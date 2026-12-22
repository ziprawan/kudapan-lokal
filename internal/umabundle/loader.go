package umabundle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"kudapan_lokal/internal/server"
	"kudapan_lokal/internal/umaclient"
	"kudapan_lokal/internal/unityfs"
)

const (
	// EnvDownloadBundlePath names the env var for the local pre-decrypted bundle cache directory.
	EnvDownloadBundlePath = "DOWNLOAD_BUNDLE_PATH"
	// DefaultDownloadBundlePath is the default local pre-decrypted bundle cache directory.
	DefaultDownloadBundlePath = "data/en/dat"
	// EnvManifestDBPath names the env var for the SQLite manifest database path.
	EnvManifestDBPath = umaclient.EnvManifestDBPath
	// DefaultManifestDBPath is the default SQLite manifest database path.
	DefaultManifestDBPath = umaclient.DefaultManifestDBPath
)

// ErrCacheMiss indicates the requested bundle is not present in DOWNLOAD_BUNDLE_PATH
// and automatic downloading has been disabled.
var ErrCacheMiss = errors.New("umabundle: bundle not present in local cache")

// AssetDownloader abstracts manifest lookup and raw CDN asset download
// (satisfied by *umaclient.AssetDownloader).
type AssetDownloader interface {
	ResolveAsset(ctx context.Context, name string) (*umaclient.ManifestAsset, error)
	DownloadAsset(ctx context.Context, asset *umaclient.ManifestAsset) ([]byte, error)
}

// Loader resolves Uma Musume assets via MANIFEST_DB_PATH, caches pre-decrypted files at
// <DOWNLOAD_BUNDLE_PATH>/<hash[:2]>/<hash>, automatically downloads missing files via
// umaclient.AssetDownloader, and parses them with internal/unityfs.
type Loader struct {
	server         server.ID
	bundleDir      string
	manifestDBPath string
	downloader     AssetDownloader
	baseKey        []byte
	autoDownload   bool
	unityFSOpts    []unityfs.Option
}

// LoaderOption customizes a Loader instance.
type LoaderOption func(*Loader)

// WithServer configures default bundleDir, manifestDBPath, and CDN base URL for srv (EN or JP).
func WithServer(srv server.ID) LoaderOption {
	return func(l *Loader) {
		if srv.Valid() {
			l.server = srv
		}
	}
}

// WithBundleDir overrides DOWNLOAD_BUNDLE_PATH (default "data/en/dat").
func WithBundleDir(dir string) LoaderOption {
	return func(l *Loader) {
		if trimmed := strings.TrimSpace(dir); trimmed != "" {
			l.bundleDir = trimmed
		}
	}
}

// WithManifestDBPath overrides MANIFEST_DB_PATH when constructing the default downloader.
func WithManifestDBPath(dbPath string) LoaderOption {
	return func(l *Loader) {
		if trimmed := strings.TrimSpace(dbPath); trimmed != "" {
			l.manifestDBPath = trimmed
		}
	}
}

// WithDownloader overrides the AssetDownloader used for manifest lookups and CDN fetches.
func WithDownloader(dl AssetDownloader) LoaderOption {
	return func(l *Loader) {
		if dl != nil {
			l.downloader = dl
		}
	}
}

// WithBaseKey overrides the XOR base key used to decrypt downloaded bundles (default DefaultBaseKey).
func WithBaseKey(key []byte) LoaderOption {
	return func(l *Loader) {
		if len(key) > 0 {
			l.baseKey = append([]byte(nil), key...)
		}
	}
}

// WithAutoDownload controls whether missing files are automatically fetched from the CDN (default true).
func WithAutoDownload(enabled bool) LoaderOption {
	return func(l *Loader) {
		l.autoDownload = enabled
	}
}

// WithUnityFSOptions appends default unityfs.Option values used by LoadBundle.
func WithUnityFSOptions(opts ...unityfs.Option) LoaderOption {
	return func(l *Loader) {
		l.unityFSOpts = append(l.unityFSOpts, opts...)
	}
}

// NewLoader constructs a Loader using DOWNLOAD_BUNDLE_PATH and MANIFEST_DB_PATH defaults
// unless overridden via LoaderOption.
func NewLoader(opts ...LoaderOption) *Loader {
	l := &Loader{
		baseKey:      DefaultBaseKey(),
		autoDownload: true,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(l)
		}
	}
	if l.bundleDir == "" {
		if l.server.Valid() {
			l.bundleDir = server.NewPaths("").BundleDir(l.server)
		} else if envDir := strings.TrimSpace(os.Getenv(EnvDownloadBundlePath)); envDir != "" {
			l.bundleDir = envDir
		} else {
			l.bundleDir = DefaultDownloadBundlePath
		}
	}
	if l.downloader == nil {
		var dlOpts []umaclient.DownloaderOption
		manifestPath := l.manifestDBPath
		if manifestPath == "" && l.server.Valid() {
			manifestPath = server.NewPaths("").ManifestDB(l.server)
		}
		if manifestPath != "" {
			dlOpts = append(dlOpts, umaclient.WithManifestDBPath(manifestPath))
		}
		if l.server.Valid() {
			dlOpts = append(dlOpts, umaclient.WithResourceURL(umaclient.ResourceURLForServer(l.server)))
		}
		l.downloader = umaclient.NewAssetDownloader(dlOpts...)
	}
	return l
}

