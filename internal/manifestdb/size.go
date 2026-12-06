package manifestdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// AssetBundleGroup bitflags matching Uma Musume's AssetBundle.AssetBundleGroup enum.
const (
	GroupDeleteOnLogin                    uint32 = 1 << 0  // 1
	GroupDownloadLogin                    uint32 = 1 << 1  // 2
	GroupTutorial                         uint32 = 1 << 2  // 4
	GroupHomeLogin                        uint32 = 1 << 3  // 8
	GroupRequiredTutorialStart            uint32 = 1 << 4  // 16
	GroupDelayRelease                     uint32 = 1 << 5  // 32
	GroupRealFanfare                      uint32 = 1 << 6  // 64
	GroupWithRealFanfare                  uint32 = 1 << 7  // 128
	GroupDataManagementTarget             uint32 = 1 << 8  // 256
	GroupDeleteOnLoginWithConditionStory  uint32 = 1 << 16 // 65536
	GroupDeleteOnLoginWithConditionEvent  uint32 = 1 << 17 // 131072
	GroupDeleteOnLoginWithConditionLive   uint32 = 1 << 18 // 262144
	GroupDeleteOnLoginWithConditionRace   uint32 = 1 << 19 // 524288
	GroupDeleteOnLoginWithConditionOthers uint32 = 1 << 20 // 1048576

	// GroupExcludedFromDownload masks AssetBundleGroup flags excluded from active in-game downloads.
	GroupExcludedFromDownload uint32 = GroupDeleteOnLogin | GroupDelayRelease
)

// Summary category keys persisted in download_size_summary.
const (
	CategoryFirstTimeDownload     = "first_time_download"
	CategoryFullDownload          = "full_download"
	CategoryFullDownloadRemaining = "full_download_remaining"
	CategoryAllEntries            = "all_entries"
)

// TypeSize holds file counts and byte totals for a single manifest_type across
// raw, first-time download, and full download subsets.
type TypeSize struct {
	ManifestType      string
	TotalFiles        int
	TotalBytes        int64
	FirstTimeFiles    int
	FirstTimeBytes    int64
	FullDownloadFiles int
	FullDownloadBytes int64
}

// DownloadSummary represents a single row in download_size_summary.
type DownloadSummary struct {
	Category    string
	FileCount   int
	TotalBytes  int64
	Description string
}

// SizeBreakdown contains the computed per-manifest_type breakdown and download tier summary.
type SizeBreakdown struct {
	Types   []TypeSize
	Summary []DownloadSummary
}

// FindSummary looks up a download summary entry by category key.
func FindSummary(items []DownloadSummary, category string) (DownloadSummary, bool) {
	for _, item := range items {
		if item.Category == category {
			return item, true
		}
	}
	return DownloadSummary{}, false
}

// FormatBinarySize formats a byte count using binary 1024-based units (B, KB, MB, GB)
// matching Uma Musume's in-game size display.
func FormatBinarySize(bytes int64) string {
	if bytes < 0 {
		bytes = 0
	}
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case bytes >= gb:
		return fmt.Sprintf("%.2f GB", float64(bytes)/float64(gb))
	case bytes >= mb:
		return fmt.Sprintf("%.2f MB", float64(bytes)/float64(mb))
	case bytes >= kb:
		return fmt.Sprintf("%.2f KB", float64(bytes)/float64(kb))
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

// FormatCount formats a non-negative integer with comma thousands separators (e.g. "167,795").
func FormatCount(n int) string {
	sign := ""
	if n < 0 {
		sign = "-"
		n = -n
	}
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		return sign + s
	}
	var sb strings.Builder
	sb.WriteString(sign)
	rem := len(s) % 3
	if rem > 0 {
		sb.WriteString(s[:rem])
		if rem < len(s) {
			sb.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		if i > rem {
			sb.WriteByte(',')
		}
		sb.WriteString(s[i : i+3])
	}
	return sb.String()
}

type sizeRow struct {
	name         string
	manifestType string
	bundleGroup  uint32
	length       int64
	dependencies string
}

// RecomputeSizeBreakdown recalculates manifest_type_sizes and download_size_summary
// from manifest_entries inside a single SQLite transaction.
func (s *Store) RecomputeSizeBreakdown(ctx context.Context) (*SizeBreakdown, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin size breakdown transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	bd, err := recomputeSizeBreakdownTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit size breakdown transaction: %w", err)
	}
	committed = true
	return bd, nil
}

