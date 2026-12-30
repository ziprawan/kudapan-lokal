// Package fstree provides an immutable, arena-packed read-only directory tree
// optimized for write-once initialization and fast directory listings.
package fstree

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

var (
	// ErrInvalidPath is returned when a supplied file path is empty, ends with '/',
	// or has '.' or '..' as its file name.
	ErrInvalidPath = errors.New("invalid path")
	// ErrPathConflict is returned when a path tries to register a file where a
	// directory already exists or a directory where a file already exists.
	ErrPathConflict = errors.New("path conflict")
)

// Dir is an immutable directory node built once at startup.
// Dirs and Files are pre-sorted alphabetically and backed by contiguous arenas
// sliced with cap == len; treat both as read-only.
type Dir struct {
	Name   string
	Parent *Dir
	Dirs   []*Dir
	Files  []string
}

// Root returns the top-level directory for any node in the tree, or nil if d is nil.
func (d *Dir) Root() *Dir {
	if d == nil {
		return nil
	}
	curr := d
	for curr.Parent != nil {
		curr = curr.Parent
	}
	return curr
}

// Path reconstructs the full '/'-anchored path from root to d ("/" for root,
// "/a/b" for nested directories, or "" if d is nil).
func (d *Dir) Path() string {
	if d == nil {
		return ""
	}
	if d.Parent == nil {
		return "/"
	}
	parts, totalLen := d.collectAncestorNames()
	var b strings.Builder
	b.Grow(totalLen + len(parts))
	for i := len(parts) - 1; i >= 0; i-- {
		b.WriteByte('/')
		b.WriteString(parts[i])
	}
	return b.String()
}

// RelPath reconstructs the manifest-style relative path from root to d without
// a leading '/' ("" for root or nil, "a/b" for nested directories).
func (d *Dir) RelPath() string {
	if d == nil || d.Parent == nil {
		return ""
	}
	parts, totalLen := d.collectAncestorNames()
	var b strings.Builder
	b.Grow(totalLen + len(parts) - 1)
	for i := len(parts) - 1; i >= 0; i-- {
		if i < len(parts)-1 {
			b.WriteByte('/')
		}
		b.WriteString(parts[i])
	}
	return b.String()
}

func (d *Dir) collectAncestorNames() ([]string, int) {
	var parts []string
	totalLen := 0
	for curr := d; curr.Parent != nil; curr = curr.Parent {
		parts = append(parts, curr.Name)
		totalLen += len(curr.Name)
	}
	return parts, totalLen
}

// FilePath returns the manifest-style relative path for a file located in d
// (e.g. "story/data/file" for a nested directory, or "livesettings" at root).
// Returns "" if d is nil or name is empty.
func (d *Dir) FilePath(name string) string {
	if d == nil || name == "" {
		return ""
	}
	rel := d.RelPath()
	if rel == "" {
		return name
	}
	return rel + "/" + name
}

// FindDir looks up a direct child directory by exact name in O(log K) time.
func (d *Dir) FindDir(name string) (*Dir, bool) {
	if d == nil || len(d.Dirs) == 0 || name == "" {
		return nil, false
	}
	i, ok := slices.BinarySearchFunc(d.Dirs, name, func(sub *Dir, target string) int {
		return cmp.Compare(sub.Name, target)
	})
	if !ok {
		return nil, false
	}
	return d.Dirs[i], true
}

// Navigate walks from d (or from root if path starts with '/').
// Supports '.' and '..' segments as well as repeated or trailing '/'.
func (d *Dir) Navigate(path string) (*Dir, bool) {
	if d == nil {
		return nil, false
	}
	curr := d
	if strings.HasPrefix(path, "/") {
		curr = d.Root()
	}
	for rest := path; ; {
		seg, next, ok := nextSegment(rest)
		if !ok {
			return curr, true
		}
		rest = next

		if seg == "." {
			continue
		}
		if seg == ".." {
			if curr.Parent != nil {
				curr = curr.Parent
			}
			continue
		}
		sub, exists := curr.FindDir(seg)
		if !exists {
			return nil, false
		}
		curr = sub
	}
}

// HasFile checks whether a file exists at a relative or '/'-anchored path.
func (d *Dir) HasFile(path string) bool {
	if d == nil {
		return false
	}
	dirPath, fileName, ok := splitFilePath(path)
	if !ok {
		return false
	}
	target := d
	if dirPath != "" {
		target, ok = d.Navigate(dirPath)
		if !ok {
			return false
		}
	}
	_, found := slices.BinarySearch(target.Files, fileName)
	return found
}

