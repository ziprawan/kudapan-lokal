# internal/fstree

## Summary

`internal/fstree` implements an immutable, arena-packed read-only directory tree (`*Dir`) built once at startup for fast directory listings and path lookups. Every `*Dir` node also satisfies Go's standard `io/fs.FS`, `io/fs.ReadDirFS`, and `io/fs.StatFS` interfaces.

---

## Responsibilities

- Build a read-only hierarchical directory tree from `/`-delimited paths via a disposable `Builder` (rejecting invalid paths and file/directory conflicts).
- Pack the frozen tree into four contiguous slabs (`[]Dir`, `[]*Dir`, `[]string`, and a single packed basename `string` arena) with 3-index sub-slices (`cap == len`) to minimize GC pressure and eliminate dead full-path string retention.
- Provide zero-allocation sorted directory listings (`d.Dirs`, `d.Files`), $O(\log K)$ child lookup (`FindDir`), relative/root-anchored navigation (`Navigate`, `HasFile`), manifest-key reconstruction (`RelPath`, `FilePath`), and standard `io/fs` compatibility (`Open`, `ReadDir`, `Stat`).

---

## Files

| File | Role |
|---|---|
| [tree.go](./tree.go) | `Dir`, `Builder`, `NewBuilder`, `BuildFromPaths`, sentinel errors (`ErrInvalidPath`, `ErrPathConflict`), arena packer, and path navigation helpers |
| [fs.go](./fs.go) | `io/fs.FS`, `io/fs.ReadDirFS`, and `io/fs.StatFS` implementations on `*Dir` with $O(\|D\|+\|F\|)$ linear-merge `ReadDir` |
| [tree_test.go](./tree_test.go) | Unit tests, arena isolation tests, `testing/fstest.TestFS` conformance checks (root and subtree), and benchmarks |

---

## Core Types & API

- **Errors**: `ErrInvalidPath`, `ErrPathConflict`.
- **Builder (`tree.go`)**:
  - `NewBuilder() *Builder`
  - `(*Builder).AddDir(path string) error`
  - `(*Builder).AddFile(path string) error` (caches the last resolved parent directory for fast sorted-stream inserts)
  - `(*Builder).Build() *Dir` (non-destructive; discard `Builder` afterward to free temporary maps)
  - `BuildFromPaths(paths []string) (*Dir, error)`
- **Read-Only Tree (`tree.go`, `fs.go`)**:
  - `Dir` (`Name`, `Parent`, `Dirs`, `Files` — pre-sorted alphabetically; treat as read-only)
  - `Root()`, `Path()`, `RelPath()`, `FilePath(name)`, `FindDir(name)`, `Navigate(path)`, `HasFile(path)`, `Counts()`, `Fprint(w, indent)`, `Print(indent)`
  - `Open(name)`, `ReadDir(name)`, `Stat(name)` (`fs.FS`, `fs.ReadDirFS`, `fs.StatFS`; files are metadata-only with empty content `0, io.EOF`)

---

## Example

```go
root, err := manifestdb.LoadTree(ctx, "data/en/manifest.db")
if err != nil {
	log.Fatal(err)
}

storyDir, ok := root.Navigate("story/data/09/0001")
if ok {
	for _, name := range storyDir.Files {
		manifestName := storyDir.FilePath(name) // "story/data/09/0001/<name>"
		_ = manifestName
	}
}
```

---

## Dependencies & Consumers

- **Internal dependencies**: *(none)*
- **External dependencies**: *(standard library only)*
- **Consumed by**:
  - [internal/manifestdb](../manifestdb/README.md) — Loads `manifest_entries` into an immutable `*fstree.Dir` via `LoadTree`, `(*Store).BuildTree`, and `BuildTreeFromEntries`.
- **Module index**: [internal/README.md](../README.md)

---

## Testing

```bash
go test -v ./internal/fstree/...
go test -bench=. -benchmem ./internal/fstree/...
```
