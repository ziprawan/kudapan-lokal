package watcher

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"kudapan_lokal/internal/appver"
	"kudapan_lokal/internal/manifestdb"
	"kudapan_lokal/internal/masterdb"
	"kudapan_lokal/internal/mdbdiff"
	"kudapan_lokal/internal/savedata"
	"kudapan_lokal/internal/server"
)

type fakeAppChecker struct {
	res *appver.CheckAllResult
}

func (f *fakeAppChecker) CheckAll(context.Context) *appver.CheckAllResult {
	return f.res
}

type failingResVerFetcher struct {
	err error
}

func (f *failingResVerFetcher) CheckResourceVersion(context.Context) (*masterdb.ResourceVersionInfo, error) {
	return nil, f.err
}

func (f *failingResVerFetcher) ResolveManifest(context.Context, *masterdb.ResourceVersionInfo) (*masterdb.MasterInfo, error) {
	return nil, f.err
}

func (f *failingResVerFetcher) DownloadMasterInfo(context.Context, *masterdb.MasterInfo, string) error {
	return f.err
}

type fakeFetcher struct {
	resVer        string
	srcDB         string
	versionCalls  int
	manifestCalls int
	downloadCalls int
}

func (f *fakeFetcher) CheckResourceVersion(context.Context) (*masterdb.ResourceVersionInfo, error) {
	f.versionCalls++
	return &masterdb.ResourceVersionInfo{
		ResourceVersion: f.resVer,
	}, nil
}

func (f *fakeFetcher) ResolveManifest(_ context.Context, rv *masterdb.ResourceVersionInfo) (*masterdb.MasterInfo, error) {
	f.manifestCalls++
	return &masterdb.MasterInfo{
		ResourceVersion: rv.ResourceVersion,
		Platform:        "Windows",
	}, nil
}

func (f *fakeFetcher) DownloadMasterInfo(_ context.Context, _ *masterdb.MasterInfo, dstPath string) error {
	f.downloadCalls++
	return copyFileAtomic(f.srcDB, dstPath)
}

type fakeNotifier struct {
	messages []string
	failOn   int
}

func (n *fakeNotifier) SendMessage(_ context.Context, text string) error {
	if n.failOn > 0 && len(n.messages)+1 == n.failOn {
		return errors.New("simulated telegram failure")
	}
	n.messages = append(n.messages, text)
	return nil
}

func TestWatcherSeedDiffRetryAndSkip(t *testing.T) {
	dir := t.TempDir()
	store, err := savedata.LoadOrInit(filepath.Join(dir, "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}

	seedDB := filepath.Join(dir, "seed.mdb")
	newDB := filepath.Join(dir, "server_v2.mdb")
	now := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)

	createWatcherTestDB(t, seedDB, false)
	createWatcherTestDB(t, newDB, true)

	fetcher := &fakeFetcher{resVer: "10008820", srcDB: newDB}
	notifier := &fakeNotifier{failOn: 2} // Fail on 2nd message first to verify atomic retry safety.

	cfg := Config{
		StatePath:        filepath.Join(dir, "state.json"),
		MasterDBPath:     filepath.Join(dir, "master.mdb"),
		SeedMasterDBPath: seedDB,
		Interval:         time.Hour,
	}
	svc, err := New(cfg, store, fetcher, notifier, WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	// First attempt fails sending message 2 -> LastResVer must NOT advance, baseline remains seedDB.
	if _, err := svc.RunOnce(context.Background()); err == nil {
		t.Fatal("expected error when notifier fails")
	}
	stAfterFail, err := LoadState(cfg.StatePath)
	if err != nil {
		t.Fatalf("LoadState() after fail error = %v", err)
	}
	if stAfterFail.LastResVer != "" {
		t.Fatalf("expected LastResVer to stay empty after failed notify, got %q", stAfterFail.LastResVer)
	}

	// Second attempt succeeds and sends both summary and campaign_data messages.
	notifier.failOn = 0
	notifier.messages = nil
	res, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce() retry error = %v", err)
	}
	if !res.Updated || res.OldResVer != savedata.DefaultResVer || res.NewResVer != "10008820" {
		t.Fatalf("unexpected CheckResult: %+v", res)
	}
	if len(res.SentMessages) != 2 {
		t.Fatalf("sent %d messages, want 2: %v", len(res.SentMessages), res.SentMessages)
	}
	if !strings.Contains(res.SentMessages[0], "campaign_data:\n  1 add(s)") {
		t.Errorf("unexpected summary message:\n%s", res.SentMessages[0])
	}
	if !strings.Contains(res.SentMessages[1], "Winter Campaign") ||
		!strings.Contains(res.SentMessages[1], "Starts: 2026-11-23 05:00:00 UTC (in 2 days 5 hours)") ||
		!strings.Contains(res.SentMessages[1], "Ends: 2026-11-30 05:00:00 UTC (in 9 days 5 hours)") {
		t.Errorf("unexpected campaign message:\n%s", res.SentMessages[1])
	}

	// Third run with same RES-VER skips manifest fetches, download, and notification.
	prevVersionCalls := fetcher.versionCalls
	prevManifestCalls := fetcher.manifestCalls
	prevDownloadCalls := fetcher.downloadCalls
	notifier.messages = nil
	resSame, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce() same version error = %v", err)
	}
	if resSame.Updated ||
		fetcher.versionCalls != prevVersionCalls+1 ||
		fetcher.manifestCalls != prevManifestCalls ||
		fetcher.downloadCalls != prevDownloadCalls ||
		len(notifier.messages) != 0 {
		t.Fatalf("expected unchanged run to check RES-VER once and skip manifests/download/notify: res=%+v ver=%d/%d manifest=%d/%d dl=%d/%d msgs=%d",
			resSame, fetcher.versionCalls, prevVersionCalls+1, fetcher.manifestCalls, prevManifestCalls, fetcher.downloadCalls, prevDownloadCalls, len(notifier.messages))
	}
}

