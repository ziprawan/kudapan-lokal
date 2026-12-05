package manifestdb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"kudapan_lokal/internal/masterdb"
)

type fakeManifestSource struct {
	mu           sync.Mutex
	winEntries   []masterdb.ManifestEntry
	subManifests map[string][]masterdb.ManifestEntry
	fetchCounts  map[string]int
	failHash     string
}

func (f *fakeManifestSource) FetchWindowsManifest(_ context.Context, _ *masterdb.ResourceVersionInfo) ([]masterdb.ManifestEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]masterdb.ManifestEntry, len(f.winEntries))
	copy(out, f.winEntries)
	return out, nil
}

func (f *fakeManifestSource) FetchSubManifest(_ context.Context, _, hashName string) ([]masterdb.ManifestEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fetchCounts == nil {
		f.fetchCounts = make(map[string]int)
	}
	f.fetchCounts[hashName]++
	if f.failHash != "" && hashName == f.failHash {
		return nil, errors.New("simulated CDN failure")
	}
	entries, ok := f.subManifests[hashName]
	if !ok {
		return nil, fmt.Errorf("unexpected manifest hash %q", hashName)
	}
	out := make([]masterdb.ManifestEntry, len(entries))
	copy(out, entries)
	return out, nil
}

func loadFixtureEntries(t *testing.T, name string) []masterdb.ManifestEntry {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "bsv", "testdata", name))
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v", name, err)
	}
	bsvBytes, err := masterdb.DecompressMaybeLZ4(raw)
	if err != nil {
		t.Fatalf("DecompressMaybeLZ4(%q) error = %v", name, err)
	}
	entries, err := masterdb.DecodeManifest(bsvBytes)
	if err != nil {
		t.Fatalf("DecodeManifest(%q) error = %v", name, err)
	}
	return entries
}

