package masterdb

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pierrec/lz4/v4"
	"github.com/vmihailenco/msgpack/v5"

	"kudapan_lokal/internal/bsv"
	"kudapan_lokal/internal/savedata"
	"kudapan_lokal/internal/server"
	"kudapan_lokal/internal/umaclient"
)

func TestCalHNameVectors(t *testing.T) {
	cases := []struct {
		name     string
		size     int64
		checksum int64
		wantHash string
	}{
		{
			name:     "Windows",
			size:     684,
			checksum: 0x7dd7a79b5ad34e2e,
			wantHash: "O6K5ITIC6AGGDN4JPSTGPC4OEDKRVHE4",
		},
		{
			name:     "master",
			size:     69,
			checksum: -0x1f38614ca76c7f9b, // 0xe0c79eb358938065 signed int64
			wantHash: "D2UKHAMVZGKBJCKBYNIQL4FLQP4FGBCU",
		},
		{
			name:     "master.mdb.lz4",
			size:     5692594,
			checksum: 0x0c85559c28c30838,
			wantHash: "BCSCY2EEA4UITBRHXVQUZXFKPS6OSBKE",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CalHName(tc.checksum, tc.size, tc.name); got != tc.wantHash {
				t.Errorf("CalHName(%d, %d, %q) = %s, want %s", tc.checksum, tc.size, tc.name, got, tc.wantHash)
			}
		})
	}
}

func TestDecompressMaybeLZ4(t *testing.T) {
	rawBSV := buildSimpleBSV([]simplifiedEntry{{Name: "Windows", Size: 10, Checksum: 20}})

	gotRaw, err := DecompressMaybeLZ4(rawBSV)
	if err != nil {
		t.Fatalf("DecompressMaybeLZ4(raw) error = %v", err)
	}
	if !bytes.Equal(gotRaw, rawBSV) {
		t.Fatal("raw BSV modified unexpectedly")
	}

	compressed := compressLZ4Frame(t, rawBSV)
	gotDec, err := DecompressMaybeLZ4(compressed)
	if err != nil {
		t.Fatalf("DecompressMaybeLZ4(lz4) error = %v", err)
	}
	if !bytes.Equal(gotDec, rawBSV) {
		t.Fatal("decompressed BSV mismatch")
	}

	if _, err := DecompressMaybeLZ4([]byte("bad!")); err == nil {
		t.Fatal("expected error for invalid header")
	}
}

