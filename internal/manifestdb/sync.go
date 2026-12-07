package manifestdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"kudapan_lokal/internal/masterdb"
)

const (
	defaultConcurrency = 6
	insertBatchSize    = 400
)

// ManifestSource abstracts CDN manifest retrieval (satisfied by *masterdb.Receiver).
type ManifestSource interface {
	FetchPlatformManifests(ctx context.Context, rv *masterdb.ResourceVersionInfo, platforms []string) (map[string][]masterdb.ManifestEntry, error)
	FetchSubManifest(ctx context.Context, cdnBase, hashName string) ([]masterdb.ManifestEntry, error)
}

// SyncResult summarizes the work performed while creating or updating manifest.db.
type SyncResult struct {
	ResourceVersion  string
	Created          bool
	Migrated         bool
	FetchedManifests int
	SkippedManifests int
	Added            int
	Updated          int
	Deleted          int
	SizeBreakdown    *SizeBreakdown
}

// SyncOption customizes a Syncer instance.
type SyncOption func(*Syncer)

// WithLogger sets an optional logger for verbose sync diagnostics.
func WithLogger(l *log.Logger) SyncOption {
	return func(s *Syncer) {
		s.logger = l
	}
}

// WithConcurrency overrides the maximum concurrent CDN sub-manifest fetches.
func WithConcurrency(n int) SyncOption {
	return func(s *Syncer) {
		if n > 0 {
			s.concurrency = n
		}
	}
}

// WithClock overrides the clock used for manifest_meta.updated_at timestamps.
func WithClock(now func() time.Time) SyncOption {
	return func(s *Syncer) {
		if now != nil {
			s.now = now
		}
	}
}

// Syncer coordinates incremental synchronization of the multi-platform SQLite manifest database.
type Syncer struct {
	src         ManifestSource
	concurrency int
	logger      *log.Logger
	now         func() time.Time
}

