package umaclient

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func createTestManifestDB(t *testing.T, rows []struct {
	name         string
	manifestType string
	lengthWin    sql.NullInt64
	checksumWin  sql.NullInt64
	encKeyWin    sql.NullInt64
}) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "manifest.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open test manifest db: %v", err)
	}
	defer db.Close()

	_, err = db.Exec(`
		CREATE TABLE manifest_entries (
			name TEXT NOT NULL,
			manifest_type TEXT NOT NULL,
			dependencies TEXT NOT NULL DEFAULT '',
			bundle_group_windows INTEGER,
			length_windows INTEGER,
			checksum_windows INTEGER,
			asset_kind_windows INTEGER,
			encryption_key_windows INTEGER,
			PRIMARY KEY (manifest_type, name)
		);
		CREATE INDEX idx_manifest_entries_name ON manifest_entries (name);
	`)
	if err != nil {
		t.Fatalf("create manifest_entries: %v", err)
	}

	for _, r := range rows {
		_, err = db.Exec(`
			INSERT INTO manifest_entries (name, manifest_type, length_windows, checksum_windows, encryption_key_windows)
			VALUES (?, ?, ?, ?, ?)`,
			r.name, r.manifestType, r.lengthWin, r.checksumWin, r.encKeyWin)
		if err != nil {
			t.Fatalf("insert test row %q: %v", r.name, err)
		}
	}
	return dbPath
}

func TestCalHNameAndEndpoints(t *testing.T) {
	// Verify CalHName deterministic uppercase Base32(SHA-1) output (32 chars, no padding).
	h := CalHName(-7190844285056306615, 15986, "sourceresources/story/still/02/0001/020001011_00/effect/still_mat_020001011_00_paper_c_add")
	if len(h) != 32 || strings.Contains(h, "=") {
		t.Fatalf("unexpected hashname %q (len=%d)", h, len(h))
	}
	if h != CalHNameBytes(-7190844285056306615, 15986, []byte("sourceresources/story/still/02/0001/020001011_00/effect/still_mat_020001011_00_paper_c_add")) {
		t.Fatalf("CalHName and CalHNameBytes diverged")
	}

	// Verify all 41 documented manifest types exist and map to expected endpoints.
	if len(defaultAssetEndpoints) != 41 {
		t.Fatalf("expected 41 default asset endpoints, got %d", len(defaultAssetEndpoints))
	}
	expected := map[string]string{
		"_3d_cutt":    "/Windows/assetbundles",
		"story":       "/Windows/assetbundles",
		"font":        "/Generic",
		"master":      "/Generic",
		"movie":       "/Generic",
		"sound":       "/Generic",
		"manifest":    "/Manifest",
		"manifest2":   "/Manifest",
		"manifest3":   "/Manifest",
		"uianimation": "/Windows/assetbundles",
	}
	for k, want := range expected {
		got, ok := AssetEndpoint(k)
		if !ok || got != want {
			t.Errorf("AssetEndpoint(%q) = (%q, %v), want (%q, true)", k, got, ok, want)
		}
	}
	if _, ok := AssetEndpoint("nonexistent_category"); ok {
		t.Errorf("expected unknown manifest type to return false")
	}

	// BuildAssetURL must not contain double slashes after /resources/.
	u, err := BuildAssetURL("https://assets-umamusume-en.akamaized.net/dl/vertical/", "story", "ABCDEF0123456789ABCDEF0123456789")
	if err != nil {
		t.Fatalf("BuildAssetURL: %v", err)
	}
	wantURL := "https://assets-umamusume-en.akamaized.net/dl/vertical/resources/Windows/assetbundles/AB/ABCDEF0123456789ABCDEF0123456789"
	if u != wantURL {
		t.Errorf("BuildAssetURL = %q, want %q", u, wantURL)
	}
	if _, err := BuildAssetURL("", "unknown_type", "ABCDEF"); !errors.Is(err, ErrUnknownManifestType) {
		t.Errorf("expected ErrUnknownManifestType, got %v", err)
	}
}

