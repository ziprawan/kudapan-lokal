package unityfs

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"strings"
)

const (
	// MetaFlagAlignBytes indicates the field (or array) is 4-byte aligned after reading.
	MetaFlagAlignBytes int32 = 0x4000
	// TypeFlagSharedSubtree indicates a v26+ node whose children are resolved from SharedSubtrees.
	TypeFlagSharedSubtree uint8 = 32

	defaultMaxTypeTreeDepth = 128
	defaultMaxArrayLen      = 16 << 20
)

// TypeTreeNode describes one field or type node in a Unity TypeTree schema.
type TypeTreeNode struct {
	Level         uint8
	Type          string
	Name          string
	ByteSize      int32
	Index         int32
	Version       int32
	TypeFlags     uint8
	VariableCount int32
	MetaFlag      int32
	RefTypeHash   uint64
	Children      []*TypeTreeNode
}

// IsAligned reports whether MetaFlag has the kAlignBytes (0x4000) bit set.
func (n *TypeTreeNode) IsAligned() bool {
	return n != nil && (n.MetaFlag&MetaFlagAlignBytes) != 0
}

// IsArray reports whether TypeFlags indicates an array node (bit 0).
func (n *TypeTreeNode) IsArray() bool {
	return n != nil && (n.TypeFlags&1) != 0
}

// Flatten returns all nodes in pre-order depth-first traversal order.
func (n *TypeTreeNode) Flatten() []*TypeTreeNode {
	if n == nil {
		return nil
	}
	var out []*TypeTreeNode
	stack := []*TypeTreeNode{n}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		out = append(out, cur)
		for i := len(cur.Children) - 1; i >= 0; i-- {
			stack = append(stack, cur.Children[i])
		}
	}
	return out
}

// DumpStructure returns a human-readable indented TypeTree dump matching UnityPy/AssetRipper.
func (n *TypeTreeNode) DumpStructure() string {
	if n == nil {
		return ""
	}
	var sb strings.Builder
	dumpNode(&sb, n, "")
	return sb.String()
}

func dumpNode(sb *strings.Builder, n *TypeTreeNode, indent string) {
	if sb.Len() > 0 {
		sb.WriteByte('\n')
	}
	fmt.Fprintf(sb, "%s%s %s // ByteSize{%x}, Index{%d}, Version{%d}, TypeFlags{%d}, MetaFlag{%d}",
		indent, n.Type, n.Name, n.ByteSize, n.Index, n.Version, n.TypeFlags, n.MetaFlag)
	nextIndent := indent + "  "
	for _, ch := range n.Children {
		dumpNode(sb, ch, nextIndent)
	}
}

// TypeTreeNodeInfo holds the decoded "mhtt" blob payload for SerializedFile version >= 23.
type TypeTreeNodeInfo struct {
	Version   int32
	Node      *TypeTreeNode
	RefHashes [][16]byte
}

// TypeTreeNodeInfoHandler wraps a v23+ TypeTree hash and optional TypeTreeNodeInfo payload.
type TypeTreeNodeInfoHandler struct {
	Hash [16]byte
	Info *TypeTreeNodeInfo
}