// NewSyncer constructs a Syncer backed by src.
func NewSyncer(src ManifestSource, opts ...SyncOption) (*Syncer, error) {
	if src == nil {
		return nil, errors.New("manifest source cannot be nil")
	}
	s := &Syncer{
		src:         src,
		concurrency: defaultConcurrency,
		now:         time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s, nil
}

// NeedsSync reports whether dbPath does not exist, uses an older schema version,
// or is out of date for resVer.
func (s *Syncer) NeedsSync(dbPath, resVer string) (bool, error) {
	return NeedsSync(dbPath, resVer)
}

// EnsureSizeBreakdown locally backfills manifest_type_sizes and
// download_size_summary on an existing v2 manifest.db if they are missing or empty.
func (s *Syncer) EnsureSizeBreakdown(ctx context.Context, dbPath string) (bool, *SizeBreakdown, error) {
	return EnsureSizeBreakdown(ctx, dbPath)
}

// Sync creates or incrementally updates the manifest SQLite database at dbPath
// to match the Windows, Android, and iOS manifest trees for rv.
func Sync(
	ctx context.Context,
	dbPath string,
	rv *masterdb.ResourceVersionInfo,
	src ManifestSource,
	opts ...SyncOption,
) (*SyncResult, error) {
	syncer, err := NewSyncer(src, opts...)
	if err != nil {
		return nil, err
	}
	return syncer.Sync(ctx, dbPath, rv)
}

type fetchTarget struct {
	hashName     string
	manifestType string
}

// Sync creates or incrementally updates dbPath to match rv's Windows, Android, and iOS manifests.
func (s *Syncer) Sync(ctx context.Context, dbPath string, rv *masterdb.ResourceVersionInfo) (*SyncResult, error) {
	if rv == nil || strings.TrimSpace(rv.ResourceVersion) == "" {
		return nil, errors.New("resource version info cannot be nil or empty")
	}
	dbPath = resolveDBPath(dbPath)
	resVer := strings.TrimSpace(rv.ResourceVersion)

	_, statErr := os.Stat(dbPath)
	created := errors.Is(statErr, os.ErrNotExist)
	if statErr != nil && !created {
		return nil, fmt.Errorf("stat manifest db %q: %w", dbPath, statErr)
	}

	// Fetch the root -> platform manifests before touching/creating the DB so
	// early network failures never create or modify the database file on disk.
	platformManifests, err := s.src.FetchPlatformManifests(ctx, rv, SupportedPlatforms)
	if err != nil {
		return nil, fmt.Errorf("fetch platform manifests: %w", err)
	}

	var (
		prevResVer     string
		migrating      bool
		oldCheckpoints map[CheckpointKey]Checkpoint
	)
	if !created {
		schemaVer, storedVer, cps, readErr := readExistingSyncState(ctx, dbPath)
		if readErr != nil {
			return nil, readErr
		}
		if schemaVer != currentSchemaVersion {
			migrating = true
			oldCheckpoints = make(map[CheckpointKey]Checkpoint)
		} else {
			prevResVer = storedVer
			oldCheckpoints = cps
		}
	} else {
		oldCheckpoints = make(map[CheckpointKey]Checkpoint)
	}

	// Build deduplicated target checkpoints across all supported platforms.
	newCheckpoints := make(map[CheckpointKey]Checkpoint)
	for _, platform := range SupportedPlatforms {
		entries := platformManifests[platform]
		for _, e := range entries {
			key := CheckpointKey{Platform: platform, ManifestType: e.Name}
			newCheckpoints[key] = Checkpoint{
				Platform:     platform,
				ManifestType: e.Name,
				Length:       e.Length,
				Checksum:     e.Checksum,
			}
		}
	}

	sortedNewKeys := make([]CheckpointKey, 0, len(newCheckpoints))
	for k := range newCheckpoints {
		sortedNewKeys = append(sortedNewKeys, k)
	}
	sort.Slice(sortedNewKeys, func(i, j int) bool {
		pi, pj := platformOrderIndex(sortedNewKeys[i].Platform), platformOrderIndex(sortedNewKeys[j].Platform)
		if pi != pj {
			return pi < pj
		}
		return sortedNewKeys[i].ManifestType < sortedNewKeys[j].ManifestType
	})

	var (
		changedCPs    []Checkpoint
		uniqueTargets []fetchTarget
		seenHashes    = make(map[string]struct{})
		skipped       int
	)
	for _, k := range sortedNewKeys {
		cp := newCheckpoints[k]
		if !migrating && prevResVer != "" {
			if old, ok := oldCheckpoints[k]; ok && old.Length == cp.Length && old.Checksum == cp.Checksum {
				skipped++
				continue
			}
		}
		changedCPs = append(changedCPs, cp)
		hashName := masterdb.CalHName(cp.Checksum, cp.Length, cp.ManifestType)
		if _, dup := seenHashes[hashName]; !dup {
			seenHashes[hashName] = struct{}{}
			uniqueTargets = append(uniqueTargets, fetchTarget{
				hashName:     hashName,
				manifestType: cp.ManifestType,
			})
		}
	}

	var removedCPs []CheckpointKey
	for oldKey := range oldCheckpoints {
		if _, ok := newCheckpoints[oldKey]; !ok {
			removedCPs = append(removedCPs, oldKey)
		}
	}
	sort.Slice(removedCPs, func(i, j int) bool {
		pi, pj := platformOrderIndex(removedCPs[i].Platform), platformOrderIndex(removedCPs[j].Platform)
		if pi != pj {
			return pi < pj
		}
		return removedCPs[i].ManifestType < removedCPs[j].ManifestType
	})

	// Download all unique changed sub-manifest hashes before opening the DB read-write.
	fetchedByHash, err := s.fetchUniqueHashes(ctx, rv.CDNBaseURL, uniqueTargets)
	if err != nil {
		return nil, err
	}

	store, err := Open(dbPath)
	if err != nil {
		return nil, err
	}
	defer store.Close()

	res := &SyncResult{
		ResourceVersion:  resVer,
		Created:          created,
		Migrated:         migrating,
		FetchedManifests: len(uniqueTargets),
		SkippedManifests: skipped,
	}

	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin manifest db transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	// If upgrading from legacy v1 schema, drop old tables and recreate v2 tables inside the tx.
	if migrating {
		dropStmts := []string{
			`DROP TABLE IF EXISTS manifest_checkpoints`,
			`DROP TABLE IF EXISTS manifest_entries`,
			`DROP TABLE IF EXISTS manifest_type_sizes`,
			`DROP TABLE IF EXISTS download_size_summary`,
		}
		for _, stmt := range dropStmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return nil, fmt.Errorf("drop legacy manifest table: %w", err)
			}
		}
		if err := execSchemaV2(ctx, tx); err != nil {
			return nil, err
		}
	}

	// Group changed and removed checkpoints by manifest_type.
	changedByType := make(map[string][]Checkpoint)
	removedByType := make(map[string][]string)
	affectedSet := make(map[string]struct{})
	for _, cp := range changedCPs {
		changedByType[cp.ManifestType] = append(changedByType[cp.ManifestType], cp)
		affectedSet[cp.ManifestType] = struct{}{}
	}
	for _, rk := range removedCPs {
		removedByType[rk.ManifestType] = append(removedByType[rk.ManifestType], rk.Platform)
		affectedSet[rk.ManifestType] = struct{}{}
	}
	affectedTypes := make([]string, 0, len(affectedSet))
	for mt := range affectedSet {
		affectedTypes = append(affectedTypes, mt)
	}
	sort.Strings(affectedTypes)

	hasExisting := !created && !migrating && prevResVer != ""
	for _, mt := range affectedTypes {
		added, updated, deleted, err := syncManifestTypeTx(
			ctx, tx, mt, hasExisting,
			changedByType[mt], removedByType[mt], fetchedByHash,
		)
		if err != nil {
			return nil, fmt.Errorf("sync manifest_type %q: %w", mt, err)
		}
		res.Added += added
		res.Updated += updated
		res.Deleted += deleted
	}

	// Recompute per-platform manifest_type_sizes and download_size_summary.
	breakdown, err := recomputeSizeBreakdownTx(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("recompute size breakdown: %w", err)
	}
	res.SizeBreakdown = breakdown

	// Record committed schema_version, resource_version, and updated_at timestamp.
	nowUnix := strconv.FormatInt(s.now().UTC().Unix(), 10)
	for _, kv := range [][2]string{
		{metaKeySchemaVersion, currentSchemaVersion},
		{metaKeyResourceVersion, resVer},
		{metaKeyUpdatedAt, nowUnix},
	} {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO manifest_meta (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, kv[0], kv[1]); err != nil {
			return nil, fmt.Errorf("update manifest_meta %q: %w", kv[0], err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit manifest db transaction: %w", err)
	}
	committed = true

	if s.logger != nil {
		s.logger.Printf("[manifestdb] synced %q to RES-VER=%s (created=%v, migrated=%v, manifests=%d fetched/%d skipped, rows +%d / ~%d / -%d%s)",
			dbPath, res.ResourceVersion, res.Created, res.Migrated, res.FetchedManifests, res.SkippedManifests,
			res.Added, res.Updated, res.Deleted, formatMultiPlatformLogSuffix(breakdown))
	}
	return res, nil
}

func formatMultiPlatformLogSuffix(bd *SizeBreakdown) string {
	if bd == nil || len(bd.Summary) == 0 {
		return ""
	}
	var parts []string
	for _, p := range SupportedPlatforms {
		ft, okFT := FindSummaryForPlatform(bd.Summary, p, CategoryFirstTimeDownload)
		fl, okFL := FindSummaryForPlatform(bd.Summary, p, CategoryFullDownload)
		all, okAll := FindSummaryForPlatform(bd.Summary, p, CategoryAllEntries)
		if !okFT && !okFL && !okAll {
			continue
		}
		fmtOpt := func(ds DownloadSummary, ok bool) string {
			if !ok {
				return "-"
			}
			return FormatBinarySize(ds.TotalBytes)
		}
		parts = append(parts, fmt.Sprintf("%s=%s/%s/%s", p, fmtOpt(ft, okFT), fmtOpt(fl, okFL), fmtOpt(all, okAll)))
	}
	if len(parts) == 0 {
		return ""
	}
	return ", " + strings.Join(parts, ", ")
}

func (s *Syncer) fetchUniqueHashes(ctx context.Context, cdnBase string, targets []fetchTarget) (map[string][]masterdb.ManifestEntry, error) {
	out := make(map[string][]masterdb.ManifestEntry, len(targets))
	if len(targets) == 0 {
		return out, nil
	}

	workers := s.concurrency
	if workers <= 0 {
		workers = defaultConcurrency
	}
	if workers > len(targets) {
		workers = len(targets)
	}

	fetchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	results := make([][]masterdb.ManifestEntry, len(targets))
	jobs := make(chan int)

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	recordErr := func(err error) {
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
		errMu.Unlock()
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if fetchCtx.Err() != nil {
					return
				}
				t := targets[idx]
				entries, err := s.src.FetchSubManifest(fetchCtx, cdnBase, t.hashName)
				if err != nil {
					recordErr(fmt.Errorf("fetch %q manifest (%s): %w", t.manifestType, t.hashName, err))
					return
				}
				results[idx] = entries
			}
		}()
	}

	for i := range targets {
		select {
		case <-fetchCtx.Done():
			break
		case jobs <- i:
		}
		if fetchCtx.Err() != nil {
			break
		}
	}
	close(jobs)
	wg.Wait()

	if firstErr != nil {
		return nil, firstErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	for i, t := range targets {
		out[t.hashName] = results[i]
	}
	return out, nil
}

