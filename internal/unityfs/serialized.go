package unityfs

import (
	"encoding/binary"
	"fmt"
	"io"
)

// SerializedFileHeader holds the parsed header fields of a Unity SerializedFile.
type SerializedFileHeader struct {
	MetadataSize uint32
	FileSize     int64
	Version      uint32
	DataOffset   int64
	BigEndian    bool
	Reserved     [3]byte
	Unknown      int64
}

// ByteOrder returns binary.BigEndian if BigEndian is true, otherwise binary.LittleEndian.
func (h SerializedFileHeader) ByteOrder() binary.ByteOrder {
	if h.BigEndian {
		return binary.BigEndian
	}
	return binary.LittleEndian
}

// LocalSerializedObjectIdentifier identifies a MonoScript or script type reference (v11+).
type LocalSerializedObjectIdentifier struct {
	LocalSerializedFileIndex int32
	LocalIdentifierInFile    int64
}

// FileIdentifier describes an external SerializedFile referenced by a SerializedFile.
type FileIdentifier struct {
	TempEmpty string
	GUID      [16]byte
	Type      int32
	Path      string
}

// Name returns the basename of Path.
func (f FileIdentifier) Name() string {
	return unityBaseName(f.Path)
}

// SerializedType describes one Unity class entry (and optional TypeTree) in a SerializedFile.
type SerializedType struct {
	ClassID          ClassIDType
	IsStrippedType   bool
	ScriptTypeIndex  int16
	ScriptID         [16]byte
	HasScriptID      bool
	OldTypeHash      [16]byte
	HasOldTypeHash   bool
	TypeTree         *TypeTreeNode
	ClassName        string
	NameSpace        string
	AssemblyName     string
	TypeDependencies []int32
	NodeInfo         *TypeTreeNodeInfoHandler
}

// ObjectInfo represents one entry in a SerializedFile's Object Table.
type ObjectInfo struct {
	File            *SerializedFile
	PathID          int64
	ByteStart       int64
	ByteSize        uint32
	TypeID          int32
	ClassID         ClassIDType
	SerializedType  *SerializedType
	ScriptTypeIndex int16
	IsDestroyed     uint16
	IsStripped      uint8
}

// RawData returns a slice of the object's serialized bytes.
func (o *ObjectInfo) RawData() []byte {
	if o == nil || o.File == nil {
		return nil
	}
	end := o.ByteStart + int64(o.ByteSize)
	if o.ByteStart < 0 || end > int64(len(o.File.rawData)) {
		return nil
	}
	return o.File.rawData[o.ByteStart:end]
}

// TypeTree returns the embedded TypeTree root node for this object, or nil if unavailable.
func (o *ObjectInfo) TypeTree() *TypeTreeNode {
	if o == nil || o.SerializedType == nil {
		return nil
	}
	return o.SerializedType.TypeTree
}

// ReadTypeTree decodes the object's binary payload using its embedded TypeTree.
func (o *ObjectInfo) ReadTypeTree(opts ...TypeTreeOption) (map[string]any, error) {
	if o == nil {
		return nil, fmt.Errorf("object is nil: %w", ErrNoTypeTree)
	}
	root := o.TypeTree()
	if root == nil {
		return nil, fmt.Errorf("object pathID=%d class=%s: %w", o.PathID, o.ClassID, ErrNoTypeTree)
	}
	return o.ReadTypeTreeWith(root, opts...)
}

// ReadTypeTreeWith decodes the object's binary payload using a caller-supplied TypeTree root node.
func (o *ObjectInfo) ReadTypeTreeWith(root *TypeTreeNode, opts ...TypeTreeOption) (map[string]any, error) {
	if o == nil || o.File == nil {
		return nil, fmt.Errorf("object or owning SerializedFile is nil")
	}
	if root == nil {
		return nil, ErrNoTypeTree
	}
	val, _, err := DecodeTypeTree(root, o.RawData(), o.File.Header.ByteOrder(), o.File, opts...)
	if err != nil {
		return nil, err
	}
	m, ok := val.(map[string]any)
	if !ok {
		return map[string]any{root.Name: val}, nil
	}
	return m, nil
}

