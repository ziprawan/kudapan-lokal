package masterdb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"kudapan_lokal/internal/bsv"
	"kudapan_lokal/internal/savedata"
	"kudapan_lokal/internal/server"
	"kudapan_lokal/internal/umaclient"
)

const (
	// DefaultCDNBaseURL is the fallback CDN base URL when server_list is empty.
	DefaultCDNBaseURL = "https://assets-umamusume-en.akamaized.net/dl/vertical/"
	// DefaultPlatform is the default platform entry selected from root.manifest.bsv.
	DefaultPlatform = "Windows"
	// DefaultOutputPath is used by DownloadMaster when dstPath is empty.
	DefaultOutputPath = "master.mdb"
	// DefaultDevice is the default device ID sent to tool/get_pre_download_resource_version.
	DefaultDevice = 4

	masterManifestEntryName = "master"
	masterDBAssetName       = "master.mdb.lz4"
)

// ResourceVersionInfo describes the latest RES-VER and CDN base URL returned
// by tool/get_pre_download_resource_version without fetching any manifests.
type ResourceVersionInfo struct {
	ResourceVersion string
	CDNBaseURL      string
}

// MasterInfo describes the resolved master.mdb.lz4 asset location and metadata.
type MasterInfo struct {
	ResourceVersion string
	CDNBaseURL      string
	Platform        string
	HashName        string
	URL             string
	CompressedSize  int64
	Checksum        int64
}

// ManifestEntry represents a decoded row from a BSV manifest file.
// For 3-column pointer manifests (root, Windows), only Name, Length, and
// Checksum are populated. For 6- or 7-column category manifests, Dependencies,
// BundleGroup, AssetKind, and EncryptionKey are populated as well.
type ManifestEntry struct {
	Name          string
	Dependencies  string
	BundleGroup   uint32
	AssetKind     uint32
	Length        int64
	Checksum      int64
	EncryptionKey uint64
}

type simplifiedEntry struct {
	Name     string
	Size     int64
	Checksum int64
}

type assetEntry6 struct {
	Name     string
	Deps     string
	Group    uint32
	Priority uint32
	Size     int64
	Checksum int64
}

type assetEntry7 struct {
	Name     string
	Deps     string
	Group    uint32
	Priority uint32
	Size     int64
	Checksum int64
	Extra    uint64
}

type preDownloadResponse struct {
	ResponseCode int `msgpack:"response_code"`
	DataHeaders  struct {
		ResultCode int `msgpack:"result_code"`
		ServerList struct {
			ResourceServer string `msgpack:"resource_server"`
		} `msgpack:"server_list"`
	} `msgpack:"data_headers"`
	Data struct {
		ResourceVersion string `msgpack:"resource_version"`
	} `msgpack:"data"`
}

// Receiver resolves and downloads master.mdb via the Uma Musume API and CDN.
type Receiver struct {
	store      *savedata.Store
	client     umaclient.Caller
	server     server.ID
	httpClient *http.Client
	cdnBaseURL string
	platform   string
	device     int
	deviceSet  bool
	logger     *log.Logger
}

// Option configures a Receiver instance.
type Option func(*Receiver)

// WithLogger attaches an optional logger for verbose manifest/download progress.
func WithLogger(l *log.Logger) Option {
	return func(r *Receiver) {
		r.logger = l
	}
}

// WithCDNBaseURL overrides the CDN base URL instead of reading server_list.resource_server.
func WithCDNBaseURL(baseURL string) Option {
	return func(r *Receiver) {
		if baseURL != "" {
			r.cdnBaseURL = normalizeCDNBaseURL(baseURL)
		}
	}
}

// WithHTTPClient overrides the *http.Client used for unencrypted CDN downloads.
func WithHTTPClient(hc *http.Client) Option {
	return func(r *Receiver) {
		if hc != nil {
			r.httpClient = hc
		}
	}
}