func TestWatcherFirstRunWithoutSeedInitializesBaseline(t *testing.T) {
	dir := t.TempDir()
	store, err := savedata.LoadOrInit(filepath.Join(dir, "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}

	srvDB := filepath.Join(dir, "srv.mdb")
	createWatcherTestDB(t, srvDB, true)

	fetcher := &fakeFetcher{resVer: "10008790", srcDB: srvDB}
	notifier := &fakeNotifier{}
	svc, err := New(Config{
		StatePath:    filepath.Join(dir, "state.json"),
		MasterDBPath: filepath.Join(dir, "master.mdb"),
	}, store, fetcher, notifier)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	res, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce() error = %v", err)
	}
	if !res.BaselineInitialized || len(notifier.messages) != 0 {
		t.Fatalf("expected baseline initialization without notifications: %+v msgs=%d", res, len(notifier.messages))
	}
	if fetcher.versionCalls != 1 || fetcher.manifestCalls != 1 || fetcher.downloadCalls != 1 {
		t.Fatalf("unexpected call counts after baseline init: %+v", fetcher)
	}

	// Subsequent check at matching RES-VER skips manifests and download completely.
	resSame, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce() second error = %v", err)
	}
	if resSame.Updated || fetcher.versionCalls != 2 || fetcher.manifestCalls != 1 || fetcher.downloadCalls != 1 {
		t.Fatalf("expected unchanged run to skip manifests/download: res=%+v fetcher=%+v", resSame, fetcher)
	}
}

func TestWatcherVerboseLoggingAndSchedule(t *testing.T) {
	dir := t.TempDir()
	store, err := savedata.LoadOrInit(filepath.Join(dir, "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}

	seedDB := filepath.Join(dir, "seed.mdb")
	newDB := filepath.Join(dir, "server_v2.mdb")
	createWatcherTestDB(t, seedDB, false)
	createWatcherTestDB(t, newDB, true)

	var logBuf bytes.Buffer
	logger := log.New(&logBuf, "", 0)
	now := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)

	fetcher := &fakeFetcher{resVer: "10008820", srcDB: newDB}
	notifier := &fakeNotifier{}

	svc, err := New(Config{
		StatePath:        filepath.Join(dir, "state.json"),
		MasterDBPath:     filepath.Join(dir, "master.mdb"),
		SeedMasterDBPath: seedDB,
		Interval:         time.Hour,
		Verbose:          true,
	}, store, fetcher, notifier, WithLogger(logger), WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	res, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce() error = %v", err)
	}
	svc.LogCheckResult(res, 150*time.Millisecond)

	// Next check at the same RES-VER logs skip of manifest/database fetches.
	if _, err := svc.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce() same RES-VER error = %v", err)
	}

	logs := logBuf.String()
	for _, want := range []string{
		"[en/check] starting update check",
		"[en/check] seeded initial baseline",
		"[en/check] server returned RES-VER=10008820",
		"[en/check] resolving manifest chain for RES-VER=10008820",
		"[en/check] diff complete: 2 table(s) changed, campaign_data (+1 / -0 / ~0)",
		"[en/check]   table campaign_data: +1 / -0 / ~0",
		"[en/check] updated RES-VER " + savedata.DefaultResVer + " -> 10008820",
		"[en/check] RES-VER=10008820 matches local baseline; skipping manifest and database fetches",
		"[en/check] no single_mode_scenario/champions_schedule changes; skipping notification",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs missing %q;\ngot:\n%s", want, logs)
		}
	}

	// Verify Run() logs the default 60s-offset aligned next schedule before arming the timer.
	var runLogBuf bytes.Buffer
	schedTime := time.Date(2026, 11, 21, 14, 50, 12, 0, time.UTC)
	schedSvc, err := New(Config{
		StatePath:    filepath.Join(dir, "state.json"),
		MasterDBPath: filepath.Join(dir, "master.mdb"),
		Interval:     time.Hour,
		CheckOnStart: false,
	}, store, fetcher, notifier, WithLogger(log.New(&runLogBuf, "", 0)), WithClock(func() time.Time { return schedTime }))
	if err != nil {
		t.Fatalf("New(schedSvc) error = %v", err)
	}
	runCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := schedSvc.Run(runCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("schedSvc.Run() error = %v, want context.DeadlineExceeded", err)
	}
	wantSched := "next check scheduled at 2026-11-21 15:01:00 UTC (in 10m48s)"
	if !strings.Contains(runLogBuf.String(), wantSched) {
		t.Errorf("Run() logs missing %q;\ngot:\n%s", wantSched, runLogBuf.String())
	}

	// Verify WithAlignmentOffset overrides default scheduling (including 0s and 90s).
	for _, tc := range []struct {
		offset time.Duration
		want   string
	}{
		{offset: 0, want: "next check scheduled at 2026-11-21 15:00:00 UTC (in 9m48s)"},
		{offset: 90 * time.Second, want: "next check scheduled at 2026-11-21 15:01:30 UTC (in 11m18s)"},
	} {
		var offsetBuf bytes.Buffer
		svcOffset, err := New(Config{
			StatePath:    filepath.Join(dir, "state.json"),
			MasterDBPath: filepath.Join(dir, "master.mdb"),
			Interval:     time.Hour,
			CheckOnStart: false,
		}, store, fetcher, notifier,
			WithLogger(log.New(&offsetBuf, "", 0)),
			WithClock(func() time.Time { return schedTime }),
			WithAlignmentOffset(tc.offset),
		)
		if err != nil {
			t.Fatalf("New(offset=%s) error = %v", tc.offset, err)
		}
		ctxOffset, cancelOffset := context.WithTimeout(context.Background(), 20*time.Millisecond)
		err = svcOffset.Run(ctxOffset)
		cancelOffset()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("svcOffset.Run(offset=%s) error = %v, want context.DeadlineExceeded", tc.offset, err)
		}
		if !strings.Contains(offsetBuf.String(), tc.want) {
			t.Errorf("Run(offset=%s) logs missing %q;\ngot:\n%s", tc.offset, tc.want, offsetBuf.String())
		}
	}

	// Verify New rejects invalid alignment offsets.
	for _, badOffset := range []time.Duration{-1 * time.Second, time.Hour} {
		if _, err := New(Config{
			StatePath:    filepath.Join(dir, "state.json"),
			MasterDBPath: filepath.Join(dir, "master.mdb"),
		}, store, fetcher, notifier, WithAlignmentOffset(badOffset)); err == nil {
			t.Fatalf("New(WithAlignmentOffset(%s)) expected error, got nil", badOffset)
		}
	}
}

