package appver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	maxGooglePlayResponseBytes = 8 << 20
	googlePlayUserAgent        = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	afInitCallbackMarker       = "AF_initDataCallback({"
)

var htmlBreakTagPattern = regexp.MustCompile(`(?i)<br\s*/?>`)

// CheckAndroid queries the Google Play Store app details page and extracts
// the published version string, updated timestamp, and release notes from the
// embedded AF_initDataCallback payload matching androidPackageID.
func (c *Checker) CheckAndroid(ctx context.Context) (VersionInfo, error) {
	u, err := url.Parse(c.googlePlayBaseURL)
	if err != nil {
		return VersionInfo{}, fmt.Errorf("parse google play base URL: %w", err)
	}
	q := u.Query()
	q.Set("id", c.androidPackageID)
	hl := c.androidLang
	if hl == "" {
		hl = DefaultAndroidLang
	}
	gl := c.androidCountry
	if gl == "" {
		gl = DefaultAndroidCountry
	}
	q.Set("hl", hl)
	q.Set("gl", gl)
	u.RawQuery = q.Encode()

	endpoint := u.String()
	c.logf("fetching Android Google Play page: %s", endpoint)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return VersionInfo{}, fmt.Errorf("build google play request: %w", err)
	}
	req.Header.Set("User-Agent", googlePlayUserAgent)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return VersionInfo{}, fmt.Errorf("fetch google play page: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGooglePlayResponseBytes))
	if err != nil {
		return VersionInfo{}, fmt.Errorf("read google play response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return VersionInfo{}, fmt.Errorf("google play returned HTTP %d: %s",
			resp.StatusCode, strings.TrimSpace(string(body[:min(len(body), 256)])))
	}

	info, err := parseGooglePlayHTML(string(body), c.androidPackageID)
	if err != nil {
		return VersionInfo{}, err
	}
	c.logf("Android Google Play version=%s updated=%s",
		info.Version, info.UpdatedAt.Format(time.RFC3339))
	return info, nil
}

func parseGooglePlayHTML(pageHTML, packageID string) (VersionInfo, error) {
	pos := 0
	for {
		idx := strings.Index(pageHTML[pos:], afInitCallbackMarker)
		if idx < 0 {
			break
		}
		start := pos + idx + len(afInitCallbackMarker)
		pos = start

		scriptEnd := strings.Index(pageHTML[start:], "</script>")
		var block string
		if scriptEnd >= 0 {
			block = pageHTML[start : start+scriptEnd]
		} else {
			block = pageHTML[start:]
		}

		dataIdx := strings.Index(block, "data:")
		if dataIdx < 0 {
			continue
		}
		rest := strings.TrimLeft(block[dataIdx+len("data:"):], " \t\r\n")
		if len(rest) == 0 || (rest[0] != '[' && rest[0] != '{') {
			continue
		}

		dec := json.NewDecoder(strings.NewReader(rest))
		dec.UseNumber()
		var root any
		if err := dec.Decode(&root); err != nil {
			continue
		}

		if jsonStringAt(root, 1, 2, 77, 0) != packageID {
			continue
		}

		version := strings.TrimSpace(jsonStringAt(root, 1, 2, 140, 0, 0, 0))
		if version == "" {
			return VersionInfo{}, errors.New("google play app version is empty")
		}
		if strings.EqualFold(version, "Varies with device") {
			return VersionInfo{}, fmt.Errorf("google play returned non-concrete version %q", version)
		}

		var updatedAt time.Time
		if sec := jsonInt64At(root, 1, 2, 145, 0, 1, 0); sec > 0 {
			updatedAt = time.Unix(sec, 0).UTC()
		} else if dateText := strings.TrimSpace(jsonStringAt(root, 1, 2, 145, 0, 0)); dateText != "" {
			if parsed, err := time.Parse("Jan 2, 2006", dateText); err == nil {
				updatedAt = parsed.UTC()
			}
		}

		releaseNotes := normalizePlayReleaseNotes(jsonStringAt(root, 1, 2, 144, 1, 1))
		return VersionInfo{
			Platform:     PlatformAndroid,
			Version:      version,
			UpdatedAt:    updatedAt,
			ReleaseNotes: releaseNotes,
			StoreURL:     "https://play.google.com/store/apps/details?id=" + packageID,
		}, nil
	}

	return VersionInfo{}, fmt.Errorf("google play app details payload for %q not found", packageID)
}

func normalizePlayReleaseNotes(raw string) string {
	s := htmlBreakTagPattern.ReplaceAllString(raw, "\n")
	s = html.UnescapeString(s)
	return strings.TrimSpace(s)
}

func jsonValueAt(root any, indices ...int) (any, bool) {
	cur := root
	for _, idx := range indices {
		arr, ok := cur.([]any)
		if !ok || idx < 0 || idx >= len(arr) {
			return nil, false
		}
		cur = arr[idx]
	}
	return cur, true
}

func jsonStringAt(root any, indices ...int) string {
	v, ok := jsonValueAt(root, indices...)
	if !ok {
		return ""
	}
	s, _ := v.(string)
	return s
}

func jsonInt64At(root any, indices ...int) int64 {
	v, ok := jsonValueAt(root, indices...)
	if !ok {
		return 0
	}
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i
		}
	case float64:
		return int64(n)
	case int64:
		return n
	}
	return 0
}
