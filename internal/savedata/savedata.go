// Package savedata manages persistent Uma Musume client session identity
// (APP-VER, RES-VER, ViewerID, and UDID) and unified multi-server watcher state
// in ${DATA_PATH}/state.json.
package savedata

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/google/uuid"

	"kudapan_lokal/internal/server"
)

const (
	// DefaultFilePath is the legacy location for standalone EN client metadata.
	DefaultFilePath = "savedata.json"
	// DefaultStateFilePath is the unified multi-server state.json path.
	DefaultStateFilePath = "data/state.json"
	// DefaultAppVer is the default EN APP-VER HTTP header value.
	DefaultAppVer = "1.36.0"
	// DefaultResVer is the default EN RES-VER HTTP header value.
	DefaultResVer = "10008810"
	// DefaultJPResVer is the initial JP RES-VER header hint for pre-download calls.
	DefaultJPResVer = "10021510:TXjBqNhXf4Q6"
	// DefaultViewerID is the default unauthenticated ViewerID value.
	DefaultViewerID = "0"
)

// Data holds the persisted client metadata fields for a single server.
type Data struct {
	AppVer   string `json:"app_ver,omitempty"`
	ResVer   string `json:"res_ver"`
	ViewerID string `json:"viewer_id"`
	UDID     string `json:"udid"`
}

// AppVersionState stores the latest known app version or build identifiers for one store platform.
type AppVersionState struct {
	Version     string `json:"version,omitempty"`
	BuildID     string `json:"build_id,omitempty"`
	ManifestGID string `json:"manifest_gid,omitempty"`
	UpdatedAt   int64  `json:"updated_at,omitempty"`
}

// ServerState holds both the API client identity and watcher baseline state for one game server.
type ServerState struct {
	Client           Data                       `json:"client"`
	LastResVer       string                     `json:"last_res_ver,omitempty"`
	PendingOldResVer string                     `json:"pending_old_res_ver,omitempty"`
	AppVersions      map[string]AppVersionState `json:"app_versions,omitempty"`
}

// Clone returns a deep copy of ServerState.
func (st ServerState) Clone() ServerState {
	out := st
	if st.AppVersions != nil {
		out.AppVersions = make(map[string]AppVersionState, len(st.AppVersions))
		for k, v := range st.AppVersions {
			out.AppVersions[k] = v
		}
	}
	return out
}

// StateFile provides a single mutex-guarded, atomically persisted store for
// multi-server state.json files containing both client identity and watcher state.
type StateFile struct {
	mu      sync.RWMutex
	path    string
	servers map[server.ID]*ServerState
}

// NewMemoryState constructs an in-memory StateFile initialized with default EN state.
func NewMemoryState() (*StateFile, error) {
	en := &ServerState{}
	if _, err := normalizeAndValidateForServer(server.EN, &en.Client); err != nil {
		return nil, err
	}
	return &StateFile{
		servers: map[server.ID]*ServerState{
			server.EN: en,
		},
	}, nil
}

// LoadOrInitState loads a unified multi-server state.json from path (or
// DefaultStateFilePath when empty). It transparently handles missing files,
// nested multi-server state.json, legacy flat watcher state.json, and legacy
// flat savedata.json.
func LoadOrInitState(path string) (*StateFile, error) {
	if path == "" {
		path = DefaultStateFilePath
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read state file %q: %w", path, err)
		}
		sf, err := NewMemoryState()
		if err != nil {
			return nil, err
		}
		sf.path = path
		if err := writeStateAtomic(path, sf.marshalMapLocked()); err != nil {
			return nil, err
		}
		return sf, nil
	}

	servers, changed, err := parseStateFileJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("parse state file %q: %w", path, err)
	}

	sf := &StateFile{
		path:    path,
		servers: servers,
	}
	if changed {
		if err := writeStateAtomic(path, sf.marshalMapLocked()); err != nil {
			return nil, err
		}
	}
	return sf, nil
}