func TestNextAlignedTime(t *testing.T) {
	wib := time.FixedZone("WIB", 7*3600)
	cases := []struct {
		name     string
		now      time.Time
		interval time.Duration
		want     time.Time
		wantWait time.Duration
	}{
		{
			name:     "mid hour +07:00",
			now:      time.Date(2026, 11, 22, 14, 50, 12, 0, wib),
			interval: time.Hour,
			want:     time.Date(2026, 11, 22, 15, 1, 0, 0, wib),
			wantWait: 10*time.Minute + 48*time.Second,
		},
		{
			name:     "top of hour before offset +07:00",
			now:      time.Date(2026, 11, 22, 15, 0, 0, 0, wib),
			interval: time.Hour,
			want:     time.Date(2026, 11, 22, 15, 1, 0, 0, wib),
			wantWait: time.Minute,
		},
		{
			name:     "exact aligned target +07:00",
			now:      time.Date(2026, 11, 22, 15, 1, 0, 0, wib),
			interval: time.Hour,
			want:     time.Date(2026, 11, 22, 16, 1, 0, 0, wib),
			wantWait: time.Hour,
		},
		{
			name:     "midnight rollover +07:00",
			now:      time.Date(2026, 11, 22, 23, 59, 59, 0, wib),
			interval: time.Hour,
			want:     time.Date(2026, 11, 23, 0, 1, 0, 0, wib),
			wantWait: time.Minute + time.Second,
		},
		{
			name:     "sub-hour interval",
			now:      time.Date(2026, 11, 22, 14, 7, 30, 0, time.UTC),
			interval: 15 * time.Minute,
			want:     time.Date(2026, 11, 22, 14, 15, 0, 0, time.UTC),
			wantWait: 7*time.Minute + 30*time.Second,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NextAlignedTime(tc.now, tc.interval)
			if !got.Equal(tc.want) {
				t.Errorf("NextAlignedTime(%v, %s) = %v, want %v", tc.now, tc.interval, got, tc.want)
			}
			if wait := got.Sub(tc.now); wait != tc.wantWait {
				t.Errorf("wait = %s, want %s", wait, tc.wantWait)
			}
		})
	}
}

func TestNextAlignedTimeWithOffset(t *testing.T) {
	wib := time.FixedZone("WIB", 7*3600)
	cases := []struct {
		name     string
		now      time.Time
		interval time.Duration
		offset   time.Duration
		want     time.Time
		wantWait time.Duration
	}{
		{
			name:     "0s offset mid hour",
			now:      time.Date(2026, 11, 22, 14, 50, 12, 0, wib),
			interval: time.Hour,
			offset:   0,
			want:     time.Date(2026, 11, 22, 15, 0, 0, 0, wib),
			wantWait: 9*time.Minute + 48*time.Second,
		},
		{
			name:     "0s offset exact hour",
			now:      time.Date(2026, 11, 22, 15, 0, 0, 0, wib),
			interval: time.Hour,
			offset:   0,
			want:     time.Date(2026, 11, 22, 16, 0, 0, 0, wib),
			wantWait: time.Hour,
		},
		{
			name:     "30s offset between :00:00 and :00:30",
			now:      time.Date(2026, 11, 22, 15, 0, 10, 0, wib),
			interval: time.Hour,
			offset:   30 * time.Second,
			want:     time.Date(2026, 11, 22, 15, 0, 30, 0, wib),
			wantWait: 20 * time.Second,
		},
		{
			name:     "60s offset between :00:00 and :01:00",
			now:      time.Date(2026, 11, 22, 15, 0, 45, 0, wib),
			interval: time.Hour,
			offset:   60 * time.Second,
			want:     time.Date(2026, 11, 22, 15, 1, 0, 0, wib),
			wantWait: 15 * time.Second,
		},
		{
			name:     "90s offset exact boundary",
			now:      time.Date(2026, 11, 22, 15, 1, 30, 0, wib),
			interval: time.Hour,
			offset:   90 * time.Second,
			want:     time.Date(2026, 11, 22, 16, 1, 30, 0, wib),
			wantWait: time.Hour,
		},
		{
			name:     "120s offset midnight rollover",
			now:      time.Date(2026, 11, 22, 23, 59, 59, 0, wib),
			interval: time.Hour,
			offset:   120 * time.Second,
			want:     time.Date(2026, 11, 23, 0, 2, 0, 0, wib),
			wantWait: 2*time.Minute + time.Second,
		},
		{
			name:     "sub-hour interval ignores hour offset",
			now:      time.Date(2026, 11, 22, 14, 7, 30, 0, time.UTC),
			interval: 15 * time.Minute,
			offset:   90 * time.Second,
			want:     time.Date(2026, 11, 22, 14, 15, 0, 0, time.UTC),
			wantWait: 7*time.Minute + 30*time.Second,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NextAlignedTimeWithOffset(tc.now, tc.interval, tc.offset)
			if !got.Equal(tc.want) {
				t.Errorf("NextAlignedTimeWithOffset(%v, %s, %s) = %v, want %v", tc.now, tc.interval, tc.offset, got, tc.want)
			}
			if wait := got.Sub(tc.now); wait != tc.wantWait {
				t.Errorf("wait = %s, want %s", wait, tc.wantWait)
			}
		})
	}
}