// Counts returns the total number of descendant directories (excluding d itself)
// and total files contained in the subtree rooted at d.
func (d *Dir) Counts() (dirs, files int) {
	if d == nil {
		return 0, 0
	}
	files = len(d.Files)
	dirs = len(d.Dirs)
	for _, sub := range d.Dirs {
		sd, sf := sub.Counts()
		dirs += sd
		files += sf
	}
	return dirs, files
}

// Fprint recursively writes the directory tree to w starting with indent.
func (d *Dir) Fprint(w io.Writer, indent string) error {
	if d == nil || w == nil {
		return nil
	}
	label := d.Name
	if d.Parent == nil {
		label = ""
	}
	if _, err := fmt.Fprintf(w, "%s%s/\n", indent, label); err != nil {
		return err
	}
	nextIndent := indent + "  "
	for _, sub := range d.Dirs {
		if err := sub.Fprint(w, nextIndent); err != nil {
			return err
		}
	}
	for _, name := range d.Files {
		if _, err := fmt.Fprintf(w, "%s%s\n", nextIndent, name); err != nil {
			return err
		}
	}
	return nil
}

// Print recursively displays the directory tree to standard output.
func (d *Dir) Print(indent string) {
	_ = d.Fprint(os.Stdout, indent)
}

// --- Startup Builder (discarded after Build) ---

type dirBuilder struct {
	name   string
	parent *dirBuilder
	dirs   map[string]*dirBuilder
	files  map[string]struct{}
}

// Builder collects paths once during initialization and freezes them into a
// compact, arena-backed *Dir tree via Build.
type Builder struct {
	root        *dirBuilder
	lastDirPath string
	lastDir     *dirBuilder
}

// NewBuilder constructs an empty tree Builder rooted at "/".
func NewBuilder() *Builder {
	return &Builder{root: &dirBuilder{name: "/"}}
}

func (b *Builder) ensureRoot() {
	if b.root == nil {
		b.root = &dirBuilder{name: "/"}
	}
}

// AddDir registers a directory path and any missing parent directories.
func (b *Builder) AddDir(path string) error {
	if b == nil {
		return fmt.Errorf("%w: nil builder", ErrInvalidPath)
	}
	_, err := b.addDir(path)
	return err
}

func (b *Builder) addDir(path string) (*dirBuilder, error) {
	b.ensureRoot()
	curr := b.root
	for rest := path; ; {
		seg, next, ok := nextSegment(rest)
		if !ok {
			return curr, nil
		}
		rest = next

		if seg == "." {
			continue
		}
		if seg == ".." {
			if curr.parent != nil {
				curr = curr.parent
			}
			continue
		}
		if _, isFile := curr.files[seg]; isFile {
			return nil, fmt.Errorf("%w: %q is already a file", ErrPathConflict, seg)
		}
		if curr.dirs == nil {
			curr.dirs = make(map[string]*dirBuilder)
		}
		child, exists := curr.dirs[seg]
		if !exists {
			child = &dirBuilder{name: seg, parent: curr}
			curr.dirs[seg] = child
		}
		curr = child
	}
}

// AddFile registers a file path and any missing parent directories.
// Duplicate registrations of the exact same file path are idempotent.
func (b *Builder) AddFile(path string) error {
	if b == nil {
		return fmt.Errorf("%w: nil builder", ErrInvalidPath)
	}
	b.ensureRoot()
	dirPath, fileName, ok := splitFilePath(path)
	if !ok {
		return fmt.Errorf("%w: %q", ErrInvalidPath, path)
	}
	target := b.root
	if dirPath != "" {
		if b.lastDir != nil && dirPath == b.lastDirPath {
			target = b.lastDir
		} else {
			var err error
			target, err = b.addDir(dirPath)
			if err != nil {
				return err
			}
			b.lastDirPath = dirPath
			b.lastDir = target
		}
	}
	if _, isDir := target.dirs[fileName]; isDir {
		return fmt.Errorf("%w: %q is already a directory", ErrPathConflict, fileName)
	}
	if target.files == nil {
		target.files = make(map[string]struct{})
	}
	target.files[fileName] = struct{}{}
	return nil
}