func syncManifestTypeTx(
	ctx context.Context,
	tx *sql.Tx,
	manifestType string,
	hasExisting bool,
	changed []Checkpoint,
	removedPlatforms []string,
	fetchedByHash map[string][]masterdb.ManifestEntry,
) (added, updated, deleted int, err error) {
	existing := make(map[string]Entry)
	if hasExisting {
		rows, err := tx.QueryContext(ctx, `SELECT `+selectEntryCols+`
			FROM manifest_entries
			WHERE manifest_type = ?`, manifestType)
		if err != nil {
			return 0, 0, 0, fmt.Errorf("load existing entries: %w", err)
		}
		for rows.Next() {
			e, scanErr := scanEntry(rows)
			if scanErr != nil {
				_ = rows.Close()
				return 0, 0, 0, scanErr
			}
			existing[e.Name] = e
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return 0, 0, 0, err
		}
		_ = rows.Close()
	}

	working := make(map[string]*Entry, len(existing))
	for name, e := range existing {
		cloned := cloneEntry(e)
		working[name] = &cloned
	}

	// Clear removed platforms and delete their checkpoint rows.
	for _, p := range removedPlatforms {
		for _, e := range working {
			setPlatformAsset(e, p, nil)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM manifest_checkpoints WHERE platform = ? AND manifest_type = ?`, p, manifestType); err != nil {
			return 0, 0, 0, fmt.Errorf("delete removed checkpoint (%s, %s): %w", p, manifestType, err)
		}
	}

	fetchedDeps := make(map[string][3]string)
	var hasFetchedPlatform [3]bool

	// Apply incoming rows for each changed platform and upsert its checkpoint.
	for _, cp := range changed {
		pIdx := platformOrderIndex(cp.Platform)
		if pIdx < 3 {
			hasFetchedPlatform[pIdx] = true
		}

		// Clear this platform on existing rows so dropped assets become nil.
		for _, e := range working {
			setPlatformAsset(e, cp.Platform, nil)
		}

		hashName := masterdb.CalHName(cp.Checksum, cp.Length, cp.ManifestType)
		incoming := fetchedByHash[hashName]
		for _, r := range incoming {
			e := working[r.Name]
			if e == nil {
				e = &Entry{
					Name:         r.Name,
					ManifestType: manifestType,
				}
				working[r.Name] = e
			}
			setPlatformAsset(e, cp.Platform, &PlatformAsset{
				BundleGroup:   r.BundleGroup,
				Length:        r.Length,
				Checksum:      r.Checksum,
				AssetKind:     r.AssetKind,
				EncryptionKey: r.EncryptionKey,
			})
			if pIdx < 3 {
				deps := fetchedDeps[r.Name]
				deps[pIdx] = r.Dependencies
				fetchedDeps[r.Name] = deps
			}
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO manifest_checkpoints (platform, manifest_type, length, checksum)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(platform, manifest_type) DO UPDATE SET
				length   = excluded.length,
				checksum = excluded.checksum`,
			cp.Platform, cp.ManifestType, cp.Length, cp.Checksum); err != nil {
			return 0, 0, 0, fmt.Errorf("upsert checkpoint (%s, %s): %w", cp.Platform, cp.ManifestType, err)
		}
	}

	// Reconcile shared Dependencies column (Windows -> Android -> iOS precedence).
	for name, e := range working {
		deps := fetchedDeps[name]
		switch {
		case e.Windows != nil:
			if hasFetchedPlatform[0] {
				e.Dependencies = deps[0]
			}
		case e.Android != nil:
			if hasFetchedPlatform[1] {
				e.Dependencies = deps[1]
			}
		case e.IOS != nil:
			if hasFetchedPlatform[2] {
				e.Dependencies = deps[2]
			}
		}
	}

	names := make([]string, 0, len(working))
	for name := range working {
		names = append(names, name)
	}
	sort.Strings(names)

	var (
		toInsert []Entry
		toUpdate []Entry
		toDelete []string
	)
	for _, name := range names {
		next := *working[name]
		old, existed := existing[name]
		if next.Windows == nil && next.Android == nil && next.IOS == nil {
			if existed {
				toDelete = append(toDelete, name)
			}
			continue
		}
		if !existed {
			toInsert = append(toInsert, next)
			continue
		}
		if !entriesEqual(old, next) {
			toUpdate = append(toUpdate, next)
		}
	}

	if len(toInsert) > 0 {
		if err := insertEntriesBatch(ctx, tx, toInsert); err != nil {
			return 0, 0, 0, err
		}
		added = len(toInsert)
	}

	if len(toUpdate) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			UPDATE manifest_entries
			SET dependencies = ?,
				bundle_group_windows = ?, length_windows = ?, checksum_windows = ?, asset_kind_windows = ?, encryption_key_windows = ?,
				bundle_group_android = ?, length_android = ?, checksum_android = ?, asset_kind_android = ?, encryption_key_android = ?,
				bundle_group_ios = ?, length_ios = ?, checksum_ios = ?, asset_kind_ios = ?, encryption_key_ios = ?
			WHERE manifest_type = ? AND name = ?`)
		if err != nil {
			return 0, 0, 0, fmt.Errorf("prepare update statement: %w", err)
		}
		defer stmt.Close()

		for _, e := range toUpdate {
			args := make([]any, 0, 18)
			args = append(args, e.Dependencies)
			args = appendPlatformAssetArgs(args, e.Windows)
			args = appendPlatformAssetArgs(args, e.Android)
			args = appendPlatformAssetArgs(args, e.IOS)
			args = append(args, e.ManifestType, e.Name)
			if _, err := stmt.ExecContext(ctx, args...); err != nil {
				return 0, 0, 0, fmt.Errorf("update entry %q: %w", e.Name, err)
			}
		}
		updated = len(toUpdate)
	}

	if len(toDelete) > 0 {
		stmt, err := tx.PrepareContext(ctx, `DELETE FROM manifest_entries WHERE manifest_type = ? AND name = ?`)
		if err != nil {
			return 0, 0, 0, fmt.Errorf("prepare delete statement: %w", err)
		}
		defer stmt.Close()

		for _, name := range toDelete {
			if _, err := stmt.ExecContext(ctx, manifestType, name); err != nil {
				return 0, 0, 0, fmt.Errorf("delete entry %q: %w", name, err)
			}
		}
		deleted = len(toDelete)
	}

	return added, updated, deleted, nil
}

func clonePlatformAsset(pa *PlatformAsset) *PlatformAsset {
	if pa == nil {
		return nil
	}
	cp := *pa
	return &cp
}

func cloneEntry(e Entry) Entry {
	return Entry{
		Name:         e.Name,
		ManifestType: e.ManifestType,
		Dependencies: e.Dependencies,
		Windows:      clonePlatformAsset(e.Windows),
		Android:      clonePlatformAsset(e.Android),
		IOS:          clonePlatformAsset(e.IOS),
	}
}

func setPlatformAsset(e *Entry, platform string, pa *PlatformAsset) {
	switch platform {
	case PlatformWindows:
		e.Windows = pa
	case PlatformAndroid:
		e.Android = pa
	case PlatformIOS:
		e.IOS = pa
	}
}

func platformAssetsEqual(a, b *PlatformAsset) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func entriesEqual(a, b Entry) bool {
	return a.Name == b.Name &&
		a.ManifestType == b.ManifestType &&
		a.Dependencies == b.Dependencies &&
		platformAssetsEqual(a.Windows, b.Windows) &&
		platformAssetsEqual(a.Android, b.Android) &&
		platformAssetsEqual(a.IOS, b.IOS)
}

func appendPlatformAssetArgs(args []any, pa *PlatformAsset) []any {
	if pa == nil {
		return append(args, nil, nil, nil, nil, nil)
	}
	return append(args,
		int64(pa.BundleGroup),
		pa.Length,
		pa.Checksum,
		int64(pa.AssetKind),
		int64(pa.EncryptionKey),
	)
}

func insertEntriesBatch(ctx context.Context, tx *sql.Tx, entries []Entry) error {
	for start := 0; start < len(entries); start += insertBatchSize {
		end := start + insertBatchSize
		if end > len(entries) {
			end = len(entries)
		}
		batch := entries[start:end]

		var sb strings.Builder
		sb.WriteString(`INSERT INTO manifest_entries (
			name, manifest_type, dependencies,
			bundle_group_windows, length_windows, checksum_windows, asset_kind_windows, encryption_key_windows,
			bundle_group_android, length_android, checksum_android, asset_kind_android, encryption_key_android,
			bundle_group_ios, length_ios, checksum_ios, asset_kind_ios, encryption_key_ios
		) VALUES `)
		args := make([]any, 0, len(batch)*18)
		for i, e := range batch {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(`(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
			args = append(args, e.Name, e.ManifestType, e.Dependencies)
			args = appendPlatformAssetArgs(args, e.Windows)
			args = appendPlatformAssetArgs(args, e.Android)
			args = appendPlatformAssetArgs(args, e.IOS)
		}
		if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
			return fmt.Errorf("batch insert %d entries: %w", len(batch), err)
		}
	}
	return nil
}