func TestSyncInitialCreationWithRealFixtures(t *testing.T) {
	masterEntries := loadFixtureEntries(t, "master.manifest.bz4")
	storyEntries := loadFixtureEntries(t, "story.manifest.bz4")

	masterCP := masterdb.ManifestEntry{Name: "master", Length: 69, Checksum: 6725179131216615993}
	storyCP := masterdb.ManifestEntry{Name: "story", Length: 834154, Checksum: -7453118668348736863}
	emptyCP := masterdb.ManifestEntry{Name: "campaign", Length: 31, Checksum: 6822856583349484187}

	src := &fakeManifestSource{
		winEntries: []masterdb.ManifestEntry{masterCP, storyCP, emptyCP},
		subManifests: map[string][]masterdb.ManifestEntry{
			masterdb.CalHName(masterCP.Checksum, masterCP.Length, masterCP.Name): masterEntries,
			masterdb.CalHName(storyCP.Checksum, storyCP.Length, storyCP.Name):    storyEntries,
			masterdb.CalHName(emptyCP.Checksum, emptyCP.Length, emptyCP.Name):    nil,
		},
	}

	dbPath := filepath.Join(t.TempDir(), "sub", "manifest.db")
	needs, err := NeedsSync(dbPath, "10008790")
	if err != nil || !needs {
		t.Fatalf("NeedsSync(missing) = (%v, %v), want (true, nil)", needs, err)
	}

	rv := &masterdb.ResourceVersionInfo{ResourceVersion: "10008790"}
	res, err := Sync(context.Background(), dbPath, rv, src,
		WithClock(func() time.Time { return time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC) }),
	)
	if err != nil {
		t.Fatalf("Sync(initial) error = %v", err)
	}
	if !res.Created || res.ResourceVersion != "10008790" || res.FetchedManifests != 3 || res.SkippedManifests != 0 {
		t.Fatalf("unexpected SyncResult: %+v", res)
	}
	wantTotal := len(masterEntries) + len(storyEntries)
	if res.Added != wantTotal || res.Updated != 0 || res.Deleted != 0 {
		t.Fatalf("row counts = (+%d / ~%d / -%d), want (+%d / ~0 / -0)", res.Added, res.Updated, res.Deleted, wantTotal)
	}

	needsAfter, err := NeedsSync(dbPath, "10008790")
	if err != nil || needsAfter {
		t.Fatalf("NeedsSync(same version) = (%v, %v), want (false, nil)", needsAfter, err)
	}
	needsNewVer, err := NeedsSync(dbPath, "10008800")
	if err != nil || !needsNewVer {
		t.Fatalf("NeedsSync(new version) = (%v, %v), want (true, nil)", needsNewVer, err)
	}

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer store.Close()

	count, err := store.CountEntries(context.Background())
	if err != nil || count != wantTotal {
		t.Fatalf("CountEntries() = (%d, %v), want (%d, nil)", count, err, wantTotal)
	}

	// Verify high-bit uint64 EncryptionKey round-trip from story.manifest.bz4.
	wantFirst := storyEntries[0]
	gotFirst, ok, err := store.GetEntry(context.Background(), "story", wantFirst.Name)
	if err != nil || !ok {
		t.Fatalf("GetEntry(story, %q) = (%+v, %v, %v)", wantFirst.Name, gotFirst, ok, err)
	}
	if gotFirst.Dependencies != wantFirst.Dependencies ||
		gotFirst.BundleGroup != wantFirst.BundleGroup ||
		gotFirst.AssetKind != wantFirst.AssetKind ||
		gotFirst.Length != wantFirst.Length ||
		gotFirst.Checksum != wantFirst.Checksum ||
		gotFirst.EncryptionKey != 13341976769169932169 {
		t.Fatalf("round-trip story entry mismatch:\ngot:  %+v\nwant: %+v", gotFirst, wantFirst)
	}

	// Verify empty 0-row category still recorded in manifest_checkpoints.
	cps, err := store.ListCheckpoints(context.Background())
	if err != nil || len(cps) != 3 {
		t.Fatalf("ListCheckpoints() = (%+v, %v), want 3 checkpoints", cps, err)
	}
}

