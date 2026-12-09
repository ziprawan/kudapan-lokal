package umabundle_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pierrec/lz4/v4"
	_ "modernc.org/sqlite"

	"kudapan_lokal/internal/umabundle"
	"kudapan_lokal/internal/umaclient"
	"kudapan_lokal/internal/unityfs"
)

// buildSyntheticUnityFS constructs a valid LZ4-compressed UnityFS bundle larger than 256 bytes
// containing a single SerializedFile (v22) with one TextAsset object so encryption hits real payload bytes.
func buildSyntheticUnityFS(t *testing.T, assetName, scriptText string) []byte {
	t.Helper()

	// Build a minimal v22 SerializedFile with a TextAsset TypeTree & payload.
	var objBuf bytes.Buffer
	writeAlignedStr := func(s string) {
		_ = binary.Write(&objBuf, binary.LittleEndian, int32(len(s)))
		objBuf.WriteString(s)
		if rem := objBuf.Len() % 4; rem != 0 {
			objBuf.Write(make([]byte, 4-rem))
		}
	}
	writeAlignedStr(assetName)
	writeAlignedStr(scriptText)
	objData := objBuf.Bytes()

	// Build TypeTree blob for TextAsset (using CommonStrings: TextAsset=847, Base=55, string=840, m_Name=427, Array=49, int=222, size=795, char=81, data=106).
	// Local string buffer holds "m_Script\x00".
	strBuf := []byte("m_Script\x00")
	type rawNode struct {
		ver       int16
		level     uint8
		typeFlags uint8
		typeOff   uint32
		nameOff   uint32
		byteSize  int32
		index     int32
		metaFlag  int32
		refHash   uint64
	}
	nodes := []rawNode{
		{ver: 1, level: 0, typeOff: 847 | 0x80000000, nameOff: 55 | 0x80000000, byteSize: -1, index: 0},
		{ver: 1, level: 1, typeOff: 840 | 0x80000000, nameOff: 427 | 0x80000000, byteSize: -1, index: 1},
		{ver: 1, level: 2, typeFlags: 1, typeOff: 49 | 0x80000000, nameOff: 49 | 0x80000000, byteSize: -1, index: 2, metaFlag: unityfs.MetaFlagAlignBytes},
		{ver: 1, level: 3, typeOff: 222 | 0x80000000, nameOff: 795 | 0x80000000, byteSize: 4, index: 3},
		{ver: 1, level: 3, typeOff: 81 | 0x80000000, nameOff: 106 | 0x80000000, byteSize: 1, index: 4},
		{ver: 1, level: 1, typeOff: 840 | 0x80000000, nameOff: 0, byteSize: -1, index: 5},
		{ver: 1, level: 2, typeFlags: 1, typeOff: 49 | 0x80000000, nameOff: 49 | 0x80000000, byteSize: -1, index: 6, metaFlag: unityfs.MetaFlagAlignBytes},
		{ver: 1, level: 3, typeOff: 222 | 0x80000000, nameOff: 795 | 0x80000000, byteSize: 4, index: 7},
		{ver: 1, level: 3, typeOff: 81 | 0x80000000, nameOff: 106 | 0x80000000, byteSize: 1, index: 8},
	}

	var meta bytes.Buffer
	meta.WriteString("2022.3.62f2\x00")
	_ = binary.Write(&meta, binary.LittleEndian, int32(unityfs.BuildTargetStandaloneWindows64))
	meta.WriteByte(1) // enableTypeTree

	// Types (1)
	_ = binary.Write(&meta, binary.LittleEndian, int32(1))
	_ = binary.Write(&meta, binary.LittleEndian, int32(unityfs.ClassIDTextAsset))
	meta.WriteByte(0)                                          // isStripped
	_ = binary.Write(&meta, binary.LittleEndian, int16(-1))    // scriptTypeIndex
	meta.Write(make([]byte, 16))                               // oldTypeHash
	_ = binary.Write(&meta, binary.LittleEndian, int32(len(nodes)))
	_ = binary.Write(&meta, binary.LittleEndian, int32(len(strBuf)))
	for _, n := range nodes {
		_ = binary.Write(&meta, binary.LittleEndian, n.ver)
		meta.WriteByte(n.level)
		meta.WriteByte(n.typeFlags)
		_ = binary.Write(&meta, binary.LittleEndian, n.typeOff)
		_ = binary.Write(&meta, binary.LittleEndian, n.nameOff)
		_ = binary.Write(&meta, binary.LittleEndian, n.byteSize)
		_ = binary.Write(&meta, binary.LittleEndian, n.index)
		_ = binary.Write(&meta, binary.LittleEndian, n.metaFlag)
		_ = binary.Write(&meta, binary.LittleEndian, n.refHash)
	}
	meta.Write(strBuf)
	_ = binary.Write(&meta, binary.LittleEndian, int32(0)) // type_dependencies

	// Objects (1)
	_ = binary.Write(&meta, binary.LittleEndian, int32(1))
	if rem := meta.Len() % 4; rem != 0 {
		meta.Write(make([]byte, 4-rem))
	}
	_ = binary.Write(&meta, binary.LittleEndian, int64(101))          // pathID
	_ = binary.Write(&meta, binary.LittleEndian, int64(0))            // byteStart
	_ = binary.Write(&meta, binary.LittleEndian, uint32(len(objData))) // byteSize
	_ = binary.Write(&meta, binary.LittleEndian, int32(0))            // typeID

	_ = binary.Write(&meta, binary.LittleEndian, int32(0)) // scriptTypes
	_ = binary.Write(&meta, binary.LittleEndian, int32(0)) // externals
	_ = binary.Write(&meta, binary.LittleEndian, int32(0)) // refTypes
	meta.WriteByte(0)                                      // userInformation

	metaBytes := meta.Bytes()
	dataOffset := 48 + len(metaBytes)
	if rem := dataOffset % 16; rem != 0 {
		dataOffset += 16 - rem
	}
	sfSize := dataOffset + len(objData)

	var sfBuf bytes.Buffer
	_ = binary.Write(&sfBuf, binary.BigEndian, uint32(0))
	_ = binary.Write(&sfBuf, binary.BigEndian, uint32(0))
	_ = binary.Write(&sfBuf, binary.BigEndian, uint32(22))
	_ = binary.Write(&sfBuf, binary.BigEndian, uint32(0))
	sfBuf.Write([]byte{0, 0, 0, 0}) // little-endian + reserved
	_ = binary.Write(&sfBuf, binary.BigEndian, uint32(len(metaBytes)))
	_ = binary.Write(&sfBuf, binary.BigEndian, int64(sfSize))
	_ = binary.Write(&sfBuf, binary.BigEndian, int64(dataOffset))
	_ = binary.Write(&sfBuf, binary.BigEndian, int64(0))
	sfBuf.Write(metaBytes)
	if rem := sfBuf.Len() % 16; rem != 0 {
		sfBuf.Write(make([]byte, 16-rem))
	}
	sfBuf.Write(objData)
	sfBytes := sfBuf.Bytes()

	// Compress sfBytes with LZ4 block.
	var c lz4.Compressor
	compData := make([]byte, lz4.CompressBlockBound(len(sfBytes)))
	n, err := c.CompressBlock(sfBytes, compData)
	if err != nil || n == 0 {
		t.Fatalf("lz4 compress failed: n=%d err=%v", n, err)
	}
	compData = compData[:n]

	// Build BlocksInfo (uncompressed, at end of bundle).
	var bi bytes.Buffer
	bi.Write(make([]byte, 16))
	_ = binary.Write(&bi, binary.BigEndian, int32(1))
	_ = binary.Write(&bi, binary.BigEndian, uint32(len(sfBytes)))
	_ = binary.Write(&bi, binary.BigEndian, uint32(len(compData)))
	_ = binary.Write(&bi, binary.BigEndian, uint16(unityfs.CompressionLZ4)|0x40)
	_ = binary.Write(&bi, binary.BigEndian, int32(1))
	_ = binary.Write(&bi, binary.BigEndian, int64(0))
	_ = binary.Write(&bi, binary.BigEndian, int64(len(sfBytes)))
	_ = binary.Write(&bi, binary.BigEndian, unityfs.DirectoryFlagSerializedFile)
	bi.WriteString("CAB-teststory\x00")
	biBytes := bi.Bytes()

	flags := uint32(unityfs.ArchiveFlagBlocksAndDirectoryInfoCombined | unityfs.ArchiveFlagBlocksInfoAtTheEnd)
	var out bytes.Buffer
	out.WriteString("UnityFS\x00")
	_ = binary.Write(&out, binary.BigEndian, uint32(6))
	out.WriteString("5.x.x\x00")
	out.WriteString("2022.3.62f2\x00")
	sizePos := out.Len()
	_ = binary.Write(&out, binary.BigEndian, int64(0))
	_ = binary.Write(&out, binary.BigEndian, uint32(len(biBytes)))
	_ = binary.Write(&out, binary.BigEndian, uint32(len(biBytes)))
	_ = binary.Write(&out, binary.BigEndian, flags)
	out.Write(compData)
	out.Write(biBytes)

	raw := out.Bytes()
	binary.BigEndian.PutUint64(raw[sizePos:sizePos+8], uint64(len(raw)))
	if len(raw) <= umabundle.HeaderPlaintextSize {
		t.Fatalf("synthetic bundle too short (%d bytes), must exceed 256 bytes", len(raw))
	}
	return raw
}

