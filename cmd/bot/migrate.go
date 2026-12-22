package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"

	"kudapan_lokal/internal/savedata"
	"kudapan_lokal/internal/server"
)

// migrateLegacyData performs non-destructive, idempotent startup migration from
// the legacy flat data layout into the multi-server ${DATA_PATH} layout:
//   - ${DATA_PATH}/manifest.db (WAL-checkpointed) -> ${DATA_PATH}/en/manifest.db
//   - ${DATA_PATH}/discord.db  (WAL-checkpointed) -> ${DATA_PATH}/app.db
//   - ${DATA_PATH}/master.mdb                     -> ${DATA_PATH}/en/master.mdb
//   - ./savedata.json + legacy flat state.json    -> merged nested ${DATA_PATH}/state.json
//     (removing ./savedata.json only after the merged state.json write succeeds)
func migrateLegacyData(paths server.Paths, legacySavedataPath string, logger *log.Logger) error {
	if logger == nil {
		logger = log.Default()
	}

	// 1. SQLite WAL-safe migrations.
	legacyManifest := filepath.Join(paths.Root, "manifest.db")
	if err := migrateSQLiteFile(legacyManifest, paths.ManifestDB(server.EN), logger); err != nil {
		return fmt.Errorf("migrate legacy manifest.db: %w", err)
	}

	legacyDiscord := filepath.Join(paths.Root, "discord.db")
	if err := migrateSQLiteFile(legacyDiscord, paths.AppDB, logger); err != nil {
		return fmt.Errorf("migrate legacy discord.db: %w", err)
	}

	// 2. Plain SQLite / binary baseline move (master.mdb is read-only / non-WAL).
	legacyMaster := filepath.Join(paths.Root, "master.mdb")
	if err := migrateRegularFile(legacyMaster, paths.MasterDB(server.EN), logger); err != nil {
		return fmt.Errorf("migrate legacy master.mdb: %w", err)
	}

	// 3. Merge legacy ./savedata.json + flat state.json into unified nested state.json.
	if err := migrateLegacySavedataIntoState(paths.State, legacySavedataPath, logger); err != nil {
		return fmt.Errorf("migrate legacy savedata.json into state.json: %w", err)
	}

	return nil
}

func migrateSQLiteFile(src, dst string, logger *log.Logger) error {
	if pathsEqual(src, dst) {
		return nil
	}
	if !pathExists(src) {
		return nil
	}
	if pathExists(dst) {
		return nil
	}

	if err := checkpointSQLiteWAL(src); err != nil {
		return fmt.Errorf("checkpoint WAL for %q: %w", src, err)
	}
	if err := moveFile(src, dst); err != nil {
		return fmt.Errorf("move %q -> %q: %w", src, dst, err)
	}
	// Clean up checkpointed WAL sidecar files after the main DB file is moved.
	for _, suffix := range []string{"-wal", "-shm"} {
		sidecar := src + suffix
		if pathExists(sidecar) {
			_ = os.Remove(sidecar)
		}
	}
	logger.Printf("[migrate] moved SQLite DB %q -> %q", src, dst)
	return nil
}

func checkpointSQLiteWAL(dbPath string) error {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000`); err != nil {
		_ = db.Close()
		return err
	}
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		_ = db.Close()
		return err
	}
	return db.Close()
}

func migrateRegularFile(src, dst string, logger *log.Logger) error {
	if pathsEqual(src, dst) || !pathExists(src) || pathExists(dst) {
		return nil
	}
	if err := moveFile(src, dst); err != nil {
		return fmt.Errorf("move %q -> %q: %w", src, dst, err)
	}
	logger.Printf("[migrate] moved %q -> %q", src, dst)
	return nil
}

func migrateLegacySavedataIntoState(statePath, legacySavedataPath string, logger *log.Logger) error {
	legacySavedataPath = strings.TrimSpace(legacySavedataPath)
	if legacySavedataPath == "" || pathsEqual(legacySavedataPath, statePath) {
		return nil
	}
	if !pathExists(legacySavedataPath) {
		return nil
	}

	// If statePath already contains a nested "en" entry with a populated client block,
	// do not overwrite it (strictly non-destructive and idempotent).
	var existingWatcher struct {
		LastResVer       string                              `json:"last_res_ver"`
		PendingOldResVer string                              `json:"pending_old_res_ver"`
		AppVersions      map[string]savedata.AppVersionState `json:"app_versions"`
	}
	if pathExists(statePath) {
		rawState, err := os.ReadFile(statePath)
		if err != nil {
			return fmt.Errorf("read existing state %q: %w", statePath, err)
		}
		var top map[string]json.RawMessage
		if err := json.Unmarshal(rawState, &top); err != nil {
			return fmt.Errorf("parse existing state %q: %w", statePath, err)
		}
		if enRaw, ok := top[string(server.EN)]; ok {
			var enState savedata.ServerState
			if err := json.Unmarshal(enRaw, &enState); err == nil && strings.TrimSpace(enState.Client.UDID) != "" {
				return nil
			}
		}
		// Legacy flat watcher state.json: preserve its fields while merging savedata.json.
		if err := json.Unmarshal(rawState, &existingWatcher); err != nil {
			return fmt.Errorf("parse legacy flat state %q: %w", statePath, err)
		}
	}

	rawSave, err := os.ReadFile(legacySavedataPath)
	if err != nil {
		return fmt.Errorf("read legacy savedata %q: %w", legacySavedataPath, err)
	}
	var legacyClient savedata.Data
	if err := json.Unmarshal(rawSave, &legacyClient); err != nil {
		return fmt.Errorf("parse legacy savedata %q: %w", legacySavedataPath, err)
	}

	merged := map[string]savedata.ServerState{
		string(server.EN): {
			Client:           legacyClient,
			LastResVer:       existingWatcher.LastResVer,
			PendingOldResVer: existingWatcher.PendingOldResVer,
			AppVersions:      existingWatcher.AppVersions,
		},
	}

	if err := writeMergedStateAtomic(statePath, merged); err != nil {
		return err
	}
	// Validate the newly written merged state.json loads cleanly before deleting legacy savedata.json.
	if _, err := savedata.LoadOrInitState(statePath); err != nil {
		return fmt.Errorf("verify merged state %q: %w", statePath, err)
	}
	if err := os.Remove(legacySavedataPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove legacy savedata %q after merge: %w", legacySavedataPath, err)
	}

	logger.Printf("[migrate] merged %q into unified %q and removed legacy file", legacySavedataPath, statePath)
	return nil
}

func writeMergedStateAtomic(path string, v any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create state dir %q: %w", dir, err)
	}
	payload, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal merged state: %w", err)
	}
	payload = append(payload, '\n')

	tmp, err := os.CreateTemp(dir, ".migrate-state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp merged state: %w", err)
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
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func moveFile(src, dst string) error {
	dir := filepath.Dir(dst)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Fallback for cross-device moves: copy to temp file in destination dir, rename, then remove src.
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp, err := os.CreateTemp(dir, ".migrate-move-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := in.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	cleanup = false
	return os.Remove(src)
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func pathsEqual(a, b string) bool {
	ca, errA := filepath.Abs(a)
	cb, errB := filepath.Abs(b)
	if errA == nil && errB == nil {
		return strings.EqualFold(filepath.Clean(ca), filepath.Clean(cb))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}
