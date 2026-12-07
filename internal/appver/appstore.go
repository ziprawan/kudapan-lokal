package appver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const maxITunesResponseBytes = 2 << 20

type itunesLookupResponse struct {
	ResultCount int `json:"resultCount"`
	Results     []struct {
		TrackID                   int64  `json:"trackId"`
		BundleID                  string `json:"bundleId"`
		Version                   string `json:"version"`
		CurrentVersionReleaseDate string `json:"currentVersionReleaseDate"`
		ReleaseNotes              string `json:"releaseNotes"`
		FileSizeBytes             string `json:"fileSizeBytes"`
		TrackViewURL              string `json:"trackViewUrl"`
	} `json:"results"`
}

// CheckIOS queries the Apple iTunes Lookup API with a cache-busting timestamp
// query parameter so Akamai serves fresh origin metadata.
func (c *Checker) CheckIOS(ctx context.Context) (VersionInfo, error) {
	u, err := url.Parse(c.itunesBaseURL)
	if err != nil {
		return VersionInfo{}, fmt.Errorf("parse itunes base URL: %w", err)
	}
	q := u.Query()
	q.Set("id", c.iosAppID)
	q.Set("country", c.iosCountry)
	q.Set("t", strconv.FormatInt(c.now().Unix(), 10))
	u.RawQuery = q.Encode()

	endpoint := u.String()
	c.logf("fetching iOS App Store lookup: %s", endpoint)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return VersionInfo{}, fmt.Errorf("build itunes lookup request: %w", err)
	}
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return VersionInfo{}, fmt.Errorf("fetch itunes lookup: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxITunesResponseBytes))
	if err != nil {
		return VersionInfo{}, fmt.Errorf("read itunes lookup response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return VersionInfo{}, fmt.Errorf("itunes lookup returned HTTP %d: %s",
			resp.StatusCode, strings.TrimSpace(string(body[:min(len(body), 256)])))
	}

	var apiResp itunesLookupResponse
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return VersionInfo{}, fmt.Errorf("decode itunes lookup response: %w", err)
	}
	if len(apiResp.Results) == 0 {
		return VersionInfo{}, fmt.Errorf("itunes lookup returned no results for id %q", c.iosAppID)
	}

	r := apiResp.Results[0]
	version := strings.TrimSpace(r.Version)
	if version == "" {
		return VersionInfo{}, errors.New("itunes lookup returned empty version")
	}

	var updatedAt time.Time
	if rawDate := strings.TrimSpace(r.CurrentVersionReleaseDate); rawDate != "" {
		if parsed, err := time.Parse(time.RFC3339, rawDate); err == nil {
			updatedAt = parsed.UTC()
		}
	}

	storeURL := strings.TrimSpace(r.TrackViewURL)
	if storeURL == "" {
		storeURL = "https://apps.apple.com/app/id" + c.iosAppID
	}

	info := VersionInfo{
		Platform:     PlatformIOS,
		Version:      version,
		UpdatedAt:    updatedAt,
		ReleaseNotes: strings.TrimSpace(r.ReleaseNotes),
		SizeBytes:    parsePositiveInt64(r.FileSizeBytes),
		StoreURL:     storeURL,
	}
	c.logf("iOS App Store version=%s updated=%s size=%d",
		info.Version, info.UpdatedAt.Format(time.RFC3339), info.SizeBytes)
	return info, nil
}