// PeekName extracts m_Name (or name) from the object's TypeTree prefix without decoding
// the entire object payload. Returns ("", false) when unavailable.
func (o *ObjectInfo) PeekName() (string, bool) {
	if o == nil || o.File == nil {
		return "", false
	}
	root := o.TypeTree()
	if root == nil {
		return "", false
	}
	return peekNameFromTypeTree(root, o.RawData(), o.File.Header.ByteOrder(), o.File)
}

// SerializedFile represents a parsed Unity SerializedFile (e.g. CAB-xxxx or standalone .assets).
type SerializedFile struct {
	Name            string
	Parent          *BundleFile
	Header          SerializedFileHeader
	UnityVersion    string
	ParsedVersion   UnityVersion
	TargetPlatform  BuildTarget
	EnableTypeTree  bool
	BigIDEnabled    int32
	Types           []SerializedType
	Objects         []*ObjectInfo
	ObjectsByID     map[int64]*ObjectInfo
	ScriptTypes     []LocalSerializedObjectIdentifier
	Externals       []FileIdentifier
	RefTypes        []SerializedType
	SharedSubtrees  map[[16]byte]*TypeTreeNodeInfoHandler
	UserInformation string

	rawData []byte
}

// IsSerializedFile checks whether data starts with a plausible SerializedFile header,
// matching UnityPy's ImportHelper.check_file_type heuristic.
func IsSerializedFile(data []byte) bool {
	if len(data) < 20 {
		return false
	}
	r := newBinaryReader(data, binary.BigEndian)
	metadataSize, err := r.readUint32()
	if err != nil {
		return false
	}
	fileSize32, err := r.readUint32()
	if err != nil {
		return false
	}
	version, err := r.readUint32()
	if err != nil {
		return false
	}
	dataOffset32, err := r.readUint32()
	if err != nil {
		return false
	}

	fileSize := int64(fileSize32)
	dataOffset := int64(dataOffset32)
	if version >= 22 {
		if len(data) < 48 {
			return false
		}
		if _, err := r.readBytesView(4); err != nil { // endian + reserved[3]
			return false
		}
		if metadataSize, err = r.readUint32(); err != nil {
			return false
		}
		if fileSize, err = r.readInt64(); err != nil {
			return false
		}
		if dataOffset, err = r.readInt64(); err != nil {
			return false
		}
		if _, err = r.readInt64(); err != nil { // unknown
			return false
		}
	}

	totalLen := int64(len(data))
	if version == 0 || version > 100 {
		return false
	}
	if fileSize <= 0 || fileSize > totalLen {
		return false
	}
	if metadataSize == 0 || int64(metadataSize) > fileSize {
		return false
	}
	if dataOffset < 0 || dataOffset > fileSize {
		return false
	}
	return true
}

// ParseSerializedFile parses a standalone SerializedFile (e.g. a CAB-* or .assets file).
func ParseSerializedFile(data []byte, opts ...Option) (*SerializedFile, error) {
	cfg := defaultParseConfig()
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	return parseSerializedFile(data, nil, "", cfg)
}

