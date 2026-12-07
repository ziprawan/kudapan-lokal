package appver

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestLiveCheckAllAppVersions(t *testing.T) {
	if os.Getenv("UMA_LIVE_TEST") != "1" {
		t.Skip("skipping live app store check; set UMA_LIVE_TEST=1 to query SteamCMD, Google Play, and iTunes")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	res := NewChecker().CheckAll(ctx)
	for _, platform := range SupportedPlatforms {
		if err, ok := res.Errors[platform]; ok {
			t.Errorf("%s check failed: %v", platform, err)
			continue
		}
		info, ok := res.Versions[platform]
		if !ok {
			t.Errorf("%s missing from CheckAll result", platform)
			continue
		}
		if info.Identifier() == "" {
			t.Errorf("%s returned empty identifier: %+v", platform, info)
		}
		t.Logf("%s: %s (updated=%s, download=%d, size=%d, notes=%q)",
			info.StoreLabel(), info.DisplayVersion(), info.UpdatedAt.Format(time.RFC3339),
			info.DownloadBytes, info.SizeBytes, info.ReleaseNotes)
	}
}
