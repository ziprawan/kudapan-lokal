package appver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kudapan_lokal/internal/server"
)

func buildGooglePlayMockHTML(key, pkg, version, releaseNotes, dateStr string, updatedSec int64) string {
	app := make([]any, 146)
	app[0] = []any{"Umamusume: Pretty Derby"}
	app[77] = []any{pkg}
	app[140] = []any{[]any{[]any{version}}}
	app[144] = []any{nil, []any{nil, releaseNotes}}
	if updatedSec > 0 {
		app[145] = []any{[]any{dateStr, []any{updatedSec, 356000000}}}
	} else {
		app[145] = []any{[]any{dateStr}}
	}
	root := []any{nil, []any{nil, nil, app}, nil}
	payload, _ := json.Marshal(root)
	return fmt.Sprintf(`<html><body>
<script>AF_initDataCallback({key: 'ds:1', hash: '1', data:["unrelated"], sideChannel: {}});</script>
<script>AF_initDataCallback({key: '%s', hash: '5', data:%s, sideChannel: {}});</script>
</body></html>`, key, string(payload))
}

func TestCheckWindows(t *testing.T) {
	t.Run("valid steamcmd payload", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/info/3224770" {
				t.Errorf("unexpected path %q", r.URL.Path)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"status": "success",
				"data": {
					"3224770": {
						"depots": {
							"3224771": {
								"config": {"oslist": "windows"},
								"manifests": {
									"public": {
										"download": "227677872",
										"gid": "804443684008825262",
										"size": "475906840"
									}
								}
							},
							"baselanguages": "english",
							"branches": {
								"public": {
									"buildid": "26751711",
									"timebuildupdated": "1794987285",
									"timeupdated": "1796022261"
								}
							},
							"privatebranches": "1"
						}
					}
				}
			}`))
		}))
		defer srv.Close()

		chk := NewChecker(WithSteamBaseURL(srv.URL + "/v1/info"))
		info, err := chk.CheckWindows(context.Background())
		if err != nil {
			t.Fatalf("CheckWindows() error = %v", err)
		}
		if info.Platform != PlatformWindows || info.BuildID != "26751711" || info.Identifier() != "26751711" {
			t.Fatalf("unexpected Windows VersionInfo: %+v", info)
		}
		if info.DisplayVersion() != "build 26751711" || info.StoreLabel() != "Windows (Steam)" {
			t.Fatalf("unexpected display/label: %q / %q", info.DisplayVersion(), info.StoreLabel())
		}
		if info.ManifestGID != "804443684008825262" || info.DownloadBytes != 227677872 || info.SizeBytes != 475906840 {
			t.Fatalf("unexpected depot metadata: %+v", info)
		}
		if info.UpdatedAt.Unix() != 1796022261 {
			t.Fatalf("UpdatedAt = %d, want 1796022261", info.UpdatedAt.Unix())
		}
	})

	t.Run("fallback to timebuildupdated and optional depot", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{
				"status": "success",
				"data": {
					"3224770": {
						"depots": {
							"branches": {
								"public": {
									"buildid": "26751712",
									"timebuildupdated": "1794987285"
								}
							}
						}
					}
				}
			}`))
		}))
		defer srv.Close()

		chk := NewChecker(WithSteamBaseURL(srv.URL))
		info, err := chk.CheckWindows(context.Background())
		if err != nil {
			t.Fatalf("CheckWindows() error = %v", err)
		}
		if info.BuildID != "26751712" || info.UpdatedAt.Unix() != 1794987285 {
			t.Fatalf("unexpected fallback info: %+v", info)
		}
	})

	t.Run("error cases", func(t *testing.T) {
		cases := []struct {
			name   string
			status int
			body   string
		}{
			{"http 500", http.StatusInternalServerError, "upstream error"},
			{"non-success status", http.StatusOK, `{"status":"error","data":{}}`},
			{"missing buildid", http.StatusOK, `{"status":"success","data":{"3224770":{"depots":{"branches":{"public":{}}}}}}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer srv.Close()

				chk := NewChecker(WithSteamBaseURL(srv.URL))
				if _, err := chk.CheckWindows(context.Background()); err == nil {
					t.Fatalf("expected error for %s, got nil", tc.name)
				}
			})
		}
	})
}

func TestCheckAndroid(t *testing.T) {
	t.Run("non-ds5 key with html break and entities", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("id") != DefaultAndroidPackageID || r.URL.Query().Get("hl") != "en" || r.URL.Query().Get("gl") != "us" {
				t.Errorf("unexpected query: %s", r.URL.RawQuery)
			}
			htmlPage := buildGooglePlayMockHTML("ds:7", DefaultAndroidPackageID, "1.36.0", "Minor bug fixed.<br/>New &amp; improved UI!", "Nov 24, 2026", 1795511878)
			_, _ = w.Write([]byte(htmlPage))
		}))
		defer srv.Close()

		chk := NewChecker(WithGooglePlayBaseURL(srv.URL))
		info, err := chk.CheckAndroid(context.Background())
		if err != nil {
			t.Fatalf("CheckAndroid() error = %v", err)
		}
		if info.Platform != PlatformAndroid || info.Version != "1.36.0" || info.Identifier() != "1.36.0" {
			t.Fatalf("unexpected Android VersionInfo: %+v", info)
		}
		if info.UpdatedAt.Unix() != 1795511878 {
			t.Fatalf("UpdatedAt = %d, want 1795511878", info.UpdatedAt.Unix())
		}
		if info.ReleaseNotes != "Minor bug fixed.\nNew & improved UI!" {
			t.Fatalf("ReleaseNotes = %q", info.ReleaseNotes)
		}
	})

	t.Run("date string fallback when timestamp absent", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			htmlPage := buildGooglePlayMockHTML("ds:5", DefaultAndroidPackageID, "1.36.1", "Hotfix", "Nov 24, 2026", 0)
			_, _ = w.Write([]byte(htmlPage))
		}))
		defer srv.Close()

		chk := NewChecker(WithGooglePlayBaseURL(srv.URL))
		info, err := chk.CheckAndroid(context.Background())
		if err != nil {
			t.Fatalf("CheckAndroid() error = %v", err)
		}
		want := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
		if !info.UpdatedAt.Equal(want) {
			t.Fatalf("UpdatedAt = %v, want %v", info.UpdatedAt, want)
		}
	})

	t.Run("varies with device and missing package errors", func(t *testing.T) {
		variesSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(buildGooglePlayMockHTML("ds:5", DefaultAndroidPackageID, "Varies with device", "", "Nov 24, 2026", 1795511878)))
		}))
		defer variesSrv.Close()

		chk := NewChecker(WithGooglePlayBaseURL(variesSrv.URL))
		if _, err := chk.CheckAndroid(context.Background()); err == nil {
			t.Fatal("expected error for 'Varies with device'")
		}

		missingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(buildGooglePlayMockHTML("ds:5", "com.other.app", "1.0.0", "", "Nov 24, 2026", 1795511878)))
		}))
		defer missingSrv.Close()

		chk2 := NewChecker(WithGooglePlayBaseURL(missingSrv.URL))
		if _, err := chk2.CheckAndroid(context.Background()); err == nil {
			t.Fatal("expected error when package block is missing")
		}
	})
}

func TestCheckIOS(t *testing.T) {
	fixedNow := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	t.Run("valid itunes lookup with cache buster", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if q.Get("id") != DefaultIOSAppID || q.Get("country") != "us" || q.Get("t") != fmt.Sprintf("%d", fixedNow.Unix()) {
				t.Errorf("unexpected query params: %s", r.URL.RawQuery)
			}
			if r.Header.Get("Cache-Control") != "no-cache" {
				t.Errorf("expected Cache-Control: no-cache, got %q", r.Header.Get("Cache-Control"))
			}
			_, _ = w.Write([]byte(`{
				"resultCount": 1,
				"results": [{
					"trackId": 6480433538,
					"bundleId": "com.cygames.umamusume",
					"version": "1.36.0",
					"currentVersionReleaseDate": "2026-11-30T07:02:54Z",
					"releaseNotes": "Minor bug fixed.",
					"fileSizeBytes": "397268992",
					"trackViewUrl": "https://apps.apple.com/us/app/umamusume-pretty-derby/id6480433538?uo=4"
				}]
			}`))
		}))
		defer srv.Close()

		chk := NewChecker(WithITunesBaseURL(srv.URL), WithClock(func() time.Time { return fixedNow }))
		info, err := chk.CheckIOS(context.Background())
		if err != nil {
			t.Fatalf("CheckIOS() error = %v", err)
		}
		if info.Platform != PlatformIOS || info.Version != "1.36.0" || info.SizeBytes != 397268992 || info.ReleaseNotes != "Minor bug fixed." {
			t.Fatalf("unexpected iOS VersionInfo: %+v", info)
		}
		wantDate := time.Date(2026, 11, 30, 7, 2, 54, 0, time.UTC)
		if !info.UpdatedAt.Equal(wantDate) {
			t.Fatalf("UpdatedAt = %v, want %v", info.UpdatedAt, wantDate)
		}
	})

	t.Run("empty results error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"resultCount": 0, "results": []}`))
		}))
		defer srv.Close()

		chk := NewChecker(WithITunesBaseURL(srv.URL))
		if _, err := chk.CheckIOS(context.Background()); err == nil {
			t.Fatal("expected error for empty iTunes results")
		}
	})
}