// ListTypeSizes returns all rows from manifest_type_sizes ordered by total_bytes descending.
func (s *Store) ListTypeSizes(ctx context.Context) ([]TypeSize, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT manifest_type, total_files, total_bytes, first_time_files, first_time_bytes, full_download_files, full_download_bytes
		FROM manifest_type_sizes
		ORDER BY total_bytes DESC, manifest_type ASC`)
	if err != nil {
		return nil, fmt.Errorf("query manifest_type_sizes: %w", err)
	}
	defer rows.Close()

	var out []TypeSize
	for rows.Next() {
		var ts TypeSize
		if err := rows.Scan(
			&ts.ManifestType,
			&ts.TotalFiles,
			&ts.TotalBytes,
			&ts.FirstTimeFiles,
			&ts.FirstTimeBytes,
			&ts.FullDownloadFiles,
			&ts.FullDownloadBytes,
		); err != nil {
			return nil, err
		}
		out = append(out, ts)
	}
	return out, rows.Err()
}

// ListDownloadSummary returns all rows from download_size_summary in canonical order.
func (s *Store) ListDownloadSummary(ctx context.Context) ([]DownloadSummary, error) {
	return queryDownloadSummary(ctx, s.db)
}

// ReadDownloadSummary reads download_size_summary from dbPath in read-only mode.
// Returns (nil, nil) if dbPath does not exist or the summary table has not been populated yet.
func ReadDownloadSummary(dbPath string) ([]DownloadSummary, error) {
	dbPath = resolveDBPath(dbPath)
	fi, err := os.Stat(dbPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat manifest db %q: %w", dbPath, err)
	}
	if fi.Size() == 0 {
		return nil, nil
	}

	db, err := openReadOnlySQLite(dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	var tableCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'download_size_summary'`).Scan(&tableCount); err != nil {
		return nil, fmt.Errorf("inspect download_size_summary in %q: %w", dbPath, err)
	}
	if tableCount == 0 {
		return nil, nil
	}

	return queryDownloadSummary(context.Background(), db)
}

// EnsureSizeBreakdown checks whether an existing manifest.db already has populated
// manifest_type_sizes and download_size_summary tables. If not, it recomputes them
// locally from manifest_entries with zero CDN fetches.
func EnsureSizeBreakdown(ctx context.Context, dbPath string) (bool, *SizeBreakdown, error) {
	dbPath = resolveDBPath(dbPath)
	fi, err := os.Stat(dbPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil, nil
		}
		return false, nil, fmt.Errorf("stat manifest db %q: %w", dbPath, err)
	}
	if fi.Size() == 0 {
		return false, nil, nil
	}

	needsBackfill, err := needsSizeBackfill(dbPath)
	if err != nil {
		return false, nil, err
	}
	if !needsBackfill {
		return false, nil, nil
	}

	store, err := Open(dbPath)
	if err != nil {
		return false, nil, err
	}
	defer store.Close()

	bd, err := store.RecomputeSizeBreakdown(ctx)
	if err != nil {
		return false, nil, err
	}
	return true, bd, nil
}

