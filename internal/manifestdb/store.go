// Package manifestdb maintains an unencrypted SQLite index of Uma Musume
// asset manifests across Windows, Android, and iOS (similar to the game's meta database).
package manifestdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

const (
	// DefaultDBPath is the default location for the SQLite manifest database.
	DefaultDBPath = "data/en/manifest.db"

	PlatformWindows = "Windows"
	PlatformAndroid = "Android"
	PlatformIOS     = "iOS"

	metaKeyResourceVersion = "resource_version"
	metaKeyUpdatedAt       = "updated_at"
	metaKeySchemaVersion   = "schema_version"
	currentSchemaVersion   = "2"
)

// SupportedPlatforms is the canonical ordering of tracked manifest platforms.
var SupportedPlatforms = []string{PlatformWindows, PlatformAndroid, PlatformIOS}

// PlatformAsset holds the per-platform fields of a manifest entry.
// A nil *PlatformAsset on Entry indicates the asset does not exist on that platform.
type PlatformAsset struct {
	BundleGroup   uint32
	Length        int64
	Checksum      int64
	AssetKind     uint32
	EncryptionKey uint64
}

// Entry represents a single asset keyed by (ManifestType, Name) across platforms.
type Entry struct {
	Name         string
	ManifestType string
	Dependencies string
	Windows      *PlatformAsset
	Android      *PlatformAsset
	IOS          *PlatformAsset
}

// Platform returns the *PlatformAsset for platform ("Windows", "Android", or "iOS").
func (e Entry) Platform(platform string) *PlatformAsset {
	switch platform {
	case PlatformWindows:
		return e.Windows
	case PlatformAndroid:
		return e.Android
	case PlatformIOS:
		return e.IOS
	default:
		return nil
	}
}

// CheckpointKey identifies a category manifest pointer for a specific platform.
type CheckpointKey struct {
	Platform     string
	ManifestType string
}

// Checkpoint records the 3-column metadata of a category manifest for a platform
// so unchanged categories can be skipped on incremental updates.
type Checkpoint struct {
	Platform     string
	ManifestType string
	Length       int64
	Checksum     int64
}

// Store provides SQLite persistence and read helpers for the manifest database.
type Store struct {
	db   *sql.DB
	path string
}

var schemaV2DDL = []string{
	`CREATE TABLE IF NOT EXISTS manifest_meta (
		key   TEXT PRIMARY KEY,
		value TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS manifest_checkpoints (
		platform      TEXT    NOT NULL,
		manifest_type TEXT    NOT NULL,
		length        INTEGER NOT NULL,
		checksum      INTEGER NOT NULL,
		PRIMARY KEY (platform, manifest_type)
	)`,
	`CREATE TABLE IF NOT EXISTS manifest_entries (
		name                   TEXT    NOT NULL,
		manifest_type          TEXT    NOT NULL,
		dependencies           TEXT    NOT NULL DEFAULT '',
		bundle_group_windows   INTEGER,
		length_windows         INTEGER,
		checksum_windows       INTEGER,
		asset_kind_windows     INTEGER,
		encryption_key_windows INTEGER,
		bundle_group_android   INTEGER,
		length_android         INTEGER,
		checksum_android       INTEGER,
		asset_kind_android     INTEGER,
		encryption_key_android INTEGER,
		bundle_group_ios       INTEGER,
		length_ios             INTEGER,
		checksum_ios           INTEGER,
		asset_kind_ios         INTEGER,
		encryption_key_ios     INTEGER,
		PRIMARY KEY (manifest_type, name)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_manifest_entries_name
		ON manifest_entries (name)`,
	`CREATE TABLE IF NOT EXISTS manifest_type_sizes (
		platform            TEXT    NOT NULL,
		manifest_type       TEXT    NOT NULL,
		total_files         INTEGER NOT NULL,
		total_bytes         INTEGER NOT NULL,
		first_time_files    INTEGER NOT NULL,
		first_time_bytes    INTEGER NOT NULL,
		full_download_files INTEGER NOT NULL,
		full_download_bytes INTEGER NOT NULL,
		PRIMARY KEY (platform, manifest_type)
	)`,
	`CREATE TABLE IF NOT EXISTS download_size_summary (
		platform    TEXT    NOT NULL,
		category    TEXT    NOT NULL,
		file_count  INTEGER NOT NULL,
		total_bytes INTEGER NOT NULL,
		description TEXT    NOT NULL DEFAULT '',
		PRIMARY KEY (platform, category)
	)`,
}

type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func execSchemaV2(ctx context.Context, exec sqlExecer) error {
	for _, stmt := range schemaV2DDL {
		if _, err := exec.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("init manifest db v2 schema: %w", err)
		}
	}
	return nil
}

