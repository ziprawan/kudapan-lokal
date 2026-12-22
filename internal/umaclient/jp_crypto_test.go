package umaclient

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/pierrec/lz4/v4"
	"github.com/vmihailenco/msgpack/v5"

	"kudapan_lokal/internal/savedata"
)

func mustDecodeHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("hex.DecodeString(%q): %v", s, err)
	}
	return b
}

// TestJPSection7SyntheticVector verifies bit-exact compliance with every
// intermediate and final value in docs/JP_ROOT_MANIFEST_SPEC.md Section 7.
func TestJPSection7SyntheticVector(t *testing.T) {
	pubSlice := mustDecodeHex(t, "7db3ffcff1124fe569fc84f28c032b6375348d1c3dbadbdcf2f25d0b04b7dd86")
	tailSlice := mustDecodeHex(t, "2e0826bc4cd8ca10575758e92d2cbc41b8ba3b39")
	seedSlice := mustDecodeHex(t, "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")

	var pubKey [32]byte
	var tail20 [20]byte
	var seed [32]byte
	copy(pubKey[:], pubSlice)
	copy(tail20[:], tailSlice)
	copy(seed[:], seedSlice)

	const udidStr = "01234567-89ab-4cde-8f01-23456789abcd"
	udid, err := uuid.Parse(udidStr)
	if err != nil {
		t.Fatalf("uuid.Parse: %v", err)
	}

	// 1. SID
	sid := ComputeJPSID("0", udidStr)
	if got := hex.EncodeToString(sid[:]); got != "f03cfccee75fe7060c04bb38390950bd" {
		t.Fatalf("sid = %s, want f03cfccee75fe7060c04bb38390950bd", got)
	}

	// 2. MsgPack body_mp (331 bytes)
	reqBody := JPRequestCommon{
		ViewerID:           0,
		Device:             2,
		DeviceID:           "00112233445566778899aabbccddeeff",
		DeviceName:         "Google Pixel 8",
		GraphicsDeviceName: "Mali-G715",
		IPAddress:          "192.168.1.42",
		PlatformOSVersion:  "Android OS 14 / API-34 (UQ1A.240205.004/11269751)",
		Carrier:            "",
		Keychain:           0,
		Locale:             "JPN",
		ButtonInfo:         "",
	}
	bodyMP, err := marshalJPBody(reqBody)
	if err != nil {
		t.Fatalf("marshalJPBody: %v", err)
	}
	const wantBodyMPHex = "8fa97669657765725f696400a664657669636502a96465766963655f6964d9203030313132323333343435353636373738383939616162626363646465656666ab6465766963655f6e616d65ae476f6f676c6520506978656c2038b467726170686963735f6465766963655f6e616d65a94d616c692d47373135aa69705f61646472657373ac3139322e3136382e312e3432b3706c6174666f726d5f6f735f76657273696f6ed931416e64726f6964204f53203134202f204150492d33342028555131412e3234303230352e3030342f313132363937353129a763617272696572a0a86b6579636861696e00a66c6f63616c65a34a504eab627574746f6e5f696e666fa0ad646d6d5f7669657765725f6964c0b1646d6d5f6f6e6574696d655f746f6b656ec0a8737465616d5f6964c0b9737465616d5f73657373696f6e5f617574685f7469636b6574c0"
	if len(bodyMP) != 331 {
		t.Fatalf("len(body_mp) = %d, want 331", len(bodyMP))
	}
	if got := hex.EncodeToString(bodyMP); got != wantBodyMPHex {
		t.Fatalf("body_mp mismatch:\ngot:  %s\nwant: %s", got, wantBodyMPHex)
	}

	// 3. SealJPRequest
	sealed, err := SealJPRequest(pubKey, tail20, sid, udid, seed, bodyMP)
	if err != nil {
		t.Fatalf("SealJPRequest: %v", err)
	}
	if len(sealed.Wire) != 419 {
		t.Fatalf("len(wire) = %d, want 419", len(sealed.Wire))
	}
	if got := hex.EncodeToString(sealed.Wire[:4]); got != "9f010000" {
		t.Fatalf("len_le4 = %s, want 9f010000", got)
	}
	if got := hex.EncodeToString(sealed.ECExport[:]); got != "01313c887428b703041052763e30e88545d4fadbe5296c704cc79a9d67142d6c" {
		t.Fatalf("ec_export = %s", got)
	}
	if got := hex.EncodeToString(sealed.SBox[:]); got != "4f864d281536349ad732a18f022ad57f8acedf2f163c2b2c37b8232d1951d53f" {
		t.Fatalf("sbox = %s", got)
	}
	if got := hex.EncodeToString(sealed.CTRHeader[:]); got != "52082a10cb1d2e5627fc3b2bb757384ecb73062370f3bf09386bec79c466312900ea7e34" {
		t.Fatalf("ctr_header = %s", got)
	}
	if got := hex.EncodeToString(sealed.GCMTag[:]); got != "25fa1291c76d3eb8952f23204f3be208" {
		t.Fatalf("gcm_tag = %s", got)
	}
	if got := hex.EncodeToString(sealed.Ciphertext[:16]); got != "33fef65c1fb80bf0c4416dbe3f8cce2a" {
		t.Fatalf("ct[:16] = %s", got)
	}

	// 4. OpenJPReply on the 430-byte synthetic sealed reply
	const replyB64 = "AAAAABAREhMUFRYXGBkaGxwdHh/MKWKWqPSB0mScdZYz/nbugBTF9Qzh636TBxIV/qQdGKJ1HbNzmnamsDm/6o2d5gndWWw8/nJc7RCrcZuFXrsddbflAQnAE17vrigY8RE78GE1FCLXkAr/JPEVLHgg95N9/VapaNCu+dBSBszE1JQfSBwgqFlLgRYvApIhMuf8sr+jftOLbcFuV9nOwfu+FqRwHdBrrQpQYctO+la0iznGiUr73FLS/mvAnRBe6OoCEe+0iwH8GHqWqZnBayU2Kb3DL+ZSQokryiNTk+TS9n6V+L3SKpIuKrIL94nhi2CMM1Ps2D7ijtprwzzyIFBu8hkLqyZDgn8Q5Fg/3Egb6v9ZFxzPvUTPBJB6dwUS0c4tBU5nwf0/iffLIsDVKKInKlCGblUE27/BRvuAAL0139EkrGstud24rmEZeCVrhKnsO6o5o1WFhHvIImZoAI/7dFzw2oAcdBrd5jyZqeIy7XGibti8Cmu8Em06vro4VZ8N2Jg3nikUbsLcALK5zBj3lGb4ClsfzRE0bKrYmhxUOu5BAQCcF8YsvsrlVw=="
	replyWire, err := base64.StdEncoding.DecodeString(replyB64)
	if err != nil {
		t.Fatalf("base64 decode synthetic reply: %v", err)
	}
	if len(replyWire) != 430 {
		t.Fatalf("len(replyWire) = %d, want 430", len(replyWire))
	}

	mpPlain, err := OpenJPReply(replyWire, sealed.SBox, sid, udid)
	if err != nil {
		t.Fatalf("OpenJPReply: %v", err)
	}

	var decoded struct {
		ResponseCode int `msgpack:"response_code"`
		DataHeaders  struct {
			ServerList struct {
				ResourceServer string `msgpack:"resource_server"`
			} `msgpack:"server_list"`
		} `msgpack:"data_headers"`
		Data struct {
			ResourceVersion string `msgpack:"resource_version"`
		} `msgpack:"data"`
	}
	if err := msgpack.Unmarshal(mpPlain, &decoded); err != nil {
		t.Fatalf("msgpack.Unmarshal reply: %v", err)
	}
	if decoded.ResponseCode != 1 {
		t.Fatalf("response_code = %d, want 1", decoded.ResponseCode)
	}
	if decoded.DataHeaders.ServerList.ResourceServer != "prd-storage-app-umamusume.akamaized.net/dl/" {
		t.Fatalf("resource_server = %q", decoded.DataHeaders.ServerList.ResourceServer)
	}
	if decoded.Data.ResourceVersion != "10021510:TXjBqNhXf4Q6" {
		t.Fatalf("resource_version = %q", decoded.Data.ResourceVersion)
	}
}