func TestWatcherThirdMessageForScenarioAndChampions(t *testing.T) {
	dir := t.TempDir()
	store, err := savedata.LoadOrInit(filepath.Join(dir, "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}

	seedDB := filepath.Join(dir, "seed.mdb")
	newDB := filepath.Join(dir, "server_v2.mdb")
	now := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)

	createWatcherTestDB(t, seedDB, false)
	createWatcherTestDB(t, newDB, true)
	addScheduleDiffTestTables(t, seedDB, false)
	addScheduleDiffTestTables(t, newDB, true)

	fetcher := &fakeFetcher{resVer: "10008820", srcDB: newDB}
	notifier := &fakeNotifier{}
	cfg := Config{
		StatePath:        filepath.Join(dir, "state.json"),
		MasterDBPath:     filepath.Join(dir, "master.mdb"),
		SeedMasterDBPath: seedDB,
		Interval:         time.Hour,
	}
	svc, err := New(cfg, store, fetcher, notifier, WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	res, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce() error = %v", err)
	}
	if len(res.SentMessages) != 3 {
		t.Fatalf("sent %d messages, want 3: %v", len(res.SentMessages), res.SentMessages)
	}
	msg3 := res.SentMessages[2]
	idxScenario := strings.Index(msg3, "single_mode_scenario changes")
	idxChampions := strings.Index(msg3, "champions_schedule changes")
	idxStory := strings.Index(msg3, "story_event_data changes")
	if idxScenario < 0 || idxChampions <= idxScenario || idxStory <= idxChampions ||
		!strings.Contains(msg3, "Grandmasters") ||
		!strings.Contains(msg3, "Pisces Cup") ||
		!strings.Contains(msg3, "Leap into a New World!") {
		t.Errorf("unexpected third message:\n%s", msg3)
	}
}

func TestWatcherSecondMessageIncludesAnnounceData(t *testing.T) {
	dir := t.TempDir()
	store, err := savedata.LoadOrInit(filepath.Join(dir, "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}

	seedDB := filepath.Join(dir, "seed.mdb")
	newDB := filepath.Join(dir, "server_v2.mdb")
	now := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)

	createWatcherTestDB(t, seedDB, false)
	createWatcherTestDB(t, newDB, true)
	addAnnounceDiffTestTables(t, seedDB, false, now)
	addAnnounceDiffTestTables(t, newDB, true, now)

	fetcher := &fakeFetcher{resVer: "10008820", srcDB: newDB}
	notifier := &fakeNotifier{}
	cfg := Config{
		StatePath:        filepath.Join(dir, "state.json"),
		MasterDBPath:     filepath.Join(dir, "master.mdb"),
		SeedMasterDBPath: seedDB,
		Interval:         time.Hour,
	}
	svc, err := New(cfg, store, fetcher, notifier, WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	res, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce() error = %v", err)
	}
	if len(res.SentMessages) != 2 {
		t.Fatalf("sent %d messages, want 2: %v", len(res.SentMessages), res.SentMessages)
	}
	msg2 := res.SentMessages[1]
	for _, want := range []string{
		"campaign_data changes",
		"Winter Campaign",
		"announce_data changes",
		"[Beyond the Horizon] Tokai Teio",
		"Type: Character",
		"[Fire at My Heels] Kitasan Black",
		"Type: Support Card",
	} {
	if !strings.Contains(msg2, want) {
			t.Errorf("second message missing %q:\n%s", want, msg2)
		}
	}
}

func TestWatcherOnUpdateCallback(t *testing.T) {
	dir := t.TempDir()
	store, err := savedata.LoadOrInit(filepath.Join(dir, "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}

	seedDB := filepath.Join(dir, "seed.mdb")
	newDB := filepath.Join(dir, "server_v2.mdb")
	now := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)

	createWatcherTestDB(t, seedDB, false)
	createWatcherTestDB(t, newDB, true)

	fetcher := &fakeFetcher{resVer: "10008900", srcDB: newDB}
	notifier := &fakeNotifier{}
	var callbackCalls int
	var gotNewVer string

	svc, err := New(Config{
		StatePath:        filepath.Join(dir, "state.json"),
		MasterDBPath:     filepath.Join(dir, "master.mdb"),
		SeedMasterDBPath: seedDB,
		Interval:         time.Hour,
	}, store, fetcher, notifier,
		WithClock(func() time.Time { return now }),
		WithOnUpdate(func(_ context.Context, _, newResVer string, diff *mdbdiff.DiffResult, _ time.Time) {
			callbackCalls++
			gotNewVer = newResVer
			if diff == nil || len(diff.Campaign.Added) != 1 {
				t.Errorf("unexpected callback diff: %+v", diff)
			}
		}),
	)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	if _, err := svc.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce(update) error = %v", err)
	}
	if callbackCalls != 1 || gotNewVer != "10008900" {
		t.Fatalf("callbackCalls=%d gotNewVer=%q, want 1 and 10008900", callbackCalls, gotNewVer)
	}

	// Unchanged RES-VER must not re-invoke callback.
	if _, err := svc.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce(unchanged) error = %v", err)
	}
	if callbackCalls != 1 {
		t.Fatalf("callbackCalls after unchanged check = %d, want 1", callbackCalls)
	}
}

type fakeManifestSyncer struct {
	syncedVer string
	syncCalls int
	needCalls int
	lastPath  string
}

func (f *fakeManifestSyncer) NeedsSync(dbPath, resVer string) (bool, error) {
	f.needCalls++
	f.lastPath = dbPath
	return f.syncedVer != resVer, nil
}

func (f *fakeManifestSyncer) Sync(_ context.Context, dbPath string, rv *masterdb.ResourceVersionInfo) (*manifestdb.SyncResult, error) {
	f.syncCalls++
	f.lastPath = dbPath
	created := f.syncedVer == ""
	f.syncedVer = rv.ResourceVersion
	return &manifestdb.SyncResult{
		ResourceVersion:  rv.ResourceVersion,
		Created:          created,
		FetchedManifests: 2,
		Added:            10,
	}, nil
}

func TestWatcherManifestSyncLifecycle(t *testing.T) {
	dir := t.TempDir()
	store, err := savedata.LoadOrInit(filepath.Join(dir, "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}

	v1DB := filepath.Join(dir, "v1.mdb")
	v2DB := filepath.Join(dir, "v2.mdb")
	createWatcherTestDB(t, v1DB, false)
	createWatcherTestDB(t, v2DB, true)

	statePath := filepath.Join(dir, "state.json")
	masterPath := filepath.Join(dir, "master.mdb")
	manifestPath := filepath.Join(dir, "manifest.db")

	fetcher := &fakeFetcher{resVer: "10008790", srcDB: v1DB}
	notifier := &fakeNotifier{}
	syncer := &fakeManifestSyncer{}

	svc, err := New(Config{
		StatePath:    statePath,
		MasterDBPath: masterPath,
		Interval:     time.Hour,
	}, store, fetcher, notifier,
		WithClock(func() time.Time { return time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC) }),
		WithManifestSync(manifestPath, syncer),
	)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	// 1. Initial baseline initializes master.mdb AND creates manifest.db.
	resInit, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce(init) error = %v", err)
	}
	if !resInit.BaselineInitialized || resInit.ManifestSync == nil || !resInit.ManifestSync.Created || syncer.syncCalls != 1 || syncer.lastPath != manifestPath {
		t.Fatalf("expected initial manifest sync: res=%+v syncer=%+v", resInit, syncer)
	}

	// 2. Unchanged RES-VER with existing up-to-date manifest.db skips Sync.
	resSkip, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce(skip) error = %v", err)
	}
	if resSkip.Updated || resSkip.ManifestSync != nil || syncer.syncCalls != 1 {
		t.Fatalf("expected manifest sync skipped when up to date: res=%+v syncer=%+v", resSkip, syncer)
	}

	// 3. Unchanged RES-VER when manifest.db is missing (simulated via cleared syncedVer) recreates manifest.db.
	syncer.syncedVer = ""
	resRecreate, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce(recreate) error = %v", err)
	}
	if resRecreate.Updated || resRecreate.ManifestSync == nil || !resRecreate.ManifestSync.Created || syncer.syncCalls != 2 {
		t.Fatalf("expected manifest sync on missing DB during unchanged RES-VER: res=%+v syncer=%+v", resRecreate, syncer)
	}

	// 4. New RES-VER updates manifest.db before notifications; retry after notify failure does not re-sync manifest.db.
	fetcher.resVer = "10008800"
	fetcher.srcDB = v2DB
	notifier.failOn = 1
	if _, err := svc.RunOnce(context.Background()); err == nil {
		t.Fatal("expected error when notifier fails")
	}
	if syncer.syncCalls != 3 || syncer.syncedVer != "10008800" {
		t.Fatalf("expected manifest sync to commit before notification failure: syncer=%+v", syncer)
	}

	notifier.failOn = 0
	resUpd, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce(retry after notify fail) error = %v", err)
	}
	if !resUpd.Updated || syncer.syncCalls != 3 {
		t.Fatalf("expected retry not to re-sync already updated manifest.db: res=%+v syncer=%+v", resUpd, syncer)
	}
}

