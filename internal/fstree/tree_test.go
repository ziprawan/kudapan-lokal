package fstree

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestBuilderAndNavigation(t *testing.T) {
	b := NewBuilder()
	for _, p := range []string{
		"the/folder/here/report.pdf",
		"the/folder/there/notes.txt",
		"the/folder/there/data.bin",
		"the/folder/there/data.bin", // duplicate is idempotent
		"the/other/folder/index.html",
		"livesettings",
		"/shader",
		"the//folder/./there/../here/extra.txt",
	} {
		if err := b.AddFile(p); err != nil {
			t.Fatalf("AddFile(%q) unexpected error: %v", p, err)
		}
	}
	if err := b.AddDir("the/empty"); err != nil {
		t.Fatalf("AddDir(the/empty) error: %v", err)
	}

	// Conflicts must fail with ErrPathConflict.
	if err := b.AddFile("the/folder"); !errors.Is(err, ErrPathConflict) {
		t.Fatalf("AddFile(existing dir) error = %v, want ErrPathConflict", err)
	}
	if err := b.AddDir("the/folder/there/data.bin"); !errors.Is(err, ErrPathConflict) {
		t.Fatalf("AddDir(existing file) error = %v, want ErrPathConflict", err)
	}
	if err := b.AddFile("the/folder/there/data.bin/child"); !errors.Is(err, ErrPathConflict) {
		t.Fatalf("AddFile(under existing file) error = %v, want ErrPathConflict", err)
	}

	// Invalid file paths must fail with ErrInvalidPath.
	for _, bad := range []string{"", "/", "a/", ".", "..", "a/.", "a/.."} {
		if err := b.AddFile(bad); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("AddFile(%q) error = %v, want ErrInvalidPath", bad, err)
		}
	}

	root := b.Build()
	// Build must be non-destructive (second call yields equivalent tree).
	root2 := b.Build()
	d1, f1 := root.Counts()
	d2, f2 := root2.Counts()
	if d1 != d2 || f1 != f2 {
		t.Fatalf("second Build() counts = (%d, %d), want (%d, %d)", d2, f2, d1, f1)
	}

	// Expected dirs: the, empty, folder, here, there, other, folder (under other) = 7.
	// Expected files: livesettings, shader, report.pdf, extra.txt, data.bin, notes.txt, index.html = 7.
	if d1 != 7 || f1 != 7 {
		t.Fatalf("root.Counts() = (%d, %d), want (7, 7)", d1, f1)
	}

	if root.Path() != "/" || root.RelPath() != "" {
		t.Errorf("root paths = (%q, %q), want (\"/\", \"\")", root.Path(), root.RelPath())
	}
	if root.FilePath("livesettings") != "livesettings" {
		t.Errorf("root.FilePath(livesettings) = %q", root.FilePath("livesettings"))
	}

	// Root files sorted alphabetically.
	if !slices.Equal(root.Files, []string{"livesettings", "shader"}) {
		t.Errorf("root.Files = %v, want [livesettings shader]", root.Files)
	}

	// Navigation & path reconstruction.
	thereDir, ok := root.Navigate("the/folder/there")
	if !ok {
		t.Fatal("Navigate(the/folder/there) failed")
	}
	if thereDir.Root() != root {
		t.Error("thereDir.Root() != root")
	}
	if thereDir.Path() != "/the/folder/there" {
		t.Errorf("thereDir.Path() = %q", thereDir.Path())
	}
	if thereDir.RelPath() != "the/folder/there" {
		t.Errorf("thereDir.RelPath() = %q", thereDir.RelPath())
	}
	if thereDir.FilePath("data.bin") != "the/folder/there/data.bin" {
		t.Errorf("thereDir.FilePath(data.bin) = %q", thereDir.FilePath("data.bin"))
	}
	if !slices.Equal(thereDir.Files, []string{"data.bin", "notes.txt"}) {
		t.Errorf("thereDir.Files = %v", thereDir.Files)
	}

	up, ok := thereDir.Navigate("..")
	if !ok || up.Path() != "/the/folder" {
		t.Errorf("Navigate(..) = (%v, %v), want /the/folder", up, ok)
	}
	if _, ok := up.FindDir("here"); !ok {
		t.Error("FindDir(here) failed")
	}
	if _, ok := up.FindDir("missing"); ok {
		t.Error("FindDir(missing) unexpectedly succeeded")
	}
	if viaAbs, ok := thereDir.Navigate("/the/other/folder/"); !ok || viaAbs.Path() != "/the/other/folder" {
		t.Errorf("Navigate(abs) = (%v, %v)", viaAbs, ok)
	}
	if same, ok := thereDir.Navigate("."); !ok || same != thereDir {
		t.Errorf("Navigate(.) = (%v, %v)", same, ok)
	}
	if atRoot, ok := root.Navigate("../../.."); !ok || atRoot != root {
		t.Errorf("Navigate(../../..) from root = (%v, %v)", atRoot, ok)
	}

	// HasFile checks (relative and root-anchored).
	for _, wantTrue := range []string{
		"livesettings",
		"/livesettings",
		"the/folder/there/data.bin",
		"/the/folder/there/data.bin",
		"the/folder/there/../here/extra.txt",
	} {
		if !root.HasFile(wantTrue) {
			t.Errorf("root.HasFile(%q) = false, want true", wantTrue)
		}
	}
	if !thereDir.HasFile("notes.txt") || !thereDir.HasFile("../here/report.pdf") || !thereDir.HasFile("/shader") {
		t.Error("relative/abs HasFile from thereDir failed")
	}
	for _, wantFalse := range []string{"", "/", "the/folder", "the/folder/", "the/folder/missing", "the/folder/there/.."} {
		if root.HasFile(wantFalse) {
			t.Errorf("root.HasFile(%q) = true, want false", wantFalse)
		}
	}

	// Fprint output check.
	var buf bytes.Buffer
	if err := root.Fprint(&buf, ""); err != nil {
		t.Fatalf("Fprint() error = %v", err)
	}
	out := buf.String()
	for _, token := range []string{"/\n", "  the/\n", "    empty/\n", "      data.bin\n", "  livesettings\n"} {
		if !strings.Contains(out, token) {
			t.Errorf("Fprint output missing %q:\n%s", token, out)
		}
	}
}

