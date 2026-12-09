package unityfs

import (
	"fmt"
)

// PPtr represents a Unity object pointer referencing another object in the same
// SerializedFile (FileID == 0) or an external SerializedFile (FileID > 0).
type PPtr struct {
	FileID int32 `json:"m_FileID"`
	PathID int64 `json:"m_PathID"`
}

// IsNull reports whether the pointer refers to no object (PathID == 0).
func (p PPtr) IsNull() bool {
	return p.PathID == 0
}

// ParsePPtr extracts a PPtr from a TypeTree-decoded map[string]any.
func ParsePPtr(v any) (PPtr, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return PPtr{}, false
	}
	fid, ok1 := asInt64(m["m_FileID"])
	pid, ok2 := asInt64(m["m_PathID"])
	if !ok1 || !ok2 {
		return PPtr{}, false
	}
	return PPtr{FileID: int32(fid), PathID: pid}, true
}

// StreamingInfo describes an external byte range stored in a .resS or .resource file
// (used by Texture2D/Mesh m_StreamData and AudioClip m_Resource).
type StreamingInfo struct {
	Offset uint64 `json:"offset"`
	Size   uint32 `json:"size"`
	Path   string `json:"path"`
}

// ParseStreamingInfo extracts a StreamingInfo from a TypeTree-decoded map[string]any.
// Supports both m_StreamData keys (offset, size, path) and AudioClip m_Resource keys
// (m_Offset, m_Size, m_Source).
func ParseStreamingInfo(v any) (StreamingInfo, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return StreamingInfo{}, false
	}
	// Standard StreamingInfo (Texture2D, Mesh, etc.)
	if p, ok := m["path"].(string); ok {
		off, okOff := asUint64(m["offset"])
		sz, okSz := asUint64(m["size"])
		if okOff && okSz {
			return StreamingInfo{Offset: off, Size: uint32(sz), Path: p}, true
		}
	}
	// StreamedResource (AudioClip m_Resource)
	if src, ok := m["m_Source"].(string); ok {
		off, okOff := asUint64(m["m_Offset"])
		sz, okSz := asUint64(m["m_Size"])
		if okOff && okSz {
			return StreamingInfo{Offset: off, Size: uint32(sz), Path: src}, true
		}
	}
	return StreamingInfo{}, false
}

// ReadFrom reads the referenced streaming bytes from sf's parent BundleFile.
func (s StreamingInfo) ReadFrom(sf *SerializedFile) ([]byte, error) {
	if sf == nil {
		return nil, ErrNoParentBundle
	}
	return sf.ReadResource(s.Path, int64(s.Offset), int64(s.Size))
}

// AssetInfo describes one asset entry inside AssetBundle.m_Container.
type AssetInfo struct {
	PreloadIndex int32 `json:"preloadIndex"`
	PreloadSize  int32 `json:"preloadSize"`
	Asset        PPtr  `json:"asset"`
}

// ContainerEntry maps a bundle asset path to its AssetInfo.
type ContainerEntry struct {
	Path string    `json:"path"`
	Info AssetInfo `json:"info"`
}

// AssetBundleInfo contains parsed metadata from a Unity AssetBundle (ClassID 142) object.
type AssetBundleInfo struct {
	Name         string           `json:"m_Name"`
	PreloadTable []PPtr           `json:"m_PreloadTable"`
	Container    []ContainerEntry `json:"m_Container"`
}

// ContainerMap returns a path -> PPtr lookup map built from Container.
func (a *AssetBundleInfo) ContainerMap() map[string]PPtr {
	out := make(map[string]PPtr, len(a.Container))
	if a == nil {
		return out
	}
	for _, entry := range a.Container {
		out[entry.Path] = entry.Info.Asset
	}
	return out
}

