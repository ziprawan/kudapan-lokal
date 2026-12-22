package umaclient

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"kudapan_lokal/internal/server"
)

const (
	// DefaultResourceURL is the default Uma Musume Global CDN base URL.
	DefaultResourceURL = "https://assets-umamusume-en.akamaized.net/dl/vertical"
	// DefaultJPResourceURL is the default Uma Musume JP CDN base URL.
	DefaultJPResourceURL = "https://prd-storage-app-umamusume.akamaized.net/dl"
	// DefaultManifestDBPath is the default SQLite manifest database path.
	DefaultManifestDBPath = "data/en/manifest.db"
	// EnvManifestDBPath is the environment variable naming the SQLite manifest database path.
	EnvManifestDBPath = "MANIFEST_DB_PATH"
	// DefaultMaxDownloadBytes caps single-asset CDN downloads (512 MiB).
	DefaultMaxDownloadBytes int64 = 512 << 20
)

var (
	// ErrAssetNotFound indicates the requested asset name does not exist in manifest_entries.
	ErrAssetNotFound = errors.New("umaclient: manifest asset not found")
	// ErrUnknownManifestType indicates manifest_type has no configured CDN resource endpoint.
	ErrUnknownManifestType = errors.New("umaclient: unknown manifest_type endpoint")
	// ErrWindowsAssetMissing indicates the manifest row exists but has no Windows platform entry.
	ErrWindowsAssetMissing = errors.New("umaclient: windows asset metadata missing in manifest")
)

// ResourceURLForServer returns the default CDN base URL for srv.
func ResourceURLForServer(srv server.ID) string {
	if srv == server.JP {
		return DefaultJPResourceURL
	}
	return DefaultResourceURL
}

var defaultAssetEndpoints = map[string]string{
	"_3d_cutt":       "/Windows/assetbundles",
	"all":            "/Windows/assetbundles",
	"announce":       "/Windows/assetbundles",
	"atlas":          "/Windows/assetbundles",
	"bg":             "/Windows/assetbundles",
	"campaign":       "/Windows/assetbundles",
	"challengematch": "/Windows/assetbundles",
	"chara":          "/Windows/assetbundles",
	"collectevent":   "/Windows/assetbundles",
	"font":           "/Generic",
	"gacha":          "/Windows/assetbundles",
	"gachaselect":    "/Windows/assetbundles",
	"guide":          "/Windows/assetbundles",
	"heroes":         "/Windows/assetbundles",
	"home":           "/Windows/assetbundles",
	"imageeffect":    "/Windows/assetbundles",
	"item":           "/Windows/assetbundles",
	"lipsync":        "/Windows/assetbundles",
	"live":           "/Windows/assetbundles",
	"loginbonus":     "/Windows/assetbundles",
	"manifest":       "/Manifest",
	"manifest2":      "/Manifest",
	"manifest3":      "/Manifest",
	"mapevent":       "/Windows/assetbundles",
	"master":         "/Generic",
	"minigame":       "/Windows/assetbundles",
	"mob":            "/Windows/assetbundles",
	"movie":          "/Generic",
	"outgame":        "/Windows/assetbundles",
	"paddock":        "/Windows/assetbundles",
	"race":           "/Windows/assetbundles",
	"ratingrace":     "/Windows/assetbundles",
	"shader":         "/Windows/assetbundles",
	"single":         "/Windows/assetbundles",
	"sound":          "/Generic",
	"story":          "/Windows/assetbundles",
	"storyevent":     "/Windows/assetbundles",
	"supportcard":    "/Windows/assetbundles",
	"teambuilding":   "/Windows/assetbundles",
	"transferevent":  "/Windows/assetbundles",
	"uianimation":    "/Windows/assetbundles",
}

func canonicalAssetPlatform(platform string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "windows":
		return "Windows", true
	case "android":
		return "Android", true
	case "ios":
		return "iOS", true
	default:
		return "", false
	}
}

// AssetEndpoint returns the Windows CDN endpoint sub-path (e.g. "/Windows/assetbundles",
// "/Generic", "/Manifest") for manifestType.
func AssetEndpoint(manifestType string) (string, bool) {
	ep, ok := defaultAssetEndpoints[strings.TrimSpace(manifestType)]
	return ep, ok
}

