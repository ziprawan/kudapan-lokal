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

func TestSizeBreakdownTransitiveDepsAndBackfill(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "manifest.db")

	masterCP := masterdb.ManifestEntry{Name: "master", Length: 10, Checksum: 1}
	storyCP := masterdb.ManifestEntry{Name: "story", Length: 20, Checksum: 2}
	soundCP := masterdb.ManifestEntry{Name: "sound", Length: 30, Checksum: 3}

	masterHash := masterdb.CalHName(masterCP.Checksum, masterCP.Length, masterCP.Name)
	storyHash := masterdb.CalHName(storyCP.Checksum, storyCP.Length, storyCP.Name)
	soundHash := masterdb.CalHName(soundCP.Checksum, soundCP.Length, soundCP.Name)

	src := &fakeManifestSource{
		winEntries: []masterdb.ManifestEntry{masterCP, storyCP, soundCP},
		subManifests: map[string][]masterdb.ManifestEntry{
			masterHash: {
				{Name: "master.mdb.lz4", BundleGroup: 0, Length: 500, Checksum: 10},
			},
			storyHash: {
				// Direct DownloadLogin -> depends on dep_a (bg=0) -> depends on dep_b (bg=0).
				{Name: "story/login_asset", Dependencies: "story/dep_a", BundleGroup: GroupDownloadLogin, Length: 1000, Checksum: 11},
				{Name: "story/dep_a", Dependencies: "story/dep_b", BundleGroup: 0, Length: 200, Checksum: 12},
				{Name: "story/dep_b", Dependencies: "", BundleGroup: 0, Length: 300, Checksum: 13},
				// Full-only optional asset (not in DownloadLogin or its deps).
				{Name: "story/optional", Dependencies: "", BundleGroup: 0, Length: 4000, Checksum: 14},
				// Excluded by DeleteOnLogin (1) and DelayRelease (32).
				{Name: "story/deleted_on_login", Dependencies: "", BundleGroup: GroupDeleteOnLogin, Length: 9000, Checksum: 15},
				{Name: "story/delayed", Dependencies: "", BundleGroup: GroupDownloadLogin | GroupDelayRelease, Length: 8000, Checksum: 16},
			},
			soundHash: {
				// Tutorial | DownloadLogin -> included in first-time download.
				{Name: "sound/bgm_tut", Dependencies: "", BundleGroup: GroupDownloadLogin | GroupTutorial, Length: 2000, Checksum: 21},
				// Tutorial only -> in full download, NOT in first-time download.
				{Name: "sound/tut_only", Dependencies: "", BundleGroup: GroupTutorial, Length: 600, Checksum: 22},
			},
		},
	}

	res, err := Sync(context.Background(), dbPath, &masterdb.ResourceVersionInfo{ResourceVersion: "10001"}, src)
	if err != nil {
		t.Fatalf("Sync() error = %v", err)
	}
	if res.SizeBreakdown == nil {
		t.Fatal("expected SizeBreakdown populated on SyncResult")
	}

	// Expected totals:
	// - first_time_download: master(500) + login_asset(1000) + dep_a(200) + dep_b(300) + bgm_tut(2000) = 4000 bytes, 5 files.
	// - full_download: first_time(4000, 5) + optional(4000, 1) + tut_only(600, 1) = 8600 bytes, 7 files.
	// - full_download_remaining: 4600 bytes, 2 files.
	// - all_entries: 8600 + deleted_on_login(9000) + delayed(8000) = 25600 bytes, 9 files.
	summary, err := ReadDownloadSummary(dbPath)
	if err != nil {
		t.Fatalf("ReadDownloadSummary() error = %v", err)
	}
	checkCat := func(cat string, wantFiles int, wantBytes int64) {
		t.Helper()
		ds, ok := FindSummary(summary, cat)
		if !ok {
			t.Fatalf("missing category %q in %+v", cat, summary)
		}
		if ds.FileCount != wantFiles || ds.TotalBytes != wantBytes {
			t.Errorf("%s = (%d files, %d bytes), want (%d files, %d bytes)", cat, ds.FileCount, ds.TotalBytes, wantFiles, wantBytes)
		}
	}
	checkCat(CategoryFirstTimeDownload, 5, 4000)
	checkCat(CategoryFullDownload, 7, 8600)
	checkCat(CategoryFullDownloadRemaining, 2, 4600)
	checkCat(CategoryAllEntries, 9, 25600)

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	types, err := store.ListTypeSizes(context.Background())
	if err != nil {
		store.Close()
		t.Fatalf("ListTypeSizes() error = %v", err)
	}
	if len(types) != 3 {
		store.Close()
		t.Fatalf("len(types) = %d, want 3: %+v", len(types), types)
	}
	// Ordered by total_bytes DESC: story (22500), sound (2600), master (500).
	if types[0].ManifestType != "story" || types[0].TotalFiles != 6 || types[0].TotalBytes != 22500 ||
		types[0].FirstTimeFiles != 3 || types[0].FirstTimeBytes != 1500 ||
		types[0].FullDownloadFiles != 4 || types[0].FullDownloadBytes != 5500 {
		t.Errorf("unexpected story TypeSize: %+v", types[0])
	}
	if types[1].ManifestType != "sound" || types[1].TotalFiles != 2 || types[1].TotalBytes != 2600 ||
		types[1].FirstTimeFiles != 1 || types[1].FirstTimeBytes != 2000 ||
		types[1].FullDownloadFiles != 2 || types[1].FullDownloadBytes != 2600 {
		t.Errorf("unexpected sound TypeSize: %+v", types[1])
	}
	if types[2].ManifestType != "master" || types[2].FirstTimeBytes != 500 || types[2].FullDownloadBytes != 500 {
		t.Errorf("unexpected master TypeSize: %+v", types[2])
	}

	// Simulate an older manifest.db that predates the size breakdown tables.
	if _, err := store.db.Exec(`DROP TABLE manifest_type_sizes; DROP TABLE download_size_summary;`); err != nil {
		store.Close()
		t.Fatalf("DROP TABLE error = %v", err)
	}
	store.Close()

	if emptySum, err := ReadDownloadSummary(dbPath); err != nil || len(emptySum) != 0 {
		t.Fatalf("ReadDownloadSummary(dropped) = (%+v, %v), want (nil, nil)", emptySum, err)
	}

	backfilled, bd, err := EnsureSizeBreakdown(context.Background(), dbPath)
	if err != nil || !backfilled || bd == nil {
		t.Fatalf("EnsureSizeBreakdown(dropped) = (%v, %+v, %v), want (true, non-nil, nil)", backfilled, bd, err)
	}
	// Second call must be a no-op.
	backfilled2, _, err := EnsureSizeBreakdown(context.Background(), dbPath)
	if err != nil || backfilled2 {
		t.Fatalf("EnsureSizeBreakdown(already populated) = (%v, %v), want (false, nil)", backfilled2, err)
	}

	if got := FormatBinarySize(15193491341); got != "14.15 GB" {
		t.Errorf("FormatBinarySize(14.15 GiB) = %q, want 14.15 GB", got)
	}
	if got := FormatBinarySize(30850809757); got != "28.73 GB" {
		t.Errorf("FormatBinarySize(28.73 GiB) = %q, want 28.73 GB", got)
	}
	if got := FormatCount(167795); got != "167,795" {
		t.Errorf("FormatCount(167795) = %q, want 167,795", got)
	}
}