func TestSyncIncrementalAddUpdateDeleteAndSkipUnchanged(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "manifest.db")

	// Version 1: "master" (1 entry), "sound" (3 entries), "obsolete" (2 entries).
	v1Master := masterdb.ManifestEntry{Name: "master", Length: 100, Checksum: 10}
	v1Sound := masterdb.ManifestEntry{Name: "sound", Length: 200, Checksum: 20}
	v1Obsolete := masterdb.ManifestEntry{Name: "obsolete", Length: 300, Checksum: 30}

	v1MasterHash := masterdb.CalHName(v1Master.Checksum, v1Master.Length, v1Master.Name)
	v1SoundHash := masterdb.CalHName(v1Sound.Checksum, v1Sound.Length, v1Sound.Name)
	v1ObsoleteHash := masterdb.CalHName(v1Obsolete.Checksum, v1Obsolete.Length, v1Obsolete.Name)

	src := &fakeManifestSource{
		winEntries: []masterdb.ManifestEntry{v1Master, v1Sound, v1Obsolete},
		subManifests: map[string][]masterdb.ManifestEntry{
			v1MasterHash: {
				{Name: "master.mdb.lz4", Length: 5000, Checksum: -100, EncryptionKey: 0},
			},
			v1SoundHash: {
				{Name: "sound/keep", Dependencies: "", BundleGroup: 0, AssetKind: 2, Length: 100, Checksum: 1, EncryptionKey: 0},
				{Name: "sound/mod_len", Dependencies: "a", BundleGroup: 1, AssetKind: 2, Length: 200, Checksum: 2, EncryptionKey: 111},
				{Name: "sound/mod_meta", Dependencies: "a", BundleGroup: 1, AssetKind: 2, Length: 300, Checksum: 3, EncryptionKey: 222},
				{Name: "sound/remove", Dependencies: "", BundleGroup: 0, AssetKind: 2, Length: 400, Checksum: 4, EncryptionKey: 0},
			},
			v1ObsoleteHash: {
				{Name: "obsolete/1", Length: 10, Checksum: 1},
				{Name: "obsolete/2", Length: 20, Checksum: 2},
			},
		},
	}

	res1, err := Sync(context.Background(), dbPath, &masterdb.ResourceVersionInfo{ResourceVersion: "10001"}, src)
	if err != nil {
		t.Fatalf("Sync(v1) error = %v", err)
	}
	if !res1.Created || res1.Added != 7 || res1.FetchedManifests != 3 {
		t.Fatalf("unexpected v1 SyncResult: %+v", res1)
	}

	// Version 2:
	// - "master": UNCHANGED (same length & checksum -> must NOT be re-fetched)
	// - "sound": CHANGED (mod_len length+checksum changed, mod_meta deps+group+kind+ekey changed, remove deleted, added inserted)
	// - "obsolete": REMOVED completely (2 entries deleted)
	// - "movie": ADDED new category (1 entry added)
	v2Sound := masterdb.ManifestEntry{Name: "sound", Length: 250, Checksum: 21}
	v2Movie := masterdb.ManifestEntry{Name: "movie", Length: 400, Checksum: 40}
	v2SoundHash := masterdb.CalHName(v2Sound.Checksum, v2Sound.Length, v2Sound.Name)
	v2MovieHash := masterdb.CalHName(v2Movie.Checksum, v2Movie.Length, v2Movie.Name)

	src.winEntries = []masterdb.ManifestEntry{v1Master, v2Sound, v2Movie}
	src.subManifests[v2SoundHash] = []masterdb.ManifestEntry{
		{Name: "sound/keep", Dependencies: "", BundleGroup: 0, AssetKind: 2, Length: 100, Checksum: 1, EncryptionKey: 0},
		{Name: "sound/mod_len", Dependencies: "a", BundleGroup: 1, AssetKind: 2, Length: 299, Checksum: 99, EncryptionKey: 111},
		{Name: "sound/mod_meta", Dependencies: "a;b", BundleGroup: 4, AssetKind: 8, Length: 300, Checksum: 3, EncryptionKey: ^uint64(0) - 7},
		{Name: "sound/added", Dependencies: "shader", BundleGroup: 2, AssetKind: 3, Length: 500, Checksum: 5, EncryptionKey: 12345},
	}
	src.subManifests[v2MovieHash] = []masterdb.ManifestEntry{
		{Name: "movie/op.usm", Length: 99999, Checksum: -555, AssetKind: 5, EncryptionKey: 9876543210987654321},
	}

	res2, err := Sync(context.Background(), dbPath, &masterdb.ResourceVersionInfo{ResourceVersion: "10002"}, src)
	if err != nil {
		t.Fatalf("Sync(v2) error = %v", err)
	}
	if res2.Created || res2.ResourceVersion != "10002" || res2.SkippedManifests != 1 || res2.FetchedManifests != 2 {
		t.Fatalf("unexpected v2 SyncResult: %+v", res2)
	}
	// Added: sound/added + movie/op.usm = 2; Updated: mod_len + mod_meta = 2; Deleted: obsolete/1 + obsolete/2 + sound/remove = 3.
	if res2.Added != 2 || res2.Updated != 2 || res2.Deleted != 3 {
		t.Fatalf("v2 row diff = (+%d / ~%d / -%d), want (+2 / ~2 / -3)", res2.Added, res2.Updated, res2.Deleted)
	}
	if src.fetchCounts[v1MasterHash] != 1 {
		t.Fatalf("unchanged master manifest fetched %d times, want 1", src.fetchCounts[v1MasterHash])
	}

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer store.Close()

	if ver, err := store.ResourceVersion(context.Background()); err != nil || ver != "10002" {
		t.Fatalf("ResourceVersion() = (%q, %v), want (10002, nil)", ver, err)
	}
	if total, err := store.CountEntries(context.Background()); err != nil || total != 6 {
		t.Fatalf("CountEntries() = (%d, %v), want (6, nil)", total, err)
	}
	if _, ok, err := store.GetEntry(context.Background(), "sound", "sound/remove"); err != nil || ok {
		t.Fatalf("expected sound/remove deleted, got ok=%v err=%v", ok, err)
	}
	if obs, err := store.ListByManifestType(context.Background(), "obsolete"); err != nil || len(obs) != 0 {
		t.Fatalf("expected obsolete category deleted, got (%+v, %v)", obs, err)
	}
	modMeta, ok, err := store.GetEntry(context.Background(), "sound", "sound/mod_meta")
	if err != nil || !ok || modMeta.Dependencies != "a;b" || modMeta.BundleGroup != 4 || modMeta.AssetKind != 8 || modMeta.EncryptionKey != (^uint64(0)-7) {
		t.Fatalf("unexpected updated sound/mod_meta: (%+v, %v, %v)", modMeta, ok, err)
	}
	movieEntry, ok, err := store.GetEntry(context.Background(), "movie", "movie/op.usm")
	if err != nil || !ok || movieEntry.Length != 99999 || movieEntry.EncryptionKey != 9876543210987654321 {
		t.Fatalf("unexpected added movie/op.usm: (%+v, %v, %v)", movieEntry, ok, err)
	}
}

