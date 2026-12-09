// Package unityfs provides a pure-Go, read-only parser for UnityFS AssetBundle
// containers, SerializedFile object databases, and TypeTree object deserialization,
// modeled on K0lb3/UnityPy.
package unityfs

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"strings"
)

const (
	// DefaultFallbackUnityVersion is used when a bundle or SerializedFile reports
	// an empty or "0.0.0" Unity version string (matching UnityPy).
	DefaultFallbackUnityVersion = "2.5.0f5"
	// DefaultMaxUncompressedSize caps total decompressed payload allocation (512 MiB).
	DefaultMaxUncompressedSize int64 = 512 << 20
	// DefaultMaxLZMADictSize caps the LZMA dictionary size accepted from a block header (128 MiB).
	DefaultMaxLZMADictSize uint32 = 128 << 20
)

type parseConfig struct {
	fallbackUnityVersion string
	maxUncompressedSize  int64
	maxLZMADictSize      uint32
	customDecompressors  map[CompressionType]Decompressor
	skipSerializedFiles  bool
}

func defaultParseConfig() *parseConfig {
	return &parseConfig{
		fallbackUnityVersion: DefaultFallbackUnityVersion,
		maxUncompressedSize:  DefaultMaxUncompressedSize,
		maxLZMADictSize:      DefaultMaxLZMADictSize,
	}
}

// Option customizes UnityFS and SerializedFile parsing behavior.
type Option func(*parseConfig)

// WithFallbackUnityVersion overrides the fallback Unity version used when a bundle
// or SerializedFile contains an empty or "0.0.0" version string.
func WithFallbackUnityVersion(version string) Option {
	return func(c *parseConfig) {
		if strings.TrimSpace(version) != "" {
			c.fallbackUnityVersion = strings.TrimSpace(version)
		}
	}
}

// WithMaxUncompressedSize overrides the maximum total uncompressed byte limit (default 512 MiB).
func WithMaxUncompressedSize(limit int64) Option {
	return func(c *parseConfig) {
		if limit > 0 {
			c.maxUncompressedSize = limit
		}
	}
}

// WithMaxLZMADictSize overrides the maximum LZMA dictionary size in bytes (default 128 MiB).
func WithMaxLZMADictSize(limit uint32) Option {
	return func(c *parseConfig) {
		if limit > 0 {
			c.maxLZMADictSize = limit
		}
	}
}

// WithCustomDecompressor registers a custom decompressor for a specific CompressionType.
func WithCustomDecompressor(comp CompressionType, fn Decompressor) Option {
	return func(c *parseConfig) {
		if fn == nil {
			return
		}
		if c.customDecompressors == nil {
			c.customDecompressors = make(map[CompressionType]Decompressor)
		}
		c.customDecompressors[comp] = fn
	}
}

// WithSkipSerializedFiles skips parsing CAB-* virtual files as SerializedFiles,
// exposing only raw virtual file byte slices.
func WithSkipSerializedFiles() Option {
	return func(c *parseConfig) {
		c.skipSerializedFiles = true
	}
}

// BundleHeader contains metadata parsed from the UnityFS container header.
type BundleHeader struct {
	Signature                string
	Version                  uint32
	UnityVersion             string
	UnityRevision            string
	ParsedVersion            UnityVersion
	Size                     int64
	CompressedBlocksInfoSize uint32
	UncompressedBlocksInfoSize uint32
	Flags                    ArchiveFlags
	UsesOldArchiveFlags      bool
	UsesBlockAlignment       bool
}

// StorageBlock describes one compressed (or uncompressed) chunk in a UnityFS bundle.
type StorageBlock struct {
	UncompressedSize uint32
	CompressedSize   uint32
	Flags            uint16
	Offset           uint64
	HasOffset        bool
}

// Compression returns the CompressionType encoded in the lower 6 bits of Flags.
func (b StorageBlock) Compression() CompressionType {
	return CompressionType(b.Flags & uint16(ArchiveFlagCompressionTypeMask))
}

