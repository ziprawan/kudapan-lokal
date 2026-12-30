package manifestdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"

	"kudapan_lokal/internal/fstree"
)

type treeConfig struct {
	platform      string
	manifestTypes []string
}

// TreeOption filters which manifest_entries are included when building a directory tree.
type TreeOption func(*treeConfig) error

// WithTreePlatform restricts the tree to entries present on platform
// ("Windows", "Android", or "iOS", case-insensitive). An empty string clears
// any platform filter and includes entries from all platforms.
func WithTreePlatform(platform string) TreeOption {
	return func(cfg *treeConfig) error {
		trimmed := strings.TrimSpace(platform)
		if trimmed == "" {
			cfg.platform = ""
			return nil
		}
		canon, err := NormalizePlatform(trimmed)
		if err != nil {
			return err
		}
		cfg.platform = canon
		return nil
	}
}

// WithTreeManifestTypes restricts the tree to entries matching any of the given
// manifest_type values (e.g. "story", "sound", "_3d_cutt"). Blank values are
// ignored and duplicates are removed.
func WithTreeManifestTypes(types ...string) TreeOption {
	return func(cfg *treeConfig) error {
		seen := make(map[string]struct{}, len(cfg.manifestTypes)+len(types))
		for _, existing := range cfg.manifestTypes {
			seen[existing] = struct{}{}
		}
		for _, raw := range types {
			t := strings.TrimSpace(raw)
			if t == "" {
				continue
			}
			if _, ok := seen[t]; ok {
				continue
			}
			seen[t] = struct{}{}
			cfg.manifestTypes = append(cfg.manifestTypes, t)
		}
		return nil
	}
}

func resolveTreeConfig(opts []TreeOption) (treeConfig, error) {
	var cfg treeConfig
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(&cfg); err != nil {
			return treeConfig{}, err
		}
	}
	return cfg, nil
}

// LoadTree opens the SQLite manifest database at dbPath in strictly read-only
// mode and builds an immutable, arena-packed *fstree.Dir tree of manifest entry
// names. It never creates or modifies dbPath.
func LoadTree(ctx context.Context, dbPath string, opts ...TreeOption) (*fstree.Dir, error) {
	cfg, err := resolveTreeConfig(opts)
	if err != nil {
		return nil, err
	}

	dbPath = resolveDBPath(dbPath)
	if _, err := os.Stat(dbPath); err != nil {
		return nil, fmt.Errorf("stat manifest db %q: %w", dbPath, err)
	}

	db, err := openReadOnlySQLite(dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	return buildTreeFromSQLDB(ctx, db, dbPath, cfg)
}

// BuildTree queries manifest_entries from the open Store and builds an immutable,
// arena-packed *fstree.Dir tree of matching entry names.
func (s *Store) BuildTree(ctx context.Context, opts ...TreeOption) (*fstree.Dir, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("manifest db store is closed or nil")
	}
	cfg, err := resolveTreeConfig(opts)
	if err != nil {
		return nil, err
	}
	return buildTreeFromSQLDB(ctx, s.db, s.path, cfg)
}

// BuildTreeFromEntries builds an immutable *fstree.Dir tree from an in-memory
// slice of manifest entries, applying any platform or manifest_type filters.
func BuildTreeFromEntries(entries []Entry, opts ...TreeOption) (*fstree.Dir, error) {
	cfg, err := resolveTreeConfig(opts)
	if err != nil {
		return nil, err
	}

	var typeSet map[string]struct{}
	if len(cfg.manifestTypes) > 0 {
		typeSet = make(map[string]struct{}, len(cfg.manifestTypes))
		for _, t := range cfg.manifestTypes {
			typeSet[t] = struct{}{}
		}
	}

	b := fstree.NewBuilder()
	for _, e := range entries {
		if cfg.platform != "" && e.Platform(cfg.platform) == nil {
			continue
		}
		if typeSet != nil {
			if _, ok := typeSet[e.ManifestType]; !ok {
				continue
			}
		}
		if err := b.AddFile(e.Name); err != nil {
			return nil, fmt.Errorf("add manifest entry %q to tree: %w", e.Name, err)
		}
	}
	return b.Build(), nil
}

func buildTreeFromSQLDB(ctx context.Context, db *sql.DB, dbPath string, cfg treeConfig) (*fstree.Dir, error) {
	var (
		clauses []string
		args    []any
	)

	if len(cfg.manifestTypes) > 0 {
		placeholders := make([]string, len(cfg.manifestTypes))
		for i, t := range cfg.manifestTypes {
			placeholders[i] = "?"
			args = append(args, t)
		}
		clauses = append(clauses, "manifest_type IN ("+strings.Join(placeholders, ", ")+")")
	}

	if cfg.platform != "" {
		colSuffix := strings.ToLower(cfg.platform)
		clauses = append(clauses, fmt.Sprintf("(length_%s IS NOT NULL OR bundle_group_%s IS NOT NULL)", colSuffix, colSuffix))
	}

	var query strings.Builder
	query.WriteString("SELECT name FROM manifest_entries")
	if len(clauses) > 0 {
		query.WriteString(" WHERE ")
		query.WriteString(strings.Join(clauses, " AND "))
	} else {
		// Unfiltered query uses idx_manifest_entries_name as a covering index-only
		// scan and streams names in sorted order for Builder's parent-dir hot cache.
		query.WriteString(" ORDER BY name")
	}

	rows, err := db.QueryContext(ctx, query.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("query manifest_entries for tree in %q: %w", dbPath, err)
	}
	defer rows.Close()

	b := fstree.NewBuilder()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan manifest entry name in %q: %w", dbPath, err)
		}
		if err := b.AddFile(name); err != nil {
			return nil, fmt.Errorf("add manifest entry %q to tree: %w", name, err)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate manifest_entries in %q: %w", dbPath, err)
	}

	return b.Build(), nil
}
