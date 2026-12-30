package manifestdb

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"
)

func seedTreeTestDB(t *testing.T) (string, *Store, []Entry) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "manifest.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	entries := []Entry{
		{
			Name:         "livesettings",
			ManifestType: "live",
			Windows:      &PlatformAsset{Length: 100, Checksum: 1},
			Android:      &PlatformAsset{Length: 100, Checksum: 1},
			IOS:          &PlatformAsset{Length: 100, Checksum: 1},
		},
		{
			Name:         "master.mdb.lz4",
			ManifestType: "master",
			Windows:      &PlatformAsset{Length: 200, Checksum: 2},
			Android:      &PlatformAsset{Length: 200, Checksum: 2},
			IOS:          &PlatformAsset{Length: 200, Checksum: 2},
		},
		{
			Name:         "shader",
			ManifestType: "shader",
			Windows:      &PlatformAsset{Length: 300, Checksum: 3},
			Android:      &PlatformAsset{Length: 300, Checksum: 3},
		},
		{
			Name:         "story/data/09/0001/storytimeline_090001001",
			ManifestType: "story",
			Windows:      &PlatformAsset{Length: 400, Checksum: 4},
			Android:      &PlatformAsset{Length: 400, Checksum: 4},
			IOS:          &PlatformAsset{Length: 400, Checksum: 4},
		},
		{
			Name:         "story/data/09/0001/storytimeline_090001002",
			ManifestType: "story",
			Windows:      &PlatformAsset{Length: 410, Checksum: 5},
		},
		{
			Name:         "sound/v/snd_voi_1001.awb",
			ManifestType: "sound",
			Android:      &PlatformAsset{Length: 500, Checksum: 6},
			IOS:          &PlatformAsset{Length: 500, Checksum: 6},
		},
		{
			Name:         "3d/animator/anm_chara_tear_animator",
			ManifestType: "_3d_cutt",
			Windows:      &PlatformAsset{Length: 600, Checksum: 7},
			IOS:          &PlatformAsset{Length: 600, Checksum: 7},
		},
	}

	const insertSQL = `
		INSERT INTO manifest_entries (
			name, manifest_type, dependencies,
			bundle_group_windows, length_windows, checksum_windows, asset_kind_windows, encryption_key_windows,
			bundle_group_android, length_android, checksum_android, asset_kind_android, encryption_key_android,
			bundle_group_ios, length_ios, checksum_ios, asset_kind_ios, encryption_key_ios
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	optPlatform := func(pa *PlatformAsset) (any, any, any, any, any) {
		if pa == nil {
			return nil, nil, nil, nil, nil
		}
		return int64(pa.BundleGroup), pa.Length, pa.Checksum, int64(pa.AssetKind), int64(pa.EncryptionKey)
	}

	for _, e := range entries {
		w1, w2, w3, w4, w5 := optPlatform(e.Windows)
		a1, a2, a3, a4, a5 := optPlatform(e.Android)
		i1, i2, i3, i4, i5 := optPlatform(e.IOS)
		if _, err := store.db.Exec(insertSQL,
			e.Name, e.ManifestType, e.Dependencies,
			w1, w2, w3, w4, w5,
			a1, a2, a3, a4, a5,
			i1, i2, i3, i4, i5,
		); err != nil {
			t.Fatalf("insert %q: %v", e.Name, err)
		}
	}

	return dbPath, store, entries
}

func TestLoadTreeBuildTreeAndFilters(t *testing.T) {
	ctx := context.Background()
	dbPath, store, entries := seedTreeTestDB(t)

	allPaths := make([]string, len(entries))
	for i, e := range entries {
		allPaths[i] = e.Name
	}

	// Unfiltered LoadTree & fstest.TestFS conformance.
	root, err := LoadTree(ctx, dbPath)
	if err != nil {
		t.Fatalf("LoadTree() error = %v", err)
	}
	if err := fstest.TestFS(root, allPaths...); err != nil {
		t.Fatalf("fstest.TestFS(LoadTree) failed: %v", err)
	}
	if _, files := root.Counts(); files != len(entries) {
		t.Fatalf("LoadTree file count = %d, want %d", files, len(entries))
	}

	// Round-trip dir.FilePath(name) -> store.GetEntryByName.
	storyDir, ok := root.Navigate("story/data/09/0001")
	if !ok {
		t.Fatal("Navigate(story/data/09/0001) failed")
	}
	for _, f := range storyDir.Files {
		full := storyDir.FilePath(f)
		got, found, err := store.GetEntryByName(ctx, full)
		if err != nil || !found || got.Name != full {
			t.Fatalf("GetEntryByName(%q) = (%+v, %v, %v), want found", full, got, found, err)
		}
	}
	if got, found, err := store.GetEntryByName(ctx, root.FilePath("livesettings")); err != nil || !found || got.ManifestType != "live" {
		t.Fatalf("GetEntryByName(livesettings) = (%+v, %v, %v)", got, found, err)
	}

	// Store.BuildTree matches LoadTree.
	fromStore, err := store.BuildTree(ctx)
	if err != nil {
		t.Fatalf("store.BuildTree() error = %v", err)
	}
	if !slices.Equal(fromStore.Files, []string{"livesettings", "master.mdb.lz4", "shader"}) {
		t.Errorf("fromStore.Files = %v", fromStore.Files)
	}

	// Platform filter (case-insensitive).
	androidTree, err := LoadTree(ctx, dbPath, WithTreePlatform("android"))
	if err != nil {
		t.Fatalf("LoadTree(android) error = %v", err)
	}
	if !androidTree.HasFile("sound/v/snd_voi_1001.awb") || androidTree.HasFile("story/data/09/0001/storytimeline_090001002") || androidTree.HasFile("3d/animator/anm_chara_tear_animator") {
		t.Error("android platform filter mismatch")
	}
	if _, files := androidTree.Counts(); files != 5 {
		t.Errorf("android file count = %d, want 5", files)
	}

	// ManifestType filter (single & multiple).
	storySoundTree, err := LoadTree(ctx, dbPath, WithTreeManifestTypes("story", "sound", "story", " "))
	if err != nil {
		t.Fatalf("LoadTree(story, sound) error = %v", err)
	}
	if _, files := storySoundTree.Counts(); files != 3 {
		t.Errorf("story+sound file count = %d, want 3", files)
	}
	if !storySoundTree.HasFile("story/data/09/0001/storytimeline_090001002") || !storySoundTree.HasFile("sound/v/snd_voi_1001.awb") || storySoundTree.HasFile("livesettings") {
		t.Error("manifest_type filter mismatch")
	}

	// Combined Platform + ManifestType filter across LoadTree, Store.BuildTree, and BuildTreeFromEntries.
	for _, tc := range []struct {
		name string
		load func() (int, bool, bool, error)
	}{
		{
			name: "LoadTree",
			load: func() (int, bool, bool, error) {
				tr, err := LoadTree(ctx, dbPath, WithTreePlatform("iOS"), WithTreeManifestTypes("story", "_3d_cutt"))
				if err != nil {
					return 0, false, false, err
				}
				_, f := tr.Counts()
				return f, tr.HasFile("3d/animator/anm_chara_tear_animator"), tr.HasFile("story/data/09/0001/storytimeline_090001002"), nil
			},
		},
		{
			name: "Store.BuildTree",
			load: func() (int, bool, bool, error) {
				tr, err := store.BuildTree(ctx, WithTreePlatform("iOS"), WithTreeManifestTypes("story", "_3d_cutt"))
				if err != nil {
					return 0, false, false, err
				}
				_, f := tr.Counts()
				return f, tr.HasFile("3d/animator/anm_chara_tear_animator"), tr.HasFile("story/data/09/0001/storytimeline_090001002"), nil
			},
		},
		{
			name: "BuildTreeFromEntries",
			load: func() (int, bool, bool, error) {
				tr, err := BuildTreeFromEntries(entries, WithTreePlatform("iOS"), WithTreeManifestTypes("story", "_3d_cutt"))
				if err != nil {
					return 0, false, false, err
				}
				_, f := tr.Counts()
				return f, tr.HasFile("3d/animator/anm_chara_tear_animator"), tr.HasFile("story/data/09/0001/storytimeline_090001002"), nil
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files, has3d, hasWinOnlyStory, err := tc.load()
			if err != nil {
				t.Fatalf("%s error = %v", tc.name, err)
			}
			if files != 2 || !has3d || hasWinOnlyStory {
				t.Errorf("%s got files=%d has3d=%v hasWinOnlyStory=%v, want (2, true, false)", tc.name, files, has3d, hasWinOnlyStory)
			}
		})
	}

	// Invalid platform returns error.
	if _, err := LoadTree(ctx, dbPath, WithTreePlatform("Linux")); err == nil {
		t.Error("LoadTree(Linux) expected error, got nil")
	}

	// Missing DB returns error and does NOT create a file on disk.
	missingPath := filepath.Join(t.TempDir(), "does_not_exist.db")
	if _, err := LoadTree(ctx, missingPath); err == nil {
		t.Error("LoadTree(missingPath) expected error, got nil")
	}
	if _, err := os.Stat(missingPath); !os.IsNotExist(err) {
		t.Errorf("LoadTree(missingPath) should not create file; stat err = %v", err)
	}
}
