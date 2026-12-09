package unityfs

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pierrec/lz4/v4"
	"github.com/ulikunitz/xz/lzma"
)

// --- Synthetic UnityFS & SerializedFile test builders ---

type testVirtualFile struct {
	path  string
	flags uint32
	data  []byte
}

type testBundleSpec struct {
	signature     string
	version       uint32
	unityVersion  string
	unityRevision string
	archiveFlags  ArchiveFlags
	blockComp     CompressionType
	chunkSize     int // 0 = single block
	files         []testVirtualFile
}

func compressTestBlock(t *testing.T, comp CompressionType, src []byte) []byte {
	t.Helper()
	switch comp {
	case CompressionNone:
		return append([]byte(nil), src...)
	case CompressionLZ4, CompressionLZ4HC:
		dst := make([]byte, lz4.CompressBlockBound(len(src)))
		var c lz4.Compressor
		n, err := c.CompressBlock(src, dst)
		if err != nil {
			t.Fatalf("lz4 compress block: %v", err)
		}
		if n == 0 {
			// Incompressible tiny block; fall back only if caller explicitly wants LZ4
			// by using compressible test payloads.
			t.Fatalf("lz4 block incompressible (%d bytes); use a compressible test payload", len(src))
		}
		return dst[:n]
	case CompressionLZMA:
		var buf bytes.Buffer
		wc := lzma.WriterConfig{
			DictCap:      64 * 1024,
			SizeInHeader: true,
			Size:         int64(len(src)),
		}
		w, err := wc.NewWriter(&buf)
		if err != nil {
			t.Fatalf("lzma writer: %v", err)
		}
		if _, err := w.Write(src); err != nil {
			t.Fatalf("lzma write: %v", err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("lzma close: %v", err)
		}
		full := buf.Bytes()
		if len(full) < 13 {
			t.Fatalf("lzma output too short: %d", len(full))
		}
		// Strip the 8-byte classic uncompressed size field [5:13] to match UnityFS raw LZMA format.
		out := make([]byte, 0, len(full)-8)
		out = append(out, full[:5]...)
		out = append(out, full[13:]...)
		return out
	default:
		t.Fatalf("unsupported test compression %v", comp)
		return nil
	}
}

func alignBytes(buf *bytes.Buffer, alignment int) {
	rem := buf.Len() % alignment
	if rem != 0 {
		buf.Write(make([]byte, alignment-rem))
	}
}

func writeCString(buf *bytes.Buffer, s string) {
	buf.WriteString(s)
	buf.WriteByte(0)
}

func buildTestBundle(t *testing.T, spec testBundleSpec) []byte {
	t.Helper()
	if spec.signature == "" {
		spec.signature = "UnityFS"
	}
	if spec.version == 0 {
		spec.version = 6
	}
	if spec.unityVersion == "" {
		spec.unityVersion = "5.x.x"
	}
	if spec.unityRevision == "" {
		spec.unityRevision = "2022.3.62f2"
	}

	// Concatenate virtual files into contiguous uncompressed stream.
	var payload bytes.Buffer
	nodes := make([]DirectoryNode, len(spec.files))
	for i, vf := range spec.files {
		nodes[i] = DirectoryNode{
			Offset: int64(payload.Len()),
			Size:   int64(len(vf.data)),
			Flags:  vf.flags,
			Path:   vf.path,
		}
		payload.Write(vf.data)
	}
	rawPayload := payload.Bytes()

	// Split into chunks and compress blocks.
	chunkSize := spec.chunkSize
	if chunkSize <= 0 || chunkSize > len(rawPayload) {
		chunkSize = len(rawPayload)
	}
	if chunkSize == 0 {
		chunkSize = 1
	}

	var compBlocks bytes.Buffer
	var blocks []StorageBlock
	for off := 0; off < len(rawPayload); off += chunkSize {
		end := off + chunkSize
		if end > len(rawPayload) {
			end = len(rawPayload)
		}
		chunk := rawPayload[off:end]
		cBytes := compressTestBlock(t, spec.blockComp, chunk)
		blk := StorageBlock{
			UncompressedSize: uint32(len(chunk)),
			CompressedSize:   uint32(len(cBytes)),
			Flags:            uint16(spec.blockComp) | 0x40,
		}
		if spec.version >= 9 {
			blk.Offset = uint64(compBlocks.Len())
			blk.HasOffset = true
		}
		blocks = append(blocks, blk)
		compBlocks.Write(cBytes)
		if spec.version >= 9 {
			alignBytes(&compBlocks, 16)
		}
	}

	// Build BlocksInfo (big-endian).
	var bi bytes.Buffer
	bi.Write(bytes.Repeat([]byte{0xAB}, 16)) // uncompressedDataHash
	_ = binary.Write(&bi, binary.BigEndian, int32(len(blocks)))
	for _, blk := range blocks {
		_ = binary.Write(&bi, binary.BigEndian, blk.UncompressedSize)
		_ = binary.Write(&bi, binary.BigEndian, blk.CompressedSize)
		_ = binary.Write(&bi, binary.BigEndian, blk.Flags)
		if spec.version >= 9 {
			_ = binary.Write(&bi, binary.BigEndian, blk.Offset)
		}
	}
	_ = binary.Write(&bi, binary.BigEndian, int32(len(nodes)))
	for _, n := range nodes {
		_ = binary.Write(&bi, binary.BigEndian, n.Offset)
		_ = binary.Write(&bi, binary.BigEndian, n.Size)
		_ = binary.Write(&bi, binary.BigEndian, n.Flags)
		writeCString(&bi, n.Path)
	}

	biRaw := bi.Bytes()
	biCompType := CompressionType(spec.archiveFlags & ArchiveFlagCompressionTypeMask)
	biComp := compressTestBlock(t, biCompType, biRaw)

	// Assemble final bundle.
	var out bytes.Buffer
	writeCString(&out, spec.signature)
	_ = binary.Write(&out, binary.BigEndian, spec.version)
	writeCString(&out, spec.unityVersion)
	writeCString(&out, spec.unityRevision)

	sizePos := out.Len()
	_ = binary.Write(&out, binary.BigEndian, int64(0)) // placeholder
	_ = binary.Write(&out, binary.BigEndian, uint32(len(biComp)))
	_ = binary.Write(&out, binary.BigEndian, uint32(len(biRaw)))
	_ = binary.Write(&out, binary.BigEndian, uint32(spec.archiveFlags))

	if spec.signature != "UnityFS" {
		out.WriteByte(0)
	}

	parsedVer := resolveUnityVersion(spec.unityRevision, DefaultFallbackUnityVersion)
	if parsedVer.NeedsHeaderBlockAlignment(spec.version) {
		alignBytes(&out, 16)
	}

	usesOld := parsedVer.UsesOldArchiveFlags()
	needPreBlockPad := !usesOld && (spec.archiveFlags&ArchiveFlagBlockInfoNeedPaddingAtStart) != 0

	if (spec.archiveFlags & ArchiveFlagBlocksInfoAtTheEnd) != 0 {
		if needPreBlockPad {
			alignBytes(&out, 16)
		}
		out.Write(compBlocks.Bytes())
		out.Write(biComp)
	} else {
		out.Write(biComp)
		if needPreBlockPad {
			alignBytes(&out, 16)
		}
		out.Write(compBlocks.Bytes())
	}

	final := out.Bytes()
	binary.BigEndian.PutUint64(final[sizePos:sizePos+8], uint64(len(final)))
	return final
}

type testSerType struct {
	classID         ClassIDType
	isStripped      bool
	scriptTypeIndex int16
	scriptID        [16]byte
	oldTypeHash     [16]byte
	root            *TypeTreeNode
	className       string
	nameSpace       string
	assemblyName    string
	deps            []int32
	v23Hash         [16]byte
	v23RefHashes    [][16]byte
}

type testSerObject struct {
	pathID          int64
	typeID          int32
	classID         ClassIDType // used when version < 16
	scriptTypeIndex int16       // used when 11 <= version < 17
	isStripped      uint8       // used when version == 15 || 16
	data            []byte
}

type testSerFileSpec struct {
	version        uint32
	bigEndian      bool
	unityVersion   string
	targetPlatform BuildTarget
	enableTypeTree bool
	types          []testSerType
	objects        []testSerObject
	scriptTypes    []LocalSerializedObjectIdentifier
	externals      []FileIdentifier
	refTypes       []testSerType
	sharedSubtrees []testSerType // v26+
	userInfo       string
}

var commonStringReverse = func() map[string]uint32 {
	m := make(map[string]uint32, len(CommonStrings))
	for off, s := range CommonStrings {
		m[s] = off
	}
	return m
}()

func encodeTypeTreeBlob(root *TypeTreeNode, order binary.ByteOrder, version uint32) []byte {
	var nodesBuf bytes.Buffer
	var strBuf bytes.Buffer
	strOffsets := map[string]uint32{}

	writeStr := func(s string) uint32 {
		if off, ok := strOffsets[s]; ok {
			return off
		}
		if cOff, ok := commonStringReverse[s]; ok {
			off := cOff | 0x80000000
			strOffsets[s] = off
			return off
		}
		off := uint32(strBuf.Len())
		strBuf.WriteString(s)
		strBuf.WriteByte(0)
		strOffsets[s] = off
		return off
	}

	flat := root.Flatten()
	for _, n := range flat {
		_ = binary.Write(&nodesBuf, order, int16(n.Version))
		nodesBuf.WriteByte(n.Level)
		nodesBuf.WriteByte(n.TypeFlags)
		_ = binary.Write(&nodesBuf, order, writeStr(n.Type))
		_ = binary.Write(&nodesBuf, order, writeStr(n.Name))
		_ = binary.Write(&nodesBuf, order, n.ByteSize)
		_ = binary.Write(&nodesBuf, order, n.Index)
		_ = binary.Write(&nodesBuf, order, n.MetaFlag)
		if version >= 19 {
			_ = binary.Write(&nodesBuf, order, n.RefTypeHash)
		}
	}

	var out bytes.Buffer
	_ = binary.Write(&out, order, int32(len(flat)))
	_ = binary.Write(&out, order, int32(strBuf.Len()))
	out.Write(nodesBuf.Bytes())
	out.Write(strBuf.Bytes())
	return out.Bytes()
}

func encodeTypeTreeLegacy(n *TypeTreeNode, order binary.ByteOrder, version uint32) []byte {
	var out bytes.Buffer
	var writeNode func(cur *TypeTreeNode)
	writeNode = func(cur *TypeTreeNode) {
		writeCString(&out, cur.Type)
		writeCString(&out, cur.Name)
		_ = binary.Write(&out, order, cur.ByteSize)
		if version == 2 {
			_ = binary.Write(&out, order, cur.VariableCount)
		}
		if version != 3 {
			_ = binary.Write(&out, order, cur.Index)
		}
		_ = binary.Write(&out, order, int32(cur.TypeFlags))
		_ = binary.Write(&out, order, cur.Version)
		if version != 3 {
			_ = binary.Write(&out, order, cur.MetaFlag)
		}
		_ = binary.Write(&out, order, int32(len(cur.Children)))
		for _, ch := range cur.Children {
			writeNode(ch)
		}
	}
	writeNode(n)
	return out.Bytes()
}

func encodeTypeTreeV23Handler(st testSerType, order binary.ByteOrder, blobVer uint32) []byte {
	var info bytes.Buffer
	info.WriteString("mhtt")
	_ = binary.Write(&info, order, int32(blobVer))
	info.Write(encodeTypeTreeBlob(st.root, order, blobVer))
	_ = binary.Write(&info, order, uint32(len(st.v23RefHashes)))
	for _, rh := range st.v23RefHashes {
		info.Write(rh[:])
	}

	var out bytes.Buffer
	out.Write(st.v23Hash[:])
	_ = binary.Write(&out, order, uint32(info.Len()))
	out.Write(info.Bytes())
	return out.Bytes()
}

func buildTestSerializedFile(t *testing.T, spec testSerFileSpec) []byte {
	t.Helper()
	if spec.version == 0 {
		spec.version = 22
	}
	if spec.unityVersion == "" {
		spec.unityVersion = "2022.3.62f2"
	}
	if spec.targetPlatform == 0 {
		spec.targetPlatform = BuildTargetStandaloneWindows64
	}

	var order binary.ByteOrder = binary.LittleEndian
	if spec.bigEndian {
		order = binary.BigEndian
	}

	var meta bytes.Buffer
	var data bytes.Buffer

	if spec.version >= 7 {
		writeCString(&meta, spec.unityVersion)
	}
	if spec.version >= 8 {
		_ = binary.Write(&meta, order, int32(spec.targetPlatform))
	}
	if spec.version >= 13 {
		if spec.enableTypeTree {
			meta.WriteByte(1)
		} else {
			meta.WriteByte(0)
		}
	}

	writeSerType := func(st testSerType, isRef bool) {
		_ = binary.Write(&meta, order, int32(st.classID))
		if spec.version >= 16 {
			if st.isStripped {
				meta.WriteByte(1)
			} else {
				meta.WriteByte(0)
			}
		}
		if spec.version >= 17 {
			_ = binary.Write(&meta, order, st.scriptTypeIndex)
		}
		if spec.version >= 13 {
			if (isRef && st.scriptTypeIndex >= 0) ||
				(spec.version < 16 && int32(st.classID) < 0) ||
				(spec.version >= 16 && st.classID == ClassIDMonoBehaviour) {
				meta.Write(st.scriptID[:])
			}
			meta.Write(st.oldTypeHash[:])
		}
		if spec.enableTypeTree {
			if spec.version >= 23 {
				meta.Write(encodeTypeTreeV23Handler(st, order, spec.version))
			} else if spec.version >= 12 || spec.version == 10 {
				meta.Write(encodeTypeTreeBlob(st.root, order, spec.version))
			} else {
				meta.Write(encodeTypeTreeLegacy(st.root, order, spec.version))
			}
			if spec.version >= 21 {
				if isRef {
					writeCString(&meta, st.className)
					writeCString(&meta, st.nameSpace)
					writeCString(&meta, st.assemblyName)
				} else {
					_ = binary.Write(&meta, order, int32(len(st.deps)))
					for _, d := range st.deps {
						_ = binary.Write(&meta, order, d)
					}
				}
			}
		}
	}

	_ = binary.Write(&meta, order, int32(len(spec.types)))
	for _, st := range spec.types {
		writeSerType(st, false)
	}

	if spec.version >= 7 && spec.version < 14 {
		_ = binary.Write(&meta, order, int32(0)) // big_id_enabled
	}

	_ = binary.Write(&meta, order, int32(len(spec.objects)))
	for _, obj := range spec.objects {
		if spec.version < 14 {
			_ = binary.Write(&meta, order, int32(obj.pathID))
		} else {
			alignBytes(&meta, 4)
			_ = binary.Write(&meta, order, obj.pathID)
		}

		objStart := data.Len()
		data.Write(obj.data)
		alignBytes(&data, 8)

		if spec.version >= 22 {
			_ = binary.Write(&meta, order, int64(objStart))
		} else {
			_ = binary.Write(&meta, order, uint32(objStart))
		}
		_ = binary.Write(&meta, order, uint32(len(obj.data)))
		_ = binary.Write(&meta, order, obj.typeID)

		if spec.version < 16 {
			_ = binary.Write(&meta, order, uint16(obj.classID))
		}
		if spec.version < 11 {
			_ = binary.Write(&meta, order, uint16(0)) // is_destroyed
		}
		if spec.version >= 11 && spec.version < 17 {
			_ = binary.Write(&meta, order, obj.scriptTypeIndex)
		}
		if spec.version == 15 || spec.version == 16 {
			meta.WriteByte(obj.isStripped)
		}
	}

	if spec.version >= 11 {
		_ = binary.Write(&meta, order, int32(len(spec.scriptTypes)))
		for _, sc := range spec.scriptTypes {
			_ = binary.Write(&meta, order, sc.LocalSerializedFileIndex)
			if spec.version < 14 {
				_ = binary.Write(&meta, order, int32(sc.LocalIdentifierInFile))
			} else {
				alignBytes(&meta, 4)
				_ = binary.Write(&meta, order, sc.LocalIdentifierInFile)
			}
		}
	}

	_ = binary.Write(&meta, order, int32(len(spec.externals)))
	for _, ext := range spec.externals {
		if spec.version >= 6 {
			writeCString(&meta, ext.TempEmpty)
		}
		if spec.version >= 5 {
			meta.Write(ext.GUID[:])
			_ = binary.Write(&meta, order, ext.Type)
		}
		writeCString(&meta, ext.Path)
	}

	if spec.version >= 20 {
		_ = binary.Write(&meta, order, int32(len(spec.refTypes)))
		for _, rt := range spec.refTypes {
			writeSerType(rt, true)
		}
	}

	if spec.version >= 26 {
		_ = binary.Write(&meta, order, int32(len(spec.sharedSubtrees)))
		for _, sub := range spec.sharedSubtrees {
			meta.Write(encodeTypeTreeV23Handler(sub, order, spec.version))
		}
	}

	if spec.version >= 5 {
		writeCString(&meta, spec.userInfo)
	}

	// Build final big-endian header + metadata + aligned object data.
	headerSize := 20
	if spec.version >= 22 {
		headerSize = 48
	}
	metaSize := meta.Len()
	dataOffset := headerSize + metaSize
	if rem := dataOffset % 16; rem != 0 {
		dataOffset += 16 - rem
	}
	fileSize := dataOffset + data.Len()

	var out bytes.Buffer
	if spec.version < 22 {
		_ = binary.Write(&out, binary.BigEndian, uint32(metaSize))
		_ = binary.Write(&out, binary.BigEndian, uint32(fileSize))
		_ = binary.Write(&out, binary.BigEndian, spec.version)
		_ = binary.Write(&out, binary.BigEndian, uint32(dataOffset))
		if spec.bigEndian {
			out.WriteByte(1)
		} else {
			out.WriteByte(0)
		}
		out.Write([]byte{0, 0, 0})
	} else {
		_ = binary.Write(&out, binary.BigEndian, uint32(0))
		_ = binary.Write(&out, binary.BigEndian, uint32(0))
		_ = binary.Write(&out, binary.BigEndian, spec.version)
		_ = binary.Write(&out, binary.BigEndian, uint32(0))
		if spec.bigEndian {
			out.WriteByte(1)
		} else {
			out.WriteByte(0)
		}
		out.Write([]byte{0, 0, 0})
		_ = binary.Write(&out, binary.BigEndian, uint32(metaSize))
		_ = binary.Write(&out, binary.BigEndian, int64(fileSize))
		_ = binary.Write(&out, binary.BigEndian, int64(dataOffset))
		_ = binary.Write(&out, binary.BigEndian, int64(0))
	}
	out.Write(meta.Bytes())
	alignBytes(&out, 16)
	out.Write(data.Bytes())
	return out.Bytes()
}

func makeStringNode(level uint8, name string) *TypeTreeNode {
	return &TypeTreeNode{
		Level: level, Type: "string", Name: name, ByteSize: -1,
		Children: []*TypeTreeNode{
			{
				Level: level + 1, Type: "Array", Name: "Array", ByteSize: -1, TypeFlags: 1, MetaFlag: MetaFlagAlignBytes,
				Children: []*TypeTreeNode{
					{Level: level + 2, Type: "int", Name: "size", ByteSize: 4},
					{Level: level + 2, Type: "char", Name: "data", ByteSize: 1},
				},
			},
		},
	}
}

func makePPtrNode(level uint8, typName, name string) *TypeTreeNode {
	return &TypeTreeNode{
		Level: level, Type: typName, Name: name, ByteSize: 12,
		Children: []*TypeTreeNode{
			{Level: level + 1, Type: "int", Name: "m_FileID", ByteSize: 4},
			{Level: level + 1, Type: "SInt64", Name: "m_PathID", ByteSize: 8},
		},
	}
}

func makeTextAssetTree() *TypeTreeNode {
	return &TypeTreeNode{
		Level: 0, Type: "TextAsset", Name: "Base", ByteSize: -1,
		Children: []*TypeTreeNode{
			makeStringNode(1, "m_Name"),
			makeStringNode(1, "m_Script"),
		},
	}
}

func makeAssetBundleTree() *TypeTreeNode {
	return &TypeTreeNode{
		Level: 0, Type: "AssetBundle", Name: "Base", ByteSize: -1,
		Children: []*TypeTreeNode{
			makeStringNode(1, "m_Name"),
			{
				Level: 1, Type: "vector", Name: "m_PreloadTable", ByteSize: -1,
				Children: []*TypeTreeNode{
					{
						Level: 2, Type: "Array", Name: "Array", ByteSize: -1, TypeFlags: 1,
						Children: []*TypeTreeNode{
							{Level: 3, Type: "int", Name: "size", ByteSize: 4},
							makePPtrNode(3, "PPtr<Object>", "data"),
						},
					},
				},
			},
			{
				Level: 1, Type: "map", Name: "m_Container", ByteSize: -1,
				Children: []*TypeTreeNode{
					{
						Level: 2, Type: "Array", Name: "Array", ByteSize: -1, TypeFlags: 1,
						Children: []*TypeTreeNode{
							{Level: 3, Type: "int", Name: "size", ByteSize: 4},
							{
								Level: 3, Type: "pair", Name: "data", ByteSize: -1,
								Children: []*TypeTreeNode{
									makeStringNode(4, "first"),
									{
										Level: 4, Type: "AssetInfo", Name: "second", ByteSize: 20,
										Children: []*TypeTreeNode{
											{Level: 5, Type: "int", Name: "preloadIndex", ByteSize: 4},
											{Level: 5, Type: "int", Name: "preloadSize", ByteSize: 4},
											makePPtrNode(5, "PPtr<Object>", "asset"),
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

func writeAlignedStr(buf *bytes.Buffer, order binary.ByteOrder, s string) {
	_ = binary.Write(buf, order, int32(len(s)))
	buf.WriteString(s)
	alignBytes(buf, 4)
}

func encodeTextAssetPayload(order binary.ByteOrder, name, script string) []byte {
	var buf bytes.Buffer
	writeAlignedStr(&buf, order, name)
	writeAlignedStr(&buf, order, script)
	return buf.Bytes()
}

func encodeAssetBundlePayload(order binary.ByteOrder, name string, preload []PPtr, container []ContainerEntry) []byte {
	var buf bytes.Buffer
	writeAlignedStr(&buf, order, name)
	_ = binary.Write(&buf, order, int32(len(preload)))
	for _, p := range preload {
		_ = binary.Write(&buf, order, p.FileID)
		_ = binary.Write(&buf, order, p.PathID)
	}
	_ = binary.Write(&buf, order, int32(len(container)))
	for _, ce := range container {
		writeAlignedStr(&buf, order, ce.Path)
		_ = binary.Write(&buf, order, ce.Info.PreloadIndex)
		_ = binary.Write(&buf, order, ce.Info.PreloadSize)
		_ = binary.Write(&buf, order, ce.Info.Asset.FileID)
		_ = binary.Write(&buf, order, ce.Info.Asset.PathID)
	}
	return buf.Bytes()
}

// --- Tests ---

func TestUnityVersionAndArchiveFlagThresholds(t *testing.T) {
	cases := []struct {
		raw       string
		oldFlags  bool
		alignV6   bool
		alignV7   bool
	}{
		{"2019.4.14f1", true, false, true},
		{"2019.4.15f1", true, true, true},
		{"2020.3.33f1", true, false, true},
		{"2020.3.34f1", false, false, true},
		{"2021.3.1f1", true, false, true},
		{"2021.3.2f1", false, false, true},
		{"2022.0.9f1", true, false, true},
		{"2022.1.1f1", false, false, true},
		{"2022.3.62f2", false, false, true},
	}
	for _, tc := range cases {
		v, err := ParseUnityVersion(tc.raw)
		if err != nil {
			t.Fatalf("ParseUnityVersion(%q): %v", tc.raw, err)
		}
		if got := v.UsesOldArchiveFlags(); got != tc.oldFlags {
			t.Errorf("%s UsesOldArchiveFlags() = %v, want %v", tc.raw, got, tc.oldFlags)
		}
		if got := v.NeedsHeaderBlockAlignment(6); got != tc.alignV6 {
			t.Errorf("%s NeedsHeaderBlockAlignment(6) = %v, want %v", tc.raw, got, tc.alignV6)
		}
		if got := v.NeedsHeaderBlockAlignment(7); got != tc.alignV7 {
			t.Errorf("%s NeedsHeaderBlockAlignment(7) = %v, want %v", tc.raw, got, tc.alignV7)
		}
	}
}

func TestBundleCompressionsAndLayouts(t *testing.T) {
	// Compressible SerializedFile + .resS + .resource payload.
	scriptBody := strings.Repeat("UmaMusume story line sample text!\n", 40)
	abData := encodeAssetBundlePayload(
		binary.LittleEndian,
		"story_bundle",
		[]PPtr{{FileID: 0, PathID: 100}},
		[]ContainerEntry{{
			Path: "assets/story/hello.txt",
			Info: AssetInfo{PreloadIndex: 0, PreloadSize: 1, Asset: PPtr{FileID: 0, PathID: 100}},
		}},
	)
	txtData := encodeTextAssetPayload(binary.LittleEndian, "hello_story", scriptBody)

	sfBytes := buildTestSerializedFile(t, testSerFileSpec{
		version:        22,
		unityVersion:   "2022.3.62f2",
		targetPlatform: BuildTargetStandaloneWindows64,
		enableTypeTree: true,
		types: []testSerType{
			{classID: ClassIDAssetBundle, scriptTypeIndex: -1, root: makeAssetBundleTree()},
			{classID: ClassIDTextAsset, scriptTypeIndex: -1, root: makeTextAssetTree()},
		},
		objects: []testSerObject{
			{pathID: 1, typeID: 0, data: abData},
			{pathID: 100, typeID: 1, data: txtData},
		},
		userInfo: "test-user",
	})
	resSBytes := bytes.Repeat([]byte("PIXEL_DATA_01234"), 128)
	resAudioBytes := bytes.Repeat([]byte("FSB5_AUDIO_DATA!"), 64)

	cases := []struct {
		name         string
		version      uint32
		unityRev     string
		archiveFlags ArchiveFlags
		blockComp    CompressionType
		chunkSize    int
	}{
		{
			name:         "Uncompressed_v6_Start",
			version:      6,
			unityRev:     "2022.3.62f2",
			archiveFlags: ArchiveFlagBlocksAndDirectoryInfoCombined,
			blockComp:    CompressionNone,
		},
		{
			name:         "LZ4_v6_End_MultiChunk",
			version:      6,
			unityRev:     "2022.3.62f2",
			archiveFlags: ArchiveFlagBlocksAndDirectoryInfoCombined | ArchiveFlagBlocksInfoAtTheEnd | ArchiveFlags(CompressionLZ4),
			blockComp:    CompressionLZ4,
			chunkSize:    512,
		},
		{
			name:         "LZ4HC_v7_AlignedHeader_PreBlockPad",
			version:      7,
			unityRev:     "2022.3.62f2",
			archiveFlags: ArchiveFlagBlocksAndDirectoryInfoCombined | ArchiveFlagBlocksInfoAtTheEnd | ArchiveFlagBlockInfoNeedPaddingAtStart | ArchiveFlags(CompressionLZ4HC),
			blockComp:    CompressionLZ4HC,
			chunkSize:    1024,
		},
		{
			name:         "LZMA_v6_2019_4_15_Aligned",
			version:      6,
			unityRev:     "2019.4.15f1",
			archiveFlags: ArchiveFlagBlocksAndDirectoryInfoCombined | ArchiveFlags(CompressionLZMA),
			blockComp:    CompressionLZMA,
			chunkSize:    0,
		},
		{
			name:         "LZ4_v9_BlockOffsets",
			version:      9,
			unityRev:     "2022.3.62f2",
			archiveFlags: ArchiveFlagBlocksAndDirectoryInfoCombined | ArchiveFlagBlocksInfoAtTheEnd | ArchiveFlags(CompressionLZ4),
			blockComp:    CompressionLZ4,
			chunkSize:    768,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildTestBundle(t, testBundleSpec{
				signature:     "UnityFS",
				version:       tc.version,
				unityRevision: tc.unityRev,
				archiveFlags:  tc.archiveFlags,
				blockComp:     tc.blockComp,
				chunkSize:     tc.chunkSize,
				files: []testVirtualFile{
					{path: "CAB-abcdef0123456789", flags: DirectoryFlagSerializedFile, data: sfBytes},
					{path: "CAB-abcdef0123456789.resS", flags: 0, data: resSBytes},
					{path: "CAB-abcdef0123456789.resource", flags: 0, data: resAudioBytes},
				},
			})

			bundle, err := Parse(raw)
			if err != nil {
				t.Fatalf("Parse failed: %v", err)
			}
			if bundle.Header.Signature != "UnityFS" || bundle.Header.Version != tc.version {
				t.Fatalf("unexpected header: %+v", bundle.Header)
			}
			if len(bundle.SerializedFiles()) != 1 {
				t.Fatalf("got %d serialized files, want 1", len(bundle.SerializedFiles()))
			}
			if len(bundle.ResourceFiles()) != 2 {
				t.Fatalf("got %d resource files, want 2", len(bundle.ResourceFiles()))
			}

			sf := bundle.SerializedFiles()[0]
			if sf.TargetPlatform != BuildTargetStandaloneWindows64 {
				t.Errorf("target platform = %v, want StandaloneWindows64", sf.TargetPlatform)
			}
			if sf.UserInformation != "test-user" {
				t.Errorf("user info = %q, want %q", sf.UserInformation, "test-user")
			}

			container := bundle.Container()
			obj, ok := container["assets/story/hello.txt"]
			if !ok {
				t.Fatalf("expected container path assets/story/hello.txt, got %v", container)
			}
			if name, ok := obj.PeekName(); !ok || name != "hello_story" {
				t.Errorf("PeekName() = (%q, %v), want (hello_story, true)", name, ok)
			}

			txt, err := ParseTextAsset(obj)
			if err != nil {
				t.Fatalf("ParseTextAsset: %v", err)
			}
			if txt.Name != "hello_story" || txt.Text() != scriptBody {
				t.Errorf("TextAsset mismatch: name=%q len=%d", txt.Name, len(txt.Script))
			}

			// Verify StreamingInfo & ReadResource against .resS and .resource.
			si := StreamingInfo{Offset: 16, Size: 32, Path: "archive:/CAB-abcdef0123456789/CAB-abcdef0123456789.resS"}
			gotPix, err := si.ReadFrom(sf)
			if err != nil {
				t.Fatalf("StreamingInfo.ReadFrom(.resS): %v", err)
			}
			if !bytes.Equal(gotPix, resSBytes[16:48]) {
				t.Errorf(".resS bytes mismatch")
			}

			gotAud, err := sf.ReadResource("archive:/CAB-abcdef0123456789/CAB-abcdef0123456789.resource", 0, 16)
			if err != nil {
				t.Fatalf("ReadResource(.resource): %v", err)
			}
			if !bytes.Equal(gotAud, resAudioBytes[:16]) {
				t.Errorf(".resource bytes mismatch")
			}
		})
	}
}

func TestArchiveFlagsOldVsModernEncryption(t *testing.T) {
	// On Unity 2020.3.33f1 (old flags), 0x200 is Unity CN encryption -> ErrUnsupportedEncryption.
	oldEnc := buildTestBundle(t, testBundleSpec{
		version:       6,
		unityRevision: "2020.3.33f1",
		archiveFlags:  ArchiveFlagBlocksAndDirectoryInfoCombined | ArchiveFlagOldUsesAssetBundleEncryption,
		blockComp:     CompressionNone,
		files:         []testVirtualFile{{path: "raw.dat", data: []byte("hello")}},
	})
	_, err := Parse(oldEnc)
	if !errors.Is(err, ErrUnsupportedEncryption) {
		t.Fatalf("expected ErrUnsupportedEncryption for old 0x200, got %v", err)
	}

	// On Unity 2022.3.62f2 (modern flags), 0x1000 is Unity CN encryption -> ErrUnsupportedEncryption.
	modEnc := buildTestBundle(t, testBundleSpec{
		version:       6,
		unityRevision: "2022.3.62f2",
		archiveFlags:  ArchiveFlagBlocksAndDirectoryInfoCombined | 0x1000,
		blockComp:     CompressionNone,
		files:         []testVirtualFile{{path: "raw.dat", data: []byte("hello")}},
	})
	_, err = Parse(modEnc)
	if !errors.Is(err, ErrUnsupportedEncryption) {
		t.Fatalf("expected ErrUnsupportedEncryption for modern 0x1000, got %v", err)
	}
}

func TestSerializedFileVersionsAndEndianness(t *testing.T) {
	// Test v15 (pre-v16 ClassID in object table, ScriptTypeIndex, IsStripped) in BigEndian.
	t.Run("v15_BigEndian", func(t *testing.T) {
		payload := encodeTextAssetPayload(binary.BigEndian, "be_doc", "big endian text")
		raw := buildTestSerializedFile(t, testSerFileSpec{
			version:        15,
			bigEndian:      true,
			unityVersion:   "5.6.7f1",
			targetPlatform: BuildTargetIOS,
			enableTypeTree: true,
			types: []testSerType{
				{classID: ClassIDTextAsset, root: makeTextAssetTree()},
			},
			objects: []testSerObject{
				{pathID: 42, typeID: int32(ClassIDTextAsset), classID: ClassIDTextAsset, scriptTypeIndex: 3, isStripped: 1, data: payload},
			},
		})
		sf, err := ParseSerializedFile(raw)
		if err != nil {
			t.Fatalf("ParseSerializedFile v15 BE: %v", err)
		}
		if !sf.Header.BigEndian || sf.TargetPlatform != BuildTargetIOS {
			t.Fatalf("unexpected v15 header/platform: %+v %v", sf.Header, sf.TargetPlatform)
		}
		obj, ok := sf.Object(42)
		if !ok {
			t.Fatalf("object 42 missing")
		}
		if obj.ScriptTypeIndex != 3 || obj.IsStripped != 1 {
			t.Errorf("scriptTypeIndex=%d isStripped=%d, want 3 and 1", obj.ScriptTypeIndex, obj.IsStripped)
		}
		txt, err := ParseTextAsset(obj)
		if err != nil || txt.Name != "be_doc" || txt.Text() != "big endian text" {
			t.Fatalf("ParseTextAsset v15 BE: %v %+v", err, txt)
		}
	})

	// Test v9 legacy recursive TypeTree (no CommonString blob).
	t.Run("v9_LegacyTypeTree", func(t *testing.T) {
		payload := encodeTextAssetPayload(binary.LittleEndian, "legacy_doc", "hello legacy")
		raw := buildTestSerializedFile(t, testSerFileSpec{
			version:        9,
			unityVersion:   "4.7.2f1",
			targetPlatform: BuildTargetStandaloneWindows,
			enableTypeTree: true,
			types: []testSerType{
				{classID: ClassIDTextAsset, root: makeTextAssetTree()},
			},
			objects: []testSerObject{
				{pathID: 7, typeID: int32(ClassIDTextAsset), classID: ClassIDTextAsset, data: payload},
			},
		})
		sf, err := ParseSerializedFile(raw)
		if err != nil {
			t.Fatalf("ParseSerializedFile v9: %v", err)
		}
		obj, ok := sf.Object(7)
		if !ok {
			t.Fatalf("object 7 missing")
		}
		txt, err := ParseTextAsset(obj)
		if err != nil || txt.Text() != "hello legacy" {
			t.Fatalf("ParseTextAsset v9: %v %+v", err, txt)
		}
	})

	// Test v26 with mhtt TypeTreeNodeInfoHandler and SharedSubtrees resolution.
	t.Run("v26_SharedSubtrees", func(t *testing.T) {
		subHash := [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
		mainHash := [16]byte{0xAA, 0xBB}

		sharedRoot := &TypeTreeNode{
			Level: 0, Type: "InnerBox", Name: "Base", ByteSize: 8,
			Children: []*TypeTreeNode{
				{Level: 1, Type: "int", Name: "x", ByteSize: 4},
				{Level: 1, Type: "int", Name: "y", ByteSize: 4},
			},
		}
		mainRoot := &TypeTreeNode{
			Level: 0, Type: "CustomObj", Name: "Base", ByteSize: -1,
			Children: []*TypeTreeNode{
				makeStringNode(1, "m_Name"),
				{Level: 1, Type: "InnerBox", Name: "box", ByteSize: 8, TypeFlags: TypeFlagSharedSubtree, RefTypeHash: 0},
			},
		}

		var objBuf bytes.Buffer
		writeAlignedStr(&objBuf, binary.LittleEndian, "v26_obj")
		_ = binary.Write(&objBuf, binary.LittleEndian, int32(11))
		_ = binary.Write(&objBuf, binary.LittleEndian, int32(22))

		raw := buildTestSerializedFile(t, testSerFileSpec{
			version:        26,
			unityVersion:   "6000.0.1f1",
			enableTypeTree: true,
			types: []testSerType{
				{
					classID:         ClassIDMonoBehaviour,
					scriptTypeIndex: 0,
					root:            mainRoot,
					v23Hash:         mainHash,
					v23RefHashes:    [][16]byte{subHash},
				},
			},
			objects: []testSerObject{
				{pathID: 99, typeID: 0, data: objBuf.Bytes()},
			},
			sharedSubtrees: []testSerType{
				{root: sharedRoot, v23Hash: subHash},
			},
		})

		sf, err := ParseSerializedFile(raw)
		if err != nil {
			t.Fatalf("ParseSerializedFile v26: %v", err)
		}
		obj, ok := sf.Object(99)
		if !ok {
			t.Fatalf("object 99 missing")
		}
		m, err := obj.ReadTypeTree()
		if err != nil {
			t.Fatalf("ReadTypeTree v26: %v", err)
		}
		box := m["box"].(map[string]any)
		if m["m_Name"] != "v26_obj" || box["x"] != int32(11) || box["y"] != int32(22) {
			t.Fatalf("unexpected v26 decoded tree: %#v", m)
		}
	})
}

func TestTypeTreeRichPrimitivesArraysRefsAndRegistry(t *testing.T) {
	refTypeTree := &TypeTreeNode{
		Level: 0, Type: "MyRefPayload", Name: "Base", ByteSize: 4,
		Children: []*TypeTreeNode{
			{Level: 1, Type: "int", Name: "score", ByteSize: 4},
		},
	}

	root := &TypeTreeNode{
		Level: 0, Type: "RichTest", Name: "Base", ByteSize: -1,
		Children: []*TypeTreeNode{
			{Level: 1, Type: "bool", Name: "flag", ByteSize: 1, MetaFlag: MetaFlagAlignBytes},
			{Level: 1, Type: "SInt8", Name: "s8", ByteSize: 1},
			{Level: 1, Type: "UInt8", Name: "u8", ByteSize: 1},
			{Level: 1, Type: "SInt16", Name: "s16", ByteSize: 2},
			{Level: 1, Type: "UInt16", Name: "u16", ByteSize: 2, MetaFlag: MetaFlagAlignBytes},
			{Level: 1, Type: "int", Name: "i32", ByteSize: 4},
			{Level: 1, Type: "unsigned int", Name: "u32", ByteSize: 4},
			{Level: 1, Type: "SInt64", Name: "i64", ByteSize: 8},
			{Level: 1, Type: "FileSize", Name: "u64", ByteSize: 8},
			{Level: 1, Type: "float", Name: "f32", ByteSize: 4},
			{Level: 1, Type: "double", Name: "f64", ByteSize: 8},
			{Level: 1, Type: "TypelessData", Name: "blob", ByteSize: -1, MetaFlag: MetaFlagAlignBytes},
			{
				Level: 1, Type: "vector", Name: "bytes", ByteSize: -1,
				Children: []*TypeTreeNode{
					{
						Level: 2, Type: "Array", Name: "Array", ByteSize: -1, TypeFlags: 1, MetaFlag: MetaFlagAlignBytes,
						Children: []*TypeTreeNode{
							{Level: 3, Type: "int", Name: "size", ByteSize: 4},
							{Level: 3, Type: "UInt8", Name: "data", ByteSize: 1},
						},
					},
				},
			},
			{
				Level: 1, Type: "vector", Name: "ints", ByteSize: -1,
				Children: []*TypeTreeNode{
					{
						Level: 2, Type: "Array", Name: "Array", ByteSize: -1, TypeFlags: 1,
						Children: []*TypeTreeNode{
							{Level: 3, Type: "int", Name: "size", ByteSize: 4},
							{Level: 3, Type: "int", Name: "data", ByteSize: 4},
						},
					},
				},
			},
			{
				Level: 1, Type: "ManagedReferencesRegistry", Name: "references", ByteSize: -1,
				Children: []*TypeTreeNode{
					{Level: 2, Type: "int", Name: "version", ByteSize: 4},
					{
						Level: 2, Type: "vector", Name: "RefIds", ByteSize: -1,
						Children: []*TypeTreeNode{
							{
								Level: 3, Type: "Array", Name: "Array", ByteSize: -1, TypeFlags: 1,
								Children: []*TypeTreeNode{
									{Level: 4, Type: "int", Name: "size", ByteSize: 4},
									{
										Level: 4, Type: "ReferencedObject", Name: "data", ByteSize: -1,
										Children: []*TypeTreeNode{
											{Level: 5, Type: "SInt64", Name: "rid", ByteSize: 8},
											{
												Level: 5, Type: "ReferencedManagedType", Name: "type", ByteSize: -1,
												Children: []*TypeTreeNode{
													makeStringNode(6, "class"),
													makeStringNode(6, "ns"),
													makeStringNode(6, "asm"),
												},
											},
											{Level: 5, Type: "ReferencedObjectData", Name: "data", ByteSize: -1},
										},
									},
								},
							},
						},
					},
				},
			},
			// Duplicate ManagedReferencesRegistry must be skipped by recursion guard.
			{Level: 1, Type: "ManagedReferencesRegistry", Name: "nestedRegistryIgnored", ByteSize: -1},
		},
	}

	var buf bytes.Buffer
	order := binary.LittleEndian
	buf.WriteByte(1) // flag
	alignBytes(&buf, 4)
	_ = binary.Write(&buf, order, int8(-5))
	buf.WriteByte(200)
	_ = binary.Write(&buf, order, int16(-1234))
	_ = binary.Write(&buf, order, uint16(54321))
	alignBytes(&buf, 4)
	_ = binary.Write(&buf, order, int32(-99))
	_ = binary.Write(&buf, order, uint32(777))
	_ = binary.Write(&buf, order, int64(-1234567890123))
	_ = binary.Write(&buf, order, uint64(9876543210987))
	_ = binary.Write(&buf, order, float32(3.5))
	_ = binary.Write(&buf, order, float64(2.25))
	// TypelessData (3 bytes + align4 because MetaFlagAlignBytes set on blob node)
	_ = binary.Write(&buf, order, int32(3))
	buf.Write([]byte{0xDE, 0xAD, 0xBE})
	alignBytes(&buf, 4)
	// bytes array (3 bytes + align4 via Array MetaFlag)
	_ = binary.Write(&buf, order, int32(3))
	buf.Write([]byte{1, 2, 3})
	alignBytes(&buf, 4)
	// ints array
	_ = binary.Write(&buf, order, int32(2))
	_ = binary.Write(&buf, order, int32(10))
	_ = binary.Write(&buf, order, int32(20))
	// ManagedReferencesRegistry
	_ = binary.Write(&buf, order, int32(2)) // version
	_ = binary.Write(&buf, order, int32(2)) // 2 RefIds (one real, one null class=="")
	// Ref 0: MyRefPayload
	_ = binary.Write(&buf, order, int64(1001))
	writeAlignedStr(&buf, order, "MyRefPayload")
	writeAlignedStr(&buf, order, "Gallop")
	writeAlignedStr(&buf, order, "Assembly-CSharp")
	_ = binary.Write(&buf, order, int32(4242))
	// Ref 1: null class
	_ = binary.Write(&buf, order, int64(-2))
	writeAlignedStr(&buf, order, "")
	writeAlignedStr(&buf, order, "")
	writeAlignedStr(&buf, order, "")

	sfBytes := buildTestSerializedFile(t, testSerFileSpec{
		version:        22,
		unityVersion:   "2022.3.62f2",
		enableTypeTree: true,
		types: []testSerType{
			{classID: ClassIDMonoBehaviour, scriptTypeIndex: 0, root: root},
		},
		objects: []testSerObject{
			{pathID: 555, typeID: 0, data: buf.Bytes()},
		},
		refTypes: []testSerType{
			{
				classID:         ClassIDMonoBehaviour,
				scriptTypeIndex: 0,
				root:            refTypeTree,
				className:       "MyRefPayload",
				nameSpace:       "Gallop",
				assemblyName:    "Assembly-CSharp",
			},
		},
	})

	sf, err := ParseSerializedFile(sfBytes)
	if err != nil {
		t.Fatalf("ParseSerializedFile: %v", err)
	}
	obj, _ := sf.Object(555)
	decoded, err := obj.ReadTypeTree()
	if err != nil {
		t.Fatalf("ReadTypeTree: %v", err)
	}

	if decoded["flag"] != true || decoded["s8"] != int8(-5) || decoded["u8"] != uint8(200) {
		t.Errorf("scalar mismatch: %#v", decoded)
	}
	if math.Abs(float64(decoded["f32"].(float32))-3.5) > 1e-6 || decoded["f64"] != float64(2.25) {
		t.Errorf("float mismatch: %#v", decoded)
	}
	if !bytes.Equal(decoded["blob"].([]byte), []byte{0xDE, 0xAD, 0xBE}) {
		t.Errorf("blob mismatch: %x", decoded["blob"])
	}
	if !bytes.Equal(decoded["bytes"].([]byte), []byte{1, 2, 3}) {
		t.Errorf("bytes array mismatch: %x", decoded["bytes"])
	}
	if ints := decoded["ints"].([]int32); len(ints) != 2 || ints[0] != 10 || ints[1] != 20 {
		t.Errorf("ints mismatch: %#v", ints)
	}

	refs := decoded["references"].(map[string]any)["RefIds"].([]any)
	if len(refs) != 2 {
		t.Fatalf("expected 2 ref objects, got %d", len(refs))
	}
	ref0 := refs[0].(map[string]any)
	if ref0["rid"] != int64(1001) || ref0["data"].(map[string]any)["score"] != int32(4242) {
		t.Errorf("ref0 mismatch: %#v", ref0)
	}
	if _, hasData := refs[1].(map[string]any)["data"]; hasData {
		t.Errorf("expected null ReferencedObject to omit data field")
	}

	// Ensure JSON marshaling succeeds cleanly.
	if _, err := json.Marshal(decoded); err != nil {
		t.Fatalf("json.Marshal decoded typetree: %v", err)
	}

	// Ensure DumpStructure works.
	dump := obj.TypeTree().DumpStructure()
	if !strings.Contains(dump, "RichTest Base") || !strings.Contains(dump, "ManagedReferencesRegistry references") {
		t.Errorf("unexpected DumpStructure output:\n%s", dump)
	}

	// Ensure ErrByteSizeMismatch is raised if trailing bytes remain with checkRead=true.
	_, _, err = DecodeTypeTree(root, append(buf.Bytes(), 0x00, 0x00, 0x00, 0x00), order, sf)
	if !errors.Is(err, ErrByteSizeMismatch) {
		t.Errorf("expected ErrByteSizeMismatch, got %v", err)
	}
}

func TestMonoBehaviourHeaderStrippedFallbackAndCrossCABPPtr(t *testing.T) {
	// Build a stripped SerializedFile (EnableTypeTree == false) with a MonoBehaviour object.
	var mbPayload bytes.Buffer
	_ = binary.Write(&mbPayload, binary.LittleEndian, int32(0))    // m_GameObject.FileID
	_ = binary.Write(&mbPayload, binary.LittleEndian, int64(10))   // m_GameObject.PathID
	mbPayload.WriteByte(1)                                         // m_Enabled
	alignBytes(&mbPayload, 4)                                      // align4
	_ = binary.Write(&mbPayload, binary.LittleEndian, int32(1))    // m_Script.FileID (external #1)
	_ = binary.Write(&mbPayload, binary.LittleEndian, int64(777))  // m_Script.PathID
	writeAlignedStr(&mbPayload, binary.LittleEndian, "storytimeline_090001")
	mbPayload.Write([]byte{1, 2, 3, 4}) // trailing custom script fields

	cab1 := buildTestSerializedFile(t, testSerFileSpec{
		version:        22,
		enableTypeTree: false,
		types: []testSerType{
			{classID: ClassIDMonoBehaviour, scriptTypeIndex: 0},
		},
		objects: []testSerObject{
			{pathID: 50, typeID: 0, data: mbPayload.Bytes()},
		},
		externals: []FileIdentifier{
			{Path: "archive:/CAB-scripts/CAB-scripts"},
		},
	})

	cab2 := buildTestSerializedFile(t, testSerFileSpec{
		version:        22,
		enableTypeTree: true,
		types: []testSerType{
			{classID: ClassIDTextAsset, scriptTypeIndex: -1, root: makeTextAssetTree()},
		},
		objects: []testSerObject{
			{pathID: 777, typeID: 0, data: encodeTextAssetPayload(binary.LittleEndian, "TargetScript", "ok")},
		},
	})

	raw := buildTestBundle(t, testBundleSpec{
		version:      6,
		archiveFlags: ArchiveFlagBlocksAndDirectoryInfoCombined,
		blockComp:    CompressionNone,
		files: []testVirtualFile{
			{path: "CAB-main", flags: DirectoryFlagSerializedFile, data: cab1},
			{path: "CAB-scripts", flags: DirectoryFlagSerializedFile, data: cab2},
		},
	})

	bundle, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	sfMain := bundle.SerializedFiles()[0]
	mbObj, ok := sfMain.Object(50)
	if !ok {
		t.Fatalf("MonoBehaviour 50 missing")
	}

	// ReadTypeTree must return ErrNoTypeTree when stripped.
	if _, err := mbObj.ReadTypeTree(); !errors.Is(err, ErrNoTypeTree) {
		t.Fatalf("expected ErrNoTypeTree, got %v", err)
	}

	// ParseMonoBehaviourHeader must still succeed via binary fallback.
	hdr, err := ParseMonoBehaviourHeader(mbObj)
	if err != nil {
		t.Fatalf("ParseMonoBehaviourHeader: %v", err)
	}
	if hdr.Name != "storytimeline_090001" || hdr.Enabled != 1 || hdr.GameObject.PathID != 10 || hdr.Script.FileID != 1 || hdr.Script.PathID != 777 {
		t.Fatalf("unexpected MonoBehaviourHeader: %+v", hdr)
	}

	// Cross-CAB PPtr resolution via Externals.
	target, err := sfMain.ResolvePPtr(hdr.Script)
	if err != nil {
		t.Fatalf("ResolvePPtr external: %v", err)
	}
	if target.PathID != 777 || target.File.Name != "CAB-scripts" {
		t.Fatalf("unexpected resolved external object: pathID=%d file=%q", target.PathID, target.File.Name)
	}
}

func TestStreamingInfoAudioResource(t *testing.T) {
	info, ok := ParseStreamingInfo(map[string]any{
		"m_Source": "archive:/CAB-audio/CAB-audio.resource",
		"m_Offset": uint64(8),
		"m_Size":   uint64(4),
	})
	if !ok || info.Path != "archive:/CAB-audio/CAB-audio.resource" || info.Offset != 8 || info.Size != 4 {
		t.Fatalf("ParseStreamingInfo(m_Resource) = (%+v, %v)", info, ok)
	}
}

func TestBundleGuardrailsAndParseFileAndSkipSerialized(t *testing.T) {
	// Invalid signature.
	if _, err := Parse([]byte("NotUnityFS\x00\x00\x00\x00\x06\x00\x00")); !errors.Is(err, ErrInvalidSignature) {
		t.Errorf("expected ErrInvalidSignature, got %v", err)
	}
	// Unsupported UnityArchive.
	if _, err := Parse([]byte("UnityArchive\x00\x00\x00\x00\x01\x00\x00")); !errors.Is(err, ErrUnsupportedVersion) {
		t.Errorf("expected ErrUnsupportedVersion for UnityArchive, got %v", err)
	}

	// MaxUncompressedSize limit.
	raw := buildTestBundle(t, testBundleSpec{
		version:      6,
		archiveFlags: ArchiveFlagBlocksAndDirectoryInfoCombined,
		blockComp:    CompressionNone,
		files:        []testVirtualFile{{path: "big.bin", data: make([]byte, 4096)}},
	})
	if _, err := Parse(raw, WithMaxUncompressedSize(1024)); !errors.Is(err, ErrSizeLimitExceeded) {
		t.Errorf("expected ErrSizeLimitExceeded, got %v", err)
	}

	// MaxLZMADictSize limit.
	fakeLZMA := []byte{0x5D, 0x00, 0x00, 0x00, 0x40, 0x00} // dictSize = 1 GiB
	if _, err := decompressLZMA(fakeLZMA, 16, 1024*1024); !errors.Is(err, ErrSizeLimitExceeded) {
		t.Errorf("expected ErrSizeLimitExceeded for huge LZMA dict, got %v", err)
	}

	// Unsupported LZHAM.
	if _, err := decompressBlock(CompressionLZHAM, []byte{1, 2}, 2, defaultParseConfig()); !errors.Is(err, ErrUnsupportedCompression) {
		t.Errorf("expected ErrUnsupportedCompression for LZHAM, got %v", err)
	}

	// Custom decompressor hook + ParseFile + ParseReader + WithSkipSerializedFiles.
	tmpFile := filepath.Join(t.TempDir(), "test.bundle")
	if err := os.WriteFile(tmpFile, raw, 0o644); err != nil {
		t.Fatalf("write temp bundle: %v", err)
	}
	bFile, err := ParseFile(tmpFile, WithSkipSerializedFiles())
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	if vf, ok := bFile.File("big.bin"); !ok || len(vf.Data) != 4096 {
		t.Fatalf("expected big.bin (4096 bytes), got ok=%v", ok)
	}

	bReader, err := ParseReader(bytes.NewReader(raw))
	if err != nil || len(bReader.Files) != 1 {
		t.Fatalf("ParseReader: %v files=%d", err, len(bReader.Files))
	}
}
