// Package appver checks published Umamusume: Pretty Derby (Global) client
// versions across Windows (Steam), Android (Google Play), and iOS (App Store).
package appver

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"kudapan_lokal/internal/server"
)

const (
	// PlatformWindows identifies the Windows (Steam) client.
	PlatformWindows = "Windows"
	// PlatformAndroid identifies the Android (Google Play) client.
	PlatformAndroid = "Android"
	// PlatformIOS identifies the iOS (Apple App Store) client.
	PlatformIOS = "iOS"

	// DefaultSteamAppID is the Steam AppID for Umamusume: Pretty Derby (Global).
	DefaultSteamAppID = "3224770"
	// DefaultSteamDepotID is the Windows Steam depot ID for Umamusume: Pretty Derby.
	DefaultSteamDepotID = "3224771"
	// DefaultAndroidPackageID is the Google Play package ID for Umamusume: Pretty Derby (Global).
	DefaultAndroidPackageID = "com.cygames.umamusume"
	// DefaultAndroidCountry is the default Google Play storefront country code (gl).
	DefaultAndroidCountry = "us"
	// DefaultAndroidLang is the default Google Play storefront language code (hl).
	DefaultAndroidLang = "en"
	// DefaultIOSAppID is the Apple App Store track ID for Umamusume: Pretty Derby (Global).
	DefaultIOSAppID = "6480433538"
	// DefaultIOSCountry is the App Store storefront country code used for iTunes Lookup.
	DefaultIOSCountry = "us"

	// DefaultJPSteamAppID is the Steam AppID for Umamusume: Pretty Derby (Japan).
	DefaultJPSteamAppID = "3564400"
	// DefaultJPSteamDepotID is the Windows Steam depot ID for Umamusume: Pretty Derby (Japan).
	DefaultJPSteamDepotID = "3564401"
	// DefaultJPAndroidPackageID is the Google Play package ID for Umamusume: Pretty Derby (Japan).
	DefaultJPAndroidPackageID = "jp.co.cygames.umamusume"
	// DefaultJPAndroidCountry is the Google Play country code (gl) for Japan.
	DefaultJPAndroidCountry = "jp"
	// DefaultJPIOSAppID is the Apple App Store track ID for Umamusume: Pretty Derby (Japan).
	DefaultJPIOSAppID = "1325457827"
	// DefaultJPIOSCountry is the App Store country code for Japan.
	DefaultJPIOSCountry = "jp"

	// DefaultSteamAPIBaseURL is the default SteamCMD info API base URL.
	DefaultSteamAPIBaseURL = "https://api.steamcmd.net/v1/info"
	// DefaultGooglePlayBaseURL is the default Google Play app details page URL.
	DefaultGooglePlayBaseURL = "https://play.google.com/store/apps/details"
	// DefaultITunesLookupBaseURL is the default Apple iTunes Lookup API URL.
	DefaultITunesLookupBaseURL = "https://itunes.apple.com/lookup"

	defaultHTTPTimeout = 20 * time.Second
)

// SupportedPlatforms lists all monitored app platforms in canonical display order.
var SupportedPlatforms = []string{PlatformWindows, PlatformAndroid, PlatformIOS}