// WithPlatform overrides the platform selected in root.manifest.bsv (default "Windows").
func WithPlatform(platform string) Option {
	return func(r *Receiver) {
		if strings.TrimSpace(platform) != "" {
			r.platform = strings.TrimSpace(platform)
		}
	}
}

// WithServer configures the target game server (EN or JP).
func WithServer(srv server.ID) Option {
	return func(r *Receiver) {
		if srv.Valid() {
			r.server = srv
		}
	}
}

// WithDevice overrides the integer device parameter sent in API requests (default 4 for EN, 2 for JP).
func WithDevice(device int) Option {
	return func(r *Receiver) {
		if device > 0 {
			r.device = device
			r.deviceSet = true
		}
	}
}

// New constructs a Receiver backed by store and an EN umaclient.Client.
// If client is nil, a default umaclient.Client is created from store.
func New(store *savedata.Store, client *umaclient.Client, opts ...Option) (*Receiver, error) {
	if store == nil {
		return nil, errors.New("savedata store cannot be nil")
	}
	var caller umaclient.Caller = client
	if client == nil {
		var err error
		client, err = umaclient.New(store)
		if err != nil {
			return nil, fmt.Errorf("create default umaclient: %w", err)
		}
		caller = client
	}
	return NewWithCaller(store, caller, opts...)
}

// NewWithCaller constructs a Receiver backed by store and any umaclient.Caller
// (EN *umaclient.Client or JP *umaclient.JPClient).
func NewWithCaller(store *savedata.Store, caller umaclient.Caller, opts ...Option) (*Receiver, error) {
	if store == nil {
		return nil, errors.New("savedata store cannot be nil")
	}
	if caller == nil {
		var err error
		caller, err = umaclient.New(store)
		if err != nil {
			return nil, fmt.Errorf("create default umaclient: %w", err)
		}
	}

	r := &Receiver{
		store:      store,
		client:     caller,
		server:     server.EN,
		httpClient: &http.Client{Timeout: 60 * time.Second},
		platform:   DefaultPlatform,
		device:     DefaultDevice,
	}
	if _, isJP := caller.(*umaclient.JPClient); isJP {
		r.server = server.JP
	}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	if r.server == server.JP && !r.deviceSet {
		if jpClient, ok := caller.(*umaclient.JPClient); ok && jpClient.Config().Device > 0 {
			r.device = jpClient.Config().Device
		} else {
			r.device = umaclient.DefaultJPDevice
		}
	}
	return r, nil
}

// ResolveMasterURL resolves the current RES-VER and manifest chain, returning
// the direct CDN URL of master.mdb.lz4.
func (r *Receiver) ResolveMasterURL(ctx context.Context) (string, error) {
	info, err := r.ResolveMaster(ctx)
	if err != nil {
		return "", err
	}
	return info.URL, nil
}

func (r *Receiver) logf(format string, args ...any) {
	if r.logger != nil {
		r.logger.Printf("[masterdb] "+format, args...)
	}
}