// AssetEndpointForPlatform returns the CDN endpoint sub-path for platform
// ("Windows", "Android", or "iOS") and manifestType.
func AssetEndpointForPlatform(platform, manifestType string) (string, bool) {
	ep, ok := defaultAssetEndpoints[strings.TrimSpace(manifestType)]
	if !ok {
		return "", false
	}
	if ep == "/Generic" || ep == "/Manifest" {
		return ep, true
	}
	canon, valid := canonicalAssetPlatform(platform)
	if !valid {
		return "", false
	}
	return "/" + canon + "/assetbundles", true
}

// BuildAssetURL constructs the Windows CDN download URL for a manifest asset:
// <resourceURL>/resources/<endpoint>/<hash[:2]>/<hash>.
func BuildAssetURL(resourceURL, manifestType, hashName string) (string, error) {
	ep, ok := AssetEndpoint(manifestType)
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrUnknownManifestType, manifestType)
	}
	return buildAssetURLWithEndpoint(resourceURL, ep, hashName)
}

// BuildAssetURLForPlatform constructs the platform-specific CDN download URL
// for a manifest asset: <resourceURL>/resources/<endpoint>/<hash[:2]>/<hash>.
func BuildAssetURLForPlatform(resourceURL, platform, manifestType, hashName string) (string, error) {
	ep, ok := AssetEndpointForPlatform(platform, manifestType)
	if !ok {
		return "", fmt.Errorf("%w: platform=%q manifest_type=%q", ErrUnknownManifestType, platform, manifestType)
	}
	return buildAssetURLWithEndpoint(resourceURL, ep, hashName)
}

// BuildAssetURLWithEndpoint constructs a CDN download URL using an explicit endpoint sub-path
// (e.g. "/Android/assetbundles", "/Generic", "/Manifest").
func BuildAssetURLWithEndpoint(resourceURL, endpoint, hashName string) (string, error) {
	return buildAssetURLWithEndpoint(resourceURL, endpoint, hashName)
}

func buildAssetURLWithEndpoint(resourceURL, endpoint, hashName string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(resourceURL), "/")
	if base == "" {
		base = DefaultResourceURL
	}
	ep := strings.Trim(strings.TrimSpace(endpoint), "/")
	if ep == "" {
		return "", fmt.Errorf("%w: empty endpoint", ErrUnknownManifestType)
	}
	h := strings.TrimSpace(hashName)
	if len(h) < 2 {
		return "", fmt.Errorf("invalid hashname %q: must be at least 2 characters", hashName)
	}
	return fmt.Sprintf("%s/resources/%s/%s/%s", base, ep, h[:2], h), nil
}

// ManifestAsset describes a resolved Windows asset entry from manifest_entries
// together with its computed CDN hashname and download URL.
type ManifestAsset struct {
	Name          string
	ManifestType  string
	Length        int64
	Checksum      int64
	EncryptionKey uint64
	HashName      string
	URL           string
}

// AssetDownloader resolves Windows manifest entries from MANIFEST_DB_PATH and
// downloads raw CDN payloads via HTTP GET.
type AssetDownloader struct {
	resourceURL      string
	manifestDBPath   string
	httpClient       *http.Client
	userAgent        string
	maxDownloadBytes int64
	endpoints        map[string]string
}

// DownloaderOption customizes an AssetDownloader.
type DownloaderOption func(*AssetDownloader)

// WithResourceURL overrides the CDN base URL (default DefaultResourceURL).
func WithResourceURL(rawURL string) DownloaderOption {
	return func(d *AssetDownloader) {
		if trimmed := strings.TrimRight(strings.TrimSpace(rawURL), "/"); trimmed != "" {
			d.resourceURL = trimmed
		}
	}
}

// WithManifestDBPath overrides the SQLite manifest database path
// (otherwise falls back to MANIFEST_DB_PATH env var, then DefaultManifestDBPath).
func WithManifestDBPath(dbPath string) DownloaderOption {
	return func(d *AssetDownloader) {
		if trimmed := strings.TrimSpace(dbPath); trimmed != "" {
			d.manifestDBPath = trimmed
		}
	}
}

// WithDownloadHTTPClient overrides the *http.Client used for CDN downloads.
func WithDownloadHTTPClient(hc *http.Client) DownloaderOption {
	return func(d *AssetDownloader) {
		if hc != nil {
			d.httpClient = hc
		}
	}
}

// WithDownloadUserAgent overrides the User-Agent header sent to the CDN.
func WithDownloadUserAgent(ua string) DownloaderOption {
	return func(d *AssetDownloader) {
		if strings.TrimSpace(ua) != "" {
			d.userAgent = ua
		}
	}
}