// IsStreamed reports whether bit 6 (0x40) of Flags is set.
func (b StorageBlock) IsStreamed() bool {
	return (b.Flags & 0x40) != 0
}

// DirectoryNode describes one virtual file entry inside the decompressed UnityFS block stream.
type DirectoryNode struct {
	Offset int64
	Size   int64
	Flags  uint32
	Path   string
}

// VirtualFileKind classifies a reconstructed file inside a UnityFS bundle.
type VirtualFileKind uint8

const (
	FileKindRaw VirtualFileKind = iota
	FileKindSerialized
	FileKindResource
	FileKindBundle
)

// String returns the human-readable virtual file kind.
func (k VirtualFileKind) String() string {
	switch k {
	case FileKindRaw:
		return "Raw"
	case FileKindSerialized:
		return "SerializedFile"
	case FileKindResource:
		return "Resource"
	case FileKindBundle:
		return "BundleFile"
	default:
		return fmt.Sprintf("VirtualFileKind(%d)", uint8(k))
	}
}

// VirtualFile represents one file extracted from a UnityFS bundle's virtual file table.
type VirtualFile struct {
	Path         string
	Name         string
	Offset       int64
	Size         int64
	Flags        uint32
	Kind         VirtualFileKind
	Data         []byte
	Serialized   *SerializedFile
	NestedBundle *BundleFile
}

// BundleFile represents a parsed UnityFS archive container and its virtual files.
type BundleFile struct {
	Header               BundleHeader
	UncompressedDataHash [16]byte
	Blocks               []StorageBlock
	Nodes                []DirectoryNode
	Files                []*VirtualFile

	filesByPath      map[string]*VirtualFile
	filesByName      map[string]*VirtualFile
	filesByLowerName map[string]*VirtualFile
}

// Parse parses a complete UnityFS bundle byte slice.
func Parse(data []byte, opts ...Option) (*BundleFile, error) {
	cfg := defaultParseConfig()
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	return parseBundle(data, cfg)
}

// ParseReader reads all bytes from r and parses them as a UnityFS bundle.
func ParseReader(r io.Reader, opts ...Option) (*BundleFile, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read unityfs stream: %w", err)
	}
	return Parse(data, opts...)
}

// ParseFile reads the file at path and parses it as a UnityFS bundle.
func ParseFile(filePath string, opts ...Option) (*BundleFile, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("read unityfs file %q: %w", filePath, err)
	}
	return Parse(data, opts...)
}