func addAnnounceDiffTestTables(t *testing.T, path string, isNew bool, now time.Time) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open() error = %v", err)
	}
	defer db.Close()

	stmts := []string{
		`CREATE TABLE announce_data (id INTEGER PRIMARY KEY, announce_type INTEGER NOT NULL, announce_id INTEGER NOT NULL, priority INTEGER NOT NULL, start_date INTEGER NOT NULL, end_date INTEGER NOT NULL)`,
		`CREATE TABLE announce_character (id INTEGER PRIMARY KEY, movie_id INTEGER NOT NULL, can_end_second INTEGER NOT NULL)`,
		`CREATE TABLE announce_support_card (id INTEGER PRIMARY KEY, type INTEGER NOT NULL, cuts_pattern INTEGER NOT NULL, support_card_id_a INTEGER NOT NULL, support_card_id_b INTEGER NOT NULL, support_card_id_c INTEGER NOT NULL)`,
		`CREATE TABLE gacha_available (gacha_id INTEGER NOT NULL, card_id INTEGER NOT NULL, card_type INTEGER NOT NULL, rarity INTEGER NOT NULL, odds INTEGER NOT NULL, is_pickup INTEGER NOT NULL, recommend_order INTEGER NOT NULL, is_prize_selectable INTEGER NOT NULL, PRIMARY KEY(gacha_id, card_id))`,
	}
	if isNew {
		start := now.Add(24 * time.Hour).Unix()
		end := now.Add(10 * 24 * time.Hour).Unix()
		stmts = append(stmts,
			`INSERT INTO text_data VALUES (4, 4, 100302, '[Beyond the Horizon] Tokai Teio'), (75, 75, 30028, '[Fire at My Heels] Kitasan Black')`,
			`INSERT INTO announce_character VALUES (104, 30010, 11800)`,
			`INSERT INTO announce_support_card VALUES (504, 3, 2, 30028, 0, 0)`,
			`INSERT INTO gacha_available VALUES (30010, 100302, 1, 3, 75000, 1, 1, 0)`,
			`INSERT INTO announce_data VALUES (30010, 1, 104, 1, `+itoa(start)+`, `+itoa(end)+`), (30011, 2, 504, 1, `+itoa(start)+`, `+itoa(end)+`)`,
		)
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("exec %q: %v", s, err)
		}
	}
}

func addScheduleDiffTestTables(t *testing.T, path string, isNew bool) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open() error = %v", err)
	}
	defer db.Close()

	stmts := []string{
		`CREATE TABLE single_mode_scenario (id INTEGER PRIMARY KEY, start_date INTEGER NOT NULL, end_date INTEGER NOT NULL, max_speed INTEGER NOT NULL, max_stamina INTEGER NOT NULL, max_pow INTEGER NOT NULL, max_guts INTEGER NOT NULL, max_wiz INTEGER NOT NULL)`,
		`CREATE TABLE champions_schedule (id INTEGER PRIMARY KEY, resource_id INTEGER NOT NULL, start_date INTEGER NOT NULL, end_date INTEGER NOT NULL)`,
		`CREATE TABLE story_event_data (story_event_id INTEGER PRIMARY KEY, announce_id INTEGER NOT NULL, consume_tp_ratio INTEGER NOT NULL, bonus_reward_ratio INTEGER NOT NULL, notice_date INTEGER NOT NULL, start_date INTEGER NOT NULL, middle_date_01 INTEGER NOT NULL, middle_date_02 INTEGER NOT NULL, ending_date INTEGER NOT NULL, end_date INTEGER NOT NULL)`,
		`INSERT INTO single_mode_scenario VALUES (1, 1700000000, 1800000000, 200, 200, 200, 200, 200)`,
		`INSERT INTO champions_schedule VALUES (22, 2, 1794952800, 1795816799)`,
		`INSERT INTO story_event_data VALUES (1022, 22, 100, 100, 1793916000, 1794261600, 1794600000, 1795000000, 1795471199, 1795730399)`,
	}
	if isNew {
		start := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC).Unix()
		end := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC).Unix()
		stmts = append(stmts,
			`INSERT INTO text_data VALUES (119, 119, 5, 'Grandmasters'), (206, 206, 23, 'Pisces Cup'), (189, 189, 1023, 'Leap into a New World!')`,
			`INSERT INTO single_mode_scenario VALUES (5, `+itoa(start)+`, 2524608000, 300, 300, 300, 300, 400)`,
			`INSERT INTO champions_schedule VALUES (23, 3, `+itoa(start)+`, `+itoa(end)+`)`,
			`INSERT INTO story_event_data VALUES (1023, 23, 100, 100, `+itoa(start)+`, `+itoa(start)+`, `+itoa(start)+`, `+itoa(start)+`, `+itoa(end)+`, `+itoa(end)+`)`,
		)
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("exec %q: %v", s, err)
		}
	}
}