func TestResolveMasterURLAndDownloadEndToEnd(t *testing.T) {
	store, err := savedata.LoadOrInit(filepath.Join(t.TempDir(), "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}
	meta := store.Data()
	iv, err := umaclient.DeriveIV(meta.UDID)
	if err != nil {
		t.Fatalf("DeriveIV() error = %v", err)
	}

	// Build fake SQLite payload & manifest chain.
	fakeSQLite := append([]byte(sqliteMagic), []byte("test-sqlite-body-data")...)
	fakeSQLiteLZ4 := compressLZ4Frame(t, fakeSQLite)
	mdbSize := int64(len(fakeSQLiteLZ4))
	mdbChecksum := int64(-1287387911940158962)
	mdbHash := CalHName(mdbChecksum, mdbSize, "master.mdb.lz4")

	masterBSV := buildMasterBSV7("master.mdb.lz4", mdbSize, mdbChecksum)
	masterBSVLZ4 := compressLZ4Frame(t, masterBSV)
	masterManifestSize := int64(len(masterBSVLZ4))
	masterManifestChecksum := int64(0x1122334455667788)
	masterManifestHash := CalHName(masterManifestChecksum, masterManifestSize, "master")

	winBSV := buildSimpleBSV([]simplifiedEntry{
		{Name: "story", Size: 100, Checksum: 1},
		{Name: "master", Size: masterManifestSize, Checksum: masterManifestChecksum},
	})
	winBSVLZ4 := compressLZ4Frame(t, winBSV)
	winSize := int64(len(winBSVLZ4))
	winChecksum := int64(-998877665544332211)
	winHash := CalHName(winChecksum, winSize, "Windows")

	rootBSV := buildSimpleBSV([]simplifiedEntry{
		{Name: "Windows", Size: winSize, Checksum: winChecksum},
		{Name: "Android", Size: 684, Checksum: 123},
	})

	const newResVer = "10009999"

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/umamusume/tool/get_pre_download_resource_version":
			cdnHost := strings.TrimPrefix(srv.URL, "http://") + "/dl/vertical/"
			respMap := map[string]any{
				"response_code": 1,
				"data_headers": map[string]any{
					"result_code": 1,
					"server_list": map[string]any{
						"resource_server": cdnHost,
					},
				},
				"data": map[string]any{
					"resource_version": newResVer,
				},
			}
			rawMsgpack, err := msgpack.Marshal(respMap)
			if err != nil {
				t.Fatalf("msgpack.Marshal() error = %v", err)
			}
			enc, err := umaclient.EncryptBody(rawMsgpack, iv, nil)
			if err != nil {
				t.Fatalf("EncryptBody() error = %v", err)
			}
			_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString(enc)))

		case fmt.Sprintf("/dl/vertical/%s/manifests/manifestdat/root.manifest.bsv", newResVer):
			_, _ = w.Write(rootBSV)

		case fmt.Sprintf("/dl/vertical/resources/Manifest/%s/%s", winHash[:2], winHash):
			_, _ = w.Write(winBSVLZ4)

		case fmt.Sprintf("/dl/vertical/resources/Manifest/%s/%s", masterManifestHash[:2], masterManifestHash):
			_, _ = w.Write(masterBSVLZ4)

		case fmt.Sprintf("/dl/vertical/resources/Generic/%s/%s", mdbHash[:2], mdbHash):
			_, _ = w.Write(fakeSQLiteLZ4)

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	apiClient, err := umaclient.New(store, umaclient.WithBaseURL(srv.URL+"/umamusume"), umaclient.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("umaclient.New() error = %v", err)
	}

	// Use WithCDNBaseURL(srv.URL + "/dl/vertical/") because httptest uses http:// rather than https://.
	recv, err := New(store, apiClient,
		WithCDNBaseURL(srv.URL+"/dl/vertical/"),
		WithHTTPClient(srv.Client()),
	)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	wantURL := fmt.Sprintf("%s/dl/vertical/resources/Generic/%s/%s", srv.URL, mdbHash[:2], mdbHash)
	gotURL, err := recv.ResolveMasterURL(context.Background())
	if err != nil {
		t.Fatalf("ResolveMasterURL() error = %v", err)
	}
	if gotURL != wantURL {
		t.Errorf("ResolveMasterURL() = %q, want %q", gotURL, wantURL)
	}

	if gotResVer := store.Data().ResVer; gotResVer != newResVer {
		t.Errorf("savedata RES-VER = %q, want %q", gotResVer, newResVer)
	}

	outPath := filepath.Join(t.TempDir(), "nested", "master.mdb")
	info, err := recv.DownloadMaster(context.Background(), outPath)
	if err != nil {
		t.Fatalf("DownloadMaster() error = %v", err)
	}
	if info.URL != wantURL || info.HashName != mdbHash || info.ResourceVersion != newResVer {
		t.Errorf("unexpected MasterInfo: %+v", info)
	}

	gotBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v", outPath, err)
	}
	if !bytes.Equal(gotBytes, fakeSQLite) {
		t.Fatalf("downloaded master.mdb mismatch: got %q, want %q", gotBytes, fakeSQLite)
	}
}

