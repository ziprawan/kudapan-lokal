// Package manifestdb maintains an unencrypted SQLite index of Uma Musume
// Windows asset manifests (similar to the game's meta database).
package manifestdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

const (
	// DefaultDBPath is the default location for the SQLite manifest database.
	DefaultDBPath = "data/manifest.db"

	metaKeyResourceVersion = "resource_version"
	metaKeyUpdatedAt       = "updated_at"
)

// Entry represents a single asset row from a per-manifest_type Windows manifest.
type Entry struct {
	Name          string
	Dependencies  string
	BundleGroup   uint32
	Length        int64
	Checksum      int64
	ManifestType  string
	AssetKind     uint32
	EncryptionKey uint64
}

// Checkpoint records the 3-column metadata of a category manifest listed inside
// the Windows manifest so unchanged categories can be skipped on update.
type Checkpoint struct {
	ManifestType string
	Length       int64
	Checksum     int64
}

// Store provides SQLite persistence and read helpers for the manifest database.
type Store struct {
	db   *sql.DB
	path string
}

// Open opens (or creates) the SQLite manifest database at dbPath and ensures
// its schema and indexes exist.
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

	stmts := []string{
		`PRAGMA busy_timeout = 5000`,
		`PRAGMA journal_mode = WAL`,
		`PRAGMA synchronous = NORMAL`,
		`CREATE TABLE IF NOT EXISTS manifest_meta (
			key   TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS manifest_checkpoints (
			manifest_type TEXT    PRIMARY KEY,
			length        INTEGER NOT NULL,
			checksum      INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS manifest_entries (
			name           TEXT    NOT NULL,
			dependencies   TEXT    NOT NULL DEFAULT '',
			bundle_group   INTEGER NOT NULL DEFAULT 0,
			length         INTEGER NOT NULL,
			checksum       INTEGER NOT NULL,
			manifest_type  TEXT    NOT NULL,
			asset_kind     INTEGER NOT NULL DEFAULT 0,
			encryption_key INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (manifest_type, name)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_manifest_entries_name
			ON manifest_entries (name)`,
		`CREATE TABLE IF NOT EXISTS manifest_type_sizes (
			manifest_type       TEXT    PRIMARY KEY,
			total_files         INTEGER NOT NULL,
			total_bytes         INTEGER NOT NULL,
			first_time_files    INTEGER NOT NULL,
			first_time_bytes    INTEGER NOT NULL,
			full_download_files INTEGER NOT NULL,
			full_download_bytes INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS download_size_summary (
			category    TEXT    PRIMARY KEY,
			file_count  INTEGER NOT NULL,
			total_bytes INTEGER NOT NULL,
			description TEXT    NOT NULL DEFAULT ''
		)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("init manifest db schema: %w", err)
		}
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
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM manifest_meta WHERE key = ?`, metaKeyResourceVersion).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("query manifest_meta %q: %w", metaKeyResourceVersion, err)
	}
	return strings.TrimSpace(val), nil
}

// ListCheckpoints returns all stored Windows category manifest checkpoints keyed
// by manifest_type.
func (s *Store) ListCheckpoints(ctx context.Context) (map[string]Checkpoint, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT manifest_type, length, checksum FROM manifest_checkpoints`)
	if err != nil {
		return nil, fmt.Errorf("query manifest_checkpoints: %w", err)
	}
	defer rows.Close()

	out := make(map[string]Checkpoint)
	for rows.Next() {
		var cp Checkpoint
		if err := rows.Scan(&cp.ManifestType, &cp.Length, &cp.Checksum); err != nil {
			return nil, err
		}
		out[cp.ManifestType] = cp
	}
	return out, rows.Err()
}

// ListByManifestType returns all stored entries for manifestType ordered by name.
func (s *Store) ListByManifestType(ctx context.Context, manifestType string) ([]Entry, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT name, dependencies, bundle_group, length, checksum, manifest_type, asset_kind, encryption_key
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
	row := s.db.QueryRowContext(ctx, `
		SELECT name, dependencies, bundle_group, length, checksum, manifest_type, asset_kind, encryption_key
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

// CountEntries returns the total number of asset rows stored in manifest_entries.
func (s *Store) CountEntries(ctx context.Context) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM manifest_entries`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count manifest_entries: %w", err)
	}
	return count, nil
}

// NeedsSync reports whether the manifest database at dbPath does not exist yet
// or has a stored resource_version different from targetResVer.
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

	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return false, err
	}
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(abs),
		RawQuery: "mode=ro",
	}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return false, fmt.Errorf("open manifest db %q read-only: %w", dbPath, err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	var tableCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'manifest_meta'`).Scan(&tableCount); err != nil {
		return false, fmt.Errorf("inspect manifest db %q: %w", dbPath, err)
	}
	if tableCount == 0 {
		return true, nil
	}

	var stored string
	err = db.QueryRow(`SELECT value FROM manifest_meta WHERE key = ?`, metaKeyResourceVersion).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read manifest_meta from %q: %w", dbPath, err)
	}
	return strings.TrimSpace(stored) != targetResVer, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanEntry(s rowScanner) (Entry, error) {
	var (
		e            Entry
		bundleGroup  int64
		assetKind    int64
		encKeySigned int64
	)
	if err := s.Scan(
		&e.Name,
		&e.Dependencies,
		&bundleGroup,
		&e.Length,
		&e.Checksum,
		&e.ManifestType,
		&assetKind,
		&encKeySigned,
	); err != nil {
		return Entry{}, err
	}
	e.BundleGroup = uint32(bundleGroup)
	e.AssetKind = uint32(assetKind)
	e.EncryptionKey = uint64(encKeySigned)
	return e, nil
}

func resolveDBPath(dbPath string) string {
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == "" {
		return DefaultDBPath
	}
	return trimmed
}