func parseSerializedFile(data []byte, parent *BundleFile, name string, cfg *parseConfig) (*SerializedFile, error) {
	if len(data) < 16 {
		return nil, fmt.Errorf("serialized file too short (%d bytes): %w", len(data), io.ErrUnexpectedEOF)
	}

	r := newBinaryReader(data, binary.BigEndian)
	metaSize, err := r.readUint32()
	if err != nil {
		return nil, fmt.Errorf("read metadata_size: %w", err)
	}
	fileSize32, err := r.readUint32()
	if err != nil {
		return nil, fmt.Errorf("read file_size: %w", err)
	}
	version, err := r.readUint32()
	if err != nil {
		return nil, fmt.Errorf("read serialized version: %w", err)
	}
	dataOffset32, err := r.readUint32()
	if err != nil {
		return nil, fmt.Errorf("read data_offset: %w", err)
	}

	if version == 0 || version > 100 {
		return nil, fmt.Errorf("%w: serialized file version %d", ErrUnsupportedVersion, version)
	}

	hdr := SerializedFileHeader{
		MetadataSize: metaSize,
		FileSize:     int64(fileSize32),
		Version:      version,
		DataOffset:   int64(dataOffset32),
	}

	if hdr.Version >= 9 {
		bigEndian, err := r.readBool()
		if err != nil {
			return nil, fmt.Errorf("read endian flag: %w", err)
		}
		resBytes, err := r.readBytesView(3)
		if err != nil {
			return nil, fmt.Errorf("read reserved bytes: %w", err)
		}
		hdr.BigEndian = bigEndian
		copy(hdr.Reserved[:], resBytes)

		if hdr.Version >= 22 {
			if hdr.MetadataSize, err = r.readUint32(); err != nil {
				return nil, fmt.Errorf("read v22 metadata_size: %w", err)
			}
			if hdr.FileSize, err = r.readInt64(); err != nil {
				return nil, fmt.Errorf("read v22 file_size: %w", err)
			}
			if hdr.DataOffset, err = r.readInt64(); err != nil {
				return nil, fmt.Errorf("read v22 data_offset: %w", err)
			}
			if hdr.Unknown, err = r.readInt64(); err != nil {
				return nil, fmt.Errorf("read v22 unknown field: %w", err)
			}
		}
	} else {
		if hdr.FileSize < int64(hdr.MetadataSize) || hdr.FileSize > int64(len(data)) {
			return nil, fmt.Errorf("invalid legacy serialized file sizes (file=%d, metadata=%d, len=%d): %w",
				hdr.FileSize, hdr.MetadataSize, len(data), io.ErrUnexpectedEOF)
		}
		if err := r.seek(int(hdr.FileSize - int64(hdr.MetadataSize))); err != nil {
			return nil, fmt.Errorf("seek legacy metadata: %w", err)
		}
		bigEndian, err := r.readBool()
		if err != nil {
			return nil, fmt.Errorf("read legacy endian flag: %w", err)
		}
		hdr.BigEndian = bigEndian
	}

	r.setOrder(hdr.ByteOrder())

	sf := &SerializedFile{
		Name:           name,
		Parent:         parent,
		Header:         hdr,
		UnityVersion:   DefaultFallbackUnityVersion,
		TargetPlatform: BuildTargetUnknownPlatform,
		EnableTypeTree: true,
		rawData:        data,
	}

	if hdr.Version >= 7 {
		uv, err := r.readCString(256)
		if err != nil {
			return nil, fmt.Errorf("read unity version: %w", err)
		}
		sf.UnityVersion = uv
	}
	versionStr := sf.UnityVersion
	if versionStr == "" || versionStr == "0.0.0" {
		if parent != nil && parent.Header.UnityRevision != "" && parent.Header.UnityRevision != "0.0.0" {
			versionStr = parent.Header.UnityRevision
		} else {
			versionStr = cfg.fallbackUnityVersion
		}
	}
	sf.ParsedVersion = resolveUnityVersion(versionStr, cfg.fallbackUnityVersion)

	if hdr.Version >= 8 {
		plat, err := r.readInt32()
		if err != nil {
			return nil, fmt.Errorf("read target platform: %w", err)
		}
		sf.TargetPlatform = BuildTarget(plat)
	}

	if hdr.Version >= 13 {
		enableTT, err := r.readBool()
		if err != nil {
			return nil, fmt.Errorf("read enable_type_tree: %w", err)
		}
		sf.EnableTypeTree = enableTT
	}

	// Types
	typeCount, err := r.readInt32()
	if err != nil {
		return nil, fmt.Errorf("read type count: %w", err)
	}
	if typeCount < 0 || int64(typeCount)*4 > int64(r.remaining()) {
		return nil, fmt.Errorf("invalid type count %d (remaining %d)", typeCount, r.remaining())
	}
	sf.Types = make([]SerializedType, int(typeCount))
	for i := 0; i < int(typeCount); i++ {
		st, err := readSerializedType(r, sf, false)
		if err != nil {
			return nil, fmt.Errorf("read type %d: %w", i, err)
		}
		sf.Types[i] = st
	}

	if hdr.Version >= 7 && hdr.Version < 14 {
		bigID, err := r.readInt32()
		if err != nil {
			return nil, fmt.Errorf("read big_id_enabled: %w", err)
		}
		sf.BigIDEnabled = bigID
	}

	// Objects
	objCount, err := r.readInt32()
	if err != nil {
		return nil, fmt.Errorf("read object count: %w", err)
	}
	if objCount < 0 || int64(objCount)*12 > int64(r.remaining()) {
		return nil, fmt.Errorf("invalid object count %d (remaining %d)", objCount, r.remaining())
	}
	sf.Objects = make([]*ObjectInfo, 0, int(objCount))
	sf.ObjectsByID = make(map[int64]*ObjectInfo, int(objCount))
	for i := 0; i < int(objCount); i++ {
		obj, err := readObjectInfo(r, sf)
		if err != nil {
			return nil, fmt.Errorf("read object %d: %w", i, err)
		}
		sf.Objects = append(sf.Objects, obj)
		sf.ObjectsByID[obj.PathID] = obj
	}

	// ScriptTypes
	if hdr.Version >= 11 {
		scriptCount, err := r.readInt32()
		if err != nil {
			return nil, fmt.Errorf("read script type count: %w", err)
		}
		if scriptCount < 0 || int64(scriptCount)*8 > int64(r.remaining()) {
			return nil, fmt.Errorf("invalid script type count %d (remaining %d)", scriptCount, r.remaining())
		}
		sf.ScriptTypes = make([]LocalSerializedObjectIdentifier, int(scriptCount))
		for i := 0; i < int(scriptCount); i++ {
			fileIdx, err := r.readInt32()
			if err != nil {
				return nil, fmt.Errorf("read script type %d file index: %w", i, err)
			}
			var localID int64
			if hdr.Version < 14 {
				id32, err := r.readInt32()
				if err != nil {
					return nil, fmt.Errorf("read script type %d id: %w", i, err)
				}
				localID = int64(id32)
			} else {
				if err := r.align(4); err != nil {
					return nil, fmt.Errorf("align script type %d id: %w", i, err)
				}
				localID, err = r.readInt64()
				if err != nil {
					return nil, fmt.Errorf("read script type %d id64: %w", i, err)
				}
			}
			sf.ScriptTypes[i] = LocalSerializedObjectIdentifier{
				LocalSerializedFileIndex: fileIdx,
				LocalIdentifierInFile:    localID,
			}
		}
	}

	// Externals
	extCount, err := r.readInt32()
	if err != nil {
		return nil, fmt.Errorf("read externals count: %w", err)
	}
	if extCount < 0 {
		return nil, fmt.Errorf("negative externals count %d", extCount)
	}
	if extCount > 0 {
		sf.Externals = make([]FileIdentifier, int(extCount))
		for i := 0; i < int(extCount); i++ {
			var fi FileIdentifier
			if hdr.Version >= 6 {
				if fi.TempEmpty, err = r.readCString(4096); err != nil {
					return nil, fmt.Errorf("read external %d temp_empty: %w", i, err)
				}
			}
			if hdr.Version >= 5 {
				guidBytes, err := r.readBytesView(16)
				if err != nil {
					return nil, fmt.Errorf("read external %d guid: %w", i, err)
				}
				copy(fi.GUID[:], guidBytes)
				if fi.Type, err = r.readInt32(); err != nil {
					return nil, fmt.Errorf("read external %d type: %w", i, err)
				}
			}
			if fi.Path, err = r.readCString(4096); err != nil {
				return nil, fmt.Errorf("read external %d path: %w", i, err)
			}
			sf.Externals[i] = fi
		}
	}

	// RefTypes (v20+)
	if hdr.Version >= 20 {
		refCount, err := r.readInt32()
		if err != nil {
			return nil, fmt.Errorf("read ref_types count: %w", err)
		}
		if refCount < 0 {
			return nil, fmt.Errorf("negative ref_types count %d", refCount)
		}
		if refCount > 0 {
			sf.RefTypes = make([]SerializedType, int(refCount))
			for i := 0; i < int(refCount); i++ {
				rt, err := readSerializedType(r, sf, true)
				if err != nil {
					return nil, fmt.Errorf("read ref_type %d: %w", i, err)
				}
				sf.RefTypes[i] = rt
			}
		}
	}

	// SharedSubtrees (v26+)
	if hdr.Version >= 26 {
		subCount, err := r.readInt32()
		if err != nil {
			return nil, fmt.Errorf("read shared_subtrees count: %w", err)
		}
		if subCount < 0 {
			return nil, fmt.Errorf("negative shared_subtrees count %d", subCount)
		}
		sf.SharedSubtrees = make(map[[16]byte]*TypeTreeNodeInfoHandler, int(subCount))
		for i := 0; i < int(subCount); i++ {
			handler, err := parseTypeTreeNodeInfoHandler(r)
			if err != nil {
				return nil, fmt.Errorf("read shared_subtree %d: %w", i, err)
			}
			sf.SharedSubtrees[handler.Hash] = handler
		}
		if err := sf.resolveSharedSubtrees(); err != nil {
			return nil, fmt.Errorf("resolve shared subtrees: %w", err)
		}
	}

	// UserInformation (v5+)
	if hdr.Version >= 5 {
		if r.remaining() > 0 {
			ui, err := r.readCString(4096)
			if err != nil {
				return nil, fmt.Errorf("read user_information: %w", err)
			}
			sf.UserInformation = ui
		}
	}

	return sf, nil
}