func parseTypeTreeNodeInfoHandler(r *binaryReader) (*TypeTreeNodeInfoHandler, error) {
	hashBytes, err := r.readBytesView(16)
	if err != nil {
		return nil, fmt.Errorf("read typetree handler hash: %w", err)
	}
	var h [16]byte
	copy(h[:], hashBytes)

	serSize, err := r.readUint32()
	if err != nil {
		return nil, fmt.Errorf("read typetree handler size: %w", err)
	}
	if serSize < 8 {
		if serSize > 0 {
			if _, err := r.readBytesView(int(serSize)); err != nil {
				return nil, fmt.Errorf("skip short typetree handler payload: %w", err)
			}
		}
		return &TypeTreeNodeInfoHandler{Hash: h}, nil
	}

	magic, err := r.readBytesView(4)
	if err != nil {
		return nil, fmt.Errorf("read typetree info magic: %w", err)
	}
	if !bytes.Equal(magic, []byte("mhtt")) {
		return nil, fmt.Errorf("invalid typetree info magic %q, want \"mhtt\"", magic)
	}
	blobVer, err := r.readInt32()
	if err != nil {
		return nil, fmt.Errorf("read typetree info version: %w", err)
	}
	node, err := parseTypeTreeBlob(r, uint32(blobVer))
	if err != nil {
		return nil, fmt.Errorf("read typetree info blob: %w", err)
	}
	refHashCount, err := r.readUint32()
	if err != nil {
		return nil, fmt.Errorf("read typetree ref_hash count: %w", err)
	}
	if int64(refHashCount)*16 > int64(r.remaining()) {
		return nil, fmt.Errorf("typetree ref_hash count %d exceeds buffer: %w", refHashCount, io.ErrUnexpectedEOF)
	}
	var refHashes [][16]byte
	if refHashCount > 0 {
		refHashes = make([][16]byte, int(refHashCount))
		for i := 0; i < int(refHashCount); i++ {
			hb, err := r.readBytesView(16)
			if err != nil {
				return nil, fmt.Errorf("read typetree ref_hash %d: %w", i, err)
			}
			copy(refHashes[i][:], hb)
		}
	}

	return &TypeTreeNodeInfoHandler{
		Hash: h,
		Info: &TypeTreeNodeInfo{
			Version:   blobVer,
			Node:      node,
			RefHashes: refHashes,
		},
	}, nil
}

func (sf *SerializedFile) resolveSharedSubtrees() error {
	resolved := make(map[[16]byte][]*TypeTreeNode)
	visiting := make(map[[16]byte]bool)

	var resolveNode func(node *TypeTreeNode, hashes [][16]byte) (*TypeTreeNode, error)
	resolveNode = func(node *TypeTreeNode, hashes [][16]byte) (*TypeTreeNode, error) {
		for _, sub := range node.Flatten()[1:] {
			if (sub.TypeFlags & TypeFlagSharedSubtree) != 0 {
				if _, err := resolveNode(sub, hashes); err != nil {
					return nil, err
				}
			}
		}
		if (node.TypeFlags & TypeFlagSharedSubtree) == 0 {
			return node, nil
		}
		idx := node.RefTypeHash
		if idx >= uint64(len(hashes)) {
			return nil, fmt.Errorf("shared subtree index %d out of range [0,%d)", idx, len(hashes))
		}
		refHash := hashes[idx]
		if children, ok := resolved[refHash]; ok {
			node.Children = children
			return node, nil
		}
		if visiting[refHash] {
			return nil, fmt.Errorf("cyclic shared subtree reference %x", refHash)
		}
		handler, ok := sf.SharedSubtrees[refHash]
		if !ok {
			return nil, fmt.Errorf("shared subtree %x not found", refHash)
		}
		visiting[refHash] = true
		var children []*TypeTreeNode
		if handler.Info != nil && handler.Info.Node != nil {
			resNode, err := resolveNode(handler.Info.Node, handler.Info.RefHashes)
			if err != nil {
				return nil, err
			}
			children = resNode.Children
		}
		delete(visiting, refHash)
		resolved[refHash] = children
		node.Children = children
		return node, nil
	}

	for i := range sf.Types {
		h := sf.Types[i].NodeInfo
		if h != nil && h.Info != nil && h.Info.Node != nil {
			n, err := resolveNode(h.Info.Node, h.Info.RefHashes)
			if err != nil {
				return err
			}
			sf.Types[i].TypeTree = n
		}
	}
	for i := range sf.RefTypes {
		h := sf.RefTypes[i].NodeInfo
		if h != nil && h.Info != nil && h.Info.Node != nil {
			n, err := resolveNode(h.Info.Node, h.Info.RefHashes)
			if err != nil {
				return err
			}
			sf.RefTypes[i].TypeTree = n
		}
	}
	return nil
}