func TestLoaderDownloadPreDecryptCacheAndParse(t *testing.T) {
	const (
		encBundleName = "story/data/09/0001/storytimeline_090001001"
		rawBundleName = "announce/test_unencrypted"
	)
	encKeySigned := int64(-5104767304539619447)
	encKey := uint64(encKeySigned)

	encPlainBundle := buildSyntheticUnityFS(t, "story_txt", strings.Repeat("Encrypted Uma Musume Story! ", 40))
	encWireBundle := umabundle.Decrypt(encPlainBundle, encKey) // XOR is symmetric

	// Sanity check: encrypted bundle fails direct unityfs.Parse, while NewReader succeeds.
	if _, err := unityfs.Parse(encWireBundle); err == nil {
		t.Fatalf("expected encrypted bundle to fail direct unityfs.Parse")
	}
	if _, err := unityfs.ParseReader(umabundle.NewReader(bytes.NewReader(encWireBundle), encKey)); err != nil {
		t.Fatalf("expected unityfs.ParseReader(umabundle.NewReader) to succeed: %v", err)
	}

	unencBundle := buildSyntheticUnityFS(t, "plain_txt", strings.Repeat("Unencrypted Bundle Content! ", 40))

	encChecksum := int64(111111111)
	unencChecksum := int64(222222222)
	encHash := umaclient.CalHName(encChecksum, int64(len(encWireBundle)), encBundleName)
	unencHash := umaclient.CalHName(unencChecksum, int64(len(unencBundle)), rawBundleName)

	// Create temporary manifest.db.
	dbPath := filepath.Join(t.TempDir(), "manifest.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open test sqlite: %v", err)
	}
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
		INSERT INTO manifest_entries (name, manifest_type, length_windows, checksum_windows, encryption_key_windows)
		VALUES (?, 'story', ?, ?, ?), (?, 'announce', ?, ?, 0);
	`, encBundleName, len(encWireBundle), encChecksum, encKeySigned,
		rawBundleName, len(unencBundle), unencChecksum)
	if err != nil {
		t.Fatalf("seed manifest_entries: %v", err)
	}
	_ = db.Close()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/resources/Windows/assetbundles/" + encHash[:2] + "/" + encHash:
			_, _ = w.Write(encWireBundle)
		case "/resources/Windows/assetbundles/" + unencHash[:2] + "/" + unencHash:
			_, _ = w.Write(unencBundle)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cacheDir := filepath.Join(t.TempDir(), "dat")
	t.Setenv(umabundle.EnvDownloadBundlePath, cacheDir)
	t.Setenv(umabundle.EnvManifestDBPath, dbPath)

	dl := umaclient.NewAssetDownloader(
		umaclient.WithResourceURL(srv.URL),
		umaclient.WithDownloadHTTPClient(srv.Client()),
	)
	loader := umabundle.NewLoader(umabundle.WithDownloader(dl))

	// 1. Offline mode on cold cache must return ErrCacheMiss without hitting HTTP.
	offlineLoader := umabundle.NewLoader(
		umabundle.WithDownloader(dl),
		umabundle.WithAutoDownload(false),
	)
	if _, _, err := offlineLoader.LoadBundle(context.Background(), encBundleName); !errors.Is(err, umabundle.ErrCacheMiss) {
		t.Fatalf("expected ErrCacheMiss with auto-download disabled, got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP hits in offline mode, got %d", hits.Load())
	}

	// 2. First LoadBundle on encrypted asset: downloads, decrypts, saves pre-decrypted file to <cacheDir>/<h[:2]>/<h>.
	bundle, asset, err := loader.LoadBundle(context.Background(), encBundleName)
	if err != nil {
		t.Fatalf("LoadBundle(encrypted) first call: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 HTTP hit on cache miss, got %d", hits.Load())
	}
	if asset.HashName != encHash || asset.EncryptionKey != encKey {
		t.Fatalf("unexpected resolved asset: %+v", asset)
	}

	cachedPath := filepath.Join(cacheDir, encHash[:2], encHash)
	diskBytes, err := os.ReadFile(cachedPath)
	if err != nil {
		t.Fatalf("expected cached file at %q: %v", cachedPath, err)
	}
	if !bytes.Equal(diskBytes, encPlainBundle) {
		t.Fatalf("cached file on disk is not pre-decrypted plaintext")
	}
	// Cached file MUST be directly parseable by unityfs.ParseFile without decryption!
	directParsed, err := unityfs.ParseFile(cachedPath)
	if err != nil {
		t.Fatalf("unityfs.ParseFile(cached pre-decrypted file) failed: %v", err)
	}
	if len(directParsed.SerializedFiles()) != 1 {
		t.Fatalf("expected 1 serialized file from direct ParseFile, got %d", len(directParsed.SerializedFiles()))
	}

	obj, ok := bundle.SerializedFiles()[0].Object(101)
	if !ok {
		t.Fatalf("object 101 missing")
	}
	txt, err := unityfs.ParseTextAsset(obj)
	if err != nil || txt.Name != "story_txt" || !strings.HasPrefix(txt.Text(), "Encrypted Uma Musume Story!") {
		t.Fatalf("unexpected decoded TextAsset: %+v err=%v", txt, err)
	}

	// 3. Shut down HTTP server and verify second LoadBundle hits disk cache with 0 network calls!
	srv.Close()
	bundle2, _, err := loader.LoadBundle(context.Background(), encBundleName)
	if err != nil {
		t.Fatalf("LoadBundle(encrypted) cache hit failed: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected still 1 HTTP hit after cache hit, got %d", hits.Load())
	}
	obj2, _ := bundle2.SerializedFiles()[0].Object(101)
	txt2, err := unityfs.ParseTextAsset(obj2)
	if err != nil || txt2.Text() != txt.Text() {
		t.Fatalf("cache hit decoded mismatch: %v", err)
	}
}