func readSerializedType(r *binaryReader, sf *SerializedFile, isRefType bool) (SerializedType, error) {
	ver := sf.Header.Version
	classIDRaw, err := r.readInt32()
	if err != nil {
		return SerializedType{}, fmt.Errorf("read class_id: %w", err)
	}
	st := SerializedType{
		ClassID:         ClassIDType(classIDRaw),
		ScriptTypeIndex: -1,
	}

	if ver >= 16 {
		if st.IsStrippedType, err = r.readBool(); err != nil {
			return SerializedType{}, fmt.Errorf("read is_stripped_type: %w", err)
		}
	}
	if ver >= 17 {
		if st.ScriptTypeIndex, err = r.readInt16(); err != nil {
			return SerializedType{}, fmt.Errorf("read script_type_index: %w", err)
		}
	}
	if ver >= 13 {
		if (isRefType && st.ScriptTypeIndex >= 0) ||
			(ver < 16 && int32(st.ClassID) < 0) ||
			(ver >= 16 && st.ClassID == ClassIDMonoBehaviour) {
			sid, err := r.readBytesView(16)
			if err != nil {
				return SerializedType{}, fmt.Errorf("read script_id: %w", err)
			}
			copy(st.ScriptID[:], sid)
			st.HasScriptID = true
		}
		oth, err := r.readBytesView(16)
		if err != nil {
			return SerializedType{}, fmt.Errorf("read old_type_hash: %w", err)
		}
		copy(st.OldTypeHash[:], oth)
		st.HasOldTypeHash = true
	}

	if sf.EnableTypeTree {
		if ver >= 23 {
			handler, err := parseTypeTreeNodeInfoHandler(r)
			if err != nil {
				return SerializedType{}, fmt.Errorf("read typetree v23 handler: %w", err)
			}
			st.NodeInfo = handler
			if handler.Info != nil {
				st.TypeTree = handler.Info.Node
			}
		} else if ver >= 12 || ver == 10 {
			node, err := parseTypeTreeBlob(r, ver)
			if err != nil {
				return SerializedType{}, fmt.Errorf("read typetree blob: %w", err)
			}
			st.TypeTree = node
		} else {
			node, err := parseTypeTreeLegacy(r, ver)
			if err != nil {
				return SerializedType{}, fmt.Errorf("read legacy typetree: %w", err)
			}
			st.TypeTree = node
		}

		if ver >= 21 {
			if isRefType {
				if st.ClassName, err = r.readCString(4096); err != nil {
					return SerializedType{}, fmt.Errorf("read ref_type class_name: %w", err)
				}
				if st.NameSpace, err = r.readCString(4096); err != nil {
					return SerializedType{}, fmt.Errorf("read ref_type namespace: %w", err)
				}
				if st.AssemblyName, err = r.readCString(4096); err != nil {
					return SerializedType{}, fmt.Errorf("read ref_type assembly_name: %w", err)
				}
			} else {
				depCount, err := r.readInt32()
				if err != nil {
					return SerializedType{}, fmt.Errorf("read type_dependencies count: %w", err)
				}
				if depCount < 0 || int64(depCount)*4 > int64(r.remaining()) {
					return SerializedType{}, fmt.Errorf("invalid type_dependencies count %d", depCount)
				}
				if depCount > 0 {
					deps := make([]int32, int(depCount))
					for i := 0; i < int(depCount); i++ {
						if deps[i], err = r.readInt32(); err != nil {
							return SerializedType{}, fmt.Errorf("read type_dependency %d: %w", i, err)
						}
					}
					st.TypeDependencies = deps
				}
			}
		}
	}

	return st, nil
}

