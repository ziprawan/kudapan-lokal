package manifestdb

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"kudapan_lokal/internal/masterdb"
)

// DownloadPreset identifies a standard Uma Musume asset download subset.
type DownloadPreset string

const (
	// PresetFirstLogin selects assets required for first-time login:
	// GroupDownloadLogin + master + transitive semicolon-delimited dependencies,
	// excluding DeleteOnLogin and DelayRelease.
	PresetFirstLogin DownloadPreset = "first-login"
	// PresetFull selects all active assets excluding DeleteOnLogin and DelayRelease.
	PresetFull DownloadPreset = "full"
)

// ParseDownloadPreset normalizes a CLI or config preset string into a DownloadPreset.
func ParseDownloadPreset(raw string) (DownloadPreset, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "first-login", "first_time_download", "first-time", "first":
		return PresetFirstLogin, nil
	case "full", "full_download", "all-active":
		return PresetFull, nil
	default:
		return "", fmt.Errorf("unknown download preset %q (want %q or %q)", raw, PresetFirstLogin, PresetFull)
	}
}

// NormalizePlatform canonicalizes a platform string to PlatformWindows,
// PlatformAndroid, or PlatformIOS.
func NormalizePlatform(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "windows":
		return PlatformWindows, nil
	case "android":
		return PlatformAndroid, nil
	case "ios":
		return PlatformIOS, nil
	default:
		return "", fmt.Errorf("unknown platform %q (want Windows, Android, or iOS)", raw)
	}
}

// PlatformAssetEntry describes a single platform-resolved manifest entry ready
// for preset selection and CDN downloading.
type PlatformAssetEntry struct {
	Name          string
	ManifestType  string
	Dependencies  string
	BundleGroup   uint32
	Length        int64
	Checksum      int64
	AssetKind     uint32
	EncryptionKey uint64
	HashName      string
}

// SelectPresetEntries filters platform manifest entries according to preset
// using the exact same rules as download_size_summary, computes HashName when
// missing, and deduplicates entries by HashName.
func SelectPresetEntries(entries []PlatformAssetEntry, preset DownloadPreset) []PlatformAssetEntry {
	if len(entries) == 0 {
		return nil
	}

	byName := make(map[string][]int, len(entries))
	active := make([]bool, len(entries))
	for i, e := range entries {
		byName[e.Name] = append(byName[e.Name], i)
		if (e.BundleGroup & GroupExcludedFromDownload) == 0 {
			active[i] = true
		}
	}

	var selected []bool
	switch preset {
	case PresetFull:
		selected = active
	default:
		// PresetFirstLogin: seed from DownloadLogin + master and expand transitive dependencies.
		selected = make([]bool, len(entries))
		var stack []int
		for i, e := range entries {
			if !active[i] {
				continue
			}
			if (e.BundleGroup&GroupDownloadLogin) != 0 || e.ManifestType == "master" {
				stack = append(stack, i)
			}
		}
		for len(stack) > 0 {
			idx := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if selected[idx] || !active[idx] {
				continue
			}
			selected[idx] = true

			deps := entries[idx].Dependencies
			if deps == "" {
				continue
			}
			for _, dep := range strings.Split(deps, ";") {
				if dep == "" {
					continue
				}
				for _, depIdx := range byName[dep] {
					if !selected[depIdx] && active[depIdx] {
						stack = append(stack, depIdx)
					}
				}
			}
		}
	}

	out := make([]PlatformAssetEntry, 0)
	seenHash := make(map[string]struct{})
	for i, e := range entries {
		if !selected[i] {
			continue
		}
		if strings.TrimSpace(e.HashName) == "" {
			e.HashName = masterdb.CalHName(e.Checksum, e.Length, e.Name)
		}
		if _, dup := seenHash[e.HashName]; dup {
			continue
		}
		seenHash[e.HashName] = struct{}{}
		out = append(out, e)
	}
	return out
}

// LoadPlatformPresetFromDB reads platform manifest entries from a synced v2
// manifest.db in read-only mode and returns the stored resource_version along
// with entries matching preset.
func LoadPlatformPresetFromDB(ctx context.Context, dbPath, platform string, preset DownloadPreset) (string, []PlatformAssetEntry, error) {
	canonPlatform, err := NormalizePlatform(platform)
	if err != nil {
		return "", nil, err
	}
	if _, err := ParseDownloadPreset(string(preset)); err != nil {
		return "", nil, err
	}

	colSuffix := strings.ToLower(canonPlatform)
	dbPath = resolveDBPath(dbPath)
	db, err := openReadOnlySQLite(dbPath)
	if err != nil {
		return "", nil, err
	}
	defer db.Close()

	resVer, err := queryMetaValue(ctx, db, metaKeyResourceVersion)
	if err != nil {
		return "", nil, err
	}

	query := fmt.Sprintf(`
		SELECT
			name, manifest_type, dependencies,
			bundle_group_%s, length_%s, checksum_%s, asset_kind_%s, encryption_key_%s
		FROM manifest_entries
		WHERE length_%s IS NOT NULL OR bundle_group_%s IS NOT NULL`,
		colSuffix, colSuffix, colSuffix, colSuffix, colSuffix, colSuffix, colSuffix,
	)

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return "", nil, fmt.Errorf("query %s manifest_entries in %q: %w", canonPlatform, dbPath, err)
	}
	defer rows.Close()

	var all []PlatformAssetEntry
	for rows.Next() {
		var (
			e                        PlatformAssetEntry
			bg, length, cs, kind, ek sql.NullInt64
		)
		if err := rows.Scan(&e.Name, &e.ManifestType, &e.Dependencies, &bg, &length, &cs, &kind, &ek); err != nil {
			return "", nil, err
		}
		e.BundleGroup = uint32(bg.Int64)
		e.Length = length.Int64
		e.Checksum = cs.Int64
		e.AssetKind = uint32(kind.Int64)
		e.EncryptionKey = uint64(ek.Int64)
		all = append(all, e)
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}

	return resVer, SelectPresetEntries(all, preset), nil
}