// Build freezes the accumulated structure into an immutable, pre-sorted *Dir tree
// backed by four contiguous slabs (nodes, child dir pointers, file names, and a
// single packed basename string arena). Build is non-destructive; callers may
// discard the Builder afterward to release temporary maps.
func (b *Builder) Build() *Dir {
	if b == nil || b.root == nil || (len(b.root.dirs) == 0 && len(b.root.files) == 0) {
		return &Dir{Name: "/"}
	}

	totalDirs, totalFiles, totalNameBytes := countBuilderTree(b.root)

	nodes := make([]Dir, totalDirs)
	var childDirs []*Dir
	if totalDirs > 1 {
		childDirs = make([]*Dir, totalDirs-1)
	}
	var allFiles []string
	if totalFiles > 0 {
		allFiles = make([]string, totalFiles)
	}

	var nameBuilder strings.Builder
	nameBuilder.Grow(totalNameBytes)
	dirSpans := make([][2]int, totalDirs)
	fileSpans := make([][2]int, totalFiles)

	nextNode := 1
	nextChildDir := 0
	nextFile := 0

	var fill func(nb *dirBuilder, nodeIdx int, parent *Dir)
	fill = func(nb *dirBuilder, nodeIdx int, parent *Dir) {
		node := &nodes[nodeIdx]
		node.Parent = parent

		if len(nb.dirs) > 0 {
			sorted := make([]*dirBuilder, 0, len(nb.dirs))
			for _, child := range nb.dirs {
				sorted = append(sorted, child)
			}
			slices.SortFunc(sorted, func(a, b *dirBuilder) int {
				return cmp.Compare(a.name, b.name)
			})

			dirStart := nextChildDir
			dirEnd := dirStart + len(sorted)
			nextChildDir = dirEnd
			node.Dirs = childDirs[dirStart:dirEnd:dirEnd]

			for i, child := range sorted {
				childNodeIdx := nextNode
				nextNode++
				start := nameBuilder.Len()
				nameBuilder.WriteString(child.name)
				dirSpans[childNodeIdx] = [2]int{start, nameBuilder.Len()}

				childDirs[dirStart+i] = &nodes[childNodeIdx]
				fill(child, childNodeIdx, node)
			}
		}

		if len(nb.files) > 0 {
			fileStart := nextFile
			fileEnd := fileStart + len(nb.files)
			nextFile = fileEnd

			idx := fileStart
			for name := range nb.files {
				allFiles[idx] = name
				idx++
			}
			slices.Sort(allFiles[fileStart:fileEnd])

			for j := fileStart; j < fileEnd; j++ {
				start := nameBuilder.Len()
				nameBuilder.WriteString(allFiles[j])
				fileSpans[j] = [2]int{start, nameBuilder.Len()}
			}
			node.Files = allFiles[fileStart:fileEnd:fileEnd]
		}
	}

	fill(b.root, 0, nil)

	arena := nameBuilder.String()
	nodes[0].Name = "/"
	for i := 1; i < totalDirs; i++ {
		nodes[i].Name = arena[dirSpans[i][0]:dirSpans[i][1]]
	}
	for j := 0; j < totalFiles; j++ {
		allFiles[j] = arena[fileSpans[j][0]:fileSpans[j][1]]
	}

	return &nodes[0]
}

func countBuilderTree(nb *dirBuilder) (dirs, files, nameBytes int) {
	dirs = 1
	files = len(nb.files)
	for name := range nb.files {
		nameBytes += len(name)
	}
	for _, child := range nb.dirs {
		nameBytes += len(child.name)
		cd, cf, cnb := countBuilderTree(child)
		dirs += cd
		files += cf
		nameBytes += cnb
	}
	return dirs, files, nameBytes
}

// BuildFromPaths builds an immutable *Dir tree from a slice of file paths.
func BuildFromPaths(paths []string) (*Dir, error) {
	b := NewBuilder()
	for _, p := range paths {
		if err := b.AddFile(p); err != nil {
			return nil, err
		}
	}
	return b.Build(), nil
}

// --- Allocation-free path helpers ---

func nextSegment(path string) (seg, rest string, ok bool) {
	for len(path) > 0 && path[0] == '/' {
		path = path[1:]
	}
	if len(path) == 0 {
		return "", "", false
	}
	if i := strings.IndexByte(path, '/'); i >= 0 {
		return path[:i], path[i+1:], true
	}
	return path, "", true
}

func splitFilePath(path string) (dirPath, fileName string, ok bool) {
	if len(path) == 0 || path[len(path)-1] == '/' {
		return "", "", false
	}
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		fileName = path[i+1:]
		if i == 0 {
			dirPath = "/"
		} else {
			dirPath = path[:i]
		}
	} else {
		fileName = path
	}
	if fileName == "" || fileName == "." || fileName == ".." {
		return "", "", false
	}
	return dirPath, fileName, true
}
