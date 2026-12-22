package umaclient

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/vmihailenco/msgpack/v5"

	"kudapan_lokal/internal/savedata"
)

const (
	// DefaultJPBaseURL is the Uma Musume JP API base URL.
	DefaultJPBaseURL = "https://api.games.umamusume.jp/umamusume"
	// DefaultJPDevice is the default JP Device header value (2 = Android).
	DefaultJPDevice = 2
	// DefaultJPDeviceSubType is the default JP Device-SubType header value (1 = Normal).
	DefaultJPDeviceSubType = 1
)

// JPConfig holds the manually supplied JP Coneshell 0x74 build parameters loaded from .env.
// No default values exist for PubKey, Tail20, or AppVer.
type JPConfig struct {
	PubKey        [JPPubKeySize]byte
	Tail20        [JPTail20Size]byte
	AppVer        string
	Device        int
	DeviceSubType int
}

// ParseJPConfig validates JP Coneshell parameters from environment strings.
// If pubKeyHex, tail20Hex, and appVer are all empty, it returns (nil, false, nil)
// indicating JP support is disabled. If partially configured or malformed, it
// returns a descriptive error so startup fails fast.
func ParseJPConfig(pubKeyHex, tail20Hex, appVer, deviceRaw, subTypeRaw string) (*JPConfig, bool, error) {
	pubKeyHex = strings.TrimSpace(pubKeyHex)
	tail20Hex = strings.TrimSpace(tail20Hex)
	appVer = strings.TrimSpace(appVer)
	deviceRaw = strings.TrimSpace(deviceRaw)
	subTypeRaw = strings.TrimSpace(subTypeRaw)

	if pubKeyHex == "" && tail20Hex == "" && appVer == "" {
		return nil, false, nil
	}

	var missing []string
	if pubKeyHex == "" {
		missing = append(missing, "JP_PUBKEY")
	}
	if tail20Hex == "" {
		missing = append(missing, "JP_TAIL20")
	}
	if appVer == "" {
		missing = append(missing, "JP_APP_VER")
	}
	if len(missing) > 0 {
		return nil, false, fmt.Errorf("incomplete JP Coneshell configuration: missing %s", strings.Join(missing, ", "))
	}

	pubBytes, err := hex.DecodeString(pubKeyHex)
	if err != nil {
		return nil, false, fmt.Errorf("invalid JP_PUBKEY hex: %w", err)
	}
	if len(pubBytes) != JPPubKeySize {
		return nil, false, fmt.Errorf("invalid JP_PUBKEY length: got %d bytes, want %d bytes (64 hex chars)", len(pubBytes), JPPubKeySize)
	}

	tailBytes, err := hex.DecodeString(tail20Hex)
	if err != nil {
		return nil, false, fmt.Errorf("invalid JP_TAIL20 hex: %w", err)
	}
	if len(tailBytes) != JPTail20Size {
		return nil, false, fmt.Errorf("invalid JP_TAIL20 length: got %d bytes, want %d bytes (40 hex chars)", len(tailBytes), JPTail20Size)
	}

	device := DefaultJPDevice
	if deviceRaw != "" {
		v, err := strconv.Atoi(deviceRaw)
		if err != nil || v <= 0 {
			return nil, false, fmt.Errorf("invalid JP_DEVICE %q: must be a positive integer", deviceRaw)
		}
		device = v
	}

	subType := DefaultJPDeviceSubType
	if subTypeRaw != "" {
		v, err := strconv.Atoi(subTypeRaw)
		if err != nil || v <= 0 {
			return nil, false, fmt.Errorf("invalid JP_DEVICE_SUBTYPE %q: must be a positive integer", subTypeRaw)
		}
		subType = v
	}

	cfg := &JPConfig{
		AppVer:        appVer,
		Device:        device,
		DeviceSubType: subType,
	}
	copy(cfg.PubKey[:], pubBytes)
	copy(cfg.Tail20[:], tailBytes)
	return cfg, true, nil
}

// JPRequestCommon matches Gallop.RequestCommon for JP tool/get_pre_download_resource_version
// in the exact 15-field MsgPack order documented in docs/JP_ROOT_MANIFEST_SPEC.md.
type JPRequestCommon struct {
	ViewerID               int64   `msgpack:"viewer_id"`
	Device                 int     `msgpack:"device"`
	DeviceID               string  `msgpack:"device_id"`
	DeviceName             string  `msgpack:"device_name"`
	GraphicsDeviceName     string  `msgpack:"graphics_device_name"`
	IPAddress              string  `msgpack:"ip_address"`
	PlatformOSVersion      string  `msgpack:"platform_os_version"`
	Carrier                string  `msgpack:"carrier"`
	Keychain               int     `msgpack:"keychain"`
	Locale                 string  `msgpack:"locale"`
	ButtonInfo             string  `msgpack:"button_info"`
	DMMViewerID            *string `msgpack:"dmm_viewer_id"`
	DMMOnetimeToken        *string `msgpack:"dmm_onetime_token"`
	SteamID                *string `msgpack:"steam_id"`
	SteamSessionAuthTicket *string `msgpack:"steam_session_auth_ticket"`
}