func sealSyntheticJPReply(t *testing.T, sbox [32]byte, sid [16]byte, udid uuid.UUID, mpPlain []byte, compressLZ4 bool) []byte {
	t.Helper()
	var outSize uint32
	payload := mpPlain
	if compressLZ4 {
		outSize = uint32(len(mpPlain))
		dst := make([]byte, lz4.CompressBlockBound(len(mpPlain)))
		n, err := lz4.CompressBlock(mpPlain, dst, nil)
		if err != nil || n == 0 {
			t.Fatalf("lz4.CompressBlock failed: n=%d err=%v", n, err)
		}
		payload = dst[:n]
	}

	keyInput := append(append(append([]byte(nil), sbox[:]...), sid[:]...), udid[:]...)
	key := md5.Sum(keyInput)
	aad := append(append([]byte(nil), sid[:]...), udid[:]...)
	iv := []byte{0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18, 0x19, 0x1a, 0x1b, 0x1c, 0x1d, 0x1e, 0x1f}

	block, err := aes.NewCipher(key[:])
	if err != nil {
		t.Fatalf("aes.NewCipher: %v", err)
	}
	gcm, err := cipher.NewGCMWithNonceSize(block, 16)
	if err != nil {
		t.Fatalf("NewGCMWithNonceSize: %v", err)
	}
	sealed := gcm.Seal(nil, iv, payload, aad)
	ct := sealed[:len(sealed)-16]
	tag := sealed[len(sealed)-16:]

	wire := make([]byte, 4+16+16+len(ct))
	binary.LittleEndian.PutUint32(wire[0:4], outSize)
	copy(wire[4:20], iv)
	copy(wire[20:36], tag)
	copy(wire[36:], ct)
	return wire
}