// Open opens (or creates) the SQLite manifest database at dbPath and ensures
// its v2 schema and indexes exist.
func Open(dbPath string) (*Store, error) {
	dbPath = resolveDBPath(dbPath)

	dir := filepath.Dir(dbPath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create manifest db directory %q: %w", dir, err)
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open manifest db %q: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping manifest db %q: %w", dbPath, err)
	}

	pragmas := []string{
		`PRAGMA busy_timeout = 5000`,
		`PRAGMA journal_mode = WAL`,
		`PRAGMA synchronous = NORMAL`,
	}
	for _, stmt := range pragmas {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("init manifest db pragma: %w", err)
		}
	}
	if err := execSchemaV2(context.Background(), db); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &Store{db: db, path: dbPath}, nil
}

// Close closes the underlying SQLite database connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// ResourceVersion returns the last committed resource_version from manifest_meta,
// or ("", nil) when no sync has committed yet.
func (s *Store) ResourceVersion(ctx context.Context) (string, error) {
	return queryMetaValue(ctx, s.db, metaKeyResourceVersion)
}

// SchemaVersion returns the stored schema_version from manifest_meta,
// or ("", nil) for legacy v1 or freshly created databases.
func (s *Store) SchemaVersion(ctx context.Context) (string, error) {
	return queryMetaValue(ctx, s.db, metaKeySchemaVersion)
}

func queryMetaValue(ctx context.Context, db *sql.DB, key string) (string, error) {
	var val string
	err := db.QueryRowContext(ctx, `SELECT value FROM manifest_meta WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("query manifest_meta %q: %w", key, err)
	}
	return strings.TrimSpace(val), nil
}

// ListCheckpoints returns all stored per-platform category manifest checkpoints
// keyed by (Platform, ManifestType).
func (s *Store) ListCheckpoints(ctx context.Context) (map[CheckpointKey]Checkpoint, error) {
	return queryCheckpoints(ctx, s.db)
}

func queryCheckpoints(ctx context.Context, db *sql.DB) (map[CheckpointKey]Checkpoint, error) {
	rows, err := db.QueryContext(ctx, `SELECT platform, manifest_type, length, checksum FROM manifest_checkpoints`)
	if err != nil {
		return nil, fmt.Errorf("query manifest_checkpoints: %w", err)
	}
	defer rows.Close()

	out := make(map[CheckpointKey]Checkpoint)
	for rows.Next() {
		var cp Checkpoint
		if err := rows.Scan(&cp.Platform, &cp.ManifestType, &cp.Length, &cp.Checksum); err != nil {
			return nil, err
		}
		out[CheckpointKey{Platform: cp.Platform, ManifestType: cp.ManifestType}] = cp
	}
	return out, rows.Err()
}

const selectEntryCols = `
	name, manifest_type, dependencies,
	bundle_group_windows, length_windows, checksum_windows, asset_kind_windows, encryption_key_windows,
	bundle_group_android, length_android, checksum_android, asset_kind_android, encryption_key_android,
	bundle_group_ios, length_ios, checksum_ios, asset_kind_ios, encryption_key_ios`

// ListByManifestType returns all stored entries for manifestType ordered by name.
func (s *Store) ListByManifestType(ctx context.Context, manifestType string) ([]Entry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+selectEntryCols+`
		FROM manifest_entries
		WHERE manifest_type = ?
		ORDER BY name ASC`, manifestType)
	if err != nil {
		return nil, fmt.Errorf("query manifest_entries (%s): %w", manifestType, err)
	}
	defer rows.Close()

	var out []Entry
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// GetEntry returns a single entry by (manifestType, name), or (Entry{}, false, nil) if absent.
func (s *Store) GetEntry(ctx context.Context, manifestType, name string) (Entry, bool, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+selectEntryCols+`
		FROM manifest_entries
		WHERE manifest_type = ? AND name = ?`, manifestType, name)
	e, err := scanEntry(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, false, nil
	}
	if err != nil {
		return Entry{}, false, fmt.Errorf("query manifest_entries (%s, %s): %w", manifestType, name, err)
	}
	return e, true, nil
}

// GetEntryByName returns a single entry by name across all manifest_types (using
// idx_manifest_entries_name), or (Entry{}, false, nil) if absent.
func (s *Store) GetEntryByName(ctx context.Context, name string) (Entry, bool, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+selectEntryCols+`
		FROM manifest_entries
		WHERE name = ?
		LIMIT 1`, name)
	e, err := scanEntry(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, false, nil
	}
	if err != nil {
		return Entry{}, false, fmt.Errorf("query manifest_entries by name (%s): %w", name, err)
	}
	return e, true, nil
}

// CountEntries returns the total number of asset rows stored in manifest_entries.
func (s *Store) CountEntries(ctx context.Context) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM manifest_entries`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count manifest_entries: %w", err)
	}
	return count, nil
}