// DefaultJPRequestCommon constructs a default unauthenticated JP RequestCommon payload,
// deriving a 32-character lowercase hex device_id from udid.
func DefaultJPRequestCommon(viewerID int64, device int, udid uuid.UUID) JPRequestCommon {
	if device <= 0 {
		device = DefaultJPDevice
	}
	return JPRequestCommon{
		ViewerID:           viewerID,
		Device:             device,
		DeviceID:           hex.EncodeToString(udid[:]),
		DeviceName:         "Google Pixel 8",
		GraphicsDeviceName: "Mali-G715",
		IPAddress:          "192.168.1.42",
		PlatformOSVersion:  "Android OS 14 / API-34 (UQ1A.240205.004/11269751)",
		Carrier:            "",
		Keychain:           0,
		Locale:             "JPN",
		ButtonInfo:         "",
	}
}

// JPClient sends Coneshell 0x74 (BOUNDARY) MessagePack POST requests to the JP
// Uma Musume API. Its APP-VER header is strictly pinned to JPConfig.AppVer from .env.
type JPClient struct {
	store        *savedata.Store
	cfg          JPConfig
	baseURL      string
	httpClient   *http.Client
	userAgent    string
	unityVersion string
	seedSource   func() ([32]byte, error)
}

// JPOption configures a JPClient instance.
type JPOption func(*JPClient)

// WithJPBaseURL overrides the JP API base URL.
func WithJPBaseURL(baseURL string) JPOption {
	return func(c *JPClient) {
		if trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/"); trimmed != "" {
			c.baseURL = trimmed
		}
	}
}