func TestOpenJPReplyLZ4BlockCompressed(t *testing.T) {
	var sbox [32]byte
	for i := range sbox {
		sbox[i] = byte(i + 1)
	}
	udid := uuid.MustParse("01234567-89ab-4cde-8f01-23456789abcd")
	sid := ComputeJPSID("0", udid.String())

	// Highly compressible repeated map payload so LZ4 block actually compresses.
	orig := map[string]any{
		"response_code": 1,
		"data": map[string]any{
			"resource_version": "10021510:TXjBqNhXf4Q6",
			"padding":          "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		},
	}
	mpPlain, err := msgpack.Marshal(orig)
	if err != nil {
		t.Fatalf("msgpack.Marshal: %v", err)
	}

	replyWire := sealSyntheticJPReply(t, sbox, sid, udid, mpPlain, true)
	got, err := OpenJPReply(replyWire, sbox, sid, udid)
	if err != nil {
		t.Fatalf("OpenJPReply(LZ4) error = %v", err)
	}
	if !bytes.Equal(got, mpPlain) {
		t.Fatalf("decrypted LZ4 payload mismatch: got %d bytes, want %d bytes", len(got), len(mpPlain))
	}
}

func TestJPClientGzippedHTTPAndPinnedAppVer(t *testing.T) {
	pubSlice := mustDecodeHex(t, "7db3ffcff1124fe569fc84f28c032b6375348d1c3dbadbdcf2f25d0b04b7dd86")
	tailSlice := mustDecodeHex(t, "2e0826bc4cd8ca10575758e92d2cbc41b8ba3b39")
	seedSlice := mustDecodeHex(t, "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")

	var cfg JPConfig
	copy(cfg.PubKey[:], pubSlice)
	copy(cfg.Tail20[:], tailSlice)
	cfg.AppVer = "2.33.2"
	cfg.Device = 2
	cfg.DeviceSubType = 1

	var seed [32]byte
	copy(seed[:], seedSlice)

	const udidStr = "01234567-89ab-4cde-8f01-23456789abcd"
	udid := uuid.MustParse(udidStr)
	sid := ComputeJPSID("0", udidStr)

	// Pre-compute expected sbox for the mock server reply.
	reqPayload := JPRequestCommon{
		ViewerID:           0,
		Device:             2,
		DeviceID:           "00112233445566778899aabbccddeeff",
		DeviceName:         "Google Pixel 8",
		GraphicsDeviceName: "Mali-G715",
		IPAddress:          "192.168.1.42",
		PlatformOSVersion:  "Android OS 14 / API-34 (UQ1A.240205.004/11269751)",
		Locale:             "JPN",
	}
	bodyMP, _ := marshalJPBody(reqPayload)
	expectedSealed, err := SealJPRequest(cfg.PubKey, cfg.Tail20, sid, udid, seed, bodyMP)
	if err != nil {
		t.Fatalf("SealJPRequest: %v", err)
	}

	replyObj := map[string]any{
		"response_code": 1,
		"data": map[string]any{
			"resource_version": "10021511:TXjBqNhXf4Q6",
		},
	}
	replyMP, _ := msgpack.Marshal(replyObj)
	replyWire := sealSyntheticJPReply(t, expectedSealed.SBox, sid, udid, replyMP, true)
	replyB64 := base64.StdEncoding.EncodeToString(replyWire)

	var seenAppVer, seenDevice, seenSubType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAppVer = r.Header.Get("APP-VER")
		seenDevice = r.Header.Get("Device")
		seenSubType = r.Header.Get("Device-SubType")

		var gzBuf bytes.Buffer
		gw := gzip.NewWriter(&gzBuf)
		_, _ = gw.Write([]byte(replyB64))
		_ = gw.Close()
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(gzBuf.Bytes())
	}))
	defer srv.Close()

	// Intentionally set a DIFFERENT AppVer in savedata store to verify JPClient ignores it and uses cfg.AppVer!
	store, err := savedata.NewMemory(savedata.Data{
		AppVer:   "9.99.9",
		ResVer:   savedata.DefaultJPResVer,
		ViewerID: "0",
		UDID:     udidStr,
	})
	if err != nil {
		t.Fatalf("savedata.NewMemory: %v", err)
	}

	client, err := NewJP(store, cfg,
		WithJPBaseURL(srv.URL),
		WithJPHTTPClient(srv.Client()),
		WithJPSeedSource(func() ([32]byte, error) { return seed, nil }),
	)
	if err != nil {
		t.Fatalf("NewJP: %v", err)
	}

	var resp struct {
		ResponseCode int `msgpack:"response_code"`
		Data         struct {
			ResourceVersion string `msgpack:"resource_version"`
		} `msgpack:"data"`
	}
	if err := client.CallInto(context.Background(), "tool/get_pre_download_resource_version", reqPayload, &resp); err != nil {
		t.Fatalf("CallInto: %v", err)
	}
	if seenAppVer != "2.33.2" {
		t.Errorf("APP-VER header = %q, want 2.33.2 (pinned from JPConfig)", seenAppVer)
	}
	if seenDevice != "2" || seenSubType != "1" {
		t.Errorf("Device/SubType = %q/%q, want 2/1", seenDevice, seenSubType)
	}
	if resp.Data.ResourceVersion != "10021511:TXjBqNhXf4Q6" {
		t.Errorf("ResourceVersion = %q, want 10021511:TXjBqNhXf4Q6", resp.Data.ResourceVersion)
	}
}