func TestSyncAtomicityOnFetchFailure(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "manifest.db")

	cp1 := masterdb.ManifestEntry{Name: "master", Length: 10, Checksum: 1}
	cp2 := masterdb.ManifestEntry{Name: "sound", Length: 20, Checksum: 2}
	h1 := masterdb.CalHName(cp1.Checksum, cp1.Length, cp1.Name)
	h2 := masterdb.CalHName(cp2.Checksum, cp2.Length, cp2.Name)

	// 1. Failure during initial sync must not leave a DB file on disk.
	src := &fakeManifestSource{
		winEntries: []masterdb.ManifestEntry{cp1, cp2},
		subManifests: map[string][]masterdb.ManifestEntry{
			h1: {{Name: "master.mdb.lz4", Length: 100, Checksum: 1}},
			h2: {{Name: "sound/a", Length: 200, Checksum: 2}},
		},
		failHash: h2,
	}
	if _, err := Sync(context.Background(), dbPath, &masterdb.ResourceVersionInfo{ResourceVersion: "10001"}, src); err == nil {
		t.Fatal("expected initial Sync() error on CDN failure")
	}
	if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no DB file after failed initial sync, stat err=%v", err)
	}

	// 2. Initial sync succeeds once CDN recovers.
	src.failHash = ""
	if _, err := Sync(context.Background(), dbPath, &masterdb.ResourceVersionInfo{ResourceVersion: "10001"}, src); err != nil {
		t.Fatalf("Sync(v1 retry) error = %v", err)
	}

	// 3. Failed v2 update must preserve v1 version and rows intact.
	cp2v2 := masterdb.ManifestEntry{Name: "sound", Length: 25, Checksum: 3}
	h2v2 := masterdb.CalHName(cp2v2.Checksum, cp2v2.Length, cp2v2.Name)
	src.winEntries = []masterdb.ManifestEntry{cp1, cp2v2}
	src.failHash = h2v2
	if _, err := Sync(context.Background(), dbPath, &masterdb.ResourceVersionInfo{ResourceVersion: "10002"}, src); err == nil {
		t.Fatal("expected v2 Sync() error on CDN failure")
	}
	if needs, err := NeedsSync(dbPath, "10001"); err != nil || needs {
		t.Fatalf("expected DB to remain cleanly at 10001 after failed v2 sync: needs=%v err=%v", needs, err)
	}
}