// VersionInfo describes the latest published client build/version for a platform.
type VersionInfo struct {
	Platform      string    `json:"platform"`
	Version       string    `json:"version,omitempty"`
	BuildID       string    `json:"build_id,omitempty"`
	ManifestGID   string    `json:"manifest_gid,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
	ReleaseNotes  string    `json:"release_notes,omitempty"`
	DownloadBytes int64     `json:"download_bytes,omitempty"`
	SizeBytes     int64     `json:"size_bytes,omitempty"`
	StoreURL      string    `json:"store_url,omitempty"`
}

// Identifier returns the canonical version/build change key for v.
func (v VersionInfo) Identifier() string {
	if v.Platform == PlatformWindows {
		return strings.TrimSpace(v.BuildID)
	}
	return strings.TrimSpace(v.Version)
}

// DisplayVersion returns the human-readable version or Steam build label for v.
func (v VersionInfo) DisplayVersion() string {
	return FormatDisplayIdentifier(v.Platform, v.Identifier())
}

// StoreLabel returns the platform name paired with its distribution store.
func (v VersionInfo) StoreLabel() string {
	return StoreLabelForPlatform(v.Platform)
}

// StoreLabelForPlatform returns the display label for a platform name.
func StoreLabelForPlatform(platform string) string {
	switch platform {
	case PlatformWindows:
		return "Windows (Steam)"
	case PlatformAndroid:
		return "Android (Google Play)"
	case PlatformIOS:
		return "iOS (App Store)"
	default:
		return strings.TrimSpace(platform)
	}
}

// FormatDisplayIdentifier formats a raw platform version/build identifier for display.
func FormatDisplayIdentifier(platform, id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if platform == PlatformWindows {
		if strings.HasPrefix(strings.ToLower(id), "build ") {
			return id
		}
		return "build " + id
	}
	return id
}

// Update describes a detected platform app version change.
type Update struct {
	Platform   string
	OldVersion string
	NewInfo    VersionInfo
}

// CheckAllResult holds per-platform fetch results and non-fatal per-platform errors.
type CheckAllResult struct {
	Versions map[string]VersionInfo
	Errors   map[string]error
}

// FormatByteSize formats a byte count using base-1024 binary units matching
// manifestdb.FormatBinarySize (GB / MB / KB / B).
func FormatByteSize(bytes int64) string {
	if bytes < 0 {
		bytes = 0
	}
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case bytes >= gb:
		return fmt.Sprintf("%.2f GB", float64(bytes)/float64(gb))
	case bytes >= mb:
		return fmt.Sprintf("%.2f MB", float64(bytes)/float64(mb))
	case bytes >= kb:
		return fmt.Sprintf("%.2f KB", float64(bytes)/float64(kb))
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

// Checker fetches published app version metadata from Steam, Google Play, and
// the Apple App Store.
type Checker struct {
	httpClient        *http.Client
	logger            *log.Logger
	now               func() time.Time
	steamBaseURL      string
	googlePlayBaseURL string
	itunesBaseURL     string
	steamAppID        string
	steamDepotID      string
	androidPackageID  string
	androidCountry    string
	androidLang       string
	iosAppID          string
	iosCountry        string
}

// Option customizes a Checker instance.
type Option func(*Checker)

// WithHTTPClient overrides the *http.Client used for store requests.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Checker) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithLogger attaches an optional logger for verbose store check logs.
func WithLogger(l *log.Logger) Option {
	return func(c *Checker) {
		c.logger = l
	}
}

// WithClock overrides the clock used for cache-busting query timestamps.
func WithClock(now func() time.Time) Option {
	return func(c *Checker) {
		if now != nil {
			c.now = now
		}
	}
}

// WithSteamBaseURL overrides the SteamCMD info API base URL.
func WithSteamBaseURL(baseURL string) Option {
	return func(c *Checker) {
		if s := strings.TrimSpace(baseURL); s != "" {
			c.steamBaseURL = strings.TrimRight(s, "/")
		}
	}
}

// WithGooglePlayBaseURL overrides the Google Play details base URL.
func WithGooglePlayBaseURL(baseURL string) Option {
	return func(c *Checker) {
		if s := strings.TrimSpace(baseURL); s != "" {
			c.googlePlayBaseURL = s
		}
	}
}

// WithITunesBaseURL overrides the Apple iTunes Lookup API base URL.
func WithITunesBaseURL(baseURL string) Option {
	return func(c *Checker) {
		if s := strings.TrimSpace(baseURL); s != "" {
			c.itunesBaseURL = s
		}
	}
}

// WithSteamAppID overrides the Steam AppID checked for Windows.
func WithSteamAppID(appID string) Option {
	return func(c *Checker) {
		if s := strings.TrimSpace(appID); s != "" {
			c.steamAppID = s
		}
	}
}

// WithSteamDepotID overrides the Steam depot ID used for Windows size/GID metadata.
func WithSteamDepotID(depotID string) Option {
	return func(c *Checker) {
		if s := strings.TrimSpace(depotID); s != "" {
			c.steamDepotID = s
		}
	}
}

// WithAndroidPackageID overrides the Google Play package ID checked for Android.
func WithAndroidPackageID(packageID string) Option {
	return func(c *Checker) {
		if s := strings.TrimSpace(packageID); s != "" {
			c.androidPackageID = s
		}
	}
}

// WithAndroidCountry overrides the Google Play storefront country code (gl query parameter).
func WithAndroidCountry(country string) Option {
	return func(c *Checker) {
		if s := strings.TrimSpace(country); s != "" {
			c.androidCountry = s
		}
	}
}

// WithAndroidLang overrides the Google Play storefront language code (hl query parameter).
func WithAndroidLang(lang string) Option {
	return func(c *Checker) {
		if s := strings.TrimSpace(lang); s != "" {
			c.androidLang = s
		}
	}
}

// WithIOSAppID overrides the Apple App Store track ID checked for iOS.
func WithIOSAppID(appID string) Option {
	return func(c *Checker) {
		if s := strings.TrimSpace(appID); s != "" {
			c.iosAppID = s
		}
	}
}

// WithIOSCountry overrides the Apple App Store country code.
func WithIOSCountry(country string) Option {
	return func(c *Checker) {
		if s := strings.TrimSpace(country); s != "" {
			c.iosCountry = s
		}
	}
}

// NewChecker constructs a multi-platform app version Checker for Global (EN).
func NewChecker(opts ...Option) *Checker {
	c := &Checker{
		httpClient:        &http.Client{Timeout: defaultHTTPTimeout},
		now:               time.Now,
		steamBaseURL:      DefaultSteamAPIBaseURL,
		googlePlayBaseURL: DefaultGooglePlayBaseURL,
		itunesBaseURL:     DefaultITunesLookupBaseURL,
		steamAppID:        DefaultSteamAppID,
		steamDepotID:      DefaultSteamDepotID,
		androidPackageID:  DefaultAndroidPackageID,
		androidCountry:    DefaultAndroidCountry,
		androidLang:       DefaultAndroidLang,
		iosAppID:          DefaultIOSAppID,
		iosCountry:        DefaultIOSCountry,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// NewCheckerForServer constructs a multi-platform app version Checker configured
// for srv (EN or JP storefront IDs and region codes) before applying opts.
func NewCheckerForServer(srv server.ID, opts ...Option) *Checker {
	var baseOpts []Option
	if srv == server.JP {
		baseOpts = []Option{
			WithSteamAppID(DefaultJPSteamAppID),
			WithSteamDepotID(DefaultJPSteamDepotID),
			WithAndroidPackageID(DefaultJPAndroidPackageID),
			WithAndroidCountry(DefaultJPAndroidCountry),
			WithAndroidLang(DefaultAndroidLang),
			WithIOSAppID(DefaultJPIOSAppID),
			WithIOSCountry(DefaultJPIOSCountry),
		}
	}
	allOpts := make([]Option, 0, len(baseOpts)+len(opts))
	allOpts = append(allOpts, baseOpts...)
	allOpts = append(allOpts, opts...)
	return NewChecker(allOpts...)
}

func (c *Checker) logf(format string, args ...any) {
	if c.logger != nil {
		c.logger.Printf("[appver] "+format, args...)
	}
}

// CheckAll concurrently queries Windows (Steam), Android (Google Play), and
// iOS (App Store). Individual platform errors are captured in Result.Errors
// without aborting the remaining platforms.
func (c *Checker) CheckAll(ctx context.Context) *CheckAllResult {
	res := &CheckAllResult{
		Versions: make(map[string]VersionInfo, len(SupportedPlatforms)),
		Errors:   make(map[string]error),
	}

	checks := []struct {
		platform string
		fn       func(context.Context) (VersionInfo, error)
	}{
		{PlatformWindows, c.CheckWindows},
		{PlatformAndroid, c.CheckAndroid},
		{PlatformIOS, c.CheckIOS},
	}

	var (
		wg sync.WaitGroup
		mu sync.Mutex
	)
	for _, chk := range checks {
		wg.Add(1)
		go func(platform string, fn func(context.Context) (VersionInfo, error)) {
			defer wg.Done()
			info, err := fn(ctx)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				res.Errors[platform] = err
				return
			}
			res.Versions[platform] = info
		}(chk.platform, chk.fn)
	}
	wg.Wait()
	return res
}