func parseBundle(data []byte, cfg *parseConfig) (*BundleFile, error) {
	r := newBinaryReader(data, binary.BigEndian)

	sig, err := r.readCString(64)
	if err != nil {
		return nil, fmt.Errorf("read bundle signature: %w", err)
	}
	ver, err := r.readUint32()
	if err != nil {
		return nil, fmt.Errorf("read bundle version: %w", err)
	}
	unityVer, err := r.readCString(256)
	if err != nil {
		return nil, fmt.Errorf("read bundle unity version: %w", err)
	}
	unityRev, err := r.readCString(256)
	if err != nil {
		return nil, fmt.Errorf("read bundle unity revision: %w", err)
	}

	switch sig {
	case "UnityFS":
		// Supported.
	case "UnityWeb", "UnityRaw":
		if ver != 6 {
			return nil, fmt.Errorf("%w: %s version %d", ErrUnsupportedVersion, sig, ver)
		}
	case "UnityArchive":
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedVersion, sig)
	default:
		return nil, fmt.Errorf("%w: %q", ErrInvalidSignature, sig)
	}

	size, err := r.readInt64()
	if err != nil {
		return nil, fmt.Errorf("read bundle size: %w", err)
	}
	compBlocksInfoSize, err := r.readUint32()
	if err != nil {
		return nil, fmt.Errorf("read compressed blocks info size: %w", err)
	}
	uncompBlocksInfoSize, err := r.readUint32()
	if err != nil {
		return nil, fmt.Errorf("read uncompressed blocks info size: %w", err)
	}
	flagsRaw, err := r.readUint32()
	if err != nil {
		return nil, fmt.Errorf("read archive flags: %w", err)
	}
	flags := ArchiveFlags(flagsRaw)

	// UnityWeb / UnityRaw v6 includes an extra padding byte after flags.
	if sig != "UnityFS" {
		if _, err := r.readUint8(); err != nil {
			return nil, fmt.Errorf("read legacy v6 padding byte: %w", err)
		}
	}

	parsedVer := resolveUnityVersion(unityRev, cfg.fallbackUnityVersion)
	usesOldFlags := parsedVer.UsesOldArchiveFlags()

	if usesOldFlags {
		if (flags & ArchiveFlagOldUsesAssetBundleEncryption) != 0 {
			return nil, fmt.Errorf("%w: legacy Unity CN encryption flag 0x%x", ErrUnsupportedEncryption, uint32(flags))
		}
	} else {
		if (flags & ArchiveFlagUsesAssetBundleEncryption) != 0 {
			return nil, fmt.Errorf("%w: Unity CN encryption flag 0x%x", ErrUnsupportedEncryption, uint32(flags))
		}
	}

	usesBlockAlignment := false
	if parsedVer.NeedsHeaderBlockAlignment(ver) {
		if err := r.align(16); err != nil {
			return nil, fmt.Errorf("align bundle header to 16 bytes: %w", err)
		}
		usesBlockAlignment = true
	}

	if int64(uncompBlocksInfoSize) > cfg.maxUncompressedSize {
		return nil, fmt.Errorf("blocks info uncompressed size %d exceeds limit %d: %w", uncompBlocksInfoSize, cfg.maxUncompressedSize, ErrSizeLimitExceeded)
	}

	start := r.position()
	var compBlocksInfo []byte
	if (flags & ArchiveFlagBlocksInfoAtTheEnd) != 0 {
		if int64(compBlocksInfoSize) > int64(r.length()-start) {
			return nil, fmt.Errorf("blocks info at end (%d bytes) overlaps header at offset %d (len %d): %w",
				compBlocksInfoSize, start, r.length(), io.ErrUnexpectedEOF)
		}
		if err := r.seek(r.length() - int(compBlocksInfoSize)); err != nil {
			return nil, fmt.Errorf("seek blocks info at end: %w", err)
		}
		compBlocksInfo, err = r.readBytesView(int(compBlocksInfoSize))
		if err != nil {
			return nil, fmt.Errorf("read blocks info at end: %w", err)
		}
		if err := r.seek(start); err != nil {
			return nil, fmt.Errorf("restore reader position after blocks info: %w", err)
		}
	} else {
		compBlocksInfo, err = r.readBytesView(int(compBlocksInfoSize))
		if err != nil {
			return nil, fmt.Errorf("read blocks info: %w", err)
		}
	}

	blocksInfoComp := CompressionType(flags & ArchiveFlagCompressionTypeMask)
	blocksInfoBytes, err := decompressBlock(blocksInfoComp, compBlocksInfo, int(uncompBlocksInfoSize), cfg)
	if err != nil {
		return nil, fmt.Errorf("decompress blocks info (%s): %w", blocksInfoComp, err)
	}

	biReader := newBinaryReader(blocksInfoBytes, binary.BigEndian)
	hashBytes, err := biReader.readBytesView(16)
	if err != nil {
		return nil, fmt.Errorf("read uncompressed data hash: %w", err)
	}
	var dataHash [16]byte
	copy(dataHash[:], hashBytes)

	blocksCount, err := biReader.readInt32()
	if err != nil {
		return nil, fmt.Errorf("read storage block count: %w", err)
	}
	if blocksCount < 0 {
		return nil, fmt.Errorf("negative storage block count %d", blocksCount)
	}
	minBlockBytes := 10
	if ver >= 9 {
		minBlockBytes = 18
	}
	if int64(blocksCount)*int64(minBlockBytes) > int64(biReader.remaining()) {
		return nil, fmt.Errorf("storage block count %d exceeds blocks info buffer: %w", blocksCount, io.ErrUnexpectedEOF)
	}

	blocks := make([]StorageBlock, int(blocksCount))
	var totalUncompressed uint64
	for i := 0; i < int(blocksCount); i++ {
		uSize, err := biReader.readUint32()
		if err != nil {
			return nil, fmt.Errorf("read block %d uncompressed size: %w", i, err)
		}
		cSize, err := biReader.readUint32()
		if err != nil {
			return nil, fmt.Errorf("read block %d compressed size: %w", i, err)
		}
		bFlags, err := biReader.readUint16()
		if err != nil {
			return nil, fmt.Errorf("read block %d flags: %w", i, err)
		}
		blk := StorageBlock{
			UncompressedSize: uSize,
			CompressedSize:   cSize,
			Flags:            bFlags,
		}
		if ver >= 9 {
			off, err := biReader.readUint64()
			if err != nil {
				return nil, fmt.Errorf("read block %d offset: %w", i, err)
			}
			blk.Offset = off
			blk.HasOffset = true
		}
		if uint64(uSize) > uint64(cfg.maxUncompressedSize)-totalUncompressed {
			return nil, fmt.Errorf("total uncompressed block size exceeds limit %d: %w", cfg.maxUncompressedSize, ErrSizeLimitExceeded)
		}
		totalUncompressed += uint64(uSize)
		blocks[i] = blk
	}

	nodesCount, err := biReader.readInt32()
	if err != nil {
		return nil, fmt.Errorf("read directory node count: %w", err)
	}
	if nodesCount < 0 {
		return nil, fmt.Errorf("negative directory node count %d", nodesCount)
	}
	if int64(nodesCount)*21 > int64(biReader.remaining()) {
		return nil, fmt.Errorf("directory node count %d exceeds blocks info buffer: %w", nodesCount, io.ErrUnexpectedEOF)
	}

	nodes := make([]DirectoryNode, int(nodesCount))
	for i := 0; i < int(nodesCount); i++ {
		off, err := biReader.readInt64()
		if err != nil {
			return nil, fmt.Errorf("read directory node %d offset: %w", i, err)
		}
		nSize, err := biReader.readInt64()
		if err != nil {
			return nil, fmt.Errorf("read directory node %d size: %w", i, err)
		}
		nFlags, err := biReader.readUint32()
		if err != nil {
			return nil, fmt.Errorf("read directory node %d flags: %w", i, err)
		}
		nPath, err := biReader.readCString(4096)
		if err != nil {
			return nil, fmt.Errorf("read directory node %d path: %w", i, err)
		}
		nodes[i] = DirectoryNode{
			Offset: off,
			Size:   nSize,
			Flags:  nFlags,
			Path:   nPath,
		}
	}

	if !usesOldFlags && (flags&ArchiveFlagBlockInfoNeedPaddingAtStart) != 0 {
		if err := r.align(16); err != nil {
			return nil, fmt.Errorf("align data blocks to 16 bytes: %w", err)
		}
	}

	baseOffset := r.position()
	if totalUncompressed > math.MaxInt {
		return nil, fmt.Errorf("total uncompressed size %d overflows int: %w", totalUncompressed, ErrSizeLimitExceeded)
	}
	payload := make([]byte, int(totalUncompressed))
	writePos := 0
	for i, blk := range blocks {
		if blk.HasOffset {
			if blk.Offset > uint64(r.length()-baseOffset) {
				return nil, fmt.Errorf("block %d offset %d exceeds bundle length %d: %w", i, blk.Offset, r.length(), io.ErrUnexpectedEOF)
			}
			if err := r.seek(baseOffset + int(blk.Offset)); err != nil {
				return nil, fmt.Errorf("seek block %d: %w", i, err)
			}
		}
		compBytes, err := r.readBytesView(int(blk.CompressedSize))
		if err != nil {
			return nil, fmt.Errorf("read block %d (%d bytes): %w", i, blk.CompressedSize, err)
		}
		decBytes, err := decompressBlock(blk.Compression(), compBytes, int(blk.UncompressedSize), cfg)
		if err != nil {
			return nil, fmt.Errorf("decompress block %d (%s): %w", i, blk.Compression(), err)
		}
		copy(payload[writePos:writePos+len(decBytes)], decBytes)
		writePos += len(decBytes)
	}

	bundle := &BundleFile{
		Header: BundleHeader{
			Signature:                  sig,
			Version:                    ver,
			UnityVersion:               unityVer,
			UnityRevision:              unityRev,
			ParsedVersion:              parsedVer,
			Size:                       size,
			CompressedBlocksInfoSize:   compBlocksInfoSize,
			UncompressedBlocksInfoSize: uncompBlocksInfoSize,
			Flags:                      flags,
			UsesOldArchiveFlags:        usesOldFlags,
			UsesBlockAlignment:         usesBlockAlignment,
		},
		UncompressedDataHash: dataHash,
		Blocks:               blocks,
		Nodes:                nodes,
		Files:                make([]*VirtualFile, 0, len(nodes)),
		filesByPath:          make(map[string]*VirtualFile, len(nodes)),
		filesByName:          make(map[string]*VirtualFile, len(nodes)),
		filesByLowerName:     make(map[string]*VirtualFile, len(nodes)),
	}

	for i, node := range nodes {
		if node.Offset < 0 || node.Size < 0 || node.Offset > int64(len(payload)) || node.Size > int64(len(payload))-node.Offset {
			return nil, fmt.Errorf("directory node %d (%q) range [%d:%d] out of bounds (payload %d): %w",
				i, node.Path, node.Offset, node.Offset+node.Size, len(payload), io.ErrUnexpectedEOF)
		}
		slice := payload[node.Offset : node.Offset+node.Size]
		name := unityBaseName(node.Path)
		vf := &VirtualFile{
			Path:   node.Path,
			Name:   name,
			Offset: node.Offset,
			Size:   node.Size,
			Flags:  node.Flags,
			Kind:   classifyVirtualFile(node.Path, slice, cfg.skipSerializedFiles),
			Data:   slice,
		}
		bundle.Files = append(bundle.Files, vf)
		bundle.filesByPath[node.Path] = vf
		if _, exists := bundle.filesByName[name]; !exists {
			bundle.filesByName[name] = vf
		}
		lowerName := strings.ToLower(name)
		if _, exists := bundle.filesByLowerName[lowerName]; !exists {
			bundle.filesByLowerName[lowerName] = vf
		}
	}

	// Second pass: parse SerializedFiles and nested bundles after all VirtualFiles are registered
	// so cross-file resource/external lookups see the complete file table.
	for _, vf := range bundle.Files {
		switch vf.Kind {
		case FileKindSerialized:
			sf, err := parseSerializedFile(vf.Data, bundle, vf.Name, cfg)
			if err != nil {
				return nil, fmt.Errorf("parse serialized file %q: %w", vf.Path, err)
			}
			vf.Serialized = sf
		case FileKindBundle:
			nested, err := parseBundle(vf.Data, cfg)
			if err != nil {
				return nil, fmt.Errorf("parse nested bundle %q: %w", vf.Path, err)
			}
			vf.NestedBundle = nested
		}
	}

	return bundle, nil
}