// WithJPHTTPClient overrides the underlying *http.Client for JPClient.
func WithJPHTTPClient(hc *http.Client) JPOption {
	return func(c *JPClient) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithJPUserAgent overrides the User-Agent header for JPClient.
func WithJPUserAgent(ua string) JPOption {
	return func(c *JPClient) {
		if strings.TrimSpace(ua) != "" {
			c.userAgent = ua
		}
	}
}

// WithJPUnityVersion overrides the X-Unity-Version header for JPClient.
func WithJPUnityVersion(version string) JPOption {
	return func(c *JPClient) {
		if strings.TrimSpace(version) != "" {
			c.unityVersion = version
		}
	}
}

// WithJPSeedSource overrides the 32-byte per-request random seed generator (for deterministic tests).
func WithJPSeedSource(fn func() ([32]byte, error)) JPOption {
	return func(c *JPClient) {
		if fn != nil {
			c.seedSource = fn
		}
	}
}

// NewJP constructs a JPClient backed by store and cfg.
func NewJP(store *savedata.Store, cfg JPConfig, opts ...JPOption) (*JPClient, error) {
	if store == nil {
		return nil, errors.New("savedata store cannot be nil")
	}
	if strings.TrimSpace(cfg.AppVer) == "" {
		return nil, errors.New("jp config app_ver cannot be empty")
	}
	if cfg.Device <= 0 {
		cfg.Device = DefaultJPDevice
	}
	if cfg.DeviceSubType <= 0 {
		cfg.DeviceSubType = DefaultJPDeviceSubType
	}

	c := &JPClient{
		store:        store,
		cfg:          cfg,
		baseURL:      DefaultJPBaseURL,
		httpClient:   &http.Client{Timeout: 30 * time.Second},
		userAgent:    DefaultUserAgent,
		unityVersion: DefaultUnityVersion,
		seedSource: func() ([32]byte, error) {
			var seed [32]byte
			_, err := rand.Read(seed[:])
			return seed, err
		},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c, nil
}

// Config returns a copy of the immutable JPConfig used by this client.
func (c *JPClient) Config() JPConfig {
	return c.cfg
}

// Call invokes function on the JP API and decodes the decrypted MessagePack response into map[string]any.
func (c *JPClient) Call(ctx context.Context, function string, payload any, reqOpts ...RequestOption) (map[string]any, error) {
	mpBytes, err := c.doCall(ctx, function, payload, reqOpts...)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := msgpack.Unmarshal(mpBytes, &out); err != nil {
		return nil, fmt.Errorf("unmarshal jp msgpack response from %q: %w", function, err)
	}
	return out, nil
}

// CallInto invokes function on the JP API and decodes the decrypted MessagePack response into dst.
func (c *JPClient) CallInto(ctx context.Context, function string, payload any, dst any, reqOpts ...RequestOption) error {
	mpBytes, err := c.doCall(ctx, function, payload, reqOpts...)
	if err != nil {
		return err
	}
	if err := msgpack.Unmarshal(mpBytes, dst); err != nil {
		return fmt.Errorf("unmarshal jp msgpack response from %q: %w", function, err)
	}
	return nil
}

// CallRaw invokes function on the JP API and returns the decrypted MessagePack bytes.
func (c *JPClient) CallRaw(ctx context.Context, function string, payload any, reqOpts ...RequestOption) ([]byte, error) {
	return c.doCall(ctx, function, payload, reqOpts...)
}

func (c *JPClient) doCall(ctx context.Context, function string, payload any, reqOpts ...RequestOption) ([]byte, error) {
	fn := strings.TrimLeft(strings.TrimSpace(function), "/")
	if fn == "" {
		return nil, errors.New("api function name cannot be empty")
	}

	var callCfg callConfig
	for _, opt := range reqOpts {
		if opt != nil {
			opt(&callCfg)
		}
	}

	meta := c.store.Data()
	udid, err := uuid.Parse(meta.UDID)
	if err != nil {
		return nil, fmt.Errorf("invalid jp savedata udid %q: %w", meta.UDID, err)
	}

	sidBytes := ComputeJPSID(meta.ViewerID, udid.String())
	if callCfg.sidOverride != nil {
		sidBytes = *callCfg.sidOverride
	}
	sidHex := hex.EncodeToString(sidBytes[:])

	bodyMP, err := marshalJPBody(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal jp msgpack payload for %q: %w", fn, err)
	}

	seed, err := c.seedSource()
	if err != nil {
		return nil, fmt.Errorf("generate jp seed: %w", err)
	}

	sealed, err := SealJPRequest(c.cfg.PubKey, c.cfg.Tail20, sidBytes, udid, seed, bodyMP)
	if err != nil {
		return nil, fmt.Errorf("seal jp request for %q: %w", fn, err)
	}
	encodedBody := base64.StdEncoding.EncodeToString(sealed.Wire)

	endpoint := c.baseURL + "/" + fn
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(encodedBody))
	if err != nil {
		return nil, fmt.Errorf("build jp http request for %q: %w", fn, err)
	}

	// Preserve exact header casing expected by the JP API.
	// APP-VER is strictly pinned to c.cfg.AppVer from .env.
	req.Header["User-Agent"] = []string{c.userAgent}
	req.Header["Accept"] = []string{"*/*"}
	req.Header["Accept-Encoding"] = []string{"deflate, gzip"}
	req.Header["SID"] = []string{sidHex}
	req.Header["APP-VER"] = []string{c.cfg.AppVer}
	req.Header["RES-VER"] = []string{meta.ResVer}
	req.Header["Content-Type"] = []string{ContentTypeMsgPack}
	req.Header["ViewerID"] = []string{meta.ViewerID}
	req.Header["Device"] = []string{strconv.Itoa(c.cfg.Device)}
	req.Header["Device-SubType"] = []string{strconv.Itoa(c.cfg.DeviceSubType)}
	req.Header["X-Unity-Version"] = []string{c.unityVersion}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("execute jp request %q: %w", fn, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read jp response body from %q: %w", fn, err)
	}

	decodedBody, err := decodeHTTPCompressedBody(respBytes, resp.Header.Get("Content-Encoding"))
	if err != nil {
		return nil, fmt.Errorf("decompress jp http body from %q: %w", fn, err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("jp api %q returned HTTP %d: %s", fn, resp.StatusCode, truncateString(string(decodedBody), 512))
	}

	cleanB64 := strings.TrimSpace(string(decodedBody))
	replyWire, err := base64.StdEncoding.DecodeString(cleanB64)
	if err != nil {
		return nil, fmt.Errorf("base64 decode jp reply from %q: %w", fn, err)
	}

	mpBytes, err := OpenJPReply(replyWire, sealed.SBox, sidBytes, udid)
	if err != nil {
		return nil, fmt.Errorf("open jp reply from %q: %w", fn, err)
	}
	return mpBytes, nil
}

func marshalJPBody(payload any) ([]byte, error) {
	var buf bytes.Buffer
	enc := msgpack.NewEncoder(&buf)
	enc.UseCompactInts(true)
	if err := enc.Encode(payload); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decodeHTTPCompressedBody(raw []byte, contentEncoding string) ([]byte, error) {
	ce := strings.ToLower(strings.TrimSpace(contentEncoding))
	// Gzip magic check (0x1f 0x8b) works even if Content-Encoding header is omitted or altered.
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		defer gr.Close()
		return io.ReadAll(io.LimitReader(gr, maxResponseBytes))
	}
	if strings.Contains(ce, "deflate") {
		if zr, err := zlib.NewReader(bytes.NewReader(raw)); err == nil {
			defer zr.Close()
			return io.ReadAll(io.LimitReader(zr, maxResponseBytes))
		}
		fr := flate.NewReader(bytes.NewReader(raw))
		defer fr.Close()
		return io.ReadAll(io.LimitReader(fr, maxResponseBytes))
	}
	return raw, nil
}