// WithAssetEndpointOverrides merges custom manifest_type -> endpoint mappings
// on top of the built-in default endpoint table.
func WithAssetEndpointOverrides(overrides map[string]string) DownloaderOption {
	return func(d *AssetDownloader) {
		for k, v := range overrides {
			key := strings.TrimSpace(k)
			val := strings.TrimSpace(v)
			if key != "" && val != "" {
				d.endpoints[key] = val
			}
		}
	}
}

// WithMaxDownloadBytes overrides the maximum single-asset download byte cap.
func WithMaxDownloadBytes(limit int64) DownloaderOption {
	return func(d *AssetDownloader) {
		if limit > 0 {
			d.maxDownloadBytes = limit
		}
	}
}

// NewAssetDownloader constructs an AssetDownloader for Uma Musume CDN assets.
func NewAssetDownloader(opts ...DownloaderOption) *AssetDownloader {
	endpoints := make(map[string]string, len(defaultAssetEndpoints))
	for k, v := range defaultAssetEndpoints {
		endpoints[k] = v
	}
	d := &AssetDownloader{
		resourceURL:      DefaultResourceURL,
		httpClient:       &http.Client{Timeout: 60 * time.Second},
		userAgent:        DefaultUserAgent,
		maxDownloadBytes: DefaultMaxDownloadBytes,
		endpoints:        endpoints,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(d)
		}
	}
	return d
}

func (d *AssetDownloader) resolveManifestDBPath() string {
	if trimmed := strings.TrimSpace(d.manifestDBPath); trimmed != "" {
		return trimmed
	}
	if envPath := strings.TrimSpace(os.Getenv(EnvManifestDBPath)); envPath != "" {
		return envPath
	}
	return DefaultManifestDBPath
}

func (d *AssetDownloader) endpointFor(manifestType string) (string, bool) {
	ep, ok := d.endpoints[strings.TrimSpace(manifestType)]
	return ep, ok
}

// ResolveAsset looks up name in manifest_entries (from MANIFEST_DB_PATH) using the
// Windows columns (length_windows, checksum_windows, encryption_key_windows) and
// computes its CDN hashname and download URL.
func (d *AssetDownloader) ResolveAsset(ctx context.Context, name string) (*ManifestAsset, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("asset name cannot be empty")
	}

	dbPath := d.resolveManifestDBPath()
	db, err := openReadOnlyManifestSQLite(dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	var (
		manifestType string
		lengthWin    sql.NullInt64
		checksumWin  sql.NullInt64
		encKeyWin    sql.NullInt64
	)
	err = db.QueryRowContext(ctx, `
		SELECT manifest_type, length_windows, checksum_windows, encryption_key_windows
		FROM manifest_entries
		WHERE name = ?
		LIMIT 1`, name).Scan(&manifestType, &lengthWin, &checksumWin, &encKeyWin)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: %q", ErrAssetNotFound, name)
	}
	if err != nil {
		return nil, fmt.Errorf("query manifest_entries for %q in %q: %w", name, dbPath, err)
	}
	if !lengthWin.Valid || !checksumWin.Valid {
		return nil, fmt.Errorf("%w: %q (manifest_type=%q)", ErrWindowsAssetMissing, name, manifestType)
	}

	ep, ok := d.endpointFor(manifestType)
	if !ok {
		return nil, fmt.Errorf("%w: %q (asset %q)", ErrUnknownManifestType, manifestType, name)
	}

	hashName := CalHName(checksumWin.Int64, lengthWin.Int64, name)
	assetURL, err := buildAssetURLWithEndpoint(d.resourceURL, ep, hashName)
	if err != nil {
		return nil, err
	}

	var encKey uint64
	if encKeyWin.Valid {
		encKey = uint64(encKeyWin.Int64)
	}

	return &ManifestAsset{
		Name:          name,
		ManifestType:  manifestType,
		Length:        lengthWin.Int64,
		Checksum:      checksumWin.Int64,
		EncryptionKey: encKey,
		HashName:      hashName,
		URL:           assetURL,
	}, nil
}

