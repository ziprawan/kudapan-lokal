package savedata

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/google/uuid"

	"kudapan_lokal/internal/server"
)

func TestLoadOrInitCreatesDefaultsAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "savedata.json")

	store, err := LoadOrInit(path)
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}

	d := store.Data()
	if d.AppVer != DefaultAppVer {
		t.Errorf("AppVer = %q, want %q", d.AppVer, DefaultAppVer)
	}
	if d.ResVer != DefaultResVer {
		t.Errorf("ResVer = %q, want %q", d.ResVer, DefaultResVer)
	}
	if d.ViewerID != DefaultViewerID {
		t.Errorf("ViewerID = %q, want %q", d.ViewerID, DefaultViewerID)
	}

	parsed, err := uuid.Parse(d.UDID)
	if err != nil {
		t.Fatalf("uuid.Parse(%q) error = %v", d.UDID, err)
	}
	if parsed.Version() != 4 {
		t.Errorf("UDID version = %d, want 4", parsed.Version())
	}

	reloaded, err := LoadOrInit(path)
	if err != nil {
		t.Fatalf("reload LoadOrInit() error = %v", err)
	}
	if reloaded.Data() != d {
		t.Errorf("reloaded data = %+v, want %+v", reloaded.Data(), d)
	}
}

func TestLoadOrInitBackfillsMissingFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "savedata.json")
	if err := os.WriteFile(path, []byte(`{"app_ver":"1.37.0","viewer_id":"123456"}`), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	store, err := LoadOrInit(path)
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}

	d := store.Data()
	if d.AppVer != "1.37.0" {
		t.Errorf("AppVer = %q, want 1.37.0", d.AppVer)
	}
	if d.ViewerID != "123456" {
		t.Errorf("ViewerID = %q, want 123456", d.ViewerID)
	}
	if d.ResVer != DefaultResVer {
		t.Errorf("ResVer = %q, want %q", d.ResVer, DefaultResVer)
	}
	if _, err := uuid.Parse(d.UDID); err != nil {
		t.Errorf("UDID = %q is not a valid UUID: %v", d.UDID, err)
	}
}

func TestLoadOrInitErrorsOnCorruptOrInvalidUDID(t *testing.T) {
	corruptPath := filepath.Join(t.TempDir(), "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte(`{not json`), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := LoadOrInit(corruptPath); err == nil {
		t.Error("expected error for corrupt JSON, got nil")
	}

	badUDIDPath := filepath.Join(t.TempDir(), "bad_udid.json")
	if err := os.WriteFile(badUDIDPath, []byte(`{"udid":"not-a-uuid"}`), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := LoadOrInit(badUDIDPath); err == nil {
		t.Error("expected error for invalid UDID, got nil")
	}
}

func TestStoreUpdateAtomic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "savedata.json")
	store, err := LoadOrInit(path)
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}
	orig := store.Data()

	if err := store.Update(func(d *Data) error {
		d.ResVer = "10009999"
		d.ViewerID = "987654321"
		return nil
	}); err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	reloaded, err := LoadOrInit(path)
	if err != nil {
		t.Fatalf("LoadOrInit() after update error = %v", err)
	}
	if got := reloaded.Data(); got.ResVer != "10009999" || got.ViewerID != "987654321" || got.UDID != orig.UDID {
		t.Errorf("updated data = %+v, want ResVer=10009999 ViewerID=987654321 UDID=%s", got, orig.UDID)
	}

	if err := store.Update(func(d *Data) error {
		d.UDID = "invalid-uuid"
		return nil
	}); err == nil {
		t.Fatal("expected Update() to fail on invalid UDID")
	}
	if got := store.Data().UDID; got != orig.UDID {
		t.Errorf("UDID mutated on failed Update(): got %q, want %q", got, orig.UDID)
	}
}

func TestNewMemoryNoDiskWrite(t *testing.T) {
	dir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd() error = %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Chdir(%q) error = %v", dir, err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	store, err := NewMemory(Data{})
	if err != nil {
		t.Fatalf("NewMemory() error = %v", err)
	}
	if store.Path() != "" {
		t.Errorf("Path() = %q, want empty", store.Path())
	}
	d := store.Data()
	if d.AppVer != DefaultAppVer || d.ResVer != DefaultResVer || d.ViewerID != DefaultViewerID {
		t.Errorf("unexpected default data: %+v", d)
	}
	parsed, err := uuid.Parse(d.UDID)
	if err != nil || parsed.Version() != 4 {
		t.Errorf("UDID = %q, want valid UUIDv4 (err=%v)", d.UDID, err)
	}

	if err := store.Update(func(d *Data) error {
		d.ResVer = "10009999"
		return nil
	}); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	if err := store.Save(); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	if got := store.Data().ResVer; got != "10009999" {
		t.Errorf("ResVer = %q, want 10009999", got)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("expected zero files written to disk, found %d", len(entries))
	}
}

