package fstree

import (
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"
	"time"
)

var (
	_ fs.FS        = (*Dir)(nil)
	_ fs.ReadDirFS = (*Dir)(nil)
	_ fs.StatFS    = (*Dir)(nil)
)

var (
	errIsDirectory  = errors.New("is a directory")
	errNotDirectory = errors.New("not a directory")
)

// Open implements fs.FS rooted at d. Directories return an fs.ReadDirFile;
// files return a metadata-only read-only fs.File with empty content (0, io.EOF).
func (d *Dir) Open(name string) (fs.File, error) {
	targetDir, fileName, isDir, err := d.resolveFSPath("open", name)
	if err != nil {
		return nil, err
	}
	if isDir {
		dispName := targetDir.Name
		if name == "." {
			dispName = "."
		}
		return &openDir{
			dir:  targetDir,
			path: name,
			info: nodeInfo{name: dispName, isDir: true},
		}, nil
	}
	return &openFile{
		info: nodeInfo{name: fileName, isDir: false},
	}, nil
}

// ReadDir implements fs.ReadDirFS rooted at d, merging already-sorted Dirs and
// Files in O(|Dirs| + |Files|) linear time into a lexically sorted slice.
func (d *Dir) ReadDir(name string) ([]fs.DirEntry, error) {
	targetDir, _, isDir, err := d.resolveFSPath("readdir", name)
	if err != nil {
		return nil, err
	}
	if !isDir {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: errNotDirectory}
	}
	return mergeDirEntries(targetDir), nil
}

// Stat implements fs.StatFS rooted at d.
func (d *Dir) Stat(name string) (fs.FileInfo, error) {
	targetDir, fileName, isDir, err := d.resolveFSPath("stat", name)
	if err != nil {
		return nil, err
	}
	if isDir {
		dispName := targetDir.Name
		if name == "." {
			dispName = "."
		}
		return nodeInfo{name: dispName, isDir: true}, nil
	}
	return nodeInfo{name: fileName, isDir: false}, nil
}

func (d *Dir) resolveFSPath(op, name string) (targetDir *Dir, fileName string, isDir bool, err error) {
	if !fs.ValidPath(name) {
		return nil, "", false, &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	if d == nil {
		return nil, "", false, &fs.PathError{Op: op, Path: name, Err: fs.ErrNotExist}
	}
	if name == "." {
		return d, "", true, nil
	}

	curr := d
	rest := name
	for {
		i := strings.IndexByte(rest, '/')
		if i < 0 {
			break
		}
		seg := rest[:i]
		rest = rest[i+1:]
		sub, ok := curr.FindDir(seg)
		if !ok {
			return nil, "", false, &fs.PathError{Op: op, Path: name, Err: fs.ErrNotExist}
		}
		curr = sub
	}

	if sub, ok := curr.FindDir(rest); ok {
		return sub, "", true, nil
	}
	if _, ok := slices.BinarySearch(curr.Files, rest); ok {
		return curr, rest, false, nil
	}
	return nil, "", false, &fs.PathError{Op: op, Path: name, Err: fs.ErrNotExist}
}

func mergeDirEntries(dir *Dir) []fs.DirEntry {
	total := len(dir.Dirs) + len(dir.Files)
	if total == 0 {
		return nil
	}
	out := make([]fs.DirEntry, 0, total)
	di, fi := 0, 0
	for di < len(dir.Dirs) && fi < len(dir.Files) {
		if dir.Dirs[di].Name < dir.Files[fi] {
			out = append(out, nodeInfo{name: dir.Dirs[di].Name, isDir: true})
			di++
		} else {
			out = append(out, nodeInfo{name: dir.Files[fi], isDir: false})
			fi++
		}
	}
	for ; di < len(dir.Dirs); di++ {
		out = append(out, nodeInfo{name: dir.Dirs[di].Name, isDir: true})
	}
	for ; fi < len(dir.Files); fi++ {
		out = append(out, nodeInfo{name: dir.Files[fi], isDir: false})
	}
	return out
}

// nodeInfo implements both fs.FileInfo and fs.DirEntry for immutable tree nodes.
type nodeInfo struct {
	name  string
	isDir bool
}

func (n nodeInfo) Name() string { return n.name }
func (n nodeInfo) Size() int64  { return 0 }
func (n nodeInfo) Mode() fs.FileMode {
	if n.isDir {
		return fs.ModeDir | 0o555
	}
	return 0o444
}
func (n nodeInfo) ModTime() time.Time        { return time.Time{} }
func (n nodeInfo) IsDir() bool               { return n.isDir }
func (n nodeInfo) Sys() any                  { return nil }
func (n nodeInfo) Type() fs.FileMode         { return n.Mode().Type() }
func (n nodeInfo) Info() (fs.FileInfo, error) { return n, nil }

type openFile struct {
	info nodeInfo
}

func (f *openFile) Stat() (fs.FileInfo, error) { return f.info, nil }
func (f *openFile) Read([]byte) (int, error)   { return 0, io.EOF }
func (f *openFile) Close() error               { return nil }

type openDir struct {
	dir  *Dir
	path string
	info nodeInfo
	di   int
	fi   int
}

func (o *openDir) Stat() (fs.FileInfo, error) { return o.info, nil }
func (o *openDir) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: o.path, Err: errIsDirectory}
}
func (o *openDir) Close() error { return nil }

func (o *openDir) ReadDir(n int) ([]fs.DirEntry, error) {
	rem := (len(o.dir.Dirs) - o.di) + (len(o.dir.Files) - o.fi)
	if rem == 0 {
		if n <= 0 {
			return nil, nil
		}
		return nil, io.EOF
	}
	take := rem
	if n > 0 && n < take {
		take = n
	}
	out := make([]fs.DirEntry, 0, take)
	for len(out) < take {
		if o.di < len(o.dir.Dirs) && (o.fi >= len(o.dir.Files) || o.dir.Dirs[o.di].Name < o.dir.Files[o.fi]) {
			out = append(out, nodeInfo{name: o.dir.Dirs[o.di].Name, isDir: true})
			o.di++
		} else {
			out = append(out, nodeInfo{name: o.dir.Files[o.fi], isDir: false})
			o.fi++
		}
	}
	return out, nil
}