// CheckResourceVersion calls tool/get_pre_download_resource_version to obtain
// the latest RES-VER and CDN base URL without fetching any manifests, updating
// savedata.Store if RES-VER changed.
func (r *Receiver) CheckResourceVersion(ctx context.Context) (*ResourceVersionInfo, error) {
	meta := r.store.Data()
	viewerID, err := strconv.ParseInt(meta.ViewerID, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("parse savedata viewer_id %q: %w", meta.ViewerID, err)
	}

	r.logf("calling tool/get_pre_download_resource_version (server=%s, viewer_id=%d, device=%d, current_res_ver=%s)",
		r.server, viewerID, r.device, meta.ResVer)

	var reqPayload any
	if r.server == server.JP {
		udid, err := uuid.Parse(meta.UDID)
		if err != nil {
			return nil, fmt.Errorf("parse savedata udid %q: %w", meta.UDID, err)
		}
		reqPayload = umaclient.DefaultJPRequestCommon(viewerID, r.device, udid)
	} else {
		reqPayload = map[string]any{
			"viewer_id": viewerID,
			"device":    r.device,
		}
	}

	var apiResp preDownloadResponse
	if err := r.client.CallInto(ctx, "tool/get_pre_download_resource_version", reqPayload, &apiResp); err != nil {
		return nil, fmt.Errorf("fetch resource version: %w", err)
	}
	if apiResp.DataHeaders.ResultCode != 1 {
		return nil, fmt.Errorf("tool/get_pre_download_resource_version returned result_code=%d (response_code=%d)",
			apiResp.DataHeaders.ResultCode, apiResp.ResponseCode)
	}

	resVer := strings.TrimSpace(apiResp.Data.ResourceVersion)
	if resVer == "" {
		return nil, errors.New("tool/get_pre_download_resource_version returned empty resource_version")
	}

	if resVer != meta.ResVer {
		if err := r.store.Update(func(d *savedata.Data) error {
			d.ResVer = resVer
			return nil
		}); err != nil {
			return nil, fmt.Errorf("persist updated RES-VER %q: %w", resVer, err)
		}
		r.logf("updated savedata RES-VER: %s -> %s", meta.ResVer, resVer)
	}

	cdnBase := r.cdnBaseURL
	if cdnBase == "" {
		cdnBase = normalizeCDNBaseURL(apiResp.DataHeaders.ServerList.ResourceServer)
	}
	if cdnBase == "" {
		cdnBase = r.defaultCDNBaseURL()
	}

	return &ResourceVersionInfo{
		ResourceVersion: resVer,
		CDNBaseURL:      cdnBase,
	}, nil
}

func (r *Receiver) defaultCDNBaseURL() string {
	if r.server == server.JP {
		return DefaultJPCDNBaseURL
	}
	return DefaultCDNBaseURL
}

func (r *Receiver) resolveCDNBase(cdnBase string) string {
	base := normalizeCDNBaseURL(cdnBase)
	if base == "" {
		base = r.cdnBaseURL
	}
	if base == "" {
		base = r.defaultCDNBaseURL()
	}
	return base
}

// FetchPlatformManifests fetches root.manifest.bsv once and downloads/decodes
// the 3-column category pointer manifest for each requested platform name
// (matched case-insensitively, e.g. "Windows", "Android", "iOS").
func (r *Receiver) FetchPlatformManifests(ctx context.Context, rv *ResourceVersionInfo, platforms []string) (map[string][]ManifestEntry, error) {
	if rv == nil || strings.TrimSpace(rv.ResourceVersion) == "" {
		return nil, errors.New("resource version info cannot be nil or empty")
	}
	if len(platforms) == 0 {
		return nil, errors.New("at least one platform must be requested")
	}
	resVer := strings.TrimSpace(rv.ResourceVersion)
	cdnBase := r.resolveCDNBase(rv.CDNBaseURL)

	var (
		rootURL     string
		rootEntries []ManifestEntry
		err         error
	)
	if r.server == server.JP {
		rootHash, rootLen, parseErr := JPRootManifestHashName(resVer)
		if parseErr != nil {
			return nil, fmt.Errorf("parse JP root manifest resource version: %w", parseErr)
		}
		rootURL = manifestCDNURL(cdnBase, rootHash)
		r.logf("fetching JP root manifest (expected %d bytes): %s", rootLen, rootURL)
		rootEntries, err = r.fetchManifestEntriesWithLen(ctx, rootURL, rootLen)
	} else {
		rootURL = fmt.Sprintf("%s%s/manifests/manifestdat/root.manifest.bsv", cdnBase, resVer)
		r.logf("fetching root manifest: %s", rootURL)
		rootEntries, err = r.fetchManifestEntries(ctx, rootURL)
	}
	if err != nil {
		return nil, fmt.Errorf("fetch root manifest (%s): %w", rootURL, err)
	}

	out := make(map[string][]ManifestEntry, len(platforms))
	for _, platform := range platforms {
		trimmed := strings.TrimSpace(platform)
		if trimmed == "" {
			return nil, errors.New("platform name cannot be empty")
		}
		if _, dup := out[trimmed]; dup {
			continue
		}
		platformEntry, ok := findEntry(rootEntries, trimmed)
		if !ok {
			return nil, fmt.Errorf("platform %q not found in root manifest", trimmed)
		}

		platformHash := CalHName(platformEntry.Checksum, platformEntry.Length, platformEntry.Name)
		platformURL := manifestCDNURL(cdnBase, platformHash)
		r.logf("fetching %s manifest (%d root entries): %s", trimmed, len(rootEntries), platformURL)
		platformEntries, err := r.fetchManifestEntries(ctx, platformURL)
		if err != nil {
			return nil, fmt.Errorf("fetch %s manifest (%s): %w", trimmed, platformURL, err)
		}
		out[trimmed] = platformEntries
	}
	return out, nil
}