func TestStateFileLegacyFlatShapesAndJPDefaults(t *testing.T) {
	// 1. Legacy flat watcher state.json
	flatWatcherPath := filepath.Join(t.TempDir(), "state.json")
	flatWatcherJSON := `{
  "last_res_ver": "10008810",
  "app_versions": {
    "Android": {"version": "1.36.0", "updated_at": 1700000000}
  }
}`
	if err := os.WriteFile(flatWatcherPath, []byte(flatWatcherJSON), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	sf, err := LoadOrInitState(flatWatcherPath)
	if err != nil {
		t.Fatalf("LoadOrInitState(flat watcher) error = %v", err)
	}
	en := sf.ServerState(server.EN)
	if en.LastResVer != "10008810" || en.AppVersions["Android"].Version != "1.36.0" {
		t.Fatalf("unexpected EN state from legacy flat watcher: %+v", en)
	}
	if en.Client.AppVer != DefaultAppVer || en.Client.UDID == "" {
		t.Fatalf("expected EN client defaults to be populated: %+v", en.Client)
	}
	if sf.HasServer(server.JP) {
		t.Fatalf("JP should not be auto-populated until accessed")
	}

	// 2. Legacy flat savedata.json
	flatSavePath := filepath.Join(t.TempDir(), "savedata.json")
	flatSaveJSON := `{"app_ver":"1.39.0","res_ver":"10009999","viewer_id":"0","udid":"01234567-89ab-4cde-8f01-23456789abcd"}`
	if err := os.WriteFile(flatSavePath, []byte(flatSaveJSON), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	sf2, err := LoadOrInitState(flatSavePath)
	if err != nil {
		t.Fatalf("LoadOrInitState(flat savedata) error = %v", err)
	}
	en2 := sf2.ServerState(server.EN)
	if en2.Client.AppVer != "1.39.0" || en2.Client.ResVer != "10009999" || en2.Client.UDID != "01234567-89ab-4cde-8f01-23456789abcd" {
		t.Fatalf("unexpected EN client from legacy flat savedata: %+v", en2.Client)
	}

	// 3. JP client store must NOT inherit EN's DefaultAppVer.
	jpStore := sf.ClientStore(server.JP)
	jpClient := jpStore.Data()
	if jpClient.AppVer != "" {
		t.Fatalf("JP Client.AppVer = %q, want empty (driven strictly by JP_APP_VER env)", jpClient.AppVer)
	}
	if jpClient.ResVer != DefaultJPResVer || jpClient.ViewerID != DefaultViewerID {
		t.Fatalf("unexpected JP client defaults: %+v", jpClient)
	}
	if _, err := uuid.Parse(jpClient.UDID); err != nil {
		t.Fatalf("invalid JP UDID %q: %v", jpClient.UDID, err)
	}

	// 4. Legacy LoadOrInit on a merged state.json preserves the nested layout.
	legacyView, err := LoadOrInit(flatWatcherPath)
	if err != nil {
		t.Fatalf("LoadOrInit(merged state.json) error = %v", err)
	}
	if err := legacyView.Update(func(d *Data) error {
		d.ResVer = "10009901"
		return nil
	}); err != nil {
		t.Fatalf("legacyView.Update() error = %v", err)
	}
	rawAfter, err := os.ReadFile(flatWatcherPath)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(rawAfter, &top); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if _, ok := top["en"]; !ok {
		t.Fatalf("merged state.json lost 'en' key: %s", string(rawAfter))
	}
	if _, ok := top["jp"]; !ok {
		t.Fatalf("merged state.json lost 'jp' key: %s", string(rawAfter))
	}
}

func TestStateFileConcurrentENAndJPUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	sf, err := LoadOrInitState(path)
	if err != nil {
		t.Fatalf("LoadOrInitState() error = %v", err)
	}
	enClient := sf.ClientStore(server.EN)
	jpClient := sf.ClientStore(server.JP)

	const iters = 20
	var wg sync.WaitGroup
	errCh := make(chan error, 4*iters)

	wg.Add(4)
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			v := fmt.Sprintf("1000%04d", i)
			if err := enClient.Update(func(d *Data) error {
				d.ResVer = v
				return nil
			}); err != nil {
				errCh <- err
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			v := fmt.Sprintf("1002%04d:TXjBqNhXf4Q6", i)
			if err := jpClient.Update(func(d *Data) error {
				d.ResVer = v
				return nil
			}); err != nil {
				errCh <- err
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			v := fmt.Sprintf("1000%04d", i)
			if err := sf.UpdateServerState(server.EN, func(st *ServerState) error {
				st.LastResVer = v
				return nil
			}); err != nil {
				errCh <- err
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			v := fmt.Sprintf("2.33.%d", i)
			if err := sf.UpdateServerState(server.JP, func(st *ServerState) error {
				if st.AppVersions == nil {
					st.AppVersions = make(map[string]AppVersionState)
				}
				st.AppVersions["Android"] = AppVersionState{Version: v, UpdatedAt: int64(i)}
				return nil
			}); err != nil {
				errCh <- err
			}
		}
	}()

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent update error: %v", err)
	}

	reloaded, err := LoadOrInitState(path)
	if err != nil {
		t.Fatalf("reload LoadOrInitState() error = %v", err)
	}
	enFinal := reloaded.ServerState(server.EN)
	jpFinal := reloaded.ServerState(server.JP)
	if enFinal.Client.ResVer != "10000019" || enFinal.LastResVer != "10000019" {
		t.Fatalf("unexpected EN final state: %+v", enFinal)
	}
	if jpFinal.Client.ResVer != "10020019:TXjBqNhXf4Q6" || jpFinal.Client.AppVer != "" {
		t.Fatalf("unexpected JP final client state: %+v", jpFinal.Client)
	}
	if jpFinal.AppVersions["Android"].Version != "2.33.19" {
		t.Fatalf("unexpected JP final app versions: %+v", jpFinal.AppVersions)
	}
}