// ParseAssetBundle parses a Unity AssetBundle (ClassID 142) object into AssetBundleInfo.
func ParseAssetBundle(obj *ObjectInfo) (*AssetBundleInfo, error) {
	if obj == nil {
		return nil, fmt.Errorf("assetbundle object is nil")
	}
	tree, err := obj.ReadTypeTree()
	if err != nil {
		return nil, fmt.Errorf("read AssetBundle typetree: %w", err)
	}
	info := &AssetBundleInfo{}
	if name, ok := tree["m_Name"].(string); ok {
		info.Name = name
	}

	if rawPreload, ok := tree["m_PreloadTable"].([]any); ok {
		info.PreloadTable = make([]PPtr, 0, len(rawPreload))
		for _, item := range rawPreload {
			if p, ok := ParsePPtr(item); ok {
				info.PreloadTable = append(info.PreloadTable, p)
			}
		}
	}

	switch rawCont := tree["m_Container"].(type) {
	case []Pair:
		info.Container = make([]ContainerEntry, 0, len(rawCont))
		for _, pair := range rawCont {
			pathStr, _ := pair.First.(string)
			ai := parseAssetInfoMap(pair.Second)
			info.Container = append(info.Container, ContainerEntry{Path: pathStr, Info: ai})
		}
	case []any:
		info.Container = make([]ContainerEntry, 0, len(rawCont))
		for _, item := range rawCont {
			if pair, ok := item.(Pair); ok {
				pathStr, _ := pair.First.(string)
				ai := parseAssetInfoMap(pair.Second)
				info.Container = append(info.Container, ContainerEntry{Path: pathStr, Info: ai})
			}
		}
	}

	return info, nil
}

func parseAssetInfoMap(v any) AssetInfo {
	m, ok := v.(map[string]any)
	if !ok {
		return AssetInfo{}
	}
	var ai AssetInfo
	if idx, ok := asInt64(m["preloadIndex"]); ok {
		ai.PreloadIndex = int32(idx)
	}
	if sz, ok := asInt64(m["preloadSize"]); ok {
		ai.PreloadSize = int32(sz)
	}
	if p, ok := ParsePPtr(m["asset"]); ok {
		ai.Asset = p
	}
	return ai
}

// TextAssetInfo holds the decoded fields of a Unity TextAsset (ClassID 49) object.
type TextAssetInfo struct {
	Name   string `json:"m_Name"`
	Script []byte `json:"m_Script"`
}

// Text returns Script as a UTF-8 string.
func (t *TextAssetInfo) Text() string {
	if t == nil {
		return ""
	}
	return string(t.Script)
}

// ParseTextAsset parses a Unity TextAsset (ClassID 49) object.
func ParseTextAsset(obj *ObjectInfo) (*TextAssetInfo, error) {
	if obj == nil {
		return nil, fmt.Errorf("textasset object is nil")
	}
	tree, err := obj.ReadTypeTree()
	if err != nil {
		return nil, fmt.Errorf("read TextAsset typetree: %w", err)
	}
	info := &TextAssetInfo{}
	if name, ok := tree["m_Name"].(string); ok {
		info.Name = name
	}
	switch s := tree["m_Script"].(type) {
	case string:
		info.Script = []byte(s)
	case []byte:
		out := make([]byte, len(s))
		copy(out, s)
		info.Script = out
	}
	return info, nil
}

// MonoBehaviourHeader holds the standard 4-field header common to every Unity MonoBehaviour.
type MonoBehaviourHeader struct {
	GameObject PPtr   `json:"m_GameObject"`
	Enabled    uint8  `json:"m_Enabled"`
	Script     PPtr   `json:"m_Script"`
	Name       string `json:"m_Name"`
}