func createWatcherTestDB(t *testing.T, path string, withNewCampaign bool) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open() error = %v", err)
	}
	defer db.Close()

	stmts := []string{
		`CREATE TABLE campaign_data (campaign_id INTEGER PRIMARY KEY, effect_type_1 INTEGER NOT NULL, start_time INTEGER NOT NULL, end_time INTEGER NOT NULL)`,
		`CREATE TABLE text_data (id INTEGER NOT NULL, category INTEGER NOT NULL, "index" INTEGER NOT NULL, text TEXT NOT NULL, PRIMARY KEY(category, "index"))`,
		`INSERT INTO campaign_data VALUES (1, 2, 1790000000, 1790500000)`,
		`INSERT INTO text_data VALUES (187, 187, 1, 'Existing'), (188, 188, 1, 'Existing desc')`,
	}
	if withNewCampaign {
		start := time.Date(2026, 11, 23, 5, 0, 0, 0, time.UTC).Unix()
		end := time.Date(2026, 11, 30, 5, 0, 0, 0, time.UTC).Unix()
		stmts = append(stmts,
			`INSERT INTO campaign_data VALUES (2, 1, `+itoa(start)+`, `+itoa(end)+`)`,
			`INSERT INTO text_data VALUES (187, 187, 2, 'Winter Campaign'), (188, 188, 2, 'Earn extra points!')`,
		)
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("exec %q: %v", s, err)
		}
	}
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func TestWatcherAppVersionInitBumpAndUpdate(t *testing.T) {
	dir := t.TempDir()
	store, err := savedata.LoadOrInit(filepath.Join(dir, "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}
	if store.Data().AppVer != savedata.DefaultAppVer {
		t.Fatalf("initial AppVer = %q, want %q", store.Data().AppVer, savedata.DefaultAppVer)
	}
	// Simulate an older persisted savedata.json so Run 1 verifies forward app_ver syncing during baseline init.
	if err := store.Update(func(d *savedata.Data) error {
		d.AppVer = "1.35.3"
		return nil
	}); err != nil {
		t.Fatalf("store.Update() error = %v", err)
	}

	dbPath := filepath.Join(dir, "master.mdb")
	createWatcherTestDB(t, dbPath, false)
	statePath := filepath.Join(dir, "state.json")
	if err := SaveStateAtomic(statePath, State{LastResVer: "10008810"}); err != nil {
		t.Fatalf("SaveStateAtomic() error = %v", err)
	}

	fetcher := &fakeFetcher{resVer: "10008810", srcDB: dbPath}
	notifier := &fakeNotifier{}
	appChecker := &fakeAppChecker{
		res: &appver.CheckAllResult{
			Versions: map[string]appver.VersionInfo{
				appver.PlatformWindows: {
					Platform:      appver.PlatformWindows,
					BuildID:       "26751711",
					ManifestGID:   "804443684008825262",
					UpdatedAt:     time.Unix(1796022261, 0).UTC(),
					DownloadBytes: 227677872,
					SizeBytes:     475906840,
				},
				appver.PlatformAndroid: {
					Platform:     appver.PlatformAndroid,
					Version:      "1.36.0",
					UpdatedAt:    time.Unix(1795511878, 0).UTC(),
					ReleaseNotes: "Minor bug fixed.",
				},
				appver.PlatformIOS: {
					Platform:     appver.PlatformIOS,
					Version:      "1.36.0",
					UpdatedAt:    time.Unix(1796022174, 0).UTC(),
					SizeBytes:    397268992,
					ReleaseNotes: "Minor bug fixed.",
				},
			},
		},
	}

	var callbackUpdates [][]appver.Update
	svc, err := New(Config{
		StatePath:    statePath,
		MasterDBPath: dbPath,
		Interval:     time.Hour,
	}, store, fetcher, notifier,
		WithAppVersionChecker(appChecker),
		WithOnAppUpdate(func(_ context.Context, updates []appver.Update, _ time.Time) {
			callbackUpdates = append(callbackUpdates, updates)
		}),
	)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	// Run 1: seeds all 3 platforms silently, bumps savedata.json app_ver to 1.36.0.
	res1, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce(1) error = %v", err)
	}
	if len(res1.SentMessages) != 0 || len(notifier.messages) != 0 || len(callbackUpdates) != 0 {
		t.Fatalf("expected silent baseline init, got sent=%d msgs=%d cb=%d", len(res1.SentMessages), len(notifier.messages), len(callbackUpdates))
	}
	if res1.AppVersionCheck == nil || len(res1.AppVersionCheck.Initialized) != 3 || res1.AppVersionCheck.SavedAppVer != "1.36.0" {
		t.Fatalf("unexpected AppVersionCheck on run 1: %+v", res1.AppVersionCheck)
	}
	if got := store.Data().AppVer; got != "1.36.0" {
		t.Fatalf("savedata AppVer = %q, want 1.36.0", got)
	}
	st1, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState() error = %v", err)
	}
	if st1.AppVersions[appver.PlatformWindows].BuildID != "26751711" ||
		st1.AppVersions[appver.PlatformAndroid].Version != "1.36.0" ||
		st1.AppVersions[appver.PlatformIOS].Version != "1.36.0" {
		t.Fatalf("unexpected seeded AppVersions: %+v", st1.AppVersions)
	}

	// Run 2: unchanged versions produce no messages or callback.
	res2, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce(2) error = %v", err)
	}
	if len(res2.SentMessages) != 0 || len(notifier.messages) != 0 || len(callbackUpdates) != 0 {
		t.Fatalf("expected no alerts on unchanged run, got sent=%d cb=%d", len(notifier.messages), len(callbackUpdates))
	}

	// Run 3: Windows and Android update simultaneously -> 1 combined Telegram msg + callback + savedata bump.
	appChecker.res.Versions[appver.PlatformWindows] = appver.VersionInfo{
		Platform:      appver.PlatformWindows,
		BuildID:       "26800000",
		ManifestGID:   "900000000000000000",
		UpdatedAt:     time.Unix(1796500000, 0).UTC(),
		DownloadBytes: 230000000,
		SizeBytes:     480000000,
	}
	appChecker.res.Versions[appver.PlatformAndroid] = appver.VersionInfo{
		Platform:     appver.PlatformAndroid,
		Version:      "1.37.0",
		UpdatedAt:    time.Unix(1796500000, 0).UTC(),
		ReleaseNotes: "New features!",
	}

	res3, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce(3) error = %v", err)
	}
	if len(res3.SentMessages) != 1 || len(notifier.messages) != 1 {
		t.Fatalf("expected 1 combined app update message, got %d", len(notifier.messages))
	}
	msg := notifier.messages[0]
	for _, want := range []string{"Windows (Steam)", "build 26751711", "build 26800000", "Android (Google Play)", "1.36.0", "1.37.0"} {
		if !strings.Contains(msg, want) {
			t.Errorf("app update message missing %q:\n%s", want, msg)
		}
	}
	if len(callbackUpdates) != 1 || len(callbackUpdates[0]) != 2 {
		t.Fatalf("expected 1 callback with 2 platform updates, got %+v", callbackUpdates)
	}
	if got := store.Data().AppVer; got != "1.37.0" {
		t.Fatalf("savedata AppVer = %q, want 1.37.0", got)
	}
	st3, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState() error = %v", err)
	}
	if st3.AppVersions[appver.PlatformWindows].BuildID != "26800000" || st3.AppVersions[appver.PlatformAndroid].Version != "1.37.0" {
		t.Fatalf("unexpected updated AppVersions in state.json: %+v", st3.AppVersions)
	}
}