func TestCheckAllPartialFailure(t *testing.T) {
	steamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","data":{"3224770":{"depots":{"branches":{"public":{"buildid":"26751711","timeupdated":"1796022261"}}}}}}`))
	}))
	defer steamSrv.Close()

	playSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("temporarily unavailable"))
	}))
	defer playSrv.Close()

	iosSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"resultCount":1,"results":[{"version":"1.36.0","currentVersionReleaseDate":"2026-11-30T07:02:54Z"}]}`))
	}))
	defer iosSrv.Close()

	chk := NewChecker(
		WithSteamBaseURL(steamSrv.URL),
		WithGooglePlayBaseURL(playSrv.URL),
		WithITunesBaseURL(iosSrv.URL),
	)
	res := chk.CheckAll(context.Background())
	if len(res.Versions) != 2 || len(res.Errors) != 1 {
		t.Fatalf("unexpected CheckAll counts: versions=%d errors=%d (%+v)", len(res.Versions), len(res.Errors), res)
	}
	if res.Versions[PlatformWindows].BuildID != "26751711" {
		t.Errorf("missing Windows build: %+v", res.Versions[PlatformWindows])
	}
	if res.Versions[PlatformIOS].Version != "1.36.0" {
		t.Errorf("missing iOS version: %+v", res.Versions[PlatformIOS])
	}
	if res.Errors[PlatformAndroid] == nil || !strings.Contains(res.Errors[PlatformAndroid].Error(), "503") {
		t.Errorf("expected Android 503 error, got %v", res.Errors[PlatformAndroid])
	}
}

func TestCompareAndHighestSemVer(t *testing.T) {
	cases := []struct {
		a, b    string
		wantCmp int
		wantOK  bool
	}{
		{"1.35.3", "1.36.0", -1, true},
		{"1.36.0", "1.35.3", 1, true},
		{"1.35.9", "1.35.10", -1, true},
		{"1.36", "1.36.0", 0, true},
		{"v1.36.0", "1.36.0", 0, true},
		{"V2.0.0", "1.99.99", 1, true},
		{"", "1.36.0", 0, false},
		{"1.36.0-beta", "1.36.0", 0, false},
		{"Varies with device", "1.36.0", 0, false},
		{"1..0", "1.0.0", 0, false},
	}
	for _, tc := range cases {
		cmp, ok := CompareSemVer(tc.a, tc.b)
		if cmp != tc.wantCmp || ok != tc.wantOK {
			t.Errorf("CompareSemVer(%q, %q) = (%d, %v), want (%d, %v)", tc.a, tc.b, cmp, ok, tc.wantCmp, tc.wantOK)
		}
	}

	if got := HighestSemVer("", "invalid", "1.35.3", "v1.36.0", "1.35.10"); got != "1.36.0" {
		t.Errorf("HighestSemVer() = %q, want 1.36.0", got)
	}
	if got := HighestSemVer("", "nope"); got != "" {
		t.Errorf("HighestSemVer(invalid) = %q, want empty", got)
	}
}

func TestFormatByteSize(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{-5, "0 B"},
		{512, "512 B"},
		{1536, "1.50 KB"},
		{227677872, "217.13 MB"},
		{475906840, "453.86 MB"},
		{397268992, "378.87 MB"},
		{2 * 1024 * 1024 * 1024, "2.00 GB"},
	}
	for _, tc := range cases {
		if got := FormatByteSize(tc.in); got != tc.want {
			t.Errorf("FormatByteSize(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestNewCheckerForServerJP(t *testing.T) {
	var steamPath, playQuery, itunesQuery string

	steamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		steamPath = r.URL.Path
		_, _ = w.Write([]byte(`{
			"status": "success",
			"data": {
				"3564400": {
					"depots": {
						"3564401": {
							"manifests": {
								"public": {"download": "1000", "gid": "999888777", "size": "2000"}
							}
						},
						"branches": {
							"public": {"buildid": "19001122", "timeupdated": "1796022261"}
						}
					}
				}
			}
		}`))
	}))
	defer steamSrv.Close()

	playSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		playQuery = r.URL.RawQuery
		_, _ = w.Write([]byte(buildGooglePlayMockHTML("ds:5", DefaultJPAndroidPackageID, "2.33.2", "JP update", "Nov 24, 2026", 1795511878)))
	}))
	defer playSrv.Close()

	itunesSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		itunesQuery = r.URL.RawQuery
		_, _ = w.Write([]byte(`{
			"resultCount": 1,
			"results": [{
				"trackId": 1325457827,
				"version": "2.33.2",
				"currentVersionReleaseDate": "2026-11-30T07:02:54Z"
			}]
		}`))
	}))
	defer itunesSrv.Close()

	chk := NewCheckerForServer(server.JP,
		WithSteamBaseURL(steamSrv.URL+"/v1/info"),
		WithGooglePlayBaseURL(playSrv.URL),
		WithITunesBaseURL(itunesSrv.URL),
	)
	res := chk.CheckAll(context.Background())
	if len(res.Errors) != 0 {
		t.Fatalf("unexpected JP CheckAll errors: %+v", res.Errors)
	}
	if steamPath != "/v1/info/3564400" {
		t.Errorf("JP Steam path = %q, want /v1/info/3564400", steamPath)
	}
	if res.Versions[PlatformWindows].BuildID != "19001122" || res.Versions[PlatformWindows].ManifestGID != "999888777" {
		t.Errorf("unexpected JP Windows info: %+v", res.Versions[PlatformWindows])
	}
	if !strings.Contains(playQuery, "id=jp.co.cygames.umamusume") || !strings.Contains(playQuery, "gl=jp") || !strings.Contains(playQuery, "hl=en") {
		t.Errorf("JP Google Play query = %q, want id=jp.co.cygames.umamusume&gl=jp&hl=en", playQuery)
	}
	if res.Versions[PlatformAndroid].Version != "2.33.2" {
		t.Errorf("unexpected JP Android info: %+v", res.Versions[PlatformAndroid])
	}
	if !strings.Contains(itunesQuery, "id=1325457827") || !strings.Contains(itunesQuery, "country=jp") {
		t.Errorf("JP iTunes query = %q, want id=1325457827&country=jp", itunesQuery)
	}
	if res.Versions[PlatformIOS].Version != "2.33.2" {
		t.Errorf("unexpected JP iOS info: %+v", res.Versions[PlatformIOS])
	}
}