func TestCheckResourceVersionDoesNotFetchManifests(t *testing.T) {
	store, err := savedata.LoadOrInit(filepath.Join(t.TempDir(), "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}
	iv, err := umaclient.DeriveIV(store.Data().UDID)
	if err != nil {
		t.Fatalf("DeriveIV() error = %v", err)
	}

	var apiCalls, cdnCalls int
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/dl/") {
			cdnCalls++
			t.Errorf("unexpected manifest/CDN request during CheckResourceVersion: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/umamusume/tool/get_pre_download_resource_version" {
			apiCalls++
			cdnHost := strings.TrimPrefix(srv.URL, "http://") + "/dl/vertical/"
			rawMsgpack, _ := msgpack.Marshal(map[string]any{
				"response_code": 1,
				"data_headers": map[string]any{
					"result_code": 1,
					"server_list": map[string]any{"resource_server": cdnHost},
				},
				"data": map[string]any{"resource_version": "10009999"},
			})
			enc, _ := umaclient.EncryptBody(rawMsgpack, iv, nil)
			_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString(enc)))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	apiClient, err := umaclient.New(store, umaclient.WithBaseURL(srv.URL+"/umamusume"), umaclient.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("umaclient.New() error = %v", err)
	}
	recv, err := New(store, apiClient, WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	rv, err := recv.CheckResourceVersion(context.Background())
	if err != nil {
		t.Fatalf("CheckResourceVersion() error = %v", err)
	}
	wantCDN := "https://" + strings.TrimPrefix(srv.URL, "http://") + "/dl/vertical/"
	if rv.ResourceVersion != "10009999" || rv.CDNBaseURL != wantCDN {
		t.Errorf("ResourceVersionInfo = %+v, want RES-VER=10009999 CDN=%q", rv, wantCDN)
	}
	if apiCalls != 1 || cdnCalls != 0 {
		t.Errorf("apiCalls=%d cdnCalls=%d, want apiCalls=1 cdnCalls=0", apiCalls, cdnCalls)
	}
}

func TestDownloadMasterRejectsNonSQLite(t *testing.T) {
	store, err := savedata.LoadOrInit(filepath.Join(t.TempDir(), "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}
	iv, err := umaclient.DeriveIV(store.Data().UDID)
	if err != nil {
		t.Fatalf("DeriveIV() error = %v", err)
	}

	corruptLZ4 := compressLZ4Frame(t, []byte("definitely not a sqlite database file"))
	mdbHash := CalHName(1, int64(len(corruptLZ4)), "master.mdb.lz4")
	masterLZ4 := compressLZ4Frame(t, buildMasterBSV7("master.mdb.lz4", int64(len(corruptLZ4)), 1))
	masterHash := CalHName(2, int64(len(masterLZ4)), "master")
	winLZ4 := compressLZ4Frame(t, buildSimpleBSV([]simplifiedEntry{{Name: "master", Size: int64(len(masterLZ4)), Checksum: 2}}))
	winHash := CalHName(3, int64(len(winLZ4)), "Windows")
	rootBSV := buildSimpleBSV([]simplifiedEntry{{Name: "Windows", Size: int64(len(winLZ4)), Checksum: 3}})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/umamusume/tool/get_pre_download_resource_version":
			rawMsgpack, _ := msgpack.Marshal(map[string]any{
				"response_code": 1,
				"data_headers":  map[string]any{"result_code": 1},
				"data":          map[string]any{"resource_version": "10008700"},
			})
			enc, _ := umaclient.EncryptBody(rawMsgpack, iv, nil)
			_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString(enc)))
		case "/dl/vertical/10008700/manifests/manifestdat/root.manifest.bsv":
			_, _ = w.Write(rootBSV)
		case fmt.Sprintf("/dl/vertical/resources/Manifest/%s/%s", winHash[:2], winHash):
			_, _ = w.Write(winLZ4)
		case fmt.Sprintf("/dl/vertical/resources/Manifest/%s/%s", masterHash[:2], masterHash):
			_, _ = w.Write(masterLZ4)
		case fmt.Sprintf("/dl/vertical/resources/Generic/%s/%s", mdbHash[:2], mdbHash):
			_, _ = w.Write(corruptLZ4)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	apiClient, err := umaclient.New(store, umaclient.WithBaseURL(srv.URL+"/umamusume"), umaclient.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("umaclient.New() error = %v", err)
	}
	recv, err := New(store, apiClient, WithCDNBaseURL(srv.URL+"/dl/vertical/"), WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	outPath := filepath.Join(t.TempDir(), "master.mdb")
	if _, err := recv.DownloadMaster(context.Background(), outPath); err == nil {
		t.Fatal("expected DownloadMaster() to fail on non-SQLite payload")
	}
	if _, err := os.Stat(outPath); !os.IsNotExist(err) {
		t.Fatalf("expected %q not to exist after failed download, stat err=%v", outPath, err)
	}
}

func TestDecodeManifestFixturesAndZeroRows(t *testing.T) {
	// Empty 0-row BSV (matching 31-byte compressed manifests like campaign/all/font).
	emptyBSV := assembleBSV(0, 0, 17, []bsv.ColumnSchema{
		{Type: bsv.TypeText},
		{Type: bsv.TypeText},
		{Type: bsv.TypeUInt},
		{Type: bsv.TypeUInt},
		{Type: bsv.TypeULong},
		{Type: bsv.TypeUNumFixed, FixedSize: 8},
		{Type: bsv.TypeUInt64},
	}, nil)
	emptyEntries, err := DecodeManifest(emptyBSV)
	if err != nil || len(emptyEntries) != 0 {
		t.Fatalf("DecodeManifest(0 rows) = (%d entries, %v), want (0, nil)", len(emptyEntries), err)
	}

	// Real master.manifest.bz4 fixture.
	masterRaw, err := os.ReadFile(filepath.Join("..", "bsv", "testdata", "master.manifest.bz4"))
	if err != nil {
		t.Fatalf("ReadFile(master.manifest.bz4) error = %v", err)
	}
	masterBSV, err := DecompressMaybeLZ4(masterRaw)
	if err != nil {
		t.Fatalf("DecompressMaybeLZ4(master) error = %v", err)
	}
	masterEntries, err := DecodeManifest(masterBSV)
	if err != nil {
		t.Fatalf("DecodeManifest(master) error = %v", err)
	}
	if len(masterEntries) != 1 || masterEntries[0].Name != "master.mdb.lz4" || masterEntries[0].Length != 5596375 || masterEntries[0].Checksum != -3653133251020749795 {
		t.Fatalf("unexpected masterEntries: %+v", masterEntries)
	}

	// Real story.manifest.bz4 fixture (32,383 rows, high-bit uint64 EncryptionKey).
	storyRaw, err := os.ReadFile(filepath.Join("..", "bsv", "testdata", "story.manifest.bz4"))
	if err != nil {
		t.Fatalf("ReadFile(story.manifest.bz4) error = %v", err)
	}
	storyBSV, err := DecompressMaybeLZ4(storyRaw)
	if err != nil {
		t.Fatalf("DecompressMaybeLZ4(story) error = %v", err)
	}
	storyEntries, err := DecodeManifest(storyBSV)
	if err != nil {
		t.Fatalf("DecodeManifest(story) error = %v", err)
	}
	if len(storyEntries) != 32383 {
		t.Fatalf("len(storyEntries) = %d, want 32383", len(storyEntries))
	}
	first := storyEntries[0]
	if first.Name != "sourceresources/story/still/02/0001/020001011_00/effect/still_mat_020001011_00_paper_c_add" ||
		first.Dependencies != "shader" ||
		first.Length != 15986 ||
		first.Checksum != -7190844285056306615 ||
		first.EncryptionKey != 13341976769169932169 {
		t.Fatalf("unexpected first story entry: %+v", first)
	}

	// 6-column legacy asset manifest (no encryption_key column).
	var row6 bytes.Buffer
	row6.WriteString("asset/a")
	row6.WriteByte(0)
	row6.WriteString("dep1;dep2")
	row6.WriteByte(0)
	row6.Write(encodeVLQ(4))  // bundle_group
	row6.Write(encodeVLQ(12)) // asset_kind
	row6.Write(encodeVLQ(9876))
	var cs6 [8]byte
	neg42 := int64(-42)
	binary.BigEndian.PutUint64(cs6[:], uint64(neg42))
	row6.Write(cs6[:])
	bsv6 := assembleBSV(1, 64, 16, []bsv.ColumnSchema{
		{Type: bsv.TypeText},
		{Type: bsv.TypeText},
		{Type: bsv.TypeUInt},
		{Type: bsv.TypeUInt},
		{Type: bsv.TypeULong},
		{Type: bsv.TypeUNumFixed, FixedSize: 8},
	}, row6.Bytes())
	entries6, err := DecodeManifest(bsv6)
	if err != nil || len(entries6) != 1 {
		t.Fatalf("DecodeManifest(6-col) = (%+v, %v)", entries6, err)
	}
	if entries6[0].Name != "asset/a" || entries6[0].Dependencies != "dep1;dep2" ||
		entries6[0].BundleGroup != 4 || entries6[0].AssetKind != 12 ||
		entries6[0].Length != 9876 || entries6[0].Checksum != -42 || entries6[0].EncryptionKey != 0 {
		t.Fatalf("unexpected 6-col entry: %+v", entries6[0])
	}
}

func TestFetchWindowsAndSubManifest(t *testing.T) {
	store, err := savedata.LoadOrInit(filepath.Join(t.TempDir(), "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}

	subBSV := buildMasterBSV7("master.mdb.lz4", 1234, 5678)
	subLZ4 := compressLZ4Frame(t, subBSV)
	subHash := CalHName(99, int64(len(subLZ4)), "master")

	winBSV := buildSimpleBSV([]simplifiedEntry{{Name: "master", Size: int64(len(subLZ4)), Checksum: 99}})
	winLZ4 := compressLZ4Frame(t, winBSV)
	winHash := CalHName(88, int64(len(winLZ4)), "Windows")

	rootBSV := buildSimpleBSV([]simplifiedEntry{{Name: "Windows", Size: int64(len(winLZ4)), Checksum: 88}})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/vertical/10009999/manifests/manifestdat/root.manifest.bsv":
			_, _ = w.Write(rootBSV)
		case fmt.Sprintf("/dl/vertical/resources/Manifest/%s/%s", winHash[:2], winHash):
			_, _ = w.Write(winLZ4)
		case fmt.Sprintf("/dl/vertical/resources/Manifest/%s/%s", subHash[:2], subHash):
			_, _ = w.Write(subLZ4)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	recv, err := New(store, nil, WithCDNBaseURL(srv.URL+"/dl/vertical/"), WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	rv := &ResourceVersionInfo{ResourceVersion: "10009999", CDNBaseURL: srv.URL + "/dl/vertical/"}
	winEntries, err := recv.FetchWindowsManifest(context.Background(), rv)
	if err != nil {
		t.Fatalf("FetchWindowsManifest() error = %v", err)
	}
	if len(winEntries) != 1 || winEntries[0].Name != "master" || winEntries[0].Checksum != 99 {
		t.Fatalf("unexpected winEntries: %+v", winEntries)
	}

	subEntries, err := recv.FetchSubManifest(context.Background(), rv.CDNBaseURL, subHash)
	if err != nil {
		t.Fatalf("FetchSubManifest() error = %v", err)
	}
	if len(subEntries) != 1 || subEntries[0].Name != "master.mdb.lz4" || subEntries[0].Length != 1234 || subEntries[0].Checksum != 5678 {
		t.Fatalf("unexpected subEntries: %+v", subEntries)
	}
}

func TestFetchPlatformManifests(t *testing.T) {
	store, err := savedata.LoadOrInit(filepath.Join(t.TempDir(), "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}

	winLZ4 := compressLZ4Frame(t, buildSimpleBSV([]simplifiedEntry{
		{Name: "master", Size: 100, Checksum: 1},
		{Name: "story", Size: 200, Checksum: 2},
	}))
	andLZ4 := compressLZ4Frame(t, buildSimpleBSV([]simplifiedEntry{
		{Name: "master", Size: 100, Checksum: 1},
		{Name: "story", Size: 201, Checksum: 3},
	}))
	iosLZ4 := compressLZ4Frame(t, buildSimpleBSV([]simplifiedEntry{
		{Name: "master", Size: 100, Checksum: 1},
		{Name: "story", Size: 202, Checksum: 4},
	}))

	winHash := CalHName(11, int64(len(winLZ4)), "Windows")
	andHash := CalHName(22, int64(len(andLZ4)), "Android")
	iosHash := CalHName(33, int64(len(iosLZ4)), "iOS")

	rootBSV := buildSimpleBSV([]simplifiedEntry{
		{Name: "Windows", Size: int64(len(winLZ4)), Checksum: 11},
		{Name: "Android", Size: int64(len(andLZ4)), Checksum: 22},
		{Name: "iOS", Size: int64(len(iosLZ4)), Checksum: 33},
	})

	rootHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/vertical/10009999/manifests/manifestdat/root.manifest.bsv":
			rootHits++
			_, _ = w.Write(rootBSV)
		case fmt.Sprintf("/dl/vertical/resources/Manifest/%s/%s", winHash[:2], winHash):
			_, _ = w.Write(winLZ4)
		case fmt.Sprintf("/dl/vertical/resources/Manifest/%s/%s", andHash[:2], andHash):
			_, _ = w.Write(andLZ4)
		case fmt.Sprintf("/dl/vertical/resources/Manifest/%s/%s", iosHash[:2], iosHash):
			_, _ = w.Write(iosLZ4)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	recv, err := New(store, nil, WithCDNBaseURL(srv.URL+"/dl/vertical/"), WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	rv := &ResourceVersionInfo{ResourceVersion: "10009999", CDNBaseURL: srv.URL + "/dl/vertical/"}
	got, err := recv.FetchPlatformManifests(context.Background(), rv, []string{"Windows", "Android", "iOS"})
	if err != nil {
		t.Fatalf("FetchPlatformManifests() error = %v", err)
	}
	if rootHits != 1 {
		t.Fatalf("root.manifest.bsv fetched %d times, want 1", rootHits)
	}
	if len(got) != 3 ||
		len(got["Windows"]) != 2 || got["Windows"][1].Checksum != 2 ||
		len(got["Android"]) != 2 || got["Android"][1].Checksum != 3 ||
		len(got["iOS"]) != 2 || got["iOS"][1].Checksum != 4 {
		t.Fatalf("unexpected platform manifests: %+v", got)
	}

	if _, err := recv.FetchPlatformManifests(context.Background(), rv, []string{"Windows", "PlayStation"}); err == nil {
		t.Fatal("expected error for missing platform PlayStation")
	}
}

func compressLZ4Frame(t *testing.T, src []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := lz4.NewWriter(&buf)
	if _, err := zw.Write(src); err != nil {
		t.Fatalf("lz4 write error = %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("lz4 close error = %v", err)
	}
	return buf.Bytes()
}

func buildSimpleBSV(entries []simplifiedEntry) []byte {
	var rows bytes.Buffer
	for _, e := range entries {
		rows.WriteString(e.Name)
		rows.WriteByte(0)
		rows.Write(encodeVLQ(uint64(e.Size)))
		var cs [8]byte
		binary.BigEndian.PutUint64(cs[:], uint64(e.Checksum))
		rows.Write(cs[:])
	}
	schemas := []bsv.ColumnSchema{
		{Type: bsv.TypeText},
		{Type: bsv.TypeULong},
		{Type: bsv.TypeUNumFixed, FixedSize: 8},
	}
	return assembleBSV(uint64(len(entries)), 24, 32, schemas, rows.Bytes())
}

func buildMasterBSV7(name string, size, checksum int64) []byte {
	var rows bytes.Buffer
	rows.WriteString(name)
	rows.WriteByte(0)
	rows.WriteByte(0) // deps ""
	rows.WriteByte(0) // group 0
	rows.WriteByte(0) // priority 0
	rows.Write(encodeVLQ(uint64(size)))
	var cs [8]byte
	binary.BigEndian.PutUint64(cs[:], uint64(checksum))
	rows.Write(cs[:])
	rows.Write(make([]byte, 8)) // col 6 (0x13)

	schemas := []bsv.ColumnSchema{
		{Type: bsv.TypeText},
		{Type: bsv.TypeText},
		{Type: bsv.TypeUInt},
		{Type: bsv.TypeUInt},
		{Type: bsv.TypeULong},
		{Type: bsv.TypeUNumFixed, FixedSize: 8},
		{Type: bsv.TypeUInt64},
	}
	return assembleBSV(1, 48, 17, schemas, rows.Bytes())
}

func assembleBSV(rowCount, maxRowSize, schemaVersion uint64, schemas []bsv.ColumnSchema, rowsData []byte) []byte {
	var hdr bytes.Buffer
	hdr.Write(encodeVLQ(rowCount))
	hdr.Write(encodeVLQ(maxRowSize))
	hdr.Write(encodeVLQ(schemaVersion))
	hdr.Write(encodeVLQ(uint64(len(schemas))))
	for _, s := range schemas {
		hdr.WriteByte(byte(s.Type))
		if s.Type.HasFixedSize() {
			hdr.Write(encodeVLQ(s.FixedSize))
		}
	}

	var out bytes.Buffer
	out.Write(bsv.Magic[:])
	var sz [2]byte
	binary.BigEndian.PutUint16(sz[:], uint16(hdr.Len()))
	out.Write(sz[:])
	out.Write(hdr.Bytes())
	out.Write(rowsData)
	return out.Bytes()
}

func encodeVLQ(v uint64) []byte {
	var tmp [10]byte
	i := len(tmp) - 1
	tmp[i] = byte(v & 0x7f)
	v >>= 7
	for v > 0 {
		i--
		tmp[i] = byte(v&0x7f) | 0x80
		v >>= 7
	}
	return append([]byte(nil), tmp[i:]...)
}

func TestParseJPResourceVersionAndHashName(t *testing.T) {
	// Worked verification example from docs/JP_ROOT_MANIFEST_SPEC.md Section 5.
	verNum, length, checksum, err := ParseJPResourceVersion("10021510:TXjBqNhXf4Q6")
	if err != nil {
		t.Fatalf("ParseJPResourceVersion() error = %v", err)
	}
	if verNum != "10021510" || length != 77 || checksum != 8701421602190885946 {
		t.Fatalf("got (%q, %d, %d), want (10021510, 77, 8701421602190885946)", verNum, length, checksum)
	}
	hashName, rootLen, err := JPRootManifestHashName("10021510:TXjBqNhXf4Q6")
	if err != nil {
		t.Fatalf("JPRootManifestHashName() error = %v", err)
	}
	if hashName != "ZQFWDCIVBSFX3CQRW6QLC2SY7BCYN6N5" || rootLen != 77 {
		t.Fatalf("got (%q, %d), want (ZQFWDCIVBSFX3CQRW6QLC2SY7BCYN6N5, 77)", hashName, rootLen)
	}

	// Multi-byte big-endian VLQ (0x85 0x2c -> 684) + negative int64 checksum.
	var raw bytes.Buffer
	raw.Write([]byte{0x85, 0x2c})
	negCS := int64(-1234567890123456789)
	var csBuf [8]byte
	binary.BigEndian.PutUint64(csBuf[:], uint64(negCS))
	raw.Write(csBuf[:])
	rv := "10029999:" + base64.StdEncoding.EncodeToString(raw.Bytes())

	ver2, len2, cs2, err := ParseJPResourceVersion(rv)
	if err != nil {
		t.Fatalf("ParseJPResourceVersion(multi-byte VLQ) error = %v", err)
	}
	if ver2 != "10029999" || len2 != 684 || cs2 != negCS {
		t.Fatalf("got (%q, %d, %d), want (10029999, 684, %d)", ver2, len2, cs2, negCS)
	}

	// Invalid cases.
	for _, bad := range []string{"", "10021510", "10021510:", "10021510:!!!", "10021510:TQ=="} {
		if _, _, _, err := ParseJPResourceVersion(bad); err == nil {
			t.Errorf("ParseJPResourceVersion(%q) expected error, got nil", bad)
		}
	}
}

func TestResolveAndDownloadJPEndToEnd(t *testing.T) {
	pubBytes, _ := hex.DecodeString("7db3ffcff1124fe569fc84f28c032b6375348d1c3dbadbdcf2f25d0b04b7dd86")
	tailBytes, _ := hex.DecodeString("2e0826bc4cd8ca10575758e92d2cbc41b8ba3b39")
	seedBytes, _ := hex.DecodeString("000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")

	var cfg umaclient.JPConfig
	copy(cfg.PubKey[:], pubBytes)
	copy(cfg.Tail20[:], tailBytes)
	cfg.AppVer = "2.33.2"
	cfg.Device = 2
	cfg.DeviceSubType = 1

	var seed [32]byte
	copy(seed[:], seedBytes)

	sf, err := savedata.NewMemoryState()
	if err != nil {
		t.Fatalf("NewMemoryState: %v", err)
	}
	jpStore := sf.ClientStore(server.JP)
	if err := jpStore.Update(func(d *savedata.Data) error {
		d.UDID = "01234567-89ab-4cde-8f01-23456789abcd"
		return nil
	}); err != nil {
		t.Fatalf("jpStore.Update: %v", err)
	}

	// Build JP manifest chain (root -> Windows -> master -> master.mdb.lz4).
	fakeSQLite := append([]byte(sqliteMagic), []byte("jp-sqlite-body-data")...)
	fakeSQLiteLZ4 := compressLZ4Frame(t, fakeSQLite)
	mdbSize := int64(len(fakeSQLiteLZ4))
	mdbChecksum := int64(0x123456789abcdef0)
	mdbHash := CalHName(mdbChecksum, mdbSize, "master.mdb.lz4")

	masterBSVLZ4 := compressLZ4Frame(t, buildMasterBSV7("master.mdb.lz4", mdbSize, mdbChecksum))
	masterManifestHash := CalHName(0x2233445566778899, int64(len(masterBSVLZ4)), "master")

	winBSVLZ4 := compressLZ4Frame(t, buildSimpleBSV([]simplifiedEntry{
		{Name: "master", Size: int64(len(masterBSVLZ4)), Checksum: 0x2233445566778899},
	}))
	winHash := CalHName(0x33445566778899aa, int64(len(winBSVLZ4)), "Windows")

	rootBSVLZ4 := compressLZ4Frame(t, buildSimpleBSV([]simplifiedEntry{
		{Name: "Windows", Size: int64(len(winBSVLZ4)), Checksum: 0x33445566778899aa},
	}))
	rootLen := int64(len(rootBSVLZ4))
	rootChecksum := int64(0x445566778899aabb)
	rootHash := CalHName(rootChecksum, rootLen, "root")

	// Encode JP resource_version "<num>:<base64(VLQ(rootLen) || BE64(rootChecksum))>".
	var rvPayload bytes.Buffer
	rvPayload.Write(encodeVLQ(uint64(rootLen)))
	var csBuf [8]byte
	binary.BigEndian.PutUint64(csBuf[:], uint64(rootChecksum))
	rvPayload.Write(csBuf[:])
	newJPResVer := "10021599:" + base64.StdEncoding.EncodeToString(rvPayload.Bytes())

	// Pre-compute the expected JP Coneshell sbox for sealing the mock API reply.
	udid := uuid.MustParse("01234567-89ab-4cde-8f01-23456789abcd")
	sid := umaclient.ComputeJPSID("0", udid.String())
	reqCommon := umaclient.DefaultJPRequestCommon(0, cfg.Device, udid)
	var mpBuf bytes.Buffer
	enc := msgpack.NewEncoder(&mpBuf)
	enc.UseCompactInts(true)
	if err := enc.Encode(reqCommon); err != nil {
		t.Fatalf("encode reqCommon: %v", err)
	}
	sealedReq, err := umaclient.SealJPRequest(cfg.PubKey, cfg.Tail20, sid, udid, seed, mpBuf.Bytes())
	if err != nil {
		t.Fatalf("SealJPRequest: %v", err)
	}

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/umamusume/tool/get_pre_download_resource_version":
			if got := r.Header.Get("APP-VER"); got != "2.33.2" {
				t.Errorf("JP APP-VER = %q, want 2.33.2", got)
			}
			cdnHost := strings.TrimPrefix(srv.URL, "http://") + "/dl/"
			mpResp, _ := msgpack.Marshal(map[string]any{
				"response_code": 1,
				"data_headers": map[string]any{
					"result_code": 1,
					"server_list": map[string]any{"resource_server": cdnHost},
				},
				"data": map[string]any{"resource_version": newJPResVer},
			})
			keyIn := append(append(append([]byte(nil), sealedReq.SBox[:]...), sid[:]...), udid[:]...)
			replyKey := md5.Sum(keyIn)
			aad := append(append([]byte(nil), sid[:]...), udid[:]...)
			iv := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
			blk, _ := aes.NewCipher(replyKey[:])
			gcm, _ := cipher.NewGCMWithNonceSize(blk, 16)
			sealed := gcm.Seal(nil, iv, mpResp, aad)
			ct := sealed[:len(sealed)-16]
			tag := sealed[len(sealed)-16:]
			wire := make([]byte, 4+16+16+len(ct))
			copy(wire[4:20], iv)
			copy(wire[20:36], tag)
			copy(wire[36:], ct)
			_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString(wire)))

		case fmt.Sprintf("/dl/resources/Manifest/%s/%s", rootHash[:2], rootHash):
			_, _ = w.Write(rootBSVLZ4)
		case fmt.Sprintf("/dl/resources/Manifest/%s/%s", winHash[:2], winHash):
			_, _ = w.Write(winBSVLZ4)
		case fmt.Sprintf("/dl/resources/Manifest/%s/%s", masterManifestHash[:2], masterManifestHash):
			_, _ = w.Write(masterBSVLZ4)
		case fmt.Sprintf("/dl/resources/Generic/%s/%s", mdbHash[:2], mdbHash):
			_, _ = w.Write(fakeSQLiteLZ4)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	jpClient, err := umaclient.NewJP(jpStore, cfg,
		umaclient.WithJPBaseURL(srv.URL+"/umamusume"),
		umaclient.WithJPHTTPClient(srv.Client()),
		umaclient.WithJPSeedSource(func() ([32]byte, error) { return seed, nil }),
	)
	if err != nil {
		t.Fatalf("NewJP: %v", err)
	}

	recv, err := NewWithCaller(jpStore, jpClient,
		WithServer(server.JP),
		WithCDNBaseURL(srv.URL+"/dl/"),
		WithHTTPClient(srv.Client()),
	)
	if err != nil {
		t.Fatalf("NewWithCaller: %v", err)
	}

	outPath := filepath.Join(t.TempDir(), "jp", "master.mdb")
	info, err := recv.DownloadMaster(context.Background(), outPath)
	if err != nil {
		t.Fatalf("DownloadMaster(JP) error = %v", err)
	}
	if info.ResourceVersion != newJPResVer || info.HashName != mdbHash {
		t.Fatalf("unexpected JP MasterInfo: %+v", info)
	}
	if got := jpStore.Data().ResVer; got != newJPResVer {
		t.Errorf("jpStore.ResVer = %q, want %q", got, newJPResVer)
	}
	if got := jpStore.Data().AppVer; got != "" {
		t.Errorf("jpStore.AppVer = %q, want empty", got)
	}
	gotBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", outPath, err)
	}
	if !bytes.Equal(gotBytes, fakeSQLite) {
		t.Fatalf("downloaded JP master.mdb mismatch")
	}
}
