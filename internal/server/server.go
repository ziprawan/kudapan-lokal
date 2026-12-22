// Package server defines canonical server identifiers (Global EN and Japan JP)
// and resolves the unified ${DATA_PATH} directory layout shared across storage,
// protocol, watcher, and bot packages.
package server

import (
	"fmt"
	"path/filepath"
	"strings"
)

// ID uniquely identifies a supported game server region.
type ID string

const (
	// EN is the Global (English) server.
	EN ID = "en"
	// JP is the Japan server.
	JP ID = "jp"

	// DefaultDataPath is the default root directory for persistent bot data.
	DefaultDataPath = "data"
)

// Supported lists every supported server ID in canonical display order.
var Supported = []ID{EN, JP}

// Valid reports whether id is a recognized server identifier.
func (id ID) Valid() bool {
	return id == EN || id == JP
}

// String returns the canonical lowercase server identifier.
func (id ID) String() string {
	return string(id)
}

// Label returns a human-readable display label for id.
func (id ID) Label() string {
	switch id {
	case EN:
		return "Global (EN)"
	case JP:
		return "Japan (JP)"
	default:
		if id == "" {
			return "Unknown"
		}
		return strings.ToUpper(string(id))
	}
}

// Tag returns the short bracketed notification prefix for id (e.g. "[EN]").
func (id ID) Tag() string {
	switch id {
	case EN:
		return "[EN]"
	case JP:
		return "[JP]"
	default:
		if id == "" {
			return "[UNKNOWN]"
		}
		return "[" + strings.ToUpper(string(id)) + "]"
	}
}

// Parse normalizes a user-supplied server name into a canonical ID.
// Accepted values (case-insensitive): "en", "global", "jp", "japan".
func Parse(raw string) (ID, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "en", "global":
		return EN, nil
	case "jp", "japan":
		return JP, nil
	default:
		return "", fmt.Errorf("unknown server %q (expected en or jp)", raw)
	}
}

// ParseFollowTargets parses a subscription target argument into one or more
// canonical server IDs. Accepted values: "en", "global", "jp", "japan", "all", "both".
func ParseFollowTargets(raw string) ([]ID, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "en", "global":
		return []ID{EN}, nil
	case "jp", "japan":
		return []ID{JP}, nil
	case "all", "both":
		return []ID{EN, JP}, nil
	default:
		return nil, fmt.Errorf("unknown target %q (expected en, jp, or all)", raw)
	}
}

// Paths resolves the unified ${DATA_PATH} directory layout.
type Paths struct {
	Root    string // ${DATA_PATH}
	State   string // ${DATA_PATH}/state.json (merged savedata + watcher state)
	AppDB   string // ${DATA_PATH}/app.db
	LogFile string // ${DATA_PATH}/bot.log
}

// NewPaths builds a Paths rooted at dataPath (defaulting to DefaultDataPath when blank).
func NewPaths(dataPath string) Paths {
	root := strings.TrimSpace(dataPath)
	if root == "" {
		root = DefaultDataPath
	}
	root = filepath.Clean(root)
	return Paths{
		Root:    root,
		State:   filepath.Join(root, "state.json"),
		AppDB:   filepath.Join(root, "app.db"),
		LogFile: filepath.Join(root, "bot.log"),
	}
}

// ServerDir returns ${DATA_PATH}/<id> (defaulting to EN if id is invalid).
func (p Paths) ServerDir(id ID) string {
	if !id.Valid() {
		id = EN
	}
	return filepath.Join(p.Root, string(id))
}

// ManifestDB returns ${DATA_PATH}/<id>/manifest.db.
func (p Paths) ManifestDB(id ID) string {
	return filepath.Join(p.ServerDir(id), "manifest.db")
}

// MasterDB returns ${DATA_PATH}/<id>/master.mdb.
func (p Paths) MasterDB(id ID) string {
	return filepath.Join(p.ServerDir(id), "master.mdb")
}

// BundleDir returns ${DATA_PATH}/<id>/dat.
func (p Paths) BundleDir(id ID) string {
	return filepath.Join(p.ServerDir(id), "dat")
}
