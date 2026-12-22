// Package watcher implements the periodic RES-VER check, baseline master.mdb
// state persistence, diffing, and notification dispatch for EN and JP servers.
package watcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"kudapan_lokal/internal/savedata"
	"kudapan_lokal/internal/server"
)

// DefaultStatePath is the default path for persisting unified state.json.
const DefaultStatePath = "data/state.json"

// AppVersionState tracks the last observed/notified client version for a single platform.
type AppVersionState = savedata.AppVersionState

// State tracks the last resource version whose master.mdb diff was processed
// and notified, plus per-platform app version baselines.
type State struct {
	LastResVer       string                     `json:"last_res_ver"`
	PendingOldResVer string                     `json:"pending_old_res_ver,omitempty"`
	AppVersions      map[string]AppVersionState `json:"app_versions,omitempty"`
}

// LoadState reads State from path, returning an empty State if the file does not exist.
// If path points to a unified multi-server state.json, it reads the EN server's watcher fields.
func LoadState(path string) (State, error) {
	return LoadServerState(path, server.EN)
}

// LoadServerState reads watcher State for srv from path (supporting both legacy flat
// state.json and unified nested state.json).
func LoadServerState(path string, srv server.ID) (State, error) {
	if path == "" {
		path = DefaultStatePath
	}
	if !srv.Valid() {
		srv = server.EN
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return State{}, nil
		}
		return State{}, fmt.Errorf("read watcher state %q: %w", path, err)
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return State{}, fmt.Errorf("parse watcher state %q: %w", path, err)
	}
	_, hasEN := top[string(server.EN)]
	_, hasJP := top[string(server.JP)]
	if hasEN || hasJP {
		entryRaw, ok := top[string(srv)]
		if !ok {
			return State{}, nil
		}
		var st savedata.ServerState
		if err := json.Unmarshal(entryRaw, &st); err != nil {
			return State{}, fmt.Errorf("parse watcher state %q (%s): %w", path, srv, err)
		}
		return State{
			LastResVer:       st.LastResVer,
			PendingOldResVer: st.PendingOldResVer,
			AppVersions:      st.AppVersions,
		}, nil
	}

	if srv != server.EN {
		return State{}, nil
	}
	var s State
	if err := json.Unmarshal(raw, &s); err != nil {
		return State{}, fmt.Errorf("parse watcher state %q: %w", path, err)
	}
	return s, nil
}

// SaveStateAtomic persists s atomically to path. If path already holds a unified
// nested state.json, it preserves client metadata and sibling servers while
// updating the EN watcher fields.
func SaveStateAtomic(path string, s State) error {
	if path == "" {
		path = DefaultStatePath
	}
	if raw, err := os.ReadFile(path); err == nil {
		var top map[string]json.RawMessage
		if json.Unmarshal(raw, &top) == nil {
			_, hasEN := top[string(server.EN)]
			_, hasJP := top[string(server.JP)]
			if hasEN || hasJP {
				sf, err := savedata.LoadOrInitState(path)
				if err != nil {
					return err
				}
				return sf.UpdateServerState(server.EN, func(st *savedata.ServerState) error {
					st.LastResVer = s.LastResVer
					st.PendingOldResVer = s.PendingOldResVer
					if s.AppVersions != nil {
						st.AppVersions = make(map[string]AppVersionState, len(s.AppVersions))
						for k, v := range s.AppVersions {
							st.AppVersions[k] = v
						}
					} else {
						st.AppVersions = nil
					}
					return nil
				})
			}
		}
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create state directory %q: %w", dir, err)
	}
	payload, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal watcher state: %w", err)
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
		return fmt.Errorf("rename state file to %q: %w", path, err)
	}
	cleanup = false
	return nil
}