// FetchWindowsManifest fetches root.manifest.bsv for rv, locates the configured
// platform entry (default "Windows"), and fetches/decodes that platform manifest.
func (r *Receiver) FetchWindowsManifest(ctx context.Context, rv *ResourceVersionInfo) ([]ManifestEntry, error) {
	res, err := r.FetchPlatformManifests(ctx, rv, []string{r.platform})
	if err != nil {
		return nil, err
	}
	return res[r.platform], nil
}

// FetchSubManifest downloads and decodes a category manifest identified by hashName
// from the CDN's resources/Manifest path.
func (r *Receiver) FetchSubManifest(ctx context.Context, cdnBase, hashName string) ([]ManifestEntry, error) {
	hashName = strings.TrimSpace(hashName)
	if len(hashName) < 2 {
		return nil, fmt.Errorf("invalid manifest hash name %q", hashName)
	}
	url := manifestCDNURL(r.resolveCDNBase(cdnBase), hashName)
	r.logf("fetching sub-manifest %s: %s", hashName, url)
	entries, err := r.fetchManifestEntries(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("fetch sub-manifest %s (%s): %w", hashName, url, err)
	}
	return entries, nil
}

// ResolveManifest traverses the root -> platform -> master manifests for rv and
// returns the resolved master.mdb.lz4 download metadata.
func (r *Receiver) ResolveManifest(ctx context.Context, rv *ResourceVersionInfo) (*MasterInfo, error) {
	if rv == nil || strings.TrimSpace(rv.ResourceVersion) == "" {
		return nil, errors.New("resource version info cannot be nil or empty")
	}
	resVer := strings.TrimSpace(rv.ResourceVersion)
	cdnBase := r.resolveCDNBase(rv.CDNBaseURL)

	// 1-2. Fetch root.manifest.bsv -> platform manifest (default "Windows") and select "master".
	platformEntries, err := r.FetchWindowsManifest(ctx, rv)
	if err != nil {
		return nil, err
	}
	masterManifestEntry, ok := findEntry(platformEntries, masterManifestEntryName)
	if !ok {
		return nil, fmt.Errorf("%q entry not found in %s manifest", masterManifestEntryName, r.platform)
	}

	// 3. Fetch master manifest and select "master.mdb.lz4" entry.
	masterHash := CalHName(masterManifestEntry.Checksum, masterManifestEntry.Length, masterManifestEntry.Name)
	masterManifestURL := manifestCDNURL(cdnBase, masterHash)
	r.logf("fetching master manifest (%d %s entries): %s", len(platformEntries), r.platform, masterManifestURL)
	masterEntries, err := r.fetchManifestEntries(ctx, masterManifestURL)
	if err != nil {
		return nil, fmt.Errorf("fetch master manifest (%s): %w", masterManifestURL, err)
	}
	mdbEntry, ok := findEntry(masterEntries, masterDBAssetName)
	if !ok {
		return nil, fmt.Errorf("%q entry not found in master manifest", masterDBAssetName)
	}

	mdbHash := CalHName(mdbEntry.Checksum, mdbEntry.Length, mdbEntry.Name)
	mdbURL := genericCDNURL(cdnBase, mdbHash)
	r.logf("resolved %s (hash=%s, compressed_size=%d bytes, url=%s)",
		masterDBAssetName, mdbHash, mdbEntry.Length, mdbURL)

	return &MasterInfo{
		ResourceVersion: resVer,
		CDNBaseURL:      cdnBase,
		Platform:        r.platform,
		HashName:        mdbHash,
		URL:             mdbURL,
		CompressedSize:  mdbEntry.Length,
		Checksum:        mdbEntry.Checksum,
	}, nil
}