func parseStateFileJSON(raw []byte) (map[server.ID]*ServerState, bool, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, false, err
	}

	servers := make(map[server.ID]*ServerState)
	changed := false

	// Case 1: Nested multi-server shape (contains "en" and/or "jp" object keys).
	_, hasEN := top[string(server.EN)]
	_, hasJP := top[string(server.JP)]
	if hasEN || hasJP {
		for _, srv := range server.Supported {
			entryRaw, ok := top[string(srv)]
			if !ok {
				continue
			}
			var st ServerState
			if err := json.Unmarshal(entryRaw, &st); err != nil {
				return nil, false, fmt.Errorf("unmarshal server %q: %w", srv, err)
			}
			c, err := normalizeAndValidateForServer(srv, &st.Client)
			if err != nil {
				return nil, false, fmt.Errorf("validate server %q client: %w", srv, err)
			}
			if c {
				changed = true
			}
			servers[srv] = &st
		}
		if _, ok := servers[server.EN]; !ok {
			en := &ServerState{}
			if _, err := normalizeAndValidateForServer(server.EN, &en.Client); err != nil {
				return nil, false, err
			}
			servers[server.EN] = en
			changed = true
		}
		return servers, changed, nil
	}

	// Case 2: Legacy flat watcher state.json or legacy flat savedata.json (or empty "{}").
	en := &ServerState{}
	_, hasFlatWatcher := top["last_res_ver"]
	_, hasFlatPending := top["pending_old_res_ver"]
	_, hasFlatAppVers := top["app_versions"]
	_, hasFlatAppVer := top["app_ver"]
	_, hasFlatResVer := top["res_ver"]
	_, hasFlatViewer := top["viewer_id"]
	_, hasFlatUDID := top["udid"]

	if hasFlatWatcher || hasFlatPending || hasFlatAppVers {
		var flat struct {
			LastResVer       string                     `json:"last_res_ver"`
			PendingOldResVer string                     `json:"pending_old_res_ver"`
			AppVersions      map[string]AppVersionState `json:"app_versions"`
		}
		if err := json.Unmarshal(raw, &flat); err != nil {
			return nil, false, err
		}
		en.LastResVer = flat.LastResVer
		en.PendingOldResVer = flat.PendingOldResVer
		en.AppVersions = flat.AppVersions
		changed = true
	}
	if hasFlatAppVer || hasFlatResVer || hasFlatViewer || hasFlatUDID {
		var d Data
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, false, err
		}
		en.Client = d
		changed = true
	}

	c, err := normalizeAndValidateForServer(server.EN, &en.Client)
	if err != nil {
		return nil, false, err
	}
	if c || len(top) == 0 {
		changed = true
	}
	servers[server.EN] = en
	return servers, changed, nil
}

// Path returns the backing file path of the StateFile (empty for in-memory instances).
func (sf *StateFile) Path() string {
	return sf.path
}

// HasServer reports whether srv currently has an entry in the StateFile.
func (sf *StateFile) HasServer(srv server.ID) bool {
	if !srv.Valid() {
		return false
	}
	sf.mu.RLock()
	defer sf.mu.RUnlock()
	_, ok := sf.servers[srv]
	return ok
}

// ServerState returns a deep-copied snapshot of srv's state (zero value if not initialized).
func (sf *StateFile) ServerState(srv server.ID) ServerState {
	if !srv.Valid() {
		srv = server.EN
	}
	sf.mu.RLock()
	defer sf.mu.RUnlock()
	st, ok := sf.servers[srv]
	if !ok || st == nil {
		return ServerState{}
	}
	return st.Clone()
}

// Snapshot returns deep copies of all initialized server states.
func (sf *StateFile) Snapshot() map[server.ID]ServerState {
	sf.mu.RLock()
	defer sf.mu.RUnlock()
	out := make(map[server.ID]ServerState, len(sf.servers))
	for k, v := range sf.servers {
		if v != nil {
			out[k] = v.Clone()
		}
	}
	return out
}