func TestArenaCapIsolationAndEmptyNilSafety(t *testing.T) {
	// Empty builder produces clean root.
	empty := NewBuilder().Build()
	if empty.Name != "/" || empty.Parent != nil || len(empty.Dirs) != 0 || len(empty.Files) != 0 {
		t.Fatalf("unexpected empty root: %+v", empty)
	}
	if dirs, files := empty.Counts(); dirs != 0 || files != 0 {
		t.Errorf("empty.Counts() = (%d, %d), want (0, 0)", dirs, files)
	}

	// Nil *Dir safety.
	var nilDir *Dir
	if nilDir.Root() != nil || nilDir.Path() != "" || nilDir.RelPath() != "" || nilDir.FilePath("a") != "" {
		t.Error("nil Dir string/root methods did not return zero values")
	}
	if _, ok := nilDir.FindDir("a"); ok {
		t.Error("nil Dir.FindDir unexpectedly succeeded")
	}
	if _, ok := nilDir.Navigate("a"); ok {
		t.Error("nil Dir.Navigate unexpectedly succeeded")
	}
	if nilDir.HasFile("a") {
		t.Error("nil Dir.HasFile unexpectedly returned true")
	}
	if d, f := nilDir.Counts(); d != 0 || f != 0 {
		t.Errorf("nil Dir.Counts() = (%d, %d)", d, f)
	}
	if _, err := nilDir.Open("."); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("nil Dir.Open(.) error = %v, want fs.ErrNotExist", err)
	}

	// Verify 3-index slicing (cap == len) prevents accidental append from mutating siblings.
	root, err := BuildFromPaths([]string{
		"a/f1",
		"a/f2",
		"b/g1",
		"b/g2",
	})
	if err != nil {
		t.Fatalf("BuildFromPaths() error = %v", err)
	}
	var checkCaps func(d *Dir)
	checkCaps = func(d *Dir) {
		if cap(d.Dirs) != len(d.Dirs) {
			t.Errorf("%s: cap(Dirs)=%d != len(Dirs)=%d", d.Path(), cap(d.Dirs), len(d.Dirs))
		}
		if cap(d.Files) != len(d.Files) {
			t.Errorf("%s: cap(Files)=%d != len(Files)=%d", d.Path(), cap(d.Files), len(d.Files))
		}
		for _, sub := range d.Dirs {
			checkCaps(sub)
		}
	}
	checkCaps(root)

	dirA, _ := root.FindDir("a")
	dirB, _ := root.FindDir("b")
	_ = append(dirA.Files, "injected")
	if !slices.Equal(dirB.Files, []string{"g1", "g2"}) {
		t.Fatalf("append on dirA.Files corrupted sibling dirB.Files: %v", dirB.Files)
	}
}

