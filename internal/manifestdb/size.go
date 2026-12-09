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

// TypeSize holds file counts and byte totals for a single (platform, manifest_type)
// across raw, first-time download, and full download subsets.
type TypeSize struct {
	Platform          string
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
	Platform    string
	Category    string
	FileCount   int
	TotalBytes  int64
	Description string
}

// SizeBreakdown contains the computed per-platform, per-manifest_type breakdown
// and download tier summary.
type SizeBreakdown struct {
	Types   []TypeSize
	Summary []DownloadSummary
}

// FindSummaryForPlatform looks up a download summary entry by (platform, category).
func FindSummaryForPlatform(items []DownloadSummary, platform, category string) (DownloadSummary, bool) {
	for _, item := range items {
		if item.Platform == platform && item.Category == category {
			return item, true
		}
	}
	return DownloadSummary{}, false
}

// FindSummary looks up a download summary entry by category, preferring PlatformWindows
// when multiple platforms are present.
func FindSummary(items []DownloadSummary, category string) (DownloadSummary, bool) {
	if ds, ok := FindSummaryForPlatform(items, PlatformWindows, category); ok {
		return ds, true
	}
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

type multiSizeRow struct {
	name         string
	manifestType string
	dependencies string
	present      [3]bool
	bundleGroup  [3]uint32
	length       [3]int64
}

// RecomputeSizeBreakdown recalculates manifest_type_sizes and download_size_summary
// across all platforms from manifest_entries inside a single SQLite transaction.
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

// ListTypeSizes returns all rows from manifest_type_sizes ordered by canonical
// platform order, then total_bytes descending, then manifest_type ascending.
func (s *Store) ListTypeSizes(ctx context.Context) ([]TypeSize, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT platform, manifest_type, total_files, total_bytes, first_time_files, first_time_bytes, full_download_files, full_download_bytes
		FROM manifest_type_sizes`)
	if err != nil {
		return nil, fmt.Errorf("query manifest_type_sizes: %w", err)
	}
	defer rows.Close()

	var out []TypeSize
	for rows.Next() {
		var ts TypeSize
		if err := rows.Scan(
			&ts.Platform,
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sortTypeSizes(out)
	return out, nil
}

func sortTypeSizes(types []TypeSize) {
	sort.Slice(types, func(i, j int) bool {
		pi, pj := platformOrderIndex(types[i].Platform), platformOrderIndex(types[j].Platform)
		if pi != pj {
			return pi < pj
		}
		if types[i].Platform != types[j].Platform {
			return types[i].Platform < types[j].Platform
		}
		if types[i].TotalBytes != types[j].TotalBytes {
			return types[i].TotalBytes > types[j].TotalBytes
		}
		return types[i].ManifestType < types[j].ManifestType
	})
}

// ListDownloadSummary returns all rows from download_size_summary in canonical
// platform and category order.
func (s *Store) ListDownloadSummary(ctx context.Context) ([]DownloadSummary, error) {
	return queryDownloadSummary(ctx, s.db)
}

// ReadDownloadSummary reads download_size_summary from dbPath in read-only mode.
// Returns (nil, nil) if dbPath does not exist or the summary table has not been populated yet.
// Gracefully reads legacy v1 summary tables (without a platform column) as PlatformWindows.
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

// EnsureSizeBreakdown checks whether an existing v2 manifest.db already has populated
// manifest_type_sizes and download_size_summary tables. If not, it recomputes them
// locally from manifest_entries with zero CDN fetches.
// Legacy v1 databases return (false, nil, nil) so NeedsSync can trigger a full v1->v2 Sync.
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

	var metaTable int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'manifest_meta'`).Scan(&metaTable); err != nil {
		return false, err
	}
	if metaTable == 0 {
		return false, nil
	}
	schemaVer, err := queryMetaValue(context.Background(), db, metaKeySchemaVersion)
	if err != nil {
		return false, err
	}
	if schemaVer != currentSchemaVersion {
		return false, nil
	}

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
		if summaryCount < len(SupportedPlatforms)*4 {
			return true, nil
		}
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
	slashPath := filepath.ToSlash(abs)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     slashPath,
		RawQuery: "mode=ro",
	}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open manifest db %q read-only: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func tableHasColumn(ctx context.Context, db *sql.DB, tableName, colName string) (bool, error) {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+tableName+`)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(name, colName) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func queryDownloadSummary(ctx context.Context, db *sql.DB) ([]DownloadSummary, error) {
	hasPlatform, err := tableHasColumn(ctx, db, "download_size_summary", "platform")
	if err != nil {
		return nil, fmt.Errorf("inspect download_size_summary columns: %w", err)
	}

	var out []DownloadSummary
	if hasPlatform {
		rows, err := db.QueryContext(ctx, `
			SELECT platform, category, file_count, total_bytes, description
			FROM download_size_summary`)
		if err != nil {
			return nil, fmt.Errorf("query download_size_summary: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			var ds DownloadSummary
			if err := rows.Scan(&ds.Platform, &ds.Category, &ds.FileCount, &ds.TotalBytes, &ds.Description); err != nil {
				return nil, err
			}
			out = append(out, ds)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	} else {
		rows, err := db.QueryContext(ctx, `
			SELECT category, file_count, total_bytes, description
			FROM download_size_summary`)
		if err != nil {
			return nil, fmt.Errorf("query legacy download_size_summary: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			var ds DownloadSummary
			ds.Platform = PlatformWindows
			if err := rows.Scan(&ds.Category, &ds.FileCount, &ds.TotalBytes, &ds.Description); err != nil {
				return nil, err
			}
			out = append(out, ds)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	sortDownloadSummaries(out)
	return out, nil
}

func sortDownloadSummaries(out []DownloadSummary) {
	catOrder := map[string]int{
		CategoryFirstTimeDownload:     0,
		CategoryFullDownload:          1,
		CategoryFullDownloadRemaining: 2,
		CategoryAllEntries:            3,
	}
	sort.Slice(out, func(i, j int) bool {
		pi, pj := platformOrderIndex(out[i].Platform), platformOrderIndex(out[j].Platform)
		if pi != pj {
			return pi < pj
		}
		if out[i].Platform != out[j].Platform {
			return out[i].Platform < out[j].Platform
		}
		oi, okI := catOrder[out[i].Category]
		oj, okJ := catOrder[out[j].Category]
		if okI && okJ && oi != oj {
			return oi < oj
		}
		if okI != okJ {
			return okI
		}
		return out[i].Category < out[j].Category
	})
}

func recomputeSizeBreakdownTx(ctx context.Context, tx *sql.Tx) (*SizeBreakdown, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT
			name, manifest_type, dependencies,
			bundle_group_windows, length_windows,
			bundle_group_android, length_android,
			bundle_group_ios, length_ios
		FROM manifest_entries`)
	if err != nil {
		return nil, fmt.Errorf("scan manifest_entries for size breakdown: %w", err)
	}

	var all []multiSizeRow
	for rows.Next() {
		var (
			r           multiSizeRow
			wBG, wLen   sql.NullInt64
			aBG, aLen   sql.NullInt64
			iBG, iLen   sql.NullInt64
		)
		if err := rows.Scan(
			&r.name, &r.manifestType, &r.dependencies,
			&wBG, &wLen,
			&aBG, &aLen,
			&iBG, &iLen,
		); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if wLen.Valid || wBG.Valid {
			r.present[0] = true
			r.bundleGroup[0] = uint32(wBG.Int64)
			r.length[0] = wLen.Int64
		}
		if aLen.Valid || aBG.Valid {
			r.present[1] = true
			r.bundleGroup[1] = uint32(aBG.Int64)
			r.length[1] = aLen.Int64
		}
		if iLen.Valid || iBG.Valid {
			r.present[2] = true
			r.bundleGroup[2] = uint32(iBG.Int64)
			r.length[2] = iLen.Int64
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	byName := make(map[string][]int, len(all))
	for i, r := range all {
		byName[r.name] = append(byName[r.name], i)
	}

	var (
		types   []TypeSize
		summary []DownloadSummary
	)

	for pIdx, platform := range SupportedPlatforms {
		fullFlags := make([]bool, len(all))
		firstTimeFlags := make([]bool, len(all))
		var stack []int

		for i, r := range all {
			if !r.present[pIdx] {
				continue
			}
			if (r.bundleGroup[pIdx] & GroupExcludedFromDownload) == 0 {
				fullFlags[i] = true
				if (r.bundleGroup[pIdx]&GroupDownloadLogin) != 0 || r.manifestType == "master" {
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
			if !r.present[pIdx] {
				continue
			}
			length := r.length[pIdx]
			ts := typeMap[r.manifestType]
			if ts == nil {
				ts = &TypeSize{
					Platform:     platform,
					ManifestType: r.manifestType,
				}
				typeMap[r.manifestType] = ts
			}
			ts.TotalFiles++
			ts.TotalBytes += length
			allFiles++
			allBytes += length

			if fullFlags[i] {
				ts.FullDownloadFiles++
				ts.FullDownloadBytes += length
				fullFiles++
				fullBytes += length
			}
			if firstTimeFlags[i] {
				ts.FirstTimeFiles++
				ts.FirstTimeBytes += length
				firstFiles++
				firstBytes += length
			}
		}

		for _, ts := range typeMap {
			types = append(types, *ts)
		}

		summary = append(summary,
			DownloadSummary{
				Platform:    platform,
				Category:    CategoryFirstTimeDownload,
				FileCount:   firstFiles,
				TotalBytes:  firstBytes,
				Description: "First-time login download (DownloadLogin + transitive dependencies + master)",
			},
			DownloadSummary{
				Platform:    platform,
				Category:    CategoryFullDownload,
				FileCount:   fullFiles,
				TotalBytes:  fullBytes,
				Description: "Full download (all active assets excluding DeleteOnLogin and DelayRelease)",
			},
			DownloadSummary{
				Platform:    platform,
				Category:    CategoryFullDownloadRemaining,
				FileCount:   fullFiles - firstFiles,
				TotalBytes:  fullBytes - firstBytes,
				Description: "Remaining full download after first-time download",
			},
			DownloadSummary{
				Platform:    platform,
				Category:    CategoryAllEntries,
				FileCount:   allFiles,
				TotalBytes:  allBytes,
				Description: "All entries across " + platform + " manifests (including DeleteOnLogin and DelayRelease)",
			},
		)
	}

	sortTypeSizes(types)
	sortDownloadSummaries(summary)

	if _, err := tx.ExecContext(ctx, `DELETE FROM manifest_type_sizes`); err != nil {
		return nil, fmt.Errorf("clear manifest_type_sizes: %w", err)
	}
	if len(types) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO manifest_type_sizes (
				platform, manifest_type, total_files, total_bytes,
				first_time_files, first_time_bytes,
				full_download_files, full_download_bytes
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return nil, fmt.Errorf("prepare manifest_type_sizes insert: %w", err)
		}
		defer stmt.Close()

		for _, ts := range types {
			if _, err := stmt.ExecContext(ctx,
				ts.Platform,
				ts.ManifestType,
				ts.TotalFiles,
				ts.TotalBytes,
				ts.FirstTimeFiles,
				ts.FirstTimeBytes,
				ts.FullDownloadFiles,
				ts.FullDownloadBytes,
			); err != nil {
				return nil, fmt.Errorf("insert manifest_type_sizes (%s, %s): %w", ts.Platform, ts.ManifestType, err)
			}
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM download_size_summary`); err != nil {
		return nil, fmt.Errorf("clear download_size_summary: %w", err)
	}
	sumStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO download_size_summary (platform, category, file_count, total_bytes, description)
		VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		return nil, fmt.Errorf("prepare download_size_summary insert: %w", err)
	}
	defer sumStmt.Close()

	for _, ds := range summary {
		if _, err := sumStmt.ExecContext(ctx, ds.Platform, ds.Category, ds.FileCount, ds.TotalBytes, ds.Description); err != nil {
			return nil, fmt.Errorf("insert download_size_summary (%s, %s): %w", ds.Platform, ds.Category, err)
		}
	}

	return &SizeBreakdown{
		Types:   types,
		Summary: summary,
	}, nil
}