// NeedsSync reports whether the manifest database at dbPath does not exist yet,
// uses an older schema version, or has a stored resource_version different from targetResVer.
func NeedsSync(dbPath, targetResVer string) (bool, error) {
	dbPath = resolveDBPath(dbPath)
	targetResVer = strings.TrimSpace(targetResVer)
	if targetResVer == "" {
		return false, errors.New("target resource version cannot be empty")
	}

	fi, err := os.Stat(dbPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		return false, fmt.Errorf("stat manifest db %q: %w", dbPath, err)
	}
	if fi.Size() == 0 {
		return true, nil
	}

	db, err := openReadOnlySQLite(dbPath)
	if err != nil {
		return false, err
	}
	defer db.Close()

	var tableCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'manifest_meta'`).Scan(&tableCount); err != nil {
		return false, fmt.Errorf("inspect manifest db %q: %w", dbPath, err)
	}
	if tableCount == 0 {
		return true, nil
	}

	schemaVer, err := queryMetaValue(context.Background(), db, metaKeySchemaVersion)
	if err != nil {
		return false, fmt.Errorf("read schema_version from %q: %w", dbPath, err)
	}
	if schemaVer != currentSchemaVersion {
		return true, nil
	}

	stored, err := queryMetaValue(context.Background(), db, metaKeyResourceVersion)
	if err != nil {
		return false, fmt.Errorf("read manifest_meta from %q: %w", dbPath, err)
	}
	if stored == "" {
		return true, nil
	}
	return stored != targetResVer, nil
}

// readExistingSyncState inspects an existing manifest.db in read-only mode so
// Sync never modifies the file on disk before all CDN fetches succeed.
func readExistingSyncState(ctx context.Context, dbPath string) (schemaVer, resVer string, checkpoints map[CheckpointKey]Checkpoint, err error) {
	checkpoints = make(map[CheckpointKey]Checkpoint)

	fi, err := os.Stat(dbPath)
	if err != nil {
		return "", "", checkpoints, fmt.Errorf("stat manifest db %q: %w", dbPath, err)
	}
	if fi.Size() == 0 {
		return "", "", checkpoints, nil
	}

	db, err := openReadOnlySQLite(dbPath)
	if err != nil {
		return "", "", nil, err
	}
	defer db.Close()

	var metaTable int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'manifest_meta'`).Scan(&metaTable); err != nil {
		return "", "", nil, fmt.Errorf("inspect manifest_meta in %q: %w", dbPath, err)
	}
	if metaTable == 0 {
		return "", "", checkpoints, nil
	}

	schemaVer, err = queryMetaValue(ctx, db, metaKeySchemaVersion)
	if err != nil {
		return "", "", nil, err
	}
	resVer, err = queryMetaValue(ctx, db, metaKeyResourceVersion)
	if err != nil {
		return "", "", nil, err
	}

	// Only query v2 manifest_checkpoints (which includes the platform column)
	// when the database is already on currentSchemaVersion.
	if schemaVer == currentSchemaVersion {
		var cpTable int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'manifest_checkpoints'`).Scan(&cpTable); err != nil {
			return "", "", nil, fmt.Errorf("inspect manifest_checkpoints in %q: %w", dbPath, err)
		}
		if cpTable > 0 {
			checkpoints, err = queryCheckpoints(ctx, db)
			if err != nil {
				return "", "", nil, err
			}
		}
	}

	return schemaVer, resVer, checkpoints, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanPlatformAsset(bg, length, checksum, kind, encKey sql.NullInt64) *PlatformAsset {
	if !length.Valid && !bg.Valid {
		return nil
	}
	return &PlatformAsset{
		BundleGroup:   uint32(bg.Int64),
		Length:        length.Int64,
		Checksum:      checksum.Int64,
		AssetKind:     uint32(kind.Int64),
		EncryptionKey: uint64(encKey.Int64),
	}
}

func scanEntry(s rowScanner) (Entry, error) {
	var (
		e Entry

		wBG, wLen, wCS, wKind, wKey sql.NullInt64
		aBG, aLen, aCS, aKind, aKey sql.NullInt64
		iBG, iLen, iCS, iKind, iKey sql.NullInt64
	)
	if err := s.Scan(
		&e.Name,
		&e.ManifestType,
		&e.Dependencies,
		&wBG, &wLen, &wCS, &wKind, &wKey,
		&aBG, &aLen, &aCS, &aKind, &aKey,
		&iBG, &iLen, &iCS, &iKind, &iKey,
	); err != nil {
		return Entry{}, err
	}
	e.Windows = scanPlatformAsset(wBG, wLen, wCS, wKind, wKey)
	e.Android = scanPlatformAsset(aBG, aLen, aCS, aKind, aKey)
	e.IOS = scanPlatformAsset(iBG, iLen, iCS, iKind, iKey)
	return e, nil
}

func resolveDBPath(dbPath string) string {
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == "" {
		return DefaultDBPath
	}
	return trimmed
}

func platformOrderIndex(platform string) int {
	for i, p := range SupportedPlatforms {
		if p == platform {
			return i
		}
	}
	return len(SupportedPlatforms)
}
