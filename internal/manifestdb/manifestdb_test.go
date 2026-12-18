package manifestdb

import (
	"context"
	"database/sql"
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
	mu              sync.Mutex
	platformEntries map[string][]masterdb.ManifestEntry
	subManifests    map[string][]masterdb.ManifestEntry
	fetchCounts     map[string]int
	failHash        string
}

func (f *fakeManifestSource) FetchPlatformManifests(_ context.Context, _ *masterdb.ResourceVersionInfo, platforms []string) (map[string][]masterdb.ManifestEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string][]masterdb.ManifestEntry, len(platforms))
	for _, p := range platforms {
		entries, ok := f.platformEntries[p]
		if !ok {
			return nil, fmt.Errorf("missing platform %q in fakeManifestSource", p)
		}
		cp := make([]masterdb.ManifestEntry, len(entries))
		copy(cp, entries)
		out[p] = cp
	}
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

	// master and campaign share identical hashes across all 3 platforms (deduplicated!).
	masterCP := masterdb.ManifestEntry{Name: "master", Length: 69, Checksum: 6725179131216615993}
	emptyCP := masterdb.ManifestEntry{Name: "campaign", Length: 31, Checksum: 6822856583349484187}

	// story differs per platform (Windows uses full real fixture; Android/iOS use distinct small variants).
	winStoryCP := masterdb.ManifestEntry{Name: "story", Length: 834154, Checksum: -7453118668348736863}
	andStoryCP := masterdb.ManifestEntry{Name: "story", Length: 834100, Checksum: 111111}
	iosStoryCP := masterdb.ManifestEntry{Name: "story", Length: 834200, Checksum: 222222}

	masterHash := masterdb.CalHName(masterCP.Checksum, masterCP.Length, masterCP.Name)
	emptyHash := masterdb.CalHName(emptyCP.Checksum, emptyCP.Length, emptyCP.Name)
	winStoryHash := masterdb.CalHName(winStoryCP.Checksum, winStoryCP.Length, winStoryCP.Name)
	andStoryHash := masterdb.CalHName(andStoryCP.Checksum, andStoryCP.Length, andStoryCP.Name)
	iosStoryHash := masterdb.CalHName(iosStoryCP.Checksum, iosStoryCP.Length, iosStoryCP.Name)

	firstStory := storyEntries[0]
	andFirst := firstStory
	andFirst.Length = 15000
	andFirst.Checksum = 1001
	andFirst.EncryptionKey = 12345678901234567890
	iosFirst := firstStory
	iosFirst.Length = 15500
	iosFirst.Checksum = 2002
	iosFirst.EncryptionKey = 15555555555555555555

	src := &fakeManifestSource{
		platformEntries: map[string][]masterdb.ManifestEntry{
			PlatformWindows: {masterCP, winStoryCP, emptyCP},
			PlatformAndroid: {masterCP, andStoryCP, emptyCP},
			PlatformIOS:     {masterCP, iosStoryCP, emptyCP},
		},
		subManifests: map[string][]masterdb.ManifestEntry{
			masterHash:   masterEntries,
			emptyHash:    nil,
			winStoryHash: storyEntries,
			andStoryHash: {andFirst},
			iosStoryHash: {iosFirst},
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
	// 9 checkpoints total, but master & campaign are shared across all 3 -> only 5 unique hashes fetched.
	if !res.Created || res.Migrated || res.ResourceVersion != "10008790" || res.FetchedManifests != 5 || res.SkippedManifests != 0 {
		t.Fatalf("unexpected SyncResult: %+v", res)
	}
	if src.fetchCounts[masterHash] != 1 || src.fetchCounts[emptyHash] != 1 {
		t.Fatalf("expected shared hashes fetched once, got fetchCounts=%+v", src.fetchCounts)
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

	if sv, err := store.SchemaVersion(context.Background()); err != nil || sv != currentSchemaVersion {
		t.Fatalf("SchemaVersion() = (%q, %v), want (%q, nil)", sv, err, currentSchemaVersion)
	}
	count, err := store.CountEntries(context.Background())
	if err != nil || count != wantTotal {
		t.Fatalf("CountEntries() = (%d, %v), want (%d, nil)", count, err, wantTotal)
	}

	// Verify high-bit uint64 EncryptionKey round-trip across all 3 platforms.
	gotFirst, ok, err := store.GetEntry(context.Background(), "story", firstStory.Name)
	if err != nil || !ok {
		t.Fatalf("GetEntry(story, %q) = (%+v, %v, %v)", firstStory.Name, gotFirst, ok, err)
	}
	if gotFirst.Dependencies != firstStory.Dependencies ||
		gotFirst.Windows == nil || gotFirst.Windows.Length != firstStory.Length || gotFirst.Windows.EncryptionKey != 13341976769169932169 ||
		gotFirst.Android == nil || gotFirst.Android.Length != 15000 || gotFirst.Android.EncryptionKey != 12345678901234567890 ||
		gotFirst.IOS == nil || gotFirst.IOS.Length != 15500 || gotFirst.IOS.EncryptionKey != 15555555555555555555 {
		t.Fatalf("round-trip story[0] mismatch: %+v", gotFirst)
	}

	// Verify Windows-only entry has nil Android and IOS pointers (SQL NULL).
	secondStory := storyEntries[1]
	gotSecond, ok, err := store.GetEntry(context.Background(), "story", secondStory.Name)
	if err != nil || !ok {
		t.Fatalf("GetEntry(story, %q) = (%+v, %v, %v)", secondStory.Name, gotSecond, ok, err)
	}
	if gotSecond.Windows == nil || gotSecond.Android != nil || gotSecond.IOS != nil {
		t.Fatalf("expected Windows-only entry with nil mobile fields, got: %+v", gotSecond)
	}

	// Verify all 9 checkpoints (3 platforms x 3 categories including empty 0-row campaign).
	cps, err := store.ListCheckpoints(context.Background())
	if err != nil || len(cps) != 9 {
		t.Fatalf("ListCheckpoints() = (%d entries, %v), want 9", len(cps), err)
	}
}

func TestSyncIncrementalSinglePlatformAndDeleteRules(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "manifest.db")

	masterCP := masterdb.ManifestEntry{Name: "master", Length: 100, Checksum: 10}
	winSoundV1 := masterdb.ManifestEntry{Name: "sound", Length: 200, Checksum: 20}
	andSoundV1 := masterdb.ManifestEntry{Name: "sound", Length: 201, Checksum: 21}
	iosSoundV1 := masterdb.ManifestEntry{Name: "sound", Length: 202, Checksum: 22}
	obsCP := masterdb.ManifestEntry{Name: "obsolete", Length: 300, Checksum: 30}

	masterHash := masterdb.CalHName(masterCP.Checksum, masterCP.Length, masterCP.Name)
	winSoundV1Hash := masterdb.CalHName(winSoundV1.Checksum, winSoundV1.Length, winSoundV1.Name)
	andSoundV1Hash := masterdb.CalHName(andSoundV1.Checksum, andSoundV1.Length, andSoundV1.Name)
	iosSoundV1Hash := masterdb.CalHName(iosSoundV1.Checksum, iosSoundV1.Length, iosSoundV1.Name)
	obsHash := masterdb.CalHName(obsCP.Checksum, obsCP.Length, obsCP.Name)

	src := &fakeManifestSource{
		platformEntries: map[string][]masterdb.ManifestEntry{
			PlatformWindows: {masterCP, winSoundV1, obsCP},
			PlatformAndroid: {masterCP, andSoundV1, obsCP},
			PlatformIOS:     {masterCP, iosSoundV1, obsCP},
		},
		subManifests: map[string][]masterdb.ManifestEntry{
			masterHash: {
				{Name: "master.mdb.lz4", Length: 5000, Checksum: -100},
			},
			winSoundV1Hash: {
				{Name: "sound/shared", Dependencies: "win_dep", BundleGroup: 2, AssetKind: 1, Length: 100, Checksum: 1, EncryptionKey: 10},
				{Name: "sound/drop_and_only", Dependencies: "", BundleGroup: 2, AssetKind: 1, Length: 200, Checksum: 2, EncryptionKey: 20},
			},
			andSoundV1Hash: {
				{Name: "sound/shared", Dependencies: "win_dep", BundleGroup: 2, AssetKind: 1, Length: 90, Checksum: 11, EncryptionKey: 110},
				{Name: "sound/drop_and_only", Dependencies: "", BundleGroup: 2, AssetKind: 1, Length: 180, Checksum: 12, EncryptionKey: 120},
				{Name: "sound/and_only_drop", Dependencies: "and_dep", BundleGroup: 2, AssetKind: 1, Length: 50, Checksum: 13, EncryptionKey: 130},
			},
			iosSoundV1Hash: {
				{Name: "sound/shared", Dependencies: "win_dep", BundleGroup: 2, AssetKind: 1, Length: 95, Checksum: 21, EncryptionKey: 210},
				{Name: "sound/drop_and_only", Dependencies: "", BundleGroup: 2, AssetKind: 1, Length: 190, Checksum: 22, EncryptionKey: 220},
			},
			obsHash: {
				{Name: "obsolete/1", Length: 10, Checksum: 1},
			},
		},
	}

	res1, err := Sync(context.Background(), dbPath, &masterdb.ResourceVersionInfo{ResourceVersion: "10001"}, src)
	if err != nil {
		t.Fatalf("Sync(v1) error = %v", err)
	}
	if !res1.Created || res1.Added != 5 || res1.FetchedManifests != 5 {
		t.Fatalf("unexpected v1 SyncResult: %+v", res1)
	}

	// Version 2:
	// - ONLY Android's "sound" changes:
	//   - sound/shared: Android length & bundle_group & encryption_key updated (Win/iOS untouched!)
	//   - sound/drop_and_only: removed from Android -> Android becomes nil, row NOT deleted!
	//   - sound/and_only_drop: removed from Android (its only platform) -> row DELETED!
	//   - sound/and_new: added on Android only -> row ADDED with nil Win/iOS!
	// - "obsolete" removed from all 3 platforms -> obsolete/1 DELETED!
	// - "master", Windows "sound", iOS "sound" UNCHANGED -> skipped (5 checkpoints skipped, only 1 manifest fetched).
	andSoundV2 := masterdb.ManifestEntry{Name: "sound", Length: 250, Checksum: 25}
	andSoundV2Hash := masterdb.CalHName(andSoundV2.Checksum, andSoundV2.Length, andSoundV2.Name)

	src.platformEntries = map[string][]masterdb.ManifestEntry{
		PlatformWindows: {masterCP, winSoundV1},
		PlatformAndroid: {masterCP, andSoundV2},
		PlatformIOS:     {masterCP, iosSoundV1},
	}
	src.subManifests[andSoundV2Hash] = []masterdb.ManifestEntry{
		{Name: "sound/shared", Dependencies: "ignored_because_win_present", BundleGroup: 6, AssetKind: 4, Length: 99, Checksum: 999, EncryptionKey: ^uint64(0) - 5},
		{Name: "sound/and_new", Dependencies: "new_and_dep", BundleGroup: 2, AssetKind: 3, Length: 777, Checksum: 77, EncryptionKey: 7777},
	}

	res2, err := Sync(context.Background(), dbPath, &masterdb.ResourceVersionInfo{ResourceVersion: "10002"}, src)
	if err != nil {
		t.Fatalf("Sync(v2) error = %v", err)
	}
	if res2.Created || res2.Migrated || res2.FetchedManifests != 1 || res2.SkippedManifests != 5 {
		t.Fatalf("unexpected v2 SyncResult: %+v", res2)
	}
	// Added: sound/and_new (1); Updated: sound/shared + sound/drop_and_only (2); Deleted: sound/and_only_drop + obsolete/1 (2).
	if res2.Added != 1 || res2.Updated != 2 || res2.Deleted != 2 {
		t.Fatalf("v2 row diff = (+%d / ~%d / -%d), want (+1 / ~2 / -2)", res2.Added, res2.Updated, res2.Deleted)
	}
	if src.fetchCounts[masterHash] != 1 || src.fetchCounts[winSoundV1Hash] != 1 || src.fetchCounts[iosSoundV1Hash] != 1 {
		t.Fatalf("unchanged manifests should not be re-fetched: %+v", src.fetchCounts)
	}

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer store.Close()

	// sound/shared: Windows & iOS untouched, Android updated, Windows Dependencies preserved.
	shared, ok, err := store.GetEntry(context.Background(), "sound", "sound/shared")
	if err != nil || !ok {
		t.Fatalf("GetEntry(sound/shared) = (%+v, %v, %v)", shared, ok, err)
	}
	if shared.Dependencies != "win_dep" ||
		shared.Windows == nil || shared.Windows.Length != 100 || shared.Windows.BundleGroup != 2 ||
		shared.IOS == nil || shared.IOS.Length != 95 || shared.IOS.BundleGroup != 2 ||
		shared.Android == nil || shared.Android.Length != 99 || shared.Android.BundleGroup != 6 || shared.Android.EncryptionKey != (^uint64(0)-5) {
		t.Fatalf("unexpected sound/shared after Android-only update: %+v", shared)
	}

	// sound/drop_and_only: Android is now nil, Windows & iOS preserved.
	dropAnd, ok, err := store.GetEntry(context.Background(), "sound", "sound/drop_and_only")
	if err != nil || !ok || dropAnd.Windows == nil || dropAnd.IOS == nil || dropAnd.Android != nil {
		t.Fatalf("expected sound/drop_and_only to have nil Android only: (%+v, %v, %v)", dropAnd, ok, err)
	}

	// sound/and_only_drop & obsolete/1: deleted completely.
	if _, ok, _ := store.GetEntry(context.Background(), "sound", "sound/and_only_drop"); ok {
		t.Fatal("expected sound/and_only_drop to be deleted")
	}
	if _, ok, _ := store.GetEntry(context.Background(), "obsolete", "obsolete/1"); ok {
		t.Fatal("expected obsolete/1 to be deleted")
	}

	// sound/and_new: Android-only with Android's Dependencies.
	andNew, ok, err := store.GetEntry(context.Background(), "sound", "sound/and_new")
	if err != nil || !ok || andNew.Dependencies != "new_and_dep" || andNew.Windows != nil || andNew.IOS != nil || andNew.Android == nil || andNew.Android.Length != 777 {
		t.Fatalf("unexpected sound/and_new: (%+v, %v, %v)", andNew, ok, err)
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
		platformEntries: map[string][]masterdb.ManifestEntry{
			PlatformWindows: {cp1, cp2},
			PlatformAndroid: {cp1, cp2},
			PlatformIOS:     {cp1, cp2},
		},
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
	src.platformEntries[PlatformWindows] = []masterdb.ManifestEntry{cp1, cp2v2}
	src.failHash = h2v2
	if _, err := Sync(context.Background(), dbPath, &masterdb.ResourceVersionInfo{ResourceVersion: "10002"}, src); err == nil {
		t.Fatal("expected v2 Sync() error on CDN failure")
	}
	if needs, err := NeedsSync(dbPath, "10001"); err != nil || needs {
		t.Fatalf("expected DB to remain cleanly at 10001 after failed v2 sync: needs=%v err=%v", needs, err)
	}
}

func TestSyncAutoMigrationFromV1Schema(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "manifest.db")

	// Construct a genuine legacy v1 Windows-only database (no schema_version, no platform columns).
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open(v1) error = %v", err)
	}
	v1Stmts := []string{
		`CREATE TABLE manifest_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`CREATE TABLE manifest_checkpoints (manifest_type TEXT PRIMARY KEY, length INTEGER NOT NULL, checksum INTEGER NOT NULL)`,
		`CREATE TABLE manifest_entries (
			name TEXT NOT NULL, dependencies TEXT NOT NULL DEFAULT '', bundle_group INTEGER NOT NULL DEFAULT 0,
			length INTEGER NOT NULL, checksum INTEGER NOT NULL, manifest_type TEXT NOT NULL,
			asset_kind INTEGER NOT NULL DEFAULT 0, encryption_key INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (manifest_type, name)
		)`,
		`CREATE TABLE manifest_type_sizes (
			manifest_type TEXT PRIMARY KEY, total_files INTEGER NOT NULL, total_bytes INTEGER NOT NULL,
			first_time_files INTEGER NOT NULL, first_time_bytes INTEGER NOT NULL,
			full_download_files INTEGER NOT NULL, full_download_bytes INTEGER NOT NULL
		)`,
		`CREATE TABLE download_size_summary (
			category TEXT PRIMARY KEY, file_count INTEGER NOT NULL, total_bytes INTEGER NOT NULL, description TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT INTO manifest_meta VALUES ('resource_version', '10001'), ('updated_at', '1700000000')`,
		`INSERT INTO manifest_checkpoints VALUES ('master', 10, 1)`,
		`INSERT INTO manifest_entries VALUES ('master.mdb.lz4', '', 0, 500, 10, 'master', 0, 0)`,
		`INSERT INTO download_size_summary VALUES ('first_time_download', 1, 500, 'legacy'), ('full_download', 1, 500, 'legacy'), ('all_entries', 1, 500, 'legacy')`,
	}
	for _, stmt := range v1Stmts {
		if _, err := rawDB.Exec(stmt); err != nil {
			rawDB.Close()
			t.Fatalf("init v1 db (%s): %v", stmt, err)
		}
	}
	rawDB.Close()

	// 1. NeedsSync must return true even at matching RES-VER because schema_version != "2".
	if needs, err := NeedsSync(dbPath, "10001"); err != nil || !needs {
		t.Fatalf("NeedsSync(v1 same resVer) = (%v, %v), want (true, nil)", needs, err)
	}

	// 2. ReadDownloadSummary degrades gracefully on v1 by tagging rows as Windows.
	v1Summary, err := ReadDownloadSummary(dbPath)
	if err != nil || len(v1Summary) != 3 {
		t.Fatalf("ReadDownloadSummary(v1) = (%+v, %v), want 3 Windows rows", v1Summary, err)
	}
	if ds, ok := FindSummaryForPlatform(v1Summary, PlatformWindows, CategoryFirstTimeDownload); !ok || ds.TotalBytes != 500 {
		t.Fatalf("unexpected v1 fallback summary: %+v", v1Summary)
	}

	// 3. EnsureSizeBreakdown must be a no-op on v1 (leaves upgrade to Sync).
	if backfilled, _, err := EnsureSizeBreakdown(context.Background(), dbPath); err != nil || backfilled {
		t.Fatalf("EnsureSizeBreakdown(v1) = (%v, %v), want (false, nil)", backfilled, err)
	}

	masterCP := masterdb.ManifestEntry{Name: "master", Length: 10, Checksum: 1}
	winStoryCP := masterdb.ManifestEntry{Name: "story", Length: 20, Checksum: 2}
	andStoryCP := masterdb.ManifestEntry{Name: "story", Length: 21, Checksum: 3}
	iosStoryCP := masterdb.ManifestEntry{Name: "story", Length: 22, Checksum: 4}
	masterHash := masterdb.CalHName(masterCP.Checksum, masterCP.Length, masterCP.Name)
	winStoryHash := masterdb.CalHName(winStoryCP.Checksum, winStoryCP.Length, winStoryCP.Name)
	andStoryHash := masterdb.CalHName(andStoryCP.Checksum, andStoryCP.Length, andStoryCP.Name)
	iosStoryHash := masterdb.CalHName(iosStoryCP.Checksum, iosStoryCP.Length, iosStoryCP.Name)

	src := &fakeManifestSource{
		platformEntries: map[string][]masterdb.ManifestEntry{
			PlatformWindows: {masterCP, winStoryCP},
			PlatformAndroid: {masterCP, andStoryCP},
			PlatformIOS:     {masterCP, iosStoryCP},
		},
		subManifests: map[string][]masterdb.ManifestEntry{
			masterHash:   {{Name: "master.mdb.lz4", Length: 500, Checksum: 10}},
			winStoryHash: {{Name: "story/a", BundleGroup: GroupDownloadLogin, Length: 1000, Checksum: 11}},
			andStoryHash: {{Name: "story/a", BundleGroup: GroupDownloadLogin, Length: 900, Checksum: 12}},
			iosStoryHash: {{Name: "story/a", BundleGroup: GroupDownloadLogin, Length: 950, Checksum: 13}},
		},
		failHash: iosStoryHash,
	}

	// 4. CDN failure during v1->v2 migration must leave v1 database completely untouched.
	if _, err := Sync(context.Background(), dbPath, &masterdb.ResourceVersionInfo{ResourceVersion: "10001"}, src); err == nil {
		t.Fatal("expected migration Sync() failure when CDN fails")
	}
	if stillV1, err := ReadDownloadSummary(dbPath); err != nil || len(stillV1) != 3 {
		t.Fatalf("expected v1 DB preserved after failed migration, got (%+v, %v)", stillV1, err)
	}

	// 5. Successful migration upgrades v1 -> v2 in place at the same RES-VER.
	src.failHash = ""
	res, err := Sync(context.Background(), dbPath, &masterdb.ResourceVersionInfo{ResourceVersion: "10001"}, src)
	if err != nil {
		t.Fatalf("Sync(migrate) error = %v", err)
	}
	if res.Created || !res.Migrated || res.Added != 2 || res.FetchedManifests != 4 {
		t.Fatalf("unexpected migration SyncResult: %+v", res)
	}
	if needs, err := NeedsSync(dbPath, "10001"); err != nil || needs {
		t.Fatalf("NeedsSync(after migrate) = (%v, %v), want (false, nil)", needs, err)
	}

	summary, err := ReadDownloadSummary(dbPath)
	if err != nil || len(summary) != 12 {
		t.Fatalf("ReadDownloadSummary(v2) = (%d rows, %v), want 12 rows", len(summary), err)
	}
	for p, wantAll := range map[string]int64{
		PlatformWindows: 1500,
		PlatformAndroid: 1400,
		PlatformIOS:     1450,
	} {
		ds, ok := FindSummaryForPlatform(summary, p, CategoryAllEntries)
		if !ok || ds.TotalBytes != wantAll {
			t.Errorf("%s all_entries = (%+v, %v), want %d bytes", p, ds, ok, wantAll)
		}
	}
}

func TestSizeBreakdownMultiPlatformTransitiveDepsAndBackfill(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "manifest.db")

	masterCP := masterdb.ManifestEntry{Name: "master", Length: 10, Checksum: 1}
	winStoryCP := masterdb.ManifestEntry{Name: "story", Length: 20, Checksum: 2}
	andStoryCP := masterdb.ManifestEntry{Name: "story", Length: 21, Checksum: 3}
	iosStoryCP := masterdb.ManifestEntry{Name: "story", Length: 22, Checksum: 4}
	soundCP := masterdb.ManifestEntry{Name: "sound", Length: 30, Checksum: 5}

	masterHash := masterdb.CalHName(masterCP.Checksum, masterCP.Length, masterCP.Name)
	winStoryHash := masterdb.CalHName(winStoryCP.Checksum, winStoryCP.Length, winStoryCP.Name)
	andStoryHash := masterdb.CalHName(andStoryCP.Checksum, andStoryCP.Length, andStoryCP.Name)
	iosStoryHash := masterdb.CalHName(iosStoryCP.Checksum, iosStoryCP.Length, iosStoryCP.Name)
	soundHash := masterdb.CalHName(soundCP.Checksum, soundCP.Length, soundCP.Name)

	src := &fakeManifestSource{
		platformEntries: map[string][]masterdb.ManifestEntry{
			PlatformWindows: {masterCP, winStoryCP, soundCP},
			PlatformAndroid: {masterCP, andStoryCP, soundCP},
			PlatformIOS:     {masterCP, iosStoryCP, soundCP},
		},
		subManifests: map[string][]masterdb.ManifestEntry{
			masterHash: {
				{Name: "master.mdb.lz4", BundleGroup: 0, Length: 500, Checksum: 10},
			},
			winStoryHash: {
				// Direct DownloadLogin -> depends on dep_a -> depends on dep_b + win_only_dep.
				{Name: "story/login_asset", Dependencies: "story/dep_a", BundleGroup: GroupDownloadLogin, Length: 1000, Checksum: 11},
				{Name: "story/dep_a", Dependencies: "story/dep_b;story/win_only_dep", BundleGroup: 0, Length: 200, Checksum: 12},
				{Name: "story/dep_b", Dependencies: "", BundleGroup: 0, Length: 300, Checksum: 13},
				{Name: "story/win_only_dep", Dependencies: "", BundleGroup: 0, Length: 100, Checksum: 17},
				{Name: "story/optional", Dependencies: "", BundleGroup: 0, Length: 4000, Checksum: 14},
				{Name: "story/deleted_on_login", Dependencies: "", BundleGroup: GroupDeleteOnLogin, Length: 9000, Checksum: 15},
				{Name: "story/delayed", Dependencies: "", BundleGroup: GroupDownloadLogin | GroupDelayRelease, Length: 8000, Checksum: 16},
			},
			andStoryHash: {
				// Android lacks story/win_only_dep and has smaller sizes + different bundle_group on optional.
				{Name: "story/login_asset", Dependencies: "story/dep_a", BundleGroup: GroupDownloadLogin, Length: 800, Checksum: 111},
				{Name: "story/dep_a", Dependencies: "story/dep_b", BundleGroup: 0, Length: 150, Checksum: 112},
				{Name: "story/dep_b", Dependencies: "", BundleGroup: 0, Length: 250, Checksum: 113},
				{Name: "story/optional", Dependencies: "", BundleGroup: GroupDownloadLogin, Length: 3000, Checksum: 114}, // DownloadLogin on Android!
				{Name: "story/deleted_on_login", Dependencies: "", BundleGroup: GroupDeleteOnLogin, Length: 7000, Checksum: 115},
				{Name: "story/delayed", Dependencies: "", BundleGroup: GroupDownloadLogin | GroupDelayRelease, Length: 6000, Checksum: 116},
			},
			iosStoryHash: {
				{Name: "story/login_asset", Dependencies: "story/dep_a", BundleGroup: GroupDownloadLogin, Length: 900, Checksum: 211},
				{Name: "story/dep_a", Dependencies: "story/dep_b", BundleGroup: 0, Length: 180, Checksum: 212},
				{Name: "story/dep_b", Dependencies: "", BundleGroup: 0, Length: 270, Checksum: 213},
				{Name: "story/optional", Dependencies: "", BundleGroup: 0, Length: 3500, Checksum: 214},
				{Name: "story/deleted_on_login", Dependencies: "", BundleGroup: GroupDeleteOnLogin, Length: 7500, Checksum: 215},
				{Name: "story/delayed", Dependencies: "", BundleGroup: GroupDownloadLogin | GroupDelayRelease, Length: 6500, Checksum: 216},
			},
			soundHash: {
				{Name: "sound/bgm_tut", Dependencies: "", BundleGroup: GroupDownloadLogin | GroupTutorial, Length: 2000, Checksum: 21},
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

	summary, err := ReadDownloadSummary(dbPath)
	if err != nil {
		t.Fatalf("ReadDownloadSummary() error = %v", err)
	}
	if len(summary) != 12 {
		t.Fatalf("len(summary) = %d, want 12", len(summary))
	}
	checkCat := func(platform, cat string, wantFiles int, wantBytes int64) {
		t.Helper()
		ds, ok := FindSummaryForPlatform(summary, platform, cat)
		if !ok {
			t.Fatalf("missing (%s, %s) in %+v", platform, cat, summary)
		}
		if ds.FileCount != wantFiles || ds.TotalBytes != wantBytes {
			t.Errorf("(%s, %s) = (%d files, %d bytes), want (%d files, %d bytes)",
				platform, cat, ds.FileCount, ds.TotalBytes, wantFiles, wantBytes)
		}
	}

	// Windows:
	// first_time: master(500)+login(1000)+dep_a(200)+dep_b(300)+win_only_dep(100)+bgm_tut(2000) = 4100 (6 files)
	// full: 4100 + optional(4000) + tut_only(600) = 8700 (8 files)
	// all: 8700 + deleted(9000) + delayed(8000) = 25700 (10 files)
	checkCat(PlatformWindows, CategoryFirstTimeDownload, 6, 4100)
	checkCat(PlatformWindows, CategoryFullDownload, 8, 8700)
	checkCat(PlatformWindows, CategoryFullDownloadRemaining, 2, 4600)
	checkCat(PlatformWindows, CategoryAllEntries, 10, 25700)

	// Android (optional has DownloadLogin on Android; win_only_dep absent so NOT counted!):
	// first_time: master(500)+login(800)+dep_a(150)+dep_b(250)+optional(3000)+bgm_tut(2000) = 6700 (6 files)
	// full: 6700 + tut_only(600) = 7300 (7 files)
	// all: 7300 + deleted(7000) + delayed(6000) = 20300 (9 files)
	checkCat(PlatformAndroid, CategoryFirstTimeDownload, 6, 6700)
	checkCat(PlatformAndroid, CategoryFullDownload, 7, 7300)
	checkCat(PlatformAndroid, CategoryFullDownloadRemaining, 1, 600)
	checkCat(PlatformAndroid, CategoryAllEntries, 9, 20300)

	// iOS (win_only_dep absent; optional is bg=0):
	// first_time: master(500)+login(900)+dep_a(180)+dep_b(270)+bgm_tut(2000) = 3850 (5 files)
	// full: 3850 + optional(3500) + tut_only(600) = 7950 (7 files)
	// all: 7950 + deleted(7500) + delayed(6500) = 21950 (9 files)
	checkCat(PlatformIOS, CategoryFirstTimeDownload, 5, 3850)
	checkCat(PlatformIOS, CategoryFullDownload, 7, 7950)
	checkCat(PlatformIOS, CategoryFullDownloadRemaining, 2, 4100)
	checkCat(PlatformIOS, CategoryAllEntries, 9, 21950)

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	types, err := store.ListTypeSizes(context.Background())
	if err != nil {
		store.Close()
		t.Fatalf("ListTypeSizes() error = %v", err)
	}
	// 3 platforms x 3 manifest_types = 9 rows.
	if len(types) != 9 {
		store.Close()
		t.Fatalf("len(types) = %d, want 9: %+v", len(types), types)
	}
	if types[0].Platform != PlatformWindows || types[0].ManifestType != "story" || types[0].TotalBytes != 22600 {
		t.Errorf("unexpected first TypeSize: %+v", types[0])
	}

	// Simulate dropped size breakdown tables on an existing v2 DB -> EnsureSizeBreakdown rebuilds locally.
	if _, err := store.db.Exec(`DROP TABLE manifest_type_sizes; DROP TABLE download_size_summary;`); err != nil {
		store.Close()
		t.Fatalf("DROP TABLE error = %v", err)
	}
	store.Close()

	if emptySum, err := ReadDownloadSummary(dbPath); err != nil || len(emptySum) != 0 {
		t.Fatalf("ReadDownloadSummary(dropped) = (%+v, %v), want (nil, nil)", emptySum, err)
	}

	backfilled, bd, err := EnsureSizeBreakdown(context.Background(), dbPath)
	if err != nil || !backfilled || bd == nil || len(bd.Summary) != 12 {
		t.Fatalf("EnsureSizeBreakdown(dropped) = (%v, %+v, %v), want (true, 12 summaries, nil)", backfilled, bd, err)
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

	schemaVer, resVer, _, err := readExistingSyncState(context.Background(), copyPath)
	if err != nil {
		t.Fatalf("readExistingSyncState() error = %v", err)
	}
	if schemaVer != currentSchemaVersion {
		if resVer != "" {
			needs, err := NeedsSync(copyPath, resVer)
			if err != nil || !needs {
				t.Fatalf("NeedsSync(v1 copy, %s) = (%v, %v), want (true, nil)", resVer, needs, err)
			}
		}
		if _, err := ReadDownloadSummary(copyPath); err != nil {
			t.Fatalf("ReadDownloadSummary(v1 copy) error = %v", err)
		}
		t.Skipf("local data/manifest.db is legacy schema %q (will upgrade to v%s on next sync)", schemaVer, currentSchemaVersion)
	}

	started := time.Now()
	backfilled, bd, err := EnsureSizeBreakdown(context.Background(), copyPath)
	if err != nil {
		t.Fatalf("EnsureSizeBreakdown() error = %v", err)
	}
	t.Logf("EnsureSizeBreakdown(local v2 copy): backfilled=%v elapsed=%s", backfilled, time.Since(started).Round(time.Millisecond))

	summary, err := ReadDownloadSummary(copyPath)
	if err != nil {
		t.Fatalf("ReadDownloadSummary() error = %v", err)
	}
	if len(summary) != 12 {
		t.Fatalf("len(summary) = %d, want 12", len(summary))
	}
	for _, p := range SupportedPlatforms {
		first, ok1 := FindSummaryForPlatform(summary, p, CategoryFirstTimeDownload)
		full, ok2 := FindSummaryForPlatform(summary, p, CategoryFullDownload)
		rem, ok3 := FindSummaryForPlatform(summary, p, CategoryFullDownloadRemaining)
		all, ok4 := FindSummaryForPlatform(summary, p, CategoryAllEntries)
		if !ok1 || !ok2 || !ok3 || !ok4 {
			t.Fatalf("missing expected categories for %s in summary: %+v", p, summary)
		}
		if first.TotalBytes+rem.TotalBytes != full.TotalBytes || first.FileCount+rem.FileCount != full.FileCount {
			t.Fatalf("%s first + remaining != full: first=%+v rem=%+v full=%+v", p, first, rem, full)
		}
		t.Logf("  %-8s first=%s full=%s all=%s", p, FormatBinarySize(first.TotalBytes), FormatBinarySize(full.TotalBytes), FormatBinarySize(all.TotalBytes))
	}
	if bd != nil {
		t.Logf("  manifest_type_sizes rows=%d", len(bd.Types))
	}
}

func TestGetEntryByName(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "manifest.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	_, err = st.db.Exec(`
		INSERT INTO manifest_entries (
			name, manifest_type, dependencies,
			bundle_group_windows, length_windows, checksum_windows, asset_kind_windows, encryption_key_windows
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		"story/data/09/0001/storytimeline_090001001", "story", "dep/a",
		2, 12345, -7190844285056306615, 0, -5104767304539619447,
	)
	if err != nil {
		t.Fatalf("insert test entry: %v", err)
	}

	got, ok, err := st.GetEntryByName(context.Background(), "story/data/09/0001/storytimeline_090001001")
	if err != nil {
		t.Fatalf("GetEntryByName: %v", err)
	}
	if !ok {
		t.Fatalf("expected entry to be found")
	}
	encKeySigned := int64(-5104767304539619447)
	if got.ManifestType != "story" || got.Windows == nil || got.Windows.Length != 12345 || got.Windows.EncryptionKey != uint64(encKeySigned) {
		t.Fatalf("unexpected entry: %+v (win=%+v)", got, got.Windows)
	}

	_, ok, err = st.GetEntryByName(context.Background(), "story/does_not_exist")
	if err != nil {
		t.Fatalf("GetEntryByName(missing): %v", err)
	}
	if ok {
		t.Fatalf("expected missing entry to return ok=false")
	}
}

func TestSelectPresetEntriesAndLoadFromDB(t *testing.T) {
	if p, err := ParseDownloadPreset(""); err != nil || p != PresetFirstLogin {
		t.Fatalf("ParseDownloadPreset(empty) = (%q, %v), want (%q, nil)", p, err, PresetFirstLogin)
	}
	if p, err := ParseDownloadPreset("first-login"); err != nil || p != PresetFirstLogin {
		t.Fatalf("ParseDownloadPreset(first-login) = (%q, %v)", p, err)
	}
	if p, err := ParseDownloadPreset("full"); err != nil || p != PresetFull {
		t.Fatalf("ParseDownloadPreset(full) = (%q, %v)", p, err)
	}
	if _, err := ParseDownloadPreset("invalid"); err == nil {
		t.Fatalf("expected error for invalid preset")
	}
	if plat, err := NormalizePlatform("android"); err != nil || plat != PlatformAndroid {
		t.Fatalf("NormalizePlatform(android) = (%q, %v)", plat, err)
	}
	if _, err := NormalizePlatform("linux"); err == nil {
		t.Fatalf("expected error for unknown platform")
	}

	// Build a multi-platform test manifest DB with transitive dependencies, master,
	// optional non-login assets, and excluded (DeleteOnLogin / DelayRelease) assets.
	masterCP := masterdb.ManifestEntry{Name: "master", Length: 10, Checksum: 1}
	storyCP := masterdb.ManifestEntry{Name: "story", Length: 20, Checksum: 2}
	soundCP := masterdb.ManifestEntry{Name: "sound", Length: 30, Checksum: 3}
	hMaster := masterdb.CalHName(masterCP.Checksum, masterCP.Length, masterCP.Name)
	hStory := masterdb.CalHName(storyCP.Checksum, storyCP.Length, storyCP.Name)
	hSound := masterdb.CalHName(soundCP.Checksum, soundCP.Length, soundCP.Name)

	src := &fakeManifestSource{
		platformEntries: map[string][]masterdb.ManifestEntry{
			PlatformWindows: {masterCP, storyCP, soundCP},
			PlatformAndroid: {masterCP, storyCP, soundCP},
			PlatformIOS:     {masterCP, storyCP, soundCP},
		},
		subManifests: map[string][]masterdb.ManifestEntry{
			hMaster: {
				{Name: "master.mdb.lz4", BundleGroup: 0, Length: 500, Checksum: 101},
			},
			hStory: {
				{Name: "story/login_root", Dependencies: "sound/dep1;story/excluded_dep", BundleGroup: GroupDownloadLogin, Length: 1000, Checksum: 102},
				{Name: "story/excluded_dep", BundleGroup: GroupDeleteOnLogin, Length: 2000, Checksum: 103},
				{Name: "story/delay_only", BundleGroup: GroupDelayRelease | GroupDownloadLogin, Length: 3000, Checksum: 104},
				{Name: "story/optional", BundleGroup: 0, Length: 4000, Checksum: 105},
			},
			hSound: {
				{Name: "sound/dep1", Dependencies: "sound/dep2", BundleGroup: 0, Length: 600, Checksum: 106},
				{Name: "sound/dep2", BundleGroup: 0, Length: 700, Checksum: 107},
				{Name: "sound/extra", BundleGroup: 0, Length: 800, Checksum: 108},
			},
		},
	}

	dbPath := filepath.Join(t.TempDir(), "manifest.db")
	syncRes, err := Sync(context.Background(), dbPath, &masterdb.ResourceVersionInfo{ResourceVersion: "10009000"}, src)
	if err != nil {
		t.Fatalf("Sync() error = %v", err)
	}

	// Verify LoadPlatformPresetFromDB matches SizeBreakdown for Android first-login & full.
	resVer, firstEntries, err := LoadPlatformPresetFromDB(context.Background(), dbPath, "android", PresetFirstLogin)
	if err != nil {
		t.Fatalf("LoadPlatformPresetFromDB(first-login) error = %v", err)
	}
	if resVer != "10009000" {
		t.Errorf("resVer = %q, want 10009000", resVer)
	}
	wantFirstSummary, ok := FindSummaryForPlatform(syncRes.SizeBreakdown.Summary, PlatformAndroid, CategoryFirstTimeDownload)
	if !ok {
		t.Fatal("missing Android first_time_download summary")
	}
	var firstBytes int64
	gotNames := make(map[string]bool)
	for _, e := range firstEntries {
		firstBytes += e.Length
		gotNames[e.Name] = true
		if len(e.HashName) != 32 {
			t.Errorf("entry %q has unexpected HashName %q", e.Name, e.HashName)
		}
	}
	if len(firstEntries) != wantFirstSummary.FileCount || firstBytes != wantFirstSummary.TotalBytes {
		t.Fatalf("first-login preset = (%d files, %d bytes), want (%d files, %d bytes)",
			len(firstEntries), firstBytes, wantFirstSummary.FileCount, wantFirstSummary.TotalBytes)
	}
	for _, wantName := range []string{"master.mdb.lz4", "story/login_root", "sound/dep1", "sound/dep2"} {
		if !gotNames[wantName] {
			t.Errorf("expected %q in first-login preset", wantName)
		}
	}
	for _, excluded := range []string{"story/excluded_dep", "story/delay_only", "story/optional", "sound/extra"} {
		if gotNames[excluded] {
			t.Errorf("did not expect %q in first-login preset", excluded)
		}
	}

	_, fullEntries, err := LoadPlatformPresetFromDB(context.Background(), dbPath, "Android", PresetFull)
	if err != nil {
		t.Fatalf("LoadPlatformPresetFromDB(full) error = %v", err)
	}
	wantFullSummary, ok := FindSummaryForPlatform(syncRes.SizeBreakdown.Summary, PlatformAndroid, CategoryFullDownload)
	if !ok {
		t.Fatal("missing Android full_download summary")
	}
	var fullBytes int64
	for _, e := range fullEntries {
		fullBytes += e.Length
	}
	if len(fullEntries) != wantFullSummary.FileCount || fullBytes != wantFullSummary.TotalBytes {
		t.Fatalf("full preset = (%d files, %d bytes), want (%d files, %d bytes)",
			len(fullEntries), fullBytes, wantFullSummary.FileCount, wantFullSummary.TotalBytes)
	}

	// Verify deduplication by HashName in SelectPresetEntries.
	dup := PlatformAssetEntry{Name: "story/dup", ManifestType: "story", BundleGroup: GroupDownloadLogin, Length: 123, Checksum: 456}
	deduped := SelectPresetEntries([]PlatformAssetEntry{dup, dup}, PresetFirstLogin)
	if len(deduped) != 1 {
		t.Fatalf("expected duplicate entries to deduplicate to 1, got %d", len(deduped))
	}
}