// DownloadAsset downloads the raw CDN bytes for a resolved ManifestAsset and validates
// its byte length when asset.Length > 0.
func (d *AssetDownloader) DownloadAsset(ctx context.Context, asset *ManifestAsset) ([]byte, error) {
	if asset == nil || strings.TrimSpace(asset.URL) == "" {
		return nil, errors.New("manifest asset and download URL cannot be empty")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
	if err != nil {
		return nil, fmt.Errorf("build asset download request for %q: %w", asset.Name, err)
	}
	if d.userAgent != "" {
		req.Header.Set("User-Agent", d.userAgent)
	}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download asset %q (%s): %w", asset.Name, asset.URL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("download asset %q (%s) returned HTTP %d: %s",
			asset.Name, asset.URL, resp.StatusCode, truncateString(string(snippet), 256))
	}

	limit := d.maxDownloadBytes
	if limit <= 0 {
		limit = DefaultMaxDownloadBytes
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read asset response %q: %w", asset.Name, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("asset %q exceeds max download limit %d bytes", asset.Name, limit)
	}
	if asset.Length > 0 && int64(len(data)) != asset.Length {
		return nil, fmt.Errorf("asset %q downloaded %d bytes, want %d", asset.Name, len(data), asset.Length)
	}
	return data, nil
}

// DownloadAssetToFile downloads raw CDN bytes for asset and atomically writes them to dstPath.
func (d *AssetDownloader) DownloadAssetToFile(ctx context.Context, asset *ManifestAsset, dstPath string) error {
	if asset == nil || strings.TrimSpace(asset.URL) == "" {
		return errors.New("manifest asset and download URL cannot be empty")
	}
	if strings.TrimSpace(dstPath) == "" {
		return errors.New("destination path cannot be empty")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
	if err != nil {
		return fmt.Errorf("build asset download request for %q: %w", asset.Name, err)
	}
	if d.userAgent != "" {
		req.Header.Set("User-Agent", d.userAgent)
	}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("download asset %q (%s): %w", asset.Name, asset.URL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("download asset %q (%s) returned HTTP %d: %s",
			asset.Name, asset.URL, resp.StatusCode, truncateString(string(snippet), 256))
	}

	dir := filepath.Dir(dstPath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create directory %q: %w", dir, err)
		}
	}

	tmp, err := os.CreateTemp(dir, ".umaasset-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file in %q: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	limit := d.maxDownloadBytes
	if limit <= 0 {
		limit = DefaultMaxDownloadBytes
	}
	written, err := io.Copy(tmp, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		_ = tmp.Close()
		return fmt.Errorf("stream asset %q to disk: %w", asset.Name, err)
	}
	if written > limit {
		_ = tmp.Close()
		return fmt.Errorf("asset %q exceeds max download limit %d bytes", asset.Name, limit)
	}
	if asset.Length > 0 && written != asset.Length {
		_ = tmp.Close()
		return fmt.Errorf("asset %q downloaded %d bytes, want %d", asset.Name, written, asset.Length)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp asset file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp asset file: %w", err)
	}

	if err := os.Rename(tmpPath, dstPath); err != nil {
		// On Windows, os.Rename may fail if dstPath already exists; remove and retry once.
		if rmErr := os.Remove(dstPath); rmErr == nil {
			err = os.Rename(tmpPath, dstPath)
		}
		if err != nil {
			return fmt.Errorf("rename temp asset to %q: %w", dstPath, err)
		}
	}
	cleanup = false
	return nil
}

// DownloadByName resolves name from MANIFEST_DB_PATH and downloads its raw CDN bytes.
func (d *AssetDownloader) DownloadByName(ctx context.Context, name string) (*ManifestAsset, []byte, error) {
	asset, err := d.ResolveAsset(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	data, err := d.DownloadAsset(ctx, asset)
	if err != nil {
		return nil, nil, err
	}
	return asset, data, nil
}

// DownloadByNameToFile resolves name from MANIFEST_DB_PATH and atomically downloads it to dstPath.
func (d *AssetDownloader) DownloadByNameToFile(ctx context.Context, name, dstPath string) (*ManifestAsset, error) {
	asset, err := d.ResolveAsset(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := d.DownloadAssetToFile(ctx, asset, dstPath); err != nil {
		return nil, err
	}
	return asset, nil
}

func openReadOnlyManifestSQLite(dbPath string) (*sql.DB, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, fmt.Errorf("stat manifest db %q: %w", dbPath, err)
	}
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, fmt.Errorf("resolve manifest db path %q: %w", dbPath, err)
	}
	slashPath := filepath.ToSlash(abs)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     slashPath,
		RawQuery: "mode=ro",
	}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open manifest db %q read-only: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("set busy_timeout on %q: %w", dbPath, err)
	}
	return db, nil
}