func TestWatcherAppVersionStaleCacheAndRetrySafety(t *testing.T) {
	dir := t.TempDir()
	store, err := savedata.LoadOrInit(filepath.Join(dir, "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}
	_ = store.Update(func(d *savedata.Data) error {
		d.AppVer = "1.36.0"
		return nil
	})

	dbPath := filepath.Join(dir, "master.mdb")
	createWatcherTestDB(t, dbPath, false)
	statePath := filepath.Join(dir, "state.json")
	if err := SaveStateAtomic(statePath, State{
		LastResVer: "10008810",
		AppVersions: map[string]AppVersionState{
			appver.PlatformWindows: {BuildID: "26751711", UpdatedAt: 1796022261},
			appver.PlatformAndroid: {Version: "1.36.0", UpdatedAt: 1795511878},
			appver.PlatformIOS:     {Version: "1.36.0", UpdatedAt: 1796022174},
		},
	}); err != nil {
		t.Fatalf("SaveStateAtomic() error = %v", err)
	}

	fetcher := &fakeFetcher{resVer: "10008810", srcDB: dbPath}
	notifier := &fakeNotifier{}
	appChecker := &fakeAppChecker{
		res: &appver.CheckAllResult{
			Versions: map[string]appver.VersionInfo{
				appver.PlatformWindows: {Platform: appver.PlatformWindows, BuildID: "26700000", UpdatedAt: time.Unix(1795000000, 0).UTC()},
				appver.PlatformAndroid: {Platform: appver.PlatformAndroid, Version: "1.35.9", UpdatedAt: time.Unix(1795000000, 0).UTC()},
				appver.PlatformIOS:     {Platform: appver.PlatformIOS, Version: "1.35.3", UpdatedAt: time.Unix(1795000000, 0).UTC()},
			},
		},
	}

	svc, err := New(Config{
		StatePath:    statePath,
		MasterDBPath: dbPath,
		Interval:     time.Hour,
	}, store, fetcher, notifier, WithAppVersionChecker(appChecker))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	// Stale/older versions must be ignored without alerting or downgrading state/savedata.
	if _, err := svc.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce(stale) error = %v", err)
	}
	if len(notifier.messages) != 0 {
		t.Fatalf("expected 0 alerts on stale cache responses, got %d", len(notifier.messages))
	}
	if store.Data().AppVer != "1.36.0" {
		t.Fatalf("savedata AppVer downgraded to %q", store.Data().AppVer)
	}
	stStale, _ := LoadState(statePath)
	if stStale.AppVersions[appver.PlatformWindows].BuildID != "26751711" || stStale.AppVersions[appver.PlatformAndroid].Version != "1.36.0" {
		t.Fatalf("state.json mutated on stale responses: %+v", stStale.AppVersions)
	}

	// Forward update with Telegram failure -> savedata bumps, but state.json stays at 1.36.0 for retry.
	appChecker.res.Versions[appver.PlatformAndroid] = appver.VersionInfo{
		Platform: appver.PlatformAndroid,
		Version:  "1.37.0",
	}
	notifier.failOn = 1
	if _, err := svc.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce(notify fail) should be non-fatal, got error = %v", err)
	}
	if store.Data().AppVer != "1.37.0" {
		t.Fatalf("expected savedata AppVer bumped to 1.37.0 even on notify failure, got %q", store.Data().AppVer)
	}
	stAfterFail, _ := LoadState(statePath)
	if stAfterFail.AppVersions[appver.PlatformAndroid].Version != "1.36.0" {
		t.Fatalf("expected state.json Android version to remain 1.36.0 after notify failure, got %q", stAfterFail.AppVersions[appver.PlatformAndroid].Version)
	}

	// Retry succeeds and advances state.json to 1.37.0.
	notifier.failOn = 0
	if _, err := svc.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce(retry) error = %v", err)
	}
	if len(notifier.messages) != 1 || !strings.Contains(notifier.messages[0], "1.37.0") {
		t.Fatalf("expected retry notification for 1.37.0, got %+v", notifier.messages)
	}
	stAfterRetry, _ := LoadState(statePath)
	if stAfterRetry.AppVersions[appver.PlatformAndroid].Version != "1.37.0" {
		t.Fatalf("expected state.json Android version 1.37.0 after retry, got %q", stAfterRetry.AppVersions[appver.PlatformAndroid].Version)
	}
}