func TestIOFSConformance(t *testing.T) {
	b := NewBuilder()
	paths := []string{
		"livesettings",
		"master.mdb.lz4",
		"story/data/09/0001/storytimeline_090001001",
		"story/data/09/0001/storytimeline_090001002",
		"story/a_root_file",
		"sound/v/voice_01.awb",
		"the/folder/here/report.pdf",
		"the/folder/there/data.bin",
		"the/folder/there/notes.txt",
	}
	for _, p := range paths {
		if err := b.AddFile(p); err != nil {
			t.Fatalf("AddFile(%q) error = %v", p, err)
		}
	}
	if err := b.AddDir("the/empty"); err != nil {
		t.Fatalf("AddDir(the/empty) error = %v", err)
	}
	root := b.Build()

	// Full stdlib fstest.TestFS on root.
	if err := fstest.TestFS(root, paths...); err != nil {
		t.Fatalf("fstest.TestFS(root) failed: %v", err)
	}

	// Full stdlib fstest.TestFS on a nested subdirectory subtree.
	folderDir, ok := root.Navigate("the/folder")
	if !ok {
		t.Fatal("Navigate(the/folder) failed")
	}
	if err := fstest.TestFS(folderDir, "here/report.pdf", "there/data.bin", "there/notes.txt"); err != nil {
		t.Fatalf("fstest.TestFS(folderDir) failed: %v", err)
	}

	// Verify merged lexical order of dirs and files in ReadDir.
	entries, err := root.ReadDir("story")
	if err != nil {
		t.Fatalf("ReadDir(story) error = %v", err)
	}
	var gotNames []string
	for _, e := range entries {
		gotNames = append(gotNames, e.Name())
	}
	if !slices.Equal(gotNames, []string{"a_root_file", "data"}) {
		t.Errorf("ReadDir(story) names = %v, want [a_root_file data]", gotNames)
	}

	// Verify ReadDir on a file returns an error (not nil).
	if _, err := root.ReadDir("livesettings"); err == nil {
		t.Error("ReadDir(file) expected error, got nil")
	}

	// Verify invalid paths return fs.ErrInvalid.
	for _, bad := range []string{"", "/", "/story", "story/", "../story", "story/./data"} {
		if _, err := root.Open(bad); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("Open(%q) error = %v, want fs.ErrInvalid", bad, err)
		}
		if _, err := root.ReadDir(bad); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("ReadDir(%q) error = %v, want fs.ErrInvalid", bad, err)
		}
		if _, err := root.Stat(bad); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("Stat(%q) error = %v, want fs.ErrInvalid", bad, err)
		}
	}

	// Verify chunked ReadDir(n) EOF behavior and ReadDir(-1) empty behavior.
	f, err := root.Open(".")
	if err != nil {
		t.Fatalf("Open(.) error = %v", err)
	}
	rdf := f.(fs.ReadDirFile)
	var chunked []string
	for {
		batch, err := rdf.ReadDir(2)
		for _, e := range batch {
			chunked = append(chunked, e.Name())
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("chunked ReadDir(2) error = %v", err)
		}
	}
	if !slices.Equal(chunked, []string{"livesettings", "master.mdb.lz4", "sound", "story", "the"}) {
		t.Errorf("chunked ReadDir(.) = %v", chunked)
	}
	// After exhaustion, ReadDir(-1) must return nil, nil (not io.EOF).
	if rest, err := rdf.ReadDir(-1); err != nil || len(rest) != 0 {
		t.Errorf("ReadDir(-1) after EOF = (%v, %v), want (nil, nil)", rest, err)
	}
	_ = rdf.Close()

	// Verify fs.Glob works out of the box.
	matches, err := fs.Glob(root, "the/folder/*/*.bin")
	if err != nil {
		t.Fatalf("fs.Glob() error = %v", err)
	}
	if !slices.Equal(matches, []string{"the/folder/there/data.bin"}) {
		t.Errorf("fs.Glob() = %v", matches)
	}
}

func makeSyntheticPaths(n int) []string {
	paths := make([]string, 0, n)
	for i := 0; i < n; i++ {
		cat := i / 10000
		grp := (i / 200) % 50
		sub := (i / 20) % 10
		paths = append(paths, fmt.Sprintf("sourceresources/cat_%02d/grp_%03d/sub_%02d/asset_%06d", cat, grp, sub, i))
	}
	return paths
}

func BenchmarkBuild(b *testing.B) {
	paths := makeSyntheticPaths(50000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		root, err := BuildFromPaths(paths)
		if err != nil {
			b.Fatal(err)
		}
		if len(root.Dirs) == 0 {
			b.Fatal("empty tree")
		}
	}
}

func BenchmarkNavigateHasFile(b *testing.B) {
	paths := makeSyntheticPaths(50000)
	root, err := BuildFromPaths(paths)
	if err != nil {
		b.Fatal(err)
	}
	targetDir := "sourceresources/cat_02/grp_025/sub_05"
	targetFile := paths[25000]
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := root.Navigate(targetDir); !ok {
			b.Fatal("Navigate failed")
		}
		if !root.HasFile(targetFile) {
			b.Fatal("HasFile failed")
		}
	}
}