func parseTypeTreeBlob(r *binaryReader, version uint32) (*TypeTreeNode, error) {
	nodeCount, err := r.readInt32()
	if err != nil {
		return nil, fmt.Errorf("read node_count: %w", err)
	}
	strBufSize, err := r.readInt32()
	if err != nil {
		return nil, fmt.Errorf("read string_buffer_size: %w", err)
	}
	if nodeCount < 0 || strBufSize < 0 {
		return nil, fmt.Errorf("invalid typetree blob counts (nodes=%d, stringBuf=%d)", nodeCount, strBufSize)
	}

	nodeSize := 24
	if version >= 19 {
		nodeSize = 32
	}
	if int64(nodeCount)*int64(nodeSize)+int64(strBufSize) > int64(r.remaining()) {
		return nil, fmt.Errorf("typetree blob exceeds remaining buffer: %w", io.ErrUnexpectedEOF)
	}

	nodeBytes, err := r.readBytesView(int(nodeCount) * nodeSize)
	if err != nil {
		return nil, err
	}
	strBuf, err := r.readBytesView(int(strBufSize))
	if err != nil {
		return nil, err
	}
	if nodeCount == 0 {
		return nil, nil
	}

	nr := newBinaryReader(nodeBytes, r.order)
	readStr := func(val uint32) (string, error) {
		if (val & 0x80000000) == 0 {
			off := int(val)
			if off < 0 || off >= len(strBuf) {
				return "", fmt.Errorf("string buffer offset %d out of range [0,%d)", off, len(strBuf))
			}
			end := bytes.IndexByte(strBuf[off:], 0)
			if end < 0 {
				return string(strBuf[off:]), nil
			}
			return string(strBuf[off : off+end]), nil
		}
		commonOff := val & 0x7FFFFFFF
		if s, ok := CommonStrings[commonOff]; ok {
			return s, nil
		}
		return fmt.Sprintf("%d", commonOff), nil
	}

	type stackEntry struct {
		node  *TypeTreeNode
		level int
	}
	fakeRoot := &TypeTreeNode{}
	stack := []stackEntry{{node: fakeRoot, level: -1}}
	parent := stack[0]
	prev := stack[0]

	for i := 0; i < int(nodeCount); i++ {
		nodeVer, err := nr.readInt16()
		if err != nil {
			return nil, err
		}
		level, err := nr.readUint8()
		if err != nil {
			return nil, err
		}
		typeFlags, err := nr.readUint8()
		if err != nil {
			return nil, err
		}
		typeStrOff, err := nr.readUint32()
		if err != nil {
			return nil, err
		}
		nameStrOff, err := nr.readUint32()
		if err != nil {
			return nil, err
		}
		byteSize, err := nr.readInt32()
		if err != nil {
			return nil, err
		}
		index, err := nr.readInt32()
		if err != nil {
			return nil, err
		}
		metaFlag, err := nr.readInt32()
		if err != nil {
			return nil, err
		}
		var refHash uint64
		if version >= 19 {
			if refHash, err = nr.readUint64(); err != nil {
				return nil, err
			}
		}

		nodeType, err := readStr(typeStrOff)
		if err != nil {
			return nil, fmt.Errorf("node %d type string: %w", i, err)
		}
		nodeName, err := readStr(nameStrOff)
		if err != nil {
			return nil, fmt.Errorf("node %d name string: %w", i, err)
		}

		node := &TypeTreeNode{
			Level:       level,
			Type:        nodeType,
			Name:        nodeName,
			ByteSize:    byteSize,
			Index:       index,
			Version:     int32(nodeVer),
			TypeFlags:   typeFlags,
			MetaFlag:    metaFlag,
			RefTypeHash: refHash,
		}

		curLevel := int(level)
		if curLevel > prev.level {
			stack = append(stack, parent)
			parent = prev
		} else if curLevel < prev.level {
			for curLevel <= parent.level && len(stack) > 0 {
				parent = stack[len(stack)-1]
				stack = stack[:len(stack)-1]
			}
		}
		parent.node.Children = append(parent.node.Children, node)
		prev = stackEntry{node: node, level: curLevel}
	}

	if len(fakeRoot.Children) == 0 {
		return nil, nil
	}
	return fakeRoot.Children[0], nil
}

