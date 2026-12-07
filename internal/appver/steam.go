package appver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const maxSteamResponseBytes = 2 << 20

type steamInfoResponse struct {
	Status string                     `json:"status"`
	Data   map[string]json.RawMessage `json:"data"`
}

type steamAppPayload struct {
	Depots map[string]json.RawMessage `json:"depots"`
}

type steamBranchesPayload struct {
	Public struct {
		BuildID          string `json:"buildid"`
		TimeUpdated      string `json:"timeupdated"`
		TimeBuildUpdated string `json:"timebuildupdated"`
	} `json:"public"`
}

type steamDepotPayload struct {
	Manifests struct {
		Public struct {
			GID      string `json:"gid"`
			Download string `json:"download"`
			Size     string `json:"size"`
		} `json:"public"`
	} `json:"manifests"`
}

// CheckWindows queries the SteamCMD info API for the Windows Steam public build ID
// and depot metadata.
func (c *Checker) CheckWindows(ctx context.Context) (VersionInfo, error) {
	endpoint := strings.TrimRight(c.steamBaseURL, "/") + "/" + c.steamAppID
	c.logf("fetching Windows Steam info: %s", endpoint)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return VersionInfo{}, fmt.Errorf("build steam request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return VersionInfo{}, fmt.Errorf("fetch steam info: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSteamResponseBytes))
	if err != nil {
		return VersionInfo{}, fmt.Errorf("read steam response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return VersionInfo{}, fmt.Errorf("steam API returned HTTP %d: %s",
			resp.StatusCode, strings.TrimSpace(string(body[:min(len(body), 256)])))
	}

	var apiResp steamInfoResponse
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return VersionInfo{}, fmt.Errorf("decode steam info response: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(apiResp.Status), "success") {
		return VersionInfo{}, fmt.Errorf("steam API returned non-success status %q", apiResp.Status)
	}

	rawApp, ok := apiResp.Data[c.steamAppID]
	if !ok || len(rawApp) == 0 {
		return VersionInfo{}, fmt.Errorf("steam app %q missing from response data", c.steamAppID)
	}

	var app steamAppPayload
	if err := json.Unmarshal(rawApp, &app); err != nil {
		return VersionInfo{}, fmt.Errorf("decode steam app %q payload: %w", c.steamAppID, err)
	}
	rawBranches, ok := app.Depots["branches"]
	if !ok || len(rawBranches) == 0 {
		return VersionInfo{}, fmt.Errorf("steam app %q missing depots.branches", c.steamAppID)
	}

	var branches steamBranchesPayload
	if err := json.Unmarshal(rawBranches, &branches); err != nil {
		return VersionInfo{}, fmt.Errorf("decode steam branches: %w", err)
	}

	buildID := strings.TrimSpace(branches.Public.BuildID)
	if buildID == "" {
		return VersionInfo{}, errors.New("steam public branch buildid is empty")
	}

	var updatedAt time.Time
	if ts := parsePositiveInt64(branches.Public.TimeUpdated); ts > 0 {
		updatedAt = time.Unix(ts, 0).UTC()
	} else if ts := parsePositiveInt64(branches.Public.TimeBuildUpdated); ts > 0 {
		updatedAt = time.Unix(ts, 0).UTC()
	}

	info := VersionInfo{
		Platform:  PlatformWindows,
		BuildID:   buildID,
		UpdatedAt: updatedAt,
		StoreURL:  "https://store.steampowered.com/app/" + c.steamAppID,
	}

	// Depot manifest metadata (GID, download/installed size) is optional enrichment.
	if rawDepot, ok := app.Depots[c.steamDepotID]; ok && len(rawDepot) > 0 {
		var depot steamDepotPayload
		if err := json.Unmarshal(rawDepot, &depot); err == nil {
			info.ManifestGID = strings.TrimSpace(depot.Manifests.Public.GID)
			info.DownloadBytes = parsePositiveInt64(depot.Manifests.Public.Download)
			info.SizeBytes = parsePositiveInt64(depot.Manifests.Public.Size)
		}
	}

	c.logf("Windows Steam public build=%s gid=%s updated=%s",
		info.BuildID, info.ManifestGID, info.UpdatedAt.Format(time.RFC3339))
	return info, nil
}

func parsePositiveInt64(raw string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}