func needsSizeBackfill(dbPath string) (bool, error) {
	db, err := openReadOnlySQLite(dbPath)
	if err != nil {
		return false, err
	}
	defer db.Close()

	var entriesTable int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'manifest_entries'`).Scan(&entriesTable); err != nil {
		return false, err
	}
	if entriesTable == 0 {
		return false, nil
	}

	var breakdownTables int
	if err := db.QueryRow(`
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'table' AND name IN ('manifest_type_sizes', 'download_size_summary')`).Scan(&breakdownTables); err != nil {
		return false, err
	}
	if breakdownTables < 2 {
		return true, nil
	}

	var summaryCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM download_size_summary`).Scan(&summaryCount); err != nil {
		return false, err
	}
	if summaryCount == 0 {
		return true, nil
	}

	var entryCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM manifest_entries`).Scan(&entryCount); err != nil {
		return false, err
	}
	if entryCount > 0 {
		var typeCount int
		if err := db.QueryRow(`SELECT COUNT(*) FROM manifest_type_sizes`).Scan(&typeCount); err != nil {
			return false, err
		}
		if typeCount == 0 {
			return true, nil
		}
	}

	return false, nil
}

func openReadOnlySQLite(dbPath string) (*sql.DB, error) {
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(abs),
		RawQuery: "mode=ro",
	}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open manifest db %q read-only: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func queryDownloadSummary(ctx context.Context, db *sql.DB) ([]DownloadSummary, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT category, file_count, total_bytes, description
		FROM download_size_summary`)
	if err != nil {
		return nil, fmt.Errorf("query download_size_summary: %w", err)
	}
	defer rows.Close()

	var out []DownloadSummary
	for rows.Next() {
		var ds DownloadSummary
		if err := rows.Scan(&ds.Category, &ds.FileCount, &ds.TotalBytes, &ds.Description); err != nil {
			return nil, err
		}
		out = append(out, ds)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	order := map[string]int{
		CategoryFirstTimeDownload:     0,
		CategoryFullDownload:          1,
		CategoryFullDownloadRemaining: 2,
		CategoryAllEntries:            3,
	}
	sort.Slice(out, func(i, j int) bool {
		oi, okI := order[out[i].Category]
		oj, okJ := order[out[j].Category]
		if okI && okJ && oi != oj {
			return oi < oj
		}
		if okI != okJ {
			return okI
		}
		return out[i].Category < out[j].Category
	})
	return out, nil
}