func TestAssetDownloaderResolveAndDownload(t *testing.T) {
	storyPayload := []byte("fake-encrypted-story-bundle-bytes-0123456789")
	soundPayload := []byte("fake-sound-awb-bytes")
	const storyName = "story/data/09/0001/storytimeline_090001001"
	const soundName = "sound/b/snd_bgm_001.awb"
	const androidOnlyName = "android/only/asset"
	const unknownCatName = "future/cat/asset"

	storyChecksum := int64(-7190844285056306615)
	storyEncKey := int64(-5104767304539619447) // negative int64 in SQLite -> high-bit uint64
	storyHash := CalHName(storyChecksum, int64(len(storyPayload)), storyName)
	soundHash := CalHName(123456789, int64(len(soundPayload)), soundName)

	dbPath := createTestManifestDB(t, []struct {
		name         string
		manifestType string
		lengthWin    sql.NullInt64
		checksumWin  sql.NullInt64
		encKeyWin    sql.NullInt64
	}{
		{
			name:         storyName,
			manifestType: "story",
			lengthWin:    sql.NullInt64{Int64: int64(len(storyPayload)), Valid: true},
			checksumWin:  sql.NullInt64{Int64: storyChecksum, Valid: true},
			encKeyWin:    sql.NullInt64{Int64: storyEncKey, Valid: true},
		},
		{
			name:         soundName,
			manifestType: "sound",
			lengthWin:    sql.NullInt64{Int64: int64(len(soundPayload)), Valid: true},
			checksumWin:  sql.NullInt64{Int64: 123456789, Valid: true},
			encKeyWin:    sql.NullInt64{Int64: 0, Valid: true},
		},
		{
			name:         androidOnlyName,
			manifestType: "story",
			lengthWin:    sql.NullInt64{Valid: false},
			checksumWin:  sql.NullInt64{Valid: false},
		},
		{
			name:         unknownCatName,
			manifestType: "brand_new_category",
			lengthWin:    sql.NullInt64{Int64: 10, Valid: true},
			checksumWin:  sql.NullInt64{Int64: 99, Valid: true},
		},
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/resources/Windows/assetbundles/" + storyHash[:2] + "/" + storyHash:
			_, _ = w.Write(storyPayload)
		case "/resources/Generic/" + soundHash[:2] + "/" + soundHash:
			_, _ = w.Write(soundPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Verify MANIFEST_DB_PATH environment fallback when WithManifestDBPath is omitted.
	t.Setenv(EnvManifestDBPath, dbPath)
	dl := NewAssetDownloader(
		WithResourceURL(srv.URL),
		WithDownloadHTTPClient(srv.Client()),
	)

	// 1. DownloadByName for Windows assetbundle.
	asset, got, err := dl.DownloadByName(context.Background(), storyName)
	if err != nil {
		t.Fatalf("DownloadByName(story): %v", err)
	}
	if !bytes.Equal(got, storyPayload) {
		t.Errorf("story payload mismatch")
	}
	if asset.HashName != storyHash || asset.EncryptionKey != uint64(storyEncKey) || asset.ManifestType != "story" {
		t.Errorf("unexpected ManifestAsset: %+v", asset)
	}

	// 2. DownloadByNameToFile for /Generic asset.
	dstPath := filepath.Join(t.TempDir(), "nested", "sound.awb")
	soundAsset, err := dl.DownloadByNameToFile(context.Background(), soundName, dstPath)
	if err != nil {
		t.Fatalf("DownloadByNameToFile(sound): %v", err)
	}
	if soundAsset.HashName != soundHash || soundAsset.EncryptionKey != 0 {
		t.Errorf("unexpected sound asset: %+v", soundAsset)
	}
	diskBytes, err := os.ReadFile(dstPath)
	if err != nil || !bytes.Equal(diskBytes, soundPayload) {
		t.Fatalf("disk sound payload mismatch: err=%v got=%q", err, diskBytes)
	}

	// 3. Error cases: not found, missing Windows columns, unknown manifest_type.
	if _, err := dl.ResolveAsset(context.Background(), "missing/asset"); !errors.Is(err, ErrAssetNotFound) {
		t.Errorf("expected ErrAssetNotFound, got %v", err)
	}
	if _, err := dl.ResolveAsset(context.Background(), androidOnlyName); !errors.Is(err, ErrWindowsAssetMissing) {
		t.Errorf("expected ErrWindowsAssetMissing, got %v", err)
	}
	if _, err := dl.ResolveAsset(context.Background(), unknownCatName); !errors.Is(err, ErrUnknownManifestType) {
		t.Errorf("expected ErrUnknownManifestType, got %v", err)
	}

	// 4. Endpoint override allows custom manifest_type.
	dlOverride := NewAssetDownloader(
		WithResourceURL(srv.URL),
		WithManifestDBPath(dbPath),
		WithAssetEndpointOverrides(map[string]string{"brand_new_category": "/Windows/assetbundles"}),
	)
	if custom, err := dlOverride.ResolveAsset(context.Background(), unknownCatName); err != nil || !strings.Contains(custom.URL, "/resources/Windows/assetbundles/") {
		t.Errorf("override ResolveAsset failed: %+v err=%v", custom, err)
	}

	// 5. Length mismatch error.
	badAsset := &ManifestAsset{
		Name:   storyName,
		Length: int64(len(storyPayload) + 5),
		URL:    asset.URL,
	}
	if _, err := dl.DownloadAsset(context.Background(), badAsset); err == nil {
		t.Errorf("expected length mismatch error")
	}
}

func TestAssetEndpointAndBuildURLForPlatform(t *testing.T) {
	const hash = "AAAAQ67ZC3K6XAJ65CTTC2UO76HRBMIF"
	cases := []struct {
		platform     string
		manifestType string
		wantEP       string
		wantOK       bool
	}{
		{"Android", "story", "/Android/assetbundles", true},
		{"android", "_3d_cutt", "/Android/assetbundles", true},
		{"Windows", "story", "/Windows/assetbundles", true},
		{"iOS", "chara", "/iOS/assetbundles", true},
		{"ios", "uianimation", "/iOS/assetbundles", true},
		{"Android", "sound", "/Generic", true},
		{"Android", "movie", "/Generic", true},
		{"Android", "font", "/Generic", true},
		{"Android", "master", "/Generic", true},
		{"Android", "manifest", "/Manifest", true},
		{"Android", "nonexistent_cat", "", false},
		{"Switch", "story", "", false},
	}

	for _, tc := range cases {
		got, ok := AssetEndpointForPlatform(tc.platform, tc.manifestType)
		if ok != tc.wantOK || got != tc.wantEP {
			t.Errorf("AssetEndpointForPlatform(%q, %q) = (%q, %v), want (%q, %v)",
				tc.platform, tc.manifestType, got, ok, tc.wantEP, tc.wantOK)
		}
	}

	gotURL, err := BuildAssetURLForPlatform("https://assets-umamusume-en.akamaized.net/dl/vertical/", "android", "story", hash)
	if err != nil {
		t.Fatalf("BuildAssetURLForPlatform(android, story) error = %v", err)
	}
	wantURL := "https://assets-umamusume-en.akamaized.net/dl/vertical/resources/Android/assetbundles/AA/" + hash
	if gotURL != wantURL {
		t.Errorf("BuildAssetURLForPlatform = %q, want %q", gotURL, wantURL)
	}

	gotGeneric, err := BuildAssetURLForPlatform("", "Android", "sound", hash)
	if err != nil {
		t.Fatalf("BuildAssetURLForPlatform(Android, sound) error = %v", err)
	}
	wantGeneric := DefaultResourceURL + "/resources/Generic/AA/" + hash
	if gotGeneric != wantGeneric {
		t.Errorf("BuildAssetURLForPlatform(sound) = %q, want %q", gotGeneric, wantGeneric)
	}

	if _, err := BuildAssetURLForPlatform("", "Android", "unknown_type", hash); !errors.Is(err, ErrUnknownManifestType) {
		t.Errorf("expected ErrUnknownManifestType, got %v", err)
	}

	customURL, err := BuildAssetURLWithEndpoint(DefaultResourceURL, "/Android/assetbundles", hash)
	if err != nil || customURL != wantURL {
		t.Errorf("BuildAssetURLWithEndpoint = (%q, %v), want (%q, nil)", customURL, err, wantURL)
	}
}