// ParseMonoBehaviourHeader parses the standard MonoBehaviour header fields.
// When an embedded TypeTree is present it decodes the prefix via TypeTree; when stripped,
// it falls back to reading the canonical binary MonoBehaviour header layout directly.
func ParseMonoBehaviourHeader(obj *ObjectInfo) (*MonoBehaviourHeader, error) {
	if obj == nil || obj.File == nil {
		return nil, fmt.Errorf("monobehaviour object is nil")
	}
	if root := obj.TypeTree(); root != nil {
		// Decode prefix up through m_Name when available so callers don't pay to decode
		// massive custom MonoBehaviour payloads just to inspect the header.
		prefixLen := 0
		for i, ch := range root.Children {
			if ch.Name == "m_Name" {
				prefixLen = i + 1
				break
			}
		}
		if prefixLen > 0 {
			prefix := &TypeTreeNode{
				Level:    root.Level,
				Type:     root.Type,
				Name:     root.Name,
				ByteSize: root.ByteSize,
				Version:  root.Version,
				Children: root.Children[:prefixLen],
			}
			val, _, err := DecodeTypeTree(prefix, obj.RawData(), obj.File.Header.ByteOrder(), obj.File, WithCheckRead(false))
			if err == nil {
				if m, ok := val.(map[string]any); ok {
					hdr := &MonoBehaviourHeader{}
					if goPtr, ok := ParsePPtr(m["m_GameObject"]); ok {
						hdr.GameObject = goPtr
					}
					if en, ok := asUint64(m["m_Enabled"]); ok {
						hdr.Enabled = uint8(en)
					}
					if scPtr, ok := ParsePPtr(m["m_Script"]); ok {
						hdr.Script = scPtr
					}
					if name, ok := m["m_Name"].(string); ok {
						hdr.Name = name
					}
					return hdr, nil
				}
			}
		}
	}

	// Stripped TypeTree fallback: canonical binary layout
	// m_GameObject (PPtr), m_Enabled (uint8 + align4), m_Script (PPtr), m_Name (aligned string).
	r := newBinaryReader(obj.RawData(), obj.File.Header.ByteOrder())
	ver := obj.File.Header.Version
	readPPtr := func() (PPtr, error) {
		fid, err := r.readInt32()
		if err != nil {
			return PPtr{}, err
		}
		var pid int64
		if ver < 14 {
			p32, err := r.readInt32()
			if err != nil {
				return PPtr{}, err
			}
			pid = int64(p32)
		} else {
			pid, err = r.readInt64()
			if err != nil {
				return PPtr{}, err
			}
		}
		return PPtr{FileID: fid, PathID: pid}, nil
	}

	goPtr, err := readPPtr()
	if err != nil {
		return nil, fmt.Errorf("read MonoBehaviour m_GameObject: %w", err)
	}
	enabled, err := r.readUint8()
	if err != nil {
		return nil, fmt.Errorf("read MonoBehaviour m_Enabled: %w", err)
	}
	if err := r.align(4); err != nil {
		return nil, fmt.Errorf("align MonoBehaviour m_Enabled: %w", err)
	}
	scPtr, err := readPPtr()
	if err != nil {
		return nil, fmt.Errorf("read MonoBehaviour m_Script: %w", err)
	}
	name, err := r.readAlignedString()
	if err != nil {
		return nil, fmt.Errorf("read MonoBehaviour m_Name: %w", err)
	}

	return &MonoBehaviourHeader{
		GameObject: goPtr,
		Enabled:    enabled,
		Script:     scPtr,
		Name:       name,
	}, nil
}

func asInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int8:
		return int64(x), true
	case int16:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case uint:
		return int64(x), true
	case uint8:
		return int64(x), true
	case uint16:
		return int64(x), true
	case uint32:
		return int64(x), true
	case uint64:
		return int64(x), true
	default:
		return 0, false
	}
}

func asUint64(v any) (uint64, bool) {
	switch x := v.(type) {
	case uint:
		return uint64(x), true
	case uint8:
		return uint64(x), true
	case uint16:
		return uint64(x), true
	case uint32:
		return uint64(x), true
	case uint64:
		return x, true
	case int:
		if x < 0 {
			return 0, false
		}
		return uint64(x), true
	case int8:
		if x < 0 {
			return 0, false
		}
		return uint64(x), true
	case int16:
		if x < 0 {
			return 0, false
		}
		return uint64(x), true
	case int32:
		if x < 0 {
			return 0, false
		}
		return uint64(x), true
	case int64:
		if x < 0 {
			return 0, false
		}
		return uint64(x), true
	default:
		return 0, false
	}
}