func readObjectInfo(r *binaryReader, sf *SerializedFile) (*ObjectInfo, error) {
	ver := sf.Header.Version
	var (
		pathID    int64
		byteStart int64
		err       error
	)

	if sf.BigIDEnabled != 0 {
		if pathID, err = r.readInt64(); err != nil {
			return nil, fmt.Errorf("read big path_id: %w", err)
		}
	} else if ver < 14 {
		id32, err := r.readInt32()
		if err != nil {
			return nil, fmt.Errorf("read path_id32: %w", err)
		}
		pathID = int64(id32)
	} else {
		if err := r.align(4); err != nil {
			return nil, fmt.Errorf("align path_id64: %w", err)
		}
		if pathID, err = r.readInt64(); err != nil {
			return nil, fmt.Errorf("read path_id64: %w", err)
		}
	}

	if ver >= 22 {
		if byteStart, err = r.readInt64(); err != nil {
			return nil, fmt.Errorf("read byte_start64: %w", err)
		}
	} else {
		bs32, err := r.readUint32()
		if err != nil {
			return nil, fmt.Errorf("read byte_start32: %w", err)
		}
		byteStart = int64(bs32)
	}
	byteStart += sf.Header.DataOffset

	byteSize, err := r.readUint32()
	if err != nil {
		return nil, fmt.Errorf("read byte_size: %w", err)
	}
	typeID, err := r.readInt32()
	if err != nil {
		return nil, fmt.Errorf("read type_id: %w", err)
	}

	var (
		classID    ClassIDType
		serType    *SerializedType
		scriptIdx  int16 = -1
		isDestr    uint16
		isStripped uint8
	)

	if ver < 16 {
		cid16, err := r.readUint16()
		if err != nil {
			return nil, fmt.Errorf("read class_id16: %w", err)
		}
		classID = ClassIDType(cid16)
		for i := range sf.Types {
			if int32(sf.Types[i].ClassID) == typeID {
				serType = &sf.Types[i]
				break
			}
		}
	} else {
		if typeID < 0 || int(typeID) >= len(sf.Types) {
			return nil, fmt.Errorf("object path_id=%d type_id=%d out of range [0,%d)", pathID, typeID, len(sf.Types))
		}
		serType = &sf.Types[typeID]
		classID = serType.ClassID
		scriptIdx = serType.ScriptTypeIndex
	}

	if ver < 11 {
		if isDestr, err = r.readUint16(); err != nil {
			return nil, fmt.Errorf("read is_destroyed: %w", err)
		}
	}
	if ver >= 11 && ver < 17 {
		if scriptIdx, err = r.readInt16(); err != nil {
			return nil, fmt.Errorf("read object script_type_index: %w", err)
		}
	}
	if ver == 15 || ver == 16 {
		if isStripped, err = r.readUint8(); err != nil {
			return nil, fmt.Errorf("read is_stripped: %w", err)
		}
	}

	if byteStart < 0 || byteStart > int64(len(sf.rawData)) || int64(byteSize) > int64(len(sf.rawData))-byteStart {
		return nil, fmt.Errorf("object path_id=%d range [%d:%d] out of bounds (file len %d): %w",
			pathID, byteStart, byteStart+int64(byteSize), len(sf.rawData), io.ErrUnexpectedEOF)
	}

	return &ObjectInfo{
		File:            sf,
		PathID:          pathID,
		ByteStart:       byteStart,
		ByteSize:        byteSize,
		TypeID:          typeID,
		ClassID:         classID,
		SerializedType:  serType,
		ScriptTypeIndex: scriptIdx,
		IsDestroyed:     isDestr,
		IsStripped:      isStripped,
	}, nil
}