func TestParseJPConfig(t *testing.T) {
	validPub := "7db3ffcff1124fe569fc84f28c032b6375348d1c3dbadbdcf2f25d0b04b7dd86"
	validTail := "2e0826bc4cd8ca10575758e92d2cbc41b8ba3b39"

	// All empty -> disabled cleanly.
	cfg, enabled, err := ParseJPConfig("", "", "", "", "")
	if err != nil || enabled || cfg != nil {
		t.Fatalf("empty ParseJPConfig = (%v, %v, %v), want (nil, false, nil)", cfg, enabled, err)
	}

	// Partial -> fail fast.
	if _, _, err := ParseJPConfig(validPub, "", "2.33.2", "", ""); err == nil {
		t.Error("expected error for missing JP_TAIL20")
	}
	if _, _, err := ParseJPConfig(validPub, validTail, "", "", ""); err == nil {
		t.Error("expected error for missing JP_APP_VER")
	}

	// Malformed hex / wrong lengths -> fail fast.
	if _, _, err := ParseJPConfig("zzzz", validTail, "2.33.2", "", ""); err == nil {
		t.Error("expected error for invalid JP_PUBKEY hex")
	}
	if _, _, err := ParseJPConfig("deadbeef", validTail, "2.33.2", "", ""); err == nil {
		t.Error("expected error for short JP_PUBKEY")
	}
	if _, _, err := ParseJPConfig(validPub, "deadbeef", "2.33.2", "", ""); err == nil {
		t.Error("expected error for short JP_TAIL20")
	}
	if _, _, err := ParseJPConfig(validPub, validTail, "2.33.2", "0", ""); err == nil {
		t.Error("expected error for invalid JP_DEVICE")
	}

	// Valid -> enabled with defaults.
	cfg, enabled, err = ParseJPConfig(validPub, validTail, "2.33.2", "", "")
	if err != nil || !enabled || cfg == nil {
		t.Fatalf("valid ParseJPConfig = (%v, %v, %v)", cfg, enabled, err)
	}
	if cfg.AppVer != "2.33.2" || cfg.Device != DefaultJPDevice || cfg.DeviceSubType != DefaultJPDeviceSubType {
		t.Fatalf("unexpected parsed JPConfig: %+v", cfg)
	}
}

func TestJPLivePreDownloadOptIn(t *testing.T) {
	if os.Getenv("UMA_JP_LIVE_TEST") != "1" {
		t.Skip("set UMA_JP_LIVE_TEST=1 with JP_PUBKEY/JP_TAIL20/JP_APP_VER to run live JP API test")
	}
	cfg, enabled, err := ParseJPConfig(
		os.Getenv("JP_PUBKEY"),
		os.Getenv("JP_TAIL20"),
		os.Getenv("JP_APP_VER"),
		os.Getenv("JP_DEVICE"),
		os.Getenv("JP_DEVICE_SUBTYPE"),
	)
	if err != nil || !enabled {
		t.Fatalf("ParseJPConfig failed: enabled=%v err=%v", enabled, err)
	}
	sf, err := savedata.NewMemoryState()
	if err != nil {
		t.Fatalf("NewMemoryState: %v", err)
	}
	jpStore := sf.ClientStore("jp")
	client, err := NewJP(jpStore, *cfg)
	if err != nil {
		t.Fatalf("NewJP: %v", err)
	}
	udid := uuid.MustParse(jpStore.Data().UDID)
	payload := DefaultJPRequestCommon(0, cfg.Device, udid)
	resp, err := client.Call(context.Background(), "tool/get_pre_download_resource_version", payload)
	if err != nil {
		t.Fatalf("live JP Call failed: %v", err)
	}
	t.Logf("live JP response: %+v", resp)
}