// ResolveMaster fetches the latest RES-VER, updates savedata.Store if changed,
// traverses root -> platform -> master manifests, and returns resolved MasterInfo.
func (r *Receiver) ResolveMaster(ctx context.Context) (*MasterInfo, error) {
	rv, err := r.CheckResourceVersion(ctx)
	if err != nil {
		return nil, err
	}
	return r.ResolveManifest(ctx, rv)
}

// DownloadMaster resolves the master.mdb.lz4 URL, downloads it, decompresses LZ4,
// validates the SQLite 3 header, and writes the database atomically to dstPath.
func (r *Receiver) DownloadMaster(ctx context.Context, dstPath string) (*MasterInfo, error) {
	info, err := r.ResolveMaster(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.DownloadMasterInfo(ctx, info, dstPath); err != nil {
		return nil, err
	}
	return info, nil
}

// DownloadMasterInfo downloads master.mdb.lz4 from an already-resolved MasterInfo,
// decompresses LZ4, validates the SQLite 3 header, and writes atomically to dstPath.
func (r *Receiver) DownloadMasterInfo(ctx context.Context, info *MasterInfo, dstPath string) error {
	if info == nil || strings.TrimSpace(info.URL) == "" {
		return errors.New("master info and download URL cannot be nil or empty")
	}
	if strings.TrimSpace(dstPath) == "" {
		dstPath = DefaultOutputPath
	}

	r.logf("downloading %s (%d compressed bytes) -> %q", info.URL, info.CompressedSize, dstPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.URL, nil)
	if err != nil {
		return fmt.Errorf("build master.mdb request: %w", err)
	}
	resp, err := r.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("download master.mdb.lz4: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("download master.mdb.lz4 (%s) returned HTTP %d: %s",
			info.URL, resp.StatusCode, strings.TrimSpace(string(snippet)))
	}

	if err := decompressSQLiteAtomic(resp.Body, dstPath); err != nil {
		return fmt.Errorf("save master.mdb to %q: %w", dstPath, err)
	}
	r.logf("saved decompressed SQLite database to %q", dstPath)
	return nil
}

func (r *Receiver) fetchManifestEntries(ctx context.Context, url string) ([]ManifestEntry, error) {
	return r.fetchManifestEntriesWithLen(ctx, url, 0)
}

func (r *Receiver) fetchManifestEntriesWithLen(ctx context.Context, url string, expectedLen int64) ([]ManifestEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := r.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body[:min(len(body), 512)])))
	}
	if len(body) > maxManifestBytes {
		return nil, fmt.Errorf("compressed manifest exceeds %d bytes", maxManifestBytes)
	}
	if expectedLen > 0 && int64(len(body)) != expectedLen {
		return nil, fmt.Errorf("manifest size mismatch: got %d bytes, expected %d", len(body), expectedLen)
	}

	bsvData, err := DecompressMaybeLZ4(body)
	if err != nil {
		return nil, err
	}
	return DecodeManifest(bsvData)
}