func resolveUnityVersion(versionStr, fallback string) UnityVersion {
	if v, err := ParseUnityVersion(versionStr); err == nil && v.Major > 0 {
		return v
	}
	if v, err := ParseUnityVersion(fallback); err == nil {
		return v
	}
	v, _ := ParseUnityVersion(DefaultFallbackUnityVersion)
	return v
}

func unityBaseName(p string) string {
	normalized := strings.ReplaceAll(p, `\`, "/")
	normalized = strings.TrimRight(normalized, "/")
	if normalized == "" {
		return ""
	}
	return path.Base(normalized)
}

func classifyVirtualFile(filePath string, data []byte, skipSerialized bool) VirtualFileKind {
	lower := strings.ToLower(filePath)
	if strings.HasSuffix(lower, ".ress") || strings.HasSuffix(lower, ".resource") {
		return FileKindResource
	}
	if strings.HasSuffix(lower, ".config") || strings.HasSuffix(lower, ".xml") || strings.HasSuffix(lower, ".dat") {
		return FileKindRaw
	}
	if bytes.HasPrefix(data, []byte("UnityFS\x00")) {
		return FileKindBundle
	}
	if !skipSerialized && IsSerializedFile(data) {
		return FileKindSerialized
	}
	return FileKindRaw
}

// File looks up a virtual file by exact path or basename (falling back to case-insensitive basename).
func (b *BundleFile) File(pathOrName string) (*VirtualFile, bool) {
	if b == nil {
		return nil, false
	}
	if vf, ok := b.filesByPath[pathOrName]; ok {
		return vf, true
	}
	base := unityBaseName(pathOrName)
	if vf, ok := b.filesByName[base]; ok {
		return vf, true
	}
	if vf, ok := b.filesByLowerName[strings.ToLower(base)]; ok {
		return vf, true
	}
	return nil, false
}

// SerializedFiles returns all parsed SerializedFiles contained in the bundle, in directory order.
func (b *BundleFile) SerializedFiles() []*SerializedFile {
	if b == nil {
		return nil
	}
	var out []*SerializedFile
	for _, vf := range b.Files {
		if vf.Serialized != nil {
			out = append(out, vf.Serialized)
		}
	}
	return out
}

// ResourceFiles returns all .resS / .resource virtual files contained in the bundle.
func (b *BundleFile) ResourceFiles() []*VirtualFile {
	if b == nil {
		return nil
	}
	var out []*VirtualFile
	for _, vf := range b.Files {
		if vf.Kind == FileKindResource {
			out = append(out, vf)
		}
	}
	return out
}

// Objects returns all ObjectInfo entries across every SerializedFile in the bundle.
func (b *BundleFile) Objects() []*ObjectInfo {
	if b == nil {
		return nil
	}
	var out []*ObjectInfo
	for _, vf := range b.Files {
		if vf.Serialized != nil {
			out = append(out, vf.Serialized.Objects...)
		}
	}
	return out
}

// Container aggregates AssetBundle m_Container asset paths across all SerializedFiles in the bundle.
func (b *BundleFile) Container() map[string]*ObjectInfo {
	out := make(map[string]*ObjectInfo)
	if b == nil {
		return out
	}
	for _, sf := range b.SerializedFiles() {
		ab, err := sf.AssetBundle()
		if err != nil || ab == nil {
			continue
		}
		for _, entry := range ab.Container {
			if entry.Info.Asset.IsNull() {
				continue
			}
			if obj, err := sf.ResolvePPtr(entry.Info.Asset); err == nil && obj != nil {
				out[entry.Path] = obj
			}
		}
	}
	return out
}

// ReadResource resolves a streaming resource path (e.g. "archive:/CAB-xxxx/CAB-xxxx.resS")
// against the bundle's virtual files and returns a copy of [offset : offset+size].
func (b *BundleFile) ReadResource(resPath string, offset, size int64) ([]byte, error) {
	if b == nil {
		return nil, ErrNoParentBundle
	}
	base := unityBaseName(resPath)
	if base == "" || base == "." {
		return nil, fmt.Errorf("invalid resource path %q: %w", resPath, ErrResourceNotFound)
	}
	if offset < 0 || size < 0 {
		return nil, fmt.Errorf("invalid resource range offset=%d size=%d", offset, size)
	}

	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	candidates := []string{
		base,
		stem + ".resource",
		stem + ".assets.resS",
		stem + ".resS",
	}

	var vf *VirtualFile
	for _, cand := range candidates {
		if found, ok := b.File(cand); ok {
			vf = found
			break
		}
	}
	if vf == nil {
		return nil, fmt.Errorf("resource %q: %w", base, ErrResourceNotFound)
	}
	if offset > int64(len(vf.Data)) || size > int64(len(vf.Data))-offset {
		return nil, fmt.Errorf("resource %q range [%d:%d] exceeds size %d: %w",
			vf.Name, offset, offset+size, len(vf.Data), io.ErrUnexpectedEOF)
	}
	out := make([]byte, int(size))
	copy(out, vf.Data[offset:offset+size])
	return out, nil
}
