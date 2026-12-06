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
	insertBatchSize    = 500
)

// ManifestSource abstracts CDN manifest retrieval (satisfied by *masterdb.Receiver).
type ManifestSource interface {
	FetchWindowsManifest(ctx context.Context, rv *masterdb.ResourceVersionInfo) ([]masterdb.ManifestEntry, error)
	FetchSubManifest(ctx context.Context, cdnBase, hashName string) ([]masterdb.ManifestEntry, error)
}

// SyncResult summarizes the work performed while creating or updating manifest.db.
type SyncResult struct {
	ResourceVersion  string
	Created          bool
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

// Syncer coordinates incremental synchronization of the SQLite manifest database.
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

// NeedsSync reports whether dbPath does not exist or is out of date for resVer.
func (s *Syncer) NeedsSync(dbPath, resVer string) (bool, error) {
	return NeedsSync(dbPath, resVer)
}

// EnsureSizeBreakdown locally backfills manifest_type_sizes and
// download_size_summary on an existing manifest.db if they are missing or empty.
func (s *Syncer) EnsureSizeBreakdown(ctx context.Context, dbPath string) (bool, *SizeBreakdown, error) {
	return EnsureSizeBreakdown(ctx, dbPath)
}

// Sync creates or incrementally updates the manifest SQLite database at dbPath
// to match the Windows manifest tree for rv.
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

type fetchedManifest struct {
	checkpoint Checkpoint
	entries    []masterdb.ManifestEntry
}

// Sync creates or incrementally updates dbPath to match rv's Windows manifests.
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

	// Fetch the Windows manifest before creating/opening the DB so early network
	// failures do not create an empty database file on disk.
	winEntries, err := s.src.FetchWindowsManifest(ctx, rv)
	if err != nil {
		return nil, fmt.Errorf("fetch Windows manifest: %w", err)
	}

	var (
		store          *Store
		prevResVer     string
		oldCheckpoints map[string]Checkpoint
	)
	if !created {
		store, err = Open(dbPath)
		if err != nil {
			return nil, err
		}
		defer store.Close()

		prevResVer, err = store.ResourceVersion(ctx)
		if err != nil {
			return nil, err
		}
		oldCheckpoints, err = store.ListCheckpoints(ctx)
		if err != nil {
			return nil, err
		}
	} else {
		oldCheckpoints = make(map[string]Checkpoint)
	}

	// Build deduplicated target checkpoints and determine which categories changed.
	newCheckpoints := make(map[string]Checkpoint, len(winEntries))
	var toFetch []Checkpoint
	skipped := 0
	for _, e := range winEntries {
		cp := Checkpoint{
			ManifestType: e.Name,
			Length:       e.Length,
			Checksum:     e.Checksum,
		}
		newCheckpoints[e.Name] = cp
	}

	catNames := make([]string, 0, len(newCheckpoints))
	for name := range newCheckpoints {
		catNames = append(catNames, name)
	}
	sort.Strings(catNames)

	for _, name := range catNames {
		cp := newCheckpoints[name]
		if prevResVer != "" {
			if old, ok := oldCheckpoints[name]; ok && old.Length == cp.Length && old.Checksum == cp.Checksum {
				skipped++
				continue
			}
		}
		toFetch = append(toFetch, cp)
	}

	fetched, err := s.fetchCategories(ctx, rv.CDNBaseURL, toFetch)
	if err != nil {
		return nil, err
	}

	// Open/create DB only after all CDN manifest downloads succeed.
	if store == nil {
		store, err = Open(dbPath)
		if err != nil {
			return nil, err
		}
		defer store.Close()
	}

	res := &SyncResult{
		ResourceVersion:  resVer,
		Created:          created,
		FetchedManifests: len(fetched),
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

	// 1. Delete categories that were removed from the Windows manifest.
	var removedCats []string
	for oldType := range oldCheckpoints {
		if _, ok := newCheckpoints[oldType]; !ok {
			removedCats = append(removedCats, oldType)
		}
	}
	sort.Strings(removedCats)
	for _, oldType := range removedCats {
		delRes, err := tx.ExecContext(ctx, `DELETE FROM manifest_entries WHERE manifest_type = ?`, oldType)
		if err != nil {
			return nil, fmt.Errorf("delete removed manifest_type %q entries: %w", oldType, err)
		}
		if n, err := delRes.RowsAffected(); err == nil {
			res.Deleted += int(n)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM manifest_checkpoints WHERE manifest_type = ?`, oldType); err != nil {
			return nil, fmt.Errorf("delete removed manifest_type %q checkpoint: %w", oldType, err)
		}
	}

	// 2. Sync each new or modified category manifest row-by-row.
	for _, fm := range fetched {
		added, updated, deleted, err := syncCategoryTx(ctx, tx, fm.checkpoint, fm.entries, prevResVer != "")
		if err != nil {
			return nil, fmt.Errorf("sync manifest_type %q: %w", fm.checkpoint.ManifestType, err)
		}
		res.Added += added
		res.Updated += updated
		res.Deleted += deleted
	}

	// 3. Recompute per-manifest_type and in-game download tier size breakdowns.
	breakdown, err := recomputeSizeBreakdownTx(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("recompute size breakdown: %w", err)
	}
	res.SizeBreakdown = breakdown

	// 4. Record committed resource_version and updated_at timestamp.
	nowUnix := strconv.FormatInt(s.now().UTC().Unix(), 10)
	for _, kv := range [][2]string{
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
		firstSize, fullSize := "-", "-"
		if ft, ok := FindSummary(breakdown.Summary, CategoryFirstTimeDownload); ok {
			firstSize = FormatBinarySize(ft.TotalBytes)
		}
		if fl, ok := FindSummary(breakdown.Summary, CategoryFullDownload); ok {
			fullSize = FormatBinarySize(fl.TotalBytes)
		}
		s.logger.Printf("[manifestdb] synced %q to RES-VER=%s (created=%v, manifests=%d fetched/%d skipped, rows +%d / ~%d / -%d, first_time=%s, full=%s)",
			dbPath, res.ResourceVersion, res.Created, res.FetchedManifests, res.SkippedManifests, res.Added, res.Updated, res.Deleted, firstSize, fullSize)
	}
	return res, nil
}

func (s *Syncer) fetchCategories(ctx context.Context, cdnBase string, targets []Checkpoint) ([]fetchedManifest, error) {
	if len(targets) == 0 {
		return nil, nil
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

	results := make([]fetchedManifest, len(targets))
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
				cp := targets[idx]
				hashName := masterdb.CalHName(cp.Checksum, cp.Length, cp.ManifestType)
				entries, err := s.src.FetchSubManifest(fetchCtx, cdnBase, hashName)
				if err != nil {
					recordErr(fmt.Errorf("fetch %q manifest (%s): %w", cp.ManifestType, hashName, err))
					return
				}
				results[idx] = fetchedManifest{
					checkpoint: cp,
					entries:    entries,
				}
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
	return results, nil
}

func syncCategoryTx(
	ctx context.Context,
	tx *sql.Tx,
	cp Checkpoint,
	incoming []masterdb.ManifestEntry,
	hasExisting bool,
) (added, updated, deleted int, err error) {
	existing := make(map[string]Entry)
	if hasExisting {
		rows, err := tx.QueryContext(ctx, `
			SELECT name, dependencies, bundle_group, length, checksum, manifest_type, asset_kind, encryption_key
			FROM manifest_entries
			WHERE manifest_type = ?`, cp.ManifestType)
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

	// Deduplicate incoming rows by Name (last occurrence wins if ever duplicated).
	dedupedOrder := make([]string, 0, len(incoming))
	incomingMap := make(map[string]Entry, len(incoming))
	for _, r := range incoming {
		if _, seen := incomingMap[r.Name]; !seen {
			dedupedOrder = append(dedupedOrder, r.Name)
		}
		incomingMap[r.Name] = Entry{
			Name:          r.Name,
			Dependencies:  r.Dependencies,
			BundleGroup:   r.BundleGroup,
			Length:        r.Length,
			Checksum:      r.Checksum,
			ManifestType:  cp.ManifestType,
			AssetKind:     r.AssetKind,
			EncryptionKey: r.EncryptionKey,
		}
	}

	var toInsert []Entry
	var toUpdate []Entry
	for _, name := range dedupedOrder {
		next := incomingMap[name]
		old, ok := existing[name]
		if !ok {
			toInsert = append(toInsert, next)
			continue
		}
		if old != next {
			toUpdate = append(toUpdate, next)
		}
		delete(existing, name)
	}

	var toDelete []string
	for name := range existing {
		toDelete = append(toDelete, name)
	}
	sort.Strings(toDelete)

	if len(toInsert) > 0 {
		if err := insertEntriesBatch(ctx, tx, toInsert); err != nil {
			return 0, 0, 0, err
		}
		added = len(toInsert)
	}

	if len(toUpdate) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			UPDATE manifest_entries
			SET dependencies = ?, bundle_group = ?, length = ?, checksum = ?, asset_kind = ?, encryption_key = ?
			WHERE manifest_type = ? AND name = ?`)
		if err != nil {
			return 0, 0, 0, fmt.Errorf("prepare update statement: %w", err)
		}
		defer stmt.Close()

		for _, e := range toUpdate {
			if _, err := stmt.ExecContext(ctx,
				e.Dependencies,
				int64(e.BundleGroup),
				e.Length,
				e.Checksum,
				int64(e.AssetKind),
				int64(e.EncryptionKey),
				e.ManifestType,
				e.Name,
			); err != nil {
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
			if _, err := stmt.ExecContext(ctx, cp.ManifestType, name); err != nil {
				return 0, 0, 0, fmt.Errorf("delete entry %q: %w", name, err)
			}
		}
		deleted = len(toDelete)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO manifest_checkpoints (manifest_type, length, checksum)
		VALUES (?, ?, ?)
		ON CONFLICT(manifest_type) DO UPDATE SET
			length   = excluded.length,
			checksum = excluded.checksum`,
		cp.ManifestType, cp.Length, cp.Checksum); err != nil {
		return 0, 0, 0, fmt.Errorf("upsert checkpoint: %w", err)
	}

	return added, updated, deleted, nil
}

func insertEntriesBatch(ctx context.Context, tx *sql.Tx, entries []Entry) error {
	for start := 0; start < len(entries); start += insertBatchSize {
		end := start + insertBatchSize
		if end > len(entries) {
			end = len(entries)
		}
		batch := entries[start:end]

		var sb strings.Builder
		sb.WriteString(`INSERT INTO manifest_entries (name, dependencies, bundle_group, length, checksum, manifest_type, asset_kind, encryption_key) VALUES `)
		args := make([]any, 0, len(batch)*8)
		for i, e := range batch {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(`(?,?,?,?,?,?,?,?)`)
			args = append(args,
				e.Name,
				e.Dependencies,
				int64(e.BundleGroup),
				e.Length,
				e.Checksum,
				e.ManifestType,
				int64(e.AssetKind),
				int64(e.EncryptionKey),
			)
		}
		if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
			return fmt.Errorf("batch insert %d entries: %w", len(batch), err)
		}
	}
	return nil
}