func TestLocalManifestDBCopySizeBreakdown(t *testing.T) {
	srcPath := filepath.Join("..", "..", "data", "manifest.db")
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		t.Skipf("skipping local manifest.db verification: %v", err)
	}

	copyPath := filepath.Join(t.TempDir(), "manifest.db")
	if err := os.WriteFile(copyPath, raw, 0o644); err != nil {
		t.Fatalf("WriteFile(copy) error = %v", err)
	}

	started := time.Now()
	backfilled, bd, err := EnsureSizeBreakdown(context.Background(), copyPath)
	if err != nil {
		t.Fatalf("EnsureSizeBreakdown() error = %v", err)
	}
	t.Logf("EnsureSizeBreakdown(local copy): backfilled=%v elapsed=%s", backfilled, time.Since(started).Round(time.Millisecond))

	summary, err := ReadDownloadSummary(copyPath)
	if err != nil {
		t.Fatalf("ReadDownloadSummary() error = %v", err)
	}
	if len(summary) != 4 {
		t.Fatalf("len(summary) = %d, want 4", len(summary))
	}
	for _, s := range summary {
		t.Logf("  %-24s files=%7d  bytes=%12d  (%s)", s.Category, s.FileCount, s.TotalBytes, FormatBinarySize(s.TotalBytes))
	}

	first, ok1 := FindSummary(summary, CategoryFirstTimeDownload)
	full, ok2 := FindSummary(summary, CategoryFullDownload)
	rem, ok3 := FindSummary(summary, CategoryFullDownloadRemaining)
	if !ok1 || !ok2 || !ok3 {
		t.Fatalf("missing expected categories in summary: %+v", summary)
	}
	if first.TotalBytes+rem.TotalBytes != full.TotalBytes || first.FileCount+rem.FileCount != full.FileCount {
		t.Fatalf("first + remaining != full: first=%+v rem=%+v full=%+v", first, rem, full)
	}
	if bd != nil {
		t.Logf("  manifest_type_sizes rows=%d, top=%s (%s)", len(bd.Types), bd.Types[0].ManifestType, FormatBinarySize(bd.Types[0].TotalBytes))
	}
}