func recomputeSizeBreakdownTx(ctx context.Context, tx *sql.Tx) (*SizeBreakdown, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT name, manifest_type, bundle_group, length, dependencies
		FROM manifest_entries`)
	if err != nil {
		return nil, fmt.Errorf("scan manifest_entries for size breakdown: %w", err)
	}

	var all []sizeRow
	for rows.Next() {
		var r sizeRow
		var bg int64
		if err := rows.Scan(&r.name, &r.manifestType, &bg, &r.length, &r.dependencies); err != nil {
			_ = rows.Close()
			return nil, err
		}
		r.bundleGroup = uint32(bg)
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	byName := make(map[string][]int, len(all))
	fullFlags := make([]bool, len(all))
	firstTimeFlags := make([]bool, len(all))
	var stack []int

	for i, r := range all {
		byName[r.name] = append(byName[r.name], i)
		if (r.bundleGroup & GroupExcludedFromDownload) == 0 {
			fullFlags[i] = true
			if (r.bundleGroup&GroupDownloadLogin) != 0 || r.manifestType == "master" {
				stack = append(stack, i)
			}
		}
	}

	// Expand transitive dependencies starting from DownloadLogin + master entries.
	for len(stack) > 0 {
		idx := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if firstTimeFlags[idx] || !fullFlags[idx] {
			continue
		}
		firstTimeFlags[idx] = true

		deps := all[idx].dependencies
		if deps == "" {
			continue
		}
		for _, dep := range strings.Split(deps, ";") {
			if dep == "" {
				continue
			}
			for _, depIdx := range byName[dep] {
				if !firstTimeFlags[depIdx] && fullFlags[depIdx] {
					stack = append(stack, depIdx)
				}
			}
		}
	}

	typeMap := make(map[string]*TypeSize)
	var (
		allFiles, firstFiles, fullFiles int
		allBytes, firstBytes, fullBytes int64
	)

	for i, r := range all {
		ts := typeMap[r.manifestType]
		if ts == nil {
			ts = &TypeSize{ManifestType: r.manifestType}
			typeMap[r.manifestType] = ts
		}
		ts.TotalFiles++
		ts.TotalBytes += r.length
		allFiles++
		allBytes += r.length

		if fullFlags[i] {
			ts.FullDownloadFiles++
			ts.FullDownloadBytes += r.length
			fullFiles++
			fullBytes += r.length
		}
		if firstTimeFlags[i] {
			ts.FirstTimeFiles++
			ts.FirstTimeBytes += r.length
			firstFiles++
			firstBytes += r.length
		}
	}

	types := make([]TypeSize, 0, len(typeMap))
	for _, ts := range typeMap {
		types = append(types, *ts)
	}
	sort.Slice(types, func(i, j int) bool {
		if types[i].TotalBytes != types[j].TotalBytes {
			return types[i].TotalBytes > types[j].TotalBytes
		}
		return types[i].ManifestType < types[j].ManifestType
	})

	summary := []DownloadSummary{
		{
			Category:    CategoryFirstTimeDownload,
			FileCount:   firstFiles,
			TotalBytes:  firstBytes,
			Description: "First-time login download (DownloadLogin + transitive dependencies + master)",
		},
		{
			Category:    CategoryFullDownload,
			FileCount:   fullFiles,
			TotalBytes:  fullBytes,
			Description: "Full download (all active assets excluding DeleteOnLogin and DelayRelease)",
		},
		{
			Category:    CategoryFullDownloadRemaining,
			FileCount:   fullFiles - firstFiles,
			TotalBytes:  fullBytes - firstBytes,
			Description: "Remaining full download after first-time download",
		},
		{
			Category:    CategoryAllEntries,
			FileCount:   allFiles,
			TotalBytes:  allBytes,
			Description: "All entries across Windows manifests (including DeleteOnLogin and DelayRelease)",
		},
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM manifest_type_sizes`); err != nil {
		return nil, fmt.Errorf("clear manifest_type_sizes: %w", err)
	}
	if len(types) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO manifest_type_sizes (
				manifest_type, total_files, total_bytes,
				first_time_files, first_time_bytes,
				full_download_files, full_download_bytes
			) VALUES (?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return nil, fmt.Errorf("prepare manifest_type_sizes insert: %w", err)
		}
		defer stmt.Close()

		for _, ts := range types {
			if _, err := stmt.ExecContext(ctx,
				ts.ManifestType,
				ts.TotalFiles,
				ts.TotalBytes,
				ts.FirstTimeFiles,
				ts.FirstTimeBytes,
				ts.FullDownloadFiles,
				ts.FullDownloadBytes,
			); err != nil {
				return nil, fmt.Errorf("insert manifest_type_sizes %q: %w", ts.ManifestType, err)
			}
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM download_size_summary`); err != nil {
		return nil, fmt.Errorf("clear download_size_summary: %w", err)
	}
	sumStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO download_size_summary (category, file_count, total_bytes, description)
		VALUES (?, ?, ?, ?)`)
	if err != nil {
		return nil, fmt.Errorf("prepare download_size_summary insert: %w", err)
	}
	defer sumStmt.Close()

	for _, ds := range summary {
		if _, err := sumStmt.ExecContext(ctx, ds.Category, ds.FileCount, ds.TotalBytes, ds.Description); err != nil {
			return nil, fmt.Errorf("insert download_size_summary %q: %w", ds.Category, err)
		}
	}

	return &SizeBreakdown{
		Types:   types,
		Summary: summary,
	}, nil
}