func TestWatcherAppVersionPreservedAcrossResVerUpdateAndAPIFailure(t *testing.T) {
	dir := t.TempDir()
	store, err := savedata.LoadOrInit(filepath.Join(dir, "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}

	baseDB := filepath.Join(dir, "master.mdb")
	newDB := filepath.Join(dir, "master_v2.mdb")
	createWatcherTestDB(t, baseDB, false)
	createWatcherTestDB(t, newDB, true)

	statePath := filepath.Join(dir, "state.json")
	if err := SaveStateAtomic(statePath, State{
		LastResVer: "10008810",
		AppVersions: map[string]AppVersionState{
			appver.PlatformWindows: {BuildID: "26751711", UpdatedAt: 1796022261},
			appver.PlatformAndroid: {Version: "1.36.0", UpdatedAt: 1795511878},
		},
	}); err != nil {
		t.Fatalf("SaveStateAtomic() error = %v", err)
	}

	// 1. RES-VER updates while one store fails -> app_versions preserved and RES-VER check succeeds.
	fetcher := &fakeFetcher{resVer: "10008820", srcDB: newDB}
	notifier := &fakeNotifier{}
	appChecker := &fakeAppChecker{
		res: &appver.CheckAllResult{
			Versions: map[string]appver.VersionInfo{
				appver.PlatformWindows: {Platform: appver.PlatformWindows, BuildID: "26751711", UpdatedAt: time.Unix(1796022261, 0).UTC()},
				appver.PlatformAndroid: {Platform: appver.PlatformAndroid, Version: "1.36.0", UpdatedAt: time.Unix(1795511878, 0).UTC()},
			},
			Errors: map[string]error{
				appver.PlatformIOS: errors.New("itunes timeout"),
			},
		},
	}

	svc, err := New(Config{
		StatePath:    statePath,
		MasterDBPath: baseDB,
		Interval:     time.Hour,
	}, store, fetcher, notifier, WithAppVersionChecker(appChecker))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	res, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce(res-ver update with partial store error) error = %v", err)
	}
	if !res.Updated || res.NewResVer != "10008820" {
		t.Fatalf("expected RES-VER update to 10008820, got %+v", res)
	}
	if res.AppVersionCheck == nil || res.AppVersionCheck.Errors[appver.PlatformIOS] == nil {
		t.Fatalf("expected recorded iOS error, got %+v", res.AppVersionCheck)
	}
	stAfterResVer, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState() error = %v", err)
	}
	if stAfterResVer.LastResVer != "10008820" ||
		stAfterResVer.AppVersions[appver.PlatformWindows].BuildID != "26751711" ||
		stAfterResVer.AppVersions[appver.PlatformAndroid].Version != "1.36.0" {
		t.Fatalf("app_versions not preserved across RES-VER update: %+v", stAfterResVer)
	}

	// 2. Game API fails (maintenance / forced update) -> app check STILL ran first, bumped savedata, notified, and saved state.
	appChecker.res = &appver.CheckAllResult{
		Versions: map[string]appver.VersionInfo{
			appver.PlatformAndroid: {Platform: appver.PlatformAndroid, Version: "1.38.0"},
		},
	}
	notifier2 := &fakeNotifier{}
	maintSvc, err := New(Config{
		StatePath:    statePath,
		MasterDBPath: baseDB,
		Interval:     time.Hour,
	}, store, &failingResVerFetcher{err: errors.New("result_code=205")}, notifier2, WithAppVersionChecker(appChecker))
	if err != nil {
		t.Fatalf("New(maint) error = %v", err)
	}
	if _, err := maintSvc.RunOnce(context.Background()); err == nil {
		t.Fatal("expected error from failing CheckResourceVersion")
	}
	if store.Data().AppVer != "1.38.0" {
		t.Fatalf("expected savedata AppVer bumped to 1.38.0 prior to API failure, got %q", store.Data().AppVer)
	}
	if len(notifier2.messages) != 1 || !strings.Contains(notifier2.messages[0], "1.38.0") {
		t.Fatalf("expected app update alert even when game API failed, got %+v", notifier2.messages)
	}
	stAfterMaint, _ := LoadState(statePath)
	if stAfterMaint.AppVersions[appver.PlatformAndroid].Version != "1.38.0" {
		t.Fatalf("expected Android state persisted at 1.38.0, got %+v", stAfterMaint.AppVersions)
	}
}

func TestWatcherMultiServerConcurrentAndJPPinnedAppVer(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	sf, err := savedata.LoadOrInitState(statePath)
	if err != nil {
		t.Fatalf("LoadOrInitState: %v", err)
	}

	enBase := filepath.Join(dir, "en", "master.mdb")
	jpBase := filepath.Join(dir, "jp", "master.mdb")
	enNew := filepath.Join(dir, "en_new.mdb")
	jpNew := filepath.Join(dir, "jp_new.mdb")
	createWatcherTestDB(t, enNew, true)
	createWatcherTestDB(t, jpNew, true)

	enFetcher := &fakeFetcher{resVer: "10009001", srcDB: enNew}
	jpFetcher := &fakeFetcher{resVer: "10021599:TXjBqNhXf4Q6", srcDB: jpNew}
	enNotifier := &fakeNotifier{}
	jpNotifier := &fakeNotifier{}

	jpAppChecker := &fakeAppChecker{
		res: &appver.CheckAllResult{
			Versions: map[string]appver.VersionInfo{
				appver.PlatformAndroid: {Platform: appver.PlatformAndroid, Version: "2.33.2"},
				appver.PlatformIOS:     {Platform: appver.PlatformIOS, Version: "2.33.2"},
			},
		},
	}

	var jpAppCbCount int
	enSvc, err := New(Config{
		Server:       server.EN,
		StatePath:    statePath,
		MasterDBPath: enBase,
	}, sf.ClientStore(server.EN), enFetcher, enNotifier, WithStateFile(sf), WithAutoSyncAppVer(true))
	if err != nil {
		t.Fatalf("New(EN): %v", err)
	}
	jpSvc, err := New(Config{
		Server:       server.JP,
		StatePath:    statePath,
		MasterDBPath: jpBase,
	}, sf.ClientStore(server.JP), jpFetcher, jpNotifier,
		WithStateFile(sf),
		WithAutoSyncAppVer(false),
		WithAppVersionChecker(jpAppChecker),
		WithOnAppUpdate(func(context.Context, []appver.Update, time.Time) {
			jpAppCbCount++
		}),
	)
	if err != nil {
		t.Fatalf("New(JP): %v", err)
	}

	// Run EN and JP concurrently for baseline initialization.
	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := enSvc.RunOnce(context.Background())
		errCh <- err
	}()
	go func() {
		defer wg.Done()
		_, err := jpSvc.RunOnce(context.Background())
		errCh <- err
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("concurrent baseline RunOnce error: %v", err)
		}
	}

	// JP client.app_ver must stay empty despite Android/iOS baseline at 2.33.2!
	if got := sf.ClientStore(server.JP).Data().AppVer; got != "" {
		t.Fatalf("JP client.app_ver = %q, want empty (autoSyncAppVer=false)", got)
	}
	if sf.ServerState(server.EN).LastResVer != "10009001" || sf.ServerState(server.JP).LastResVer != "10021599:TXjBqNhXf4Q6" {
		t.Fatalf("unexpected merged state.json baselines: EN=%q JP=%q",
			sf.ServerState(server.EN).LastResVer, sf.ServerState(server.JP).LastResVer)
	}

	// Simulate JP storefront bump to 2.34.0 -> alerts with [JP], updates jp.app_versions, keeps jp.client.app_ver empty.
	jpAppChecker.res.Versions[appver.PlatformAndroid] = appver.VersionInfo{Platform: appver.PlatformAndroid, Version: "2.34.0"}
	if _, err := jpSvc.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce(JP app bump): %v", err)
	}
	if len(jpNotifier.messages) != 1 || !strings.Contains(jpNotifier.messages[0], "[JP] App Version Updated") || !strings.Contains(jpNotifier.messages[0], "2.34.0") {
		t.Fatalf("expected [JP] App Version Updated notification, got: %+v", jpNotifier.messages)
	}
	if jpAppCbCount != 1 {
		t.Fatalf("jpAppCbCount = %d, want 1", jpAppCbCount)
	}
	if got := sf.ClientStore(server.JP).Data().AppVer; got != "" {
		t.Fatalf("JP client.app_ver mutated to %q after store bump; want empty", got)
	}
	if got := sf.ServerState(server.JP).AppVersions[appver.PlatformAndroid].Version; got != "2.34.0" {
		t.Fatalf("jp.app_versions.Android = %q, want 2.34.0", got)
	}
}