// Object returns the ObjectInfo with pathID, or (nil, false) if not present.
func (sf *SerializedFile) Object(pathID int64) (*ObjectInfo, bool) {
	if sf == nil {
		return nil, false
	}
	obj, ok := sf.ObjectsByID[pathID]
	return obj, ok
}

// ObjectsByClass returns all objects matching classID in file order.
func (sf *SerializedFile) ObjectsByClass(classID ClassIDType) []*ObjectInfo {
	if sf == nil {
		return nil
	}
	var out []*ObjectInfo
	for _, obj := range sf.Objects {
		if obj.ClassID == classID {
			out = append(out, obj)
		}
	}
	return out
}

// ResolvePPtr resolves a Unity PPtr within this SerializedFile (FileID == 0) or against
// sibling SerializedFiles in the parent BundleFile (FileID > 0 via Externals).
func (sf *SerializedFile) ResolvePPtr(p PPtr) (*ObjectInfo, error) {
	if sf == nil || p.IsNull() {
		return nil, nil
	}
	if p.FileID == 0 {
		obj, ok := sf.Object(p.PathID)
		if !ok {
			return nil, fmt.Errorf("object path_id=%d not found in %q", p.PathID, sf.Name)
		}
		return obj, nil
	}
	if p.FileID < 0 || int(p.FileID) > len(sf.Externals) {
		return nil, fmt.Errorf("external file_id=%d out of range [1,%d]", p.FileID, len(sf.Externals))
	}
	if sf.Parent == nil {
		return nil, ErrNoParentBundle
	}
	ext := sf.Externals[p.FileID-1]
	vf, ok := sf.Parent.File(ext.Path)
	if !ok || vf.Serialized == nil {
		return nil, fmt.Errorf("external serialized file %q not found in bundle", ext.Path)
	}
	obj, ok := vf.Serialized.Object(p.PathID)
	if !ok {
		return nil, fmt.Errorf("object path_id=%d not found in external %q", p.PathID, ext.Path)
	}
	return obj, nil
}

// ReadResource reads streaming bytes from a .resS or .resource file in the parent bundle.
func (sf *SerializedFile) ReadResource(resPath string, offset, size int64) ([]byte, error) {
	if sf == nil || sf.Parent == nil {
		return nil, ErrNoParentBundle
	}
	return sf.Parent.ReadResource(resPath, offset, size)
}

// AssetBundle locates and parses the AssetBundle (ClassID 142) metadata object if present.
// Returns (nil, nil) if this SerializedFile does not contain an AssetBundle object.
func (sf *SerializedFile) AssetBundle() (*AssetBundleInfo, error) {
	if sf == nil {
		return nil, nil
	}
	for _, obj := range sf.Objects {
		if obj.ClassID == ClassIDAssetBundle {
			return ParseAssetBundle(obj)
		}
	}
	return nil, nil
}