// LocalPath returns the sharded local cache path <bundleDir>/<hash[:2]>/<hash>.
func (l *Loader) LocalPath(hashName string) (string, error) {
	h := strings.TrimSpace(hashName)
	if len(h) < 2 {
		return "", fmt.Errorf("umabundle: invalid hashname %q", hashName)
	}
	return filepath.Join(l.bundleDir, h[:2], h), nil
}

// Resolve looks up name in MANIFEST_DB_PATH and returns its resolved ManifestAsset
// and expected local cache file path.
func (l *Loader) Resolve(ctx context.Context, name string) (*umaclient.ManifestAsset, string, error) {
	asset, err := l.downloader.ResolveAsset(ctx, name)
	if err != nil {
		return nil, "", err
	}
	localPath, err := l.LocalPath(asset.HashName)
	if err != nil {
		return nil, "", err
	}
	return asset, localPath, nil
}

// EnsureFile ensures the pre-decrypted file for name exists at <bundleDir>/<hash[:2]>/<hash>.
// If already present with matching byte length, no network call is made.
// Otherwise (when auto-download is enabled), it downloads raw bytes from the CDN, decrypts
// them in place using encryption_key_windows, and atomically writes the pre-decrypted file.
func (l *Loader) EnsureFile(ctx context.Context, name string) (*umaclient.ManifestAsset, string, error) {
	asset, localPath, _, err := l.ensureAndOptionalBytes(ctx, name, false)
	if err != nil {
		return nil, "", err
	}
	return asset, localPath, nil
}

// ReadBytes ensures the pre-decrypted file for name is cached locally (downloading and
// decrypting if missing) and returns its decrypted bytes.
func (l *Loader) ReadBytes(ctx context.Context, name string) (*umaclient.ManifestAsset, []byte, error) {
	asset, _, data, err := l.ensureAndOptionalBytes(ctx, name, true)
	if err != nil {
		return nil, nil, err
	}
	return asset, data, nil
}

// LoadBundle resolves name, reads (or downloads + decrypts + caches) the pre-decrypted
// UnityFS bundle bytes, and parses them into a *unityfs.BundleFile.
func (l *Loader) LoadBundle(ctx context.Context, name string, opts ...unityfs.Option) (*unityfs.BundleFile, *umaclient.ManifestAsset, error) {
	asset, data, err := l.ReadBytes(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	allOpts := make([]unityfs.Option, 0, len(l.unityFSOpts)+len(opts))
	allOpts = append(allOpts, l.unityFSOpts...)
	allOpts = append(allOpts, opts...)

	bundle, err := unityfs.Parse(data, allOpts...)
	if err != nil {
		return nil, asset, fmt.Errorf("parse unityfs bundle %q (%s): %w", name, asset.HashName, err)
	}
	return bundle, asset, nil
}

func (l *Loader) ensureAndOptionalBytes(ctx context.Context, name string, wantBytes bool) (*umaclient.ManifestAsset, string, []byte, error) {
	asset, localPath, err := l.Resolve(ctx, name)
	if err != nil {
		return nil, "", nil, err
	}

	if fi, statErr := os.Stat(localPath); statErr == nil && !fi.IsDir() {
		if asset.Length <= 0 || fi.Size() == asset.Length {
			if !wantBytes {
				return asset, localPath, nil, nil
			}
			data, err := os.ReadFile(localPath)
			if err != nil {
				return nil, "", nil, fmt.Errorf("read cached bundle %q (%s): %w", name, localPath, err)
			}
			return asset, localPath, data, nil
		}
	}

	if !l.autoDownload {
		return nil, "", nil, fmt.Errorf("%w: %q (%s)", ErrCacheMiss, name, localPath)
	}

	raw, err := l.downloader.DownloadAsset(ctx, asset)
	if err != nil {
		return nil, "", nil, err
	}
	if err := DecryptInPlaceWithBase(raw, asset.EncryptionKey, l.baseKey); err != nil {
		return nil, "", nil, fmt.Errorf("decrypt bundle %q: %w", name, err)
	}
	if err := writeFileAtomic(localPath, raw); err != nil {
		return nil, "", nil, fmt.Errorf("cache pre-decrypted bundle %q to %q: %w", name, localPath, err)
	}
	if !wantBytes {
		return asset, localPath, nil, nil
	}
	return asset, localPath, raw, nil
}

func writeFileAtomic(dstPath string, data []byte) error {
	dir := filepath.Dir(dstPath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create cache dir %q: %w", dir, err)
		}
	}
	tmp, err := os.CreateTemp(dir, ".umabundle-*.tmp")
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

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		if rmErr := os.Remove(dstPath); rmErr == nil {
			err = os.Rename(tmpPath, dstPath)
		}
		if err != nil {
			return fmt.Errorf("rename temp file to %q: %w", dstPath, err)
		}
	}
	cleanup = false
	return nil
}

// EnsureFile ensures the pre-decrypted bundle for name exists using default environment configuration.
func EnsureFile(ctx context.Context, name string) (*umaclient.ManifestAsset, string, error) {
	return NewLoader().EnsureFile(ctx, name)
}

// ReadBytes returns the pre-decrypted bundle bytes for name using default environment configuration.
func ReadBytes(ctx context.Context, name string) (*umaclient.ManifestAsset, []byte, error) {
	return NewLoader().ReadBytes(ctx, name)
}

// LoadBundle loads and parses the UnityFS bundle for name using default environment configuration.
func LoadBundle(ctx context.Context, name string, opts ...unityfs.Option) (*unityfs.BundleFile, *umaclient.ManifestAsset, error) {
	return NewLoader().LoadBundle(ctx, name, opts...)
}