// ClientStore returns a *Store view scoped to srv's client block, sharing sf's
// mutex and backing state.json file so concurrent client & watcher updates never race.
func (sf *StateFile) ClientStore(srv server.ID) *Store {
	if !srv.Valid() {
		srv = server.EN
	}
	sf.mu.Lock()
	defer sf.mu.Unlock()

	if _, ok := sf.servers[srv]; !ok {
		st := &ServerState{}
		_, _ = normalizeAndValidateForServer(srv, &st.Client)
		sf.servers[srv] = st
		if sf.path != "" {
			_ = writeStateAtomic(sf.path, sf.marshalMapLocked())
		}
	}
	return &Store{
		parent: sf,
		srv:    srv,
	}
}

// UpdateServerState atomically mutates srv's ServerState under sf's lock, validates
// client fields, persists state.json atomically when backed by a file, and commits
// the change in memory only on success.
func (sf *StateFile) UpdateServerState(srv server.ID, fn func(*ServerState) error) error {
	if !srv.Valid() {
		return fmt.Errorf("unsupported server %q", srv)
	}
	sf.mu.Lock()
	defer sf.mu.Unlock()

	var current ServerState
	if existing, ok := sf.servers[srv]; ok && existing != nil {
		current = existing.Clone()
	} else {
		if _, err := normalizeAndValidateForServer(srv, &current.Client); err != nil {
			return err
		}
	}

	next := current.Clone()
	if err := fn(&next); err != nil {
		return err
	}
	if _, err := normalizeAndValidateForServer(srv, &next.Client); err != nil {
		return fmt.Errorf("validate updated state (%s): %w", srv, err)
	}

	prev, hadPrev := sf.servers[srv]
	sf.servers[srv] = &next
	if sf.path != "" {
		if err := writeStateAtomic(sf.path, sf.marshalMapLocked()); err != nil {
			if hadPrev {
				sf.servers[srv] = prev
			} else {
				delete(sf.servers, srv)
			}
			return err
		}
	}
	return nil
}

func (sf *StateFile) marshalMapLocked() map[string]ServerState {
	out := make(map[string]ServerState, len(sf.servers))
	for _, srv := range server.Supported {
		if st, ok := sf.servers[srv]; ok && st != nil {
			out[string(srv)] = st.Clone()
		}
	}
	return out
}

// Store provides thread-safe access and atomic persistence for Data.
// When created via StateFile.ClientStore(srv), all reads/writes delegate to the
// parent StateFile under its shared mutex and unified state.json file.
type Store struct {
	mu     sync.RWMutex
	path   string
	data   Data
	parent *StateFile
	srv    server.ID
}

// NewMemory constructs an in-memory Store backed by no file on disk.
// Missing fields are initialized with defaults and a new UUIDv4 UDID.
func NewMemory(d Data) (*Store, error) {
	if _, err := normalizeAndValidate(&d); err != nil {
		return nil, err
	}
	return &Store{data: d, srv: server.EN}, nil
}

// LoadOrInit loads savedata from path (or DefaultFilePath when path is empty).
// If path points to a merged nested state.json, it transparently returns a Store
// backed by that StateFile scoped to EN so legacy callers preserve the nested layout.
// Missing files or missing fields are initialized with defaults and a new UUIDv4
// UDID, then written atomically to disk.
func LoadOrInit(path string) (*Store, error) {
	if path == "" {
		path = DefaultFilePath
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read savedata %q: %w", path, err)
		}

		var d Data
		if _, err := normalizeAndValidate(&d); err != nil {
			return nil, err
		}
		if err := writeJSONAtomic(path, d); err != nil {
			return nil, err
		}
		return &Store{path: path, data: d, srv: server.EN}, nil
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("parse savedata %q: %w", path, err)
	}
	if _, hasEN := top[string(server.EN)]; hasEN {
		sf, err := LoadOrInitState(path)
		if err != nil {
			return nil, err
		}
		return sf.ClientStore(server.EN), nil
	}

	var d Data
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("parse savedata %q: %w", path, err)
	}

	changed, err := normalizeAndValidate(&d)
	if err != nil {
		return nil, fmt.Errorf("validate savedata %q: %w", path, err)
	}
	if changed {
		if err := writeJSONAtomic(path, d); err != nil {
			return nil, err
		}
	}

	return &Store{path: path, data: d, srv: server.EN}, nil
}