func parseTypeTreeLegacy(r *binaryReader, version uint32) (*TypeTreeNode, error) {
	return parseTypeTreeLegacyNode(r, version, 0)
}

func parseTypeTreeLegacyNode(r *binaryReader, version uint32, level uint8) (*TypeTreeNode, error) {
	if int(level) > defaultMaxTypeTreeDepth {
		return nil, fmt.Errorf("legacy typetree depth %d exceeds limit", level)
	}
	nodeType, err := r.readCString(4096)
	if err != nil {
		return nil, err
	}
	nodeName, err := r.readCString(4096)
	if err != nil {
		return nil, err
	}
	byteSize, err := r.readInt32()
	if err != nil {
		return nil, err
	}
	var varCount int32
	if version == 2 {
		if varCount, err = r.readInt32(); err != nil {
			return nil, err
		}
	}
	var index int32
	if version != 3 {
		if index, err = r.readInt32(); err != nil {
			return nil, err
		}
	}
	typeFlags, err := r.readInt32()
	if err != nil {
		return nil, err
	}
	nodeVer, err := r.readInt32()
	if err != nil {
		return nil, err
	}
	var metaFlag int32
	if version != 3 {
		if metaFlag, err = r.readInt32(); err != nil {
			return nil, err
		}
	}
	childCount, err := r.readInt32()
	if err != nil {
		return nil, err
	}
	if childCount < 0 {
		return nil, fmt.Errorf("negative legacy typetree children count %d", childCount)
	}

	node := &TypeTreeNode{
		Level:         level,
		Type:          nodeType,
		Name:          nodeName,
		ByteSize:      byteSize,
		Index:         index,
		Version:       nodeVer,
		TypeFlags:     uint8(typeFlags),
		VariableCount: varCount,
		MetaFlag:      metaFlag,
	}
	if childCount > 0 {
		node.Children = make([]*TypeTreeNode, int(childCount))
		for i := 0; i < int(childCount); i++ {
			ch, err := parseTypeTreeLegacyNode(r, version, level+1)
			if err != nil {
				return nil, err
			}
			node.Children[i] = ch
		}
	}
	return node, nil
}

// Pair represents a Unity TypeTree "pair" value (typically elements of a Unity map).
type Pair struct {
	First  any `json:"first"`
	Second any `json:"second"`
}

type typeTreeDecodeConfig struct {
	checkRead   bool
	maxDepth    int
	maxArrayLen int
}

// TypeTreeOption customizes DecodeTypeTree / ObjectInfo.ReadTypeTree.
type TypeTreeOption func(*typeTreeDecodeConfig)

// WithCheckRead controls whether DecodeTypeTree requires bytesRead == len(data) (default true).
func WithCheckRead(check bool) TypeTreeOption {
	return func(c *typeTreeDecodeConfig) {
		c.checkRead = check
	}
}

// WithMaxDepth overrides the maximum nesting depth allowed during TypeTree decoding (default 128).
func WithMaxDepth(depth int) TypeTreeOption {
	return func(c *typeTreeDecodeConfig) {
		if depth > 0 {
			c.maxDepth = depth
		}
	}
}

// WithMaxArrayLen overrides the maximum array element count allowed during TypeTree decoding.
func WithMaxArrayLen(maxLen int) TypeTreeOption {
	return func(c *typeTreeDecodeConfig) {
		if maxLen > 0 {
			c.maxArrayLen = maxLen
		}
	}
}

type decodeState struct {
	sf          *SerializedFile
	hasRegistry bool
	maxDepth    int
	maxArrayLen int
}