// DecodeManifest parses raw BSV manifest bytes (3-, 6-, or 7-column layouts,
// as well as empty 0-row manifests) into ManifestEntry records.
func DecodeManifest(bsvData []byte) ([]ManifestEntry, error) {
	rd, err := bsv.NewReader(bsvData)
	if err != nil {
		return nil, err
	}
	if rd.RowCount() == 0 {
		return nil, nil
	}
	cols := len(rd.Header().Schemas)

	capHint := int(rd.RowCount())
	if rd.RowCount() > 65536 {
		capHint = 65536
	}
	out := make([]ManifestEntry, 0, capHint)

	switch cols {
	case 3:
		var row simplifiedEntry
		for {
			ok, err := rd.NextInto(&row)
			if err != nil {
				return nil, err
			}
			if !ok {
				return out, nil
			}
			out = append(out, ManifestEntry{
				Name:     row.Name,
				Length:   row.Size,
				Checksum: row.Checksum,
			})
		}

	case 6:
		var row assetEntry6
		for {
			ok, err := rd.NextInto(&row)
			if err != nil {
				return nil, err
			}
			if !ok {
				return out, nil
			}
			out = append(out, ManifestEntry{
				Name:         row.Name,
				Dependencies: row.Deps,
				BundleGroup:  row.Group,
				AssetKind:    row.Priority,
				Length:       row.Size,
				Checksum:     row.Checksum,
			})
		}

	case 7:
		var row assetEntry7
		for {
			ok, err := rd.NextInto(&row)
			if err != nil {
				return nil, err
			}
			if !ok {
				return out, nil
			}
			out = append(out, ManifestEntry{
				Name:          row.Name,
				Dependencies:  row.Deps,
				BundleGroup:   row.Group,
				AssetKind:     row.Priority,
				Length:        row.Size,
				Checksum:      row.Checksum,
				EncryptionKey: row.Extra,
			})
		}

	default:
		if cols > 7 {
			for {
				row, ok, err := rd.Next()
				if err != nil {
					return nil, err
				}
				if !ok {
					return out, nil
				}
				name, err := row[0].AsString()
				if err != nil {
					return nil, fmt.Errorf("manifest col 0 (name): %w", err)
				}
				deps, err := row[1].AsString()
				if err != nil {
					return nil, fmt.Errorf("manifest col 1 (deps): %w", err)
				}
				group, err := row[2].AsUint64()
				if err != nil {
					return nil, fmt.Errorf("manifest col 2 (group): %w", err)
				}
				kind, err := row[3].AsUint64()
				if err != nil {
					return nil, fmt.Errorf("manifest col 3 (kind): %w", err)
				}
				length, err := row[4].AsInt64()
				if err != nil {
					return nil, fmt.Errorf("manifest col 4 (length): %w", err)
				}
				checksum, err := row[5].AsInt64()
				if err != nil {
					return nil, fmt.Errorf("manifest col 5 (checksum): %w", err)
				}
				encKey, err := row[6].AsUint64()
				if err != nil {
					return nil, fmt.Errorf("manifest col 6 (encryption_key): %w", err)
				}
				out = append(out, ManifestEntry{
					Name:          name,
					Dependencies:  deps,
					BundleGroup:   uint32(group),
					AssetKind:     uint32(kind),
					Length:        length,
					Checksum:      checksum,
					EncryptionKey: encKey,
				})
			}
		}
		return nil, fmt.Errorf("unsupported manifest column count %d", cols)
	}
}

func findEntry(entries []ManifestEntry, name string) (ManifestEntry, bool) {
	for _, e := range entries {
		if e.Name == name {
			return e, true
		}
	}
	for _, e := range entries {
		if strings.EqualFold(e.Name, name) {
			return e, true
		}
	}
	return ManifestEntry{}, false
}

func manifestCDNURL(cdnBase, hashName string) string {
	return fmt.Sprintf("%sresources/Manifest/%s/%s", cdnBase, hashName[:2], hashName)
}

func genericCDNURL(cdnBase, hashName string) string {
	return fmt.Sprintf("%sresources/Generic/%s/%s", cdnBase, hashName[:2], hashName)
}

func normalizeCDNBaseURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		s = "https://" + strings.TrimLeft(s, "/")
	}
	if !strings.HasSuffix(s, "/") {
		s += "/"
	}
	return s
}