// Path returns the backing file path of the store.
func (s *Store) Path() string {
	if s.parent != nil {
		return s.parent.Path()
	}
	return s.path
}

// Data returns a snapshot of the stored metadata.
func (s *Store) Data() Data {
	if s.parent != nil {
		return s.parent.ServerState(s.srv).Client
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data
}

// Save writes the current store state atomically to disk.
// For in-memory stores created with NewMemory, Save validates the data without writing to disk.
func (s *Store) Save() error {
	if s.parent != nil {
		return s.parent.UpdateServerState(s.srv, func(*ServerState) error { return nil })
	}

	s.mu.RLock()
	d := s.data
	s.mu.RUnlock()

	if _, err := normalizeAndValidate(&d); err != nil {
		return fmt.Errorf("validate savedata: %w", err)
	}
	if s.path == "" {
		return nil
	}
	return writeJSONAtomic(s.path, d)
}

// Update mutates a copy of the stored data, validates it, persists it
// atomically to disk (when backed by a file), and commits the update in memory only on success.
func (s *Store) Update(fn func(*Data) error) error {
	if s.parent != nil {
		return s.parent.UpdateServerState(s.srv, func(st *ServerState) error {
			return fn(&st.Client)
		})
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	next := s.data
	if err := fn(&next); err != nil {
		return err
	}
	if _, err := normalizeAndValidate(&next); err != nil {
		return fmt.Errorf("validate updated savedata: %w", err)
	}
	if s.path != "" {
		if err := writeJSONAtomic(s.path, next); err != nil {
			return err
		}
	}
	s.data = next
	return nil
}

func normalizeAndValidate(d *Data) (bool, error) {
	return normalizeAndValidateForServer(server.EN, d)
}

func normalizeAndValidateForServer(srv server.ID, d *Data) (bool, error) {
	changed := false
	if srv == server.JP {
		// JP APP-VER is strictly driven by JP_APP_VER in .env; never backfill EN's DefaultAppVer.
		if d.ResVer == "" {
			d.ResVer = DefaultJPResVer
			changed = true
		}
	} else {
		if d.AppVer == "" {
			d.AppVer = DefaultAppVer
			changed = true
		}
		if d.ResVer == "" {
			d.ResVer = DefaultResVer
			changed = true
		}
	}
	if d.ViewerID == "" {
		d.ViewerID = DefaultViewerID
		changed = true
	}
	if d.UDID == "" {
		u, err := uuid.NewRandom()
		if err != nil {
			return false, fmt.Errorf("generate uuidv4 udid: %w", err)
		}
		d.UDID = u.String()
		changed = true
		return changed, nil
	}

	parsed, err := uuid.Parse(d.UDID)
	if err != nil {
		return false, fmt.Errorf("invalid udid %q: %w", d.UDID, err)
	}
	canonical := parsed.String()
	if canonical != d.UDID {
		d.UDID = canonical
		changed = true
	}
	return changed, nil
}

func writeJSONAtomic(path string, v any) error {
	return writeStateAtomic(path, v)
}

func writeStateAtomic(path string, v any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create state directory %q: %w", dir, err)
	}

	payload, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal state: %w", err)
	}
	payload = append(payload, '\n')

	tmp, err := os.CreateTemp(dir, ".state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp state file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp state file: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp state file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename state file: %w", err)
	}
	cleanup = false
	return nil
}