// DecodeTypeTree decodes binary object data according to root using UnityPy's TypeTreeHelper rules.
// Returns the decoded Go value (usually map[string]any), number of bytes consumed, and any error.
func DecodeTypeTree(
	root *TypeTreeNode,
	data []byte,
	order binary.ByteOrder,
	sf *SerializedFile,
	opts ...TypeTreeOption,
) (any, int, error) {
	if root == nil {
		return nil, 0, ErrNoTypeTree
	}
	cfg := typeTreeDecodeConfig{
		checkRead:   true,
		maxDepth:    defaultMaxTypeTreeDepth,
		maxArrayLen: defaultMaxArrayLen,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	r := newBinaryReader(data, order)
	st := decodeState{
		sf:          sf,
		maxDepth:    cfg.maxDepth,
		maxArrayLen: cfg.maxArrayLen,
	}

	val, err := decodeNodeValue(root, r, st, 0)
	if err != nil {
		return nil, r.position(), err
	}
	bytesRead := r.position()
	if cfg.checkRead && bytesRead != len(data) {
		return nil, bytesRead, fmt.Errorf("read %d of %d bytes: %w", bytesRead, len(data), ErrByteSizeMismatch)
	}
	return val, bytesRead, nil
}

func decodeNodeValue(node *TypeTreeNode, r *binaryReader, st decodeState, depth int) (any, error) {
	if depth > st.maxDepth {
		return nil, fmt.Errorf("typetree decode depth %d exceeds limit %d at %s", depth, st.maxDepth, node.Name)
	}

	align := node.IsAligned()
	var (
		val any
		err error
	)

	switch node.Type {
	case "SInt8":
		val, err = r.readInt8()
	case "UInt8", "char":
		val, err = r.readUint8()
	case "short", "SInt16":
		val, err = r.readInt16()
	case "unsigned short", "UInt16":
		val, err = r.readUint16()
	case "int", "SInt32":
		val, err = r.readInt32()
	case "unsigned int", "UInt32", "Type*":
		val, err = r.readUint32()
	case "long long", "SInt64":
		val, err = r.readInt64()
	case "unsigned long long", "UInt64", "FileSize":
		val, err = r.readUint64()
	case "float":
		val, err = r.readFloat32()
	case "double":
		val, err = r.readFloat64()
	case "bool":
		val, err = r.readBool()
	case "string":
		val, err = r.readAlignedString()
	case "TypelessData":
		val, err = r.readByteArray()
	case "pair":
		if len(node.Children) < 2 {
			return nil, fmt.Errorf("pair node %q has %d children, want 2", node.Name, len(node.Children))
		}
		first, err1 := decodeNodeValue(node.Children[0], r, st, depth+1)
		if err1 != nil {
			return nil, err1
		}
		second, err2 := decodeNodeValue(node.Children[1], r, st, depth+1)
		if err2 != nil {
			return nil, err2
		}
		val = Pair{First: first, Second: second}
	case "ReferencedObject":
		obj := make(map[string]any, len(node.Children))
		for _, ch := range node.Children {
			if ch.Type == "ReferencedObjectData" {
				refNode, refErr := lookupRefTypeNode(obj, st.sf)
				if refErr != nil {
					return nil, refErr
				}
				if refNode == nil {
					continue
				}
				chVal, chErr := decodeNodeValue(refNode, r, st, depth+1)
				if chErr != nil {
					return nil, chErr
				}
				obj[ch.Name] = chVal
			} else {
				chVal, chErr := decodeNodeValue(ch, r, st, depth+1)
				if chErr != nil {
					return nil, chErr
				}
				obj[ch.Name] = chVal
			}
		}
		val = obj
	default:
		if len(node.Children) > 0 && node.Children[0].Type == "Array" {
			arrNode := node.Children[0]
			if len(arrNode.Children) < 2 {
				return nil, fmt.Errorf("array node under %q has %d children, want 2", node.Name, len(arrNode.Children))
			}
			if arrNode.IsAligned() {
				align = true
			}
			count32, cErr := r.readInt32()
			if cErr != nil {
				return nil, fmt.Errorf("read array length for %q: %w", node.Name, cErr)
			}
			if count32 < 0 {
				return nil, fmt.Errorf("negative array length %d for %q", count32, node.Name)
			}
			count := int(count32)
			if count > st.maxArrayLen {
				return nil, fmt.Errorf("array length %d for %q exceeds limit %d", count, node.Name, st.maxArrayLen)
			}
			elem := arrNode.Children[1]
			val, err = decodeArrayElements(elem, r, st, count, depth+1)
		} else {
			obj := make(map[string]any, len(node.Children))
			childState := st
			for _, ch := range node.Children {
				if ch.Type == "ManagedReferencesRegistry" {
					if childState.hasRegistry {
						continue
					}
					childState.hasRegistry = true
				}
				chVal, chErr := decodeNodeValue(ch, r, childState, depth+1)
				if chErr != nil {
					return nil, fmt.Errorf("field %s.%s: %w", node.Name, ch.Name, chErr)
				}
				obj[ch.Name] = chVal
			}
			val = obj
		}
	}

	if err != nil {
		return nil, err
	}
	if align {
		if err := r.align(4); err != nil {
			return nil, fmt.Errorf("align field %q (%s): %w", node.Name, node.Type, err)
		}
	}
	return val, nil
}

func decodeArrayElements(elem *TypeTreeNode, r *binaryReader, st decodeState, count int, depth int) (any, error) {
	// Packed primitive and pair array paths matching UnityPyBoost TypeTreeHelper.cpp.
	switch elem.Type {
	case "UInt8", "char":
		out, err := r.readBytes(count)
		if err != nil {
			return nil, err
		}
		if elem.IsAligned() {
			if err := r.align(4); err != nil {
				return nil, err
			}
		}
		return out, nil

	case "SInt8":
		raw, err := r.readBytesView(count)
		if err != nil {
			return nil, err
		}
		out := make([]int8, count)
		for i, b := range raw {
			out[i] = int8(b)
		}
		if elem.IsAligned() {
			if err := r.align(4); err != nil {
				return nil, err
			}
		}
		return out, nil

	case "bool":
		raw, err := r.readBytesView(count)
		if err != nil {
			return nil, err
		}
		out := make([]bool, count)
		for i, b := range raw {
			out[i] = b != 0
		}
		if elem.IsAligned() {
			if err := r.align(4); err != nil {
				return nil, err
			}
		}
		return out, nil

	case "short", "SInt16":
		if count*2 > r.remaining() {
			return nil, io.ErrUnexpectedEOF
		}
		out := make([]int16, count)
		for i := 0; i < count; i++ {
			v, err := r.readInt16()
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		if elem.IsAligned() {
			if err := r.align(4); err != nil {
				return nil, err
			}
		}
		return out, nil

	case "unsigned short", "UInt16":
		if count*2 > r.remaining() {
			return nil, io.ErrUnexpectedEOF
		}
		out := make([]uint16, count)
		for i := 0; i < count; i++ {
			v, err := r.readUint16()
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		if elem.IsAligned() {
			if err := r.align(4); err != nil {
				return nil, err
			}
		}
		return out, nil

	case "int", "SInt32":
		if count*4 > r.remaining() {
			return nil, io.ErrUnexpectedEOF
		}
		out := make([]int32, count)
		for i := 0; i < count; i++ {
			v, err := r.readInt32()
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		if elem.IsAligned() {
			if err := r.align(4); err != nil {
				return nil, err
			}
		}
		return out, nil

	case "unsigned int", "UInt32", "Type*":
		if count*4 > r.remaining() {
			return nil, io.ErrUnexpectedEOF
		}
		out := make([]uint32, count)
		for i := 0; i < count; i++ {
			v, err := r.readUint32()
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		if elem.IsAligned() {
			if err := r.align(4); err != nil {
				return nil, err
			}
		}
		return out, nil

	case "long long", "SInt64":
		if count*8 > r.remaining() {
			return nil, io.ErrUnexpectedEOF
		}
		out := make([]int64, count)
		for i := 0; i < count; i++ {
			v, err := r.readInt64()
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		if elem.IsAligned() {
			if err := r.align(4); err != nil {
				return nil, err
			}
		}
		return out, nil

	case "unsigned long long", "UInt64", "FileSize":
		if count*8 > r.remaining() {
			return nil, io.ErrUnexpectedEOF
		}
		out := make([]uint64, count)
		for i := 0; i < count; i++ {
			v, err := r.readUint64()
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		if elem.IsAligned() {
			if err := r.align(4); err != nil {
				return nil, err
			}
		}
		return out, nil

	case "float":
		if count*4 > r.remaining() {
			return nil, io.ErrUnexpectedEOF
		}
		out := make([]float32, count)
		for i := 0; i < count; i++ {
			v, err := r.readFloat32()
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		if elem.IsAligned() {
			if err := r.align(4); err != nil {
				return nil, err
			}
		}
		return out, nil

	case "double":
		if count*8 > r.remaining() {
			return nil, io.ErrUnexpectedEOF
		}
		out := make([]float64, count)
		for i := 0; i < count; i++ {
			v, err := r.readFloat64()
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		if elem.IsAligned() {
			if err := r.align(4); err != nil {
				return nil, err
			}
		}
		return out, nil

	case "pair":
		if len(elem.Children) < 2 {
			return nil, fmt.Errorf("pair array element has %d children, want 2", len(elem.Children))
		}
		out := make([]Pair, count)
		for i := 0; i < count; i++ {
			first, err := decodeNodeValue(elem.Children[0], r, st, depth+1)
			if err != nil {
				return nil, err
			}
			second, err := decodeNodeValue(elem.Children[1], r, st, depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = Pair{First: first, Second: second}
		}
		if elem.IsAligned() {
			if err := r.align(4); err != nil {
				return nil, err
			}
		}
		return out, nil
	}

	// Non-primitive elements (string, TypelessData, structs, nested arrays, ReferencedObject).
	out := make([]any, count)
	for i := 0; i < count; i++ {
		v, err := decodeNodeValue(elem, r, st, depth+1)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func lookupRefTypeNode(refObj map[string]any, sf *SerializedFile) (*TypeTreeNode, error) {
	rawType, ok := refObj["type"]
	if !ok {
		return nil, fmt.Errorf("ReferencedObject missing 'type' field")
	}
	typeMap, ok := rawType.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("ReferencedObject 'type' field has unexpected Go type %T", rawType)
	}
	cls, _ := typeMap["class"].(string)
	ns, _ := typeMap["ns"].(string)
	asm, _ := typeMap["asm"].(string)

	if cls == "" {
		return nil, nil
	}
	if sf == nil || len(sf.RefTypes) == 0 {
		return nil, fmt.Errorf("SerializedFile has no ref_types to resolve %s.%s (%s)", ns, cls, asm)
	}
	for i := range sf.RefTypes {
		rt := &sf.RefTypes[i]
		if rt.ClassName == cls && rt.NameSpace == ns && rt.AssemblyName == asm {
			return rt.TypeTree, nil
		}
	}
	return nil, fmt.Errorf("referenced type not found: class=%q ns=%q asm=%q", cls, ns, asm)
}

func peekNameFromTypeTree(root *TypeTreeNode, data []byte, order binary.ByteOrder, sf *SerializedFile) (string, bool) {
	if root == nil {
		return "", false
	}
	for i, ch := range root.Children {
		if ch.Name == "m_Name" || ch.Name == "name" {
			prefix := &TypeTreeNode{
				Level:    root.Level,
				Type:     root.Type,
				Name:     root.Name,
				ByteSize: root.ByteSize,
				Version:  root.Version,
				Children: root.Children[:i+1],
			}
			val, _, err := DecodeTypeTree(prefix, data, order, sf, WithCheckRead(false))
			if err != nil {
				return "", false
			}
			m, ok := val.(map[string]any)
			if !ok {
				return "", false
			}
			s, ok := m[ch.Name].(string)
			return s, ok
		}
	}
	return "", false
}
