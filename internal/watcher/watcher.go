package watcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"kudapan_lokal/internal/appver"
	"kudapan_lokal/internal/manifestdb"
	"kudapan_lokal/internal/masterdb"
	"kudapan_lokal/internal/mdbdiff"
	"kudapan_lokal/internal/notify"
	"kudapan_lokal/internal/savedata"
	"kudapan_lokal/internal/server"
)

const (
	// DefaultMasterDBPath is the default cached baseline master.mdb location.
	DefaultMasterDBPath = "data/en/master.mdb"
	// DefaultInterval is the default polling interval (once per hour).
	DefaultInterval = time.Hour
	// DefaultAlignmentOffsetSeconds is the default delay in seconds past the top
	// of the hour for hourly version checks.
	DefaultAlignmentOffsetSeconds = 60
	// DefaultAlignmentOffset shifts hourly checks 60 seconds past the top of the
	// hour (:01:00) so upstream updates published at :00 are available when fetched.
	DefaultAlignmentOffset = DefaultAlignmentOffsetSeconds * time.Second
)

// MasterFetcher abstracts masterdb.Receiver for testing.
type MasterFetcher interface {
	CheckResourceVersion(ctx context.Context) (*masterdb.ResourceVersionInfo, error)
	ResolveManifest(ctx context.Context, rv *masterdb.ResourceVersionInfo) (*masterdb.MasterInfo, error)
	DownloadMasterInfo(ctx context.Context, info *masterdb.MasterInfo, dstPath string) error
}

// ManifestSyncer abstracts manifestdb.Syncer for testing.
type ManifestSyncer interface {
	NeedsSync(dbPath, resVer string) (bool, error)
	Sync(ctx context.Context, dbPath string, rv *masterdb.ResourceVersionInfo) (*manifestdb.SyncResult, error)
}

// AppVersionChecker abstracts appver.Checker for testing.
type AppVersionChecker interface {
	CheckAll(ctx context.Context) *appver.CheckAllResult
}

// AppVersionCheckResult describes the outcome of the per-platform app version check.
type AppVersionCheckResult struct {
	Initialized []string
	Updates     []appver.Update
	Errors      map[string]error
	SavedAppVer string
}

// Config configures the hourly resource watcher.
type Config struct {
	Server           server.ID
	StatePath        string
	MasterDBPath     string
	SeedMasterDBPath string
	Interval         time.Duration
	CheckOnStart     bool
	Verbose          bool
}

// CheckResult describes the outcome of a single watcher check cycle.
type CheckResult struct {
	CheckedAt           time.Time
	OldResVer           string
	NewResVer           string
	BaselineInitialized bool
	Updated             bool
	Diff                *mdbdiff.DiffResult
	ManifestSync        *manifestdb.SyncResult
	AppVersionCheck     *AppVersionCheckResult
	SentMessages        []string
}

// UpdateCallback is invoked after a master.mdb update is diffed and primary
// notifications succeed, prior to promoting the new baseline.
type UpdateCallback func(ctx context.Context, oldResVer, newResVer string, diff *mdbdiff.DiffResult, checkedAt time.Time)

// AppUpdateCallback is invoked after one or more platform app updates are
// detected and primary Telegram notification succeeds.
type AppUpdateCallback func(ctx context.Context, updates []appver.Update, checkedAt time.Time)

// Service coordinates periodic RES-VER checks, master.mdb diffing, and notifications.
type Service struct {
	cfg             Config
	store           *savedata.Store
	stateFile       *savedata.StateFile
	autoSyncAppVer  bool
	fetcher         MasterFetcher
	notifier        notify.Notifier
	onUpdate        UpdateCallback
	onAppUpdate     AppUpdateCallback
	appChecker      AppVersionChecker
	manifestDBPath  string
	manifestSyncer  ManifestSyncer
	logger          *log.Logger
	now             func() time.Time
	alignmentOffset time.Duration
}

// Option customizes a Service instance.
type Option func(*Service)

// WithLogger sets the logger used during Run loop iterations.
func WithLogger(l *log.Logger) Option {
	return func(s *Service) {
		if l != nil {
			s.logger = l
		}
	}
}

// WithClock overrides the clock used for campaign countdown calculations.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// WithOnUpdate registers a callback invoked whenever master.mdb updates.
func WithOnUpdate(fn UpdateCallback) Option {
	return func(s *Service) {
		if fn != nil {
			s.onUpdate = fn
		}
	}
}

// WithAlignmentOffset configures the offset past the top of the hour for
// whole-hour schedule alignment (including 0 for exact :00:00 alignment).
func WithAlignmentOffset(offset time.Duration) Option {
	return func(s *Service) {
		s.alignmentOffset = offset
	}
}

// WithManifestSync enables automatic creation and incremental synchronization
// of the SQLite manifest database at dbPath during each watcher check.
func WithManifestSync(dbPath string, syncer ManifestSyncer) Option {
	return func(s *Service) {
		if syncer != nil {
			if dbPath == "" {
				dbPath = manifestdb.DefaultDBPath
			}
			s.manifestDBPath = dbPath
			s.manifestSyncer = syncer
		}
	}
}

// WithAppVersionChecker enables periodic multi-platform app version checks
// (Windows/Steam, Android/Google Play, iOS/App Store) during each watcher cycle.
func WithAppVersionChecker(checker AppVersionChecker) Option {
	return func(s *Service) {
		if checker != nil {
			s.appChecker = checker
		}
	}
}

// WithStateFile binds the watcher to a unified mutex-guarded savedata.StateFile
// so concurrent EN/JP client and watcher updates share one lock and state.json file.
func WithStateFile(sf *savedata.StateFile) Option {
	return func(s *Service) {
		if sf != nil {
			s.stateFile = sf
		}
	}
}

// WithAutoSyncAppVer controls whether detected Android/iOS store version bumps
// automatically advance store's client.app_ver (default true; set false for JP
// where APP-VER is strictly pinned to JP_APP_VER from .env).
func WithAutoSyncAppVer(enabled bool) Option {
	return func(s *Service) {
		s.autoSyncAppVer = enabled
	}
}

// WithOnAppUpdate registers a callback invoked whenever one or more platforms
// publish a new app version and primary notifications succeed.
func WithOnAppUpdate(fn AppUpdateCallback) Option {
	return func(s *Service) {
		if fn != nil {
			s.onAppUpdate = fn
		}
	}
}

// New constructs a watcher Service.
func New(cfg Config, store *savedata.Store, fetcher MasterFetcher, notifier notify.Notifier, opts ...Option) (*Service, error) {
	if store == nil {
		return nil, errors.New("savedata store cannot be nil")
	}
	if fetcher == nil {
		return nil, errors.New("masterdb fetcher cannot be nil")
	}
	if notifier == nil {
		return nil, errors.New("notifier cannot be nil")
	}
	if !cfg.Server.Valid() {
		cfg.Server = server.EN
	}
	if cfg.StatePath == "" {
		cfg.StatePath = DefaultStatePath
	}
	if cfg.MasterDBPath == "" {
		cfg.MasterDBPath = DefaultMasterDBPath
	}
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}

	s := &Service{
		cfg:             cfg,
		store:           store,
		autoSyncAppVer:  true,
		fetcher:         fetcher,
		notifier:        notifier,
		logger:          log.Default(),
		now:             time.Now,
		alignmentOffset: DefaultAlignmentOffset,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if s.alignmentOffset < 0 {
		return nil, fmt.Errorf("alignment offset cannot be negative: %s", s.alignmentOffset)
	}
	if s.alignmentOffset >= time.Hour {
		return nil, fmt.Errorf("alignment offset must be less than 1h: %s", s.alignmentOffset)
	}
	return s, nil
}

// NextAlignedTime returns the next check time strictly after now aligned to an
// interval boundary. For whole-hour intervals (including 1h), alignment runs in
// now's local timezone at the default 60-second offset (e.g. HH:01:00).
func NextAlignedTime(now time.Time, interval time.Duration) time.Time {
	return NextAlignedTimeWithOffset(now, interval, DefaultAlignmentOffset)
}

// NextAlignedTimeWithOffset returns the next check time strictly after now
// aligned to an interval boundary. For whole-hour intervals (including 1h),
// alignment runs in now's local timezone shifted by offset past the top of the hour.
func NextAlignedTimeWithOffset(now time.Time, interval, offset time.Duration) time.Time {
	if interval <= 0 {
		interval = DefaultInterval
	}
	if offset < 0 {
		offset = 0
	}
	if interval >= time.Hour && interval%time.Hour == 0 {
		effectiveOffset := offset % interval
		hourTarget := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), 0, 0, 0, now.Location()).Add(effectiveOffset)
		for !hourTarget.After(now) {
			hourTarget = hourTarget.Add(interval)
		}
		return hourTarget
	}
	return now.Truncate(interval).Add(interval)
}

func formatWaitDuration(d time.Duration) time.Duration {
	if d >= time.Second {
		return d.Round(time.Second)
	}
	return d.Round(time.Millisecond)
}

func (s *Service) checkTag() string {
	return fmt.Sprintf("[%s/check]", s.cfg.Server)
}

func (s *Service) appCheckTag() string {
	return fmt.Sprintf("[%s/app-check]", s.cfg.Server)
}

func (s *Service) loadState() (State, error) {
	if s.stateFile != nil {
		srvState := s.stateFile.ServerState(s.cfg.Server)
		return State{
			LastResVer:       srvState.LastResVer,
			PendingOldResVer: srvState.PendingOldResVer,
			AppVersions:      srvState.AppVersions,
		}, nil
	}
	return LoadServerState(s.cfg.StatePath, s.cfg.Server)
}

func (s *Service) saveState(st State) error {
	if s.stateFile != nil {
		return s.stateFile.UpdateServerState(s.cfg.Server, func(target *savedata.ServerState) error {
			target.LastResVer = st.LastResVer
			target.PendingOldResVer = st.PendingOldResVer
			if st.AppVersions != nil {
				target.AppVersions = make(map[string]AppVersionState, len(st.AppVersions))
				for k, v := range st.AppVersions {
					target.AppVersions[k] = v
				}
			} else {
				target.AppVersions = nil
			}
			return nil
		})
	}
	return SaveStateAtomic(s.cfg.StatePath, st)
}

func (s *Service) stateDisplayPath() string {
	if s.stateFile != nil && s.stateFile.Path() != "" {
		return s.stateFile.Path()
	}
	return s.cfg.StatePath
}

// Run runs the check loop aligned to cfg.Interval boundaries until ctx is canceled.
func (s *Service) Run(ctx context.Context) error {
	s.logger.Printf("[%s] watcher loop started (interval=%s, offset=%s, check_on_start=%v, db=%q, state=%q)",
		s.cfg.Server, s.cfg.Interval, s.alignmentOffset, s.cfg.CheckOnStart, s.cfg.MasterDBPath, s.stateDisplayPath())

	runCheck := func() {
		started := s.now()
		res, err := s.RunOnce(ctx)
		elapsed := s.now().Sub(started).Round(time.Millisecond)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.logger.Printf("%s failed (after %s): %v", s.checkTag(), elapsed, err)
			return
		}
		s.LogCheckResult(res, elapsed)
	}

	if s.cfg.CheckOnStart {
		runCheck()
		if ctx.Err() != nil {
			s.logger.Printf("[%s] watcher loop stopping: %v", s.cfg.Server, ctx.Err())
			return ctx.Err()
		}
	}

	var lastTarget time.Time
	for {
		now := s.now()
		nextAt := NextAlignedTimeWithOffset(now, s.cfg.Interval, s.alignmentOffset)
		if !lastTarget.IsZero() && !nextAt.After(lastTarget) {
			nextAt = lastTarget.Add(s.cfg.Interval)
		}
		lastTarget = nextAt

		wait := nextAt.Sub(now)
		if wait < 0 {
			wait = 0
		}
		s.logger.Printf("[%s] next check scheduled at %s (in %s)",
			s.cfg.Server, nextAt.Format("2006-01-02 15:04:05 MST"), formatWaitDuration(wait))

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			s.logger.Printf("[%s] watcher loop stopping: %v", s.cfg.Server, ctx.Err())
			return ctx.Err()
		case <-timer.C:
			runCheck()
		}
	}
}

// LogCheckResult emits a concise summary log line for a completed CheckResult.
func (s *Service) LogCheckResult(res *CheckResult, elapsed time.Duration) {
	if res == nil {
		return
	}
	appSuffix := formatAppCheckSummarySuffix(res.AppVersionCheck)
	switch {
	case res.BaselineInitialized:
		s.logger.Printf("%s initialized baseline master.mdb at RES-VER=%s (no notification sent%s, took %s)",
			s.checkTag(), res.NewResVer, appSuffix, elapsed)
	case res.Updated:
		s.logger.Printf("%s updated RES-VER %s -> %s (%d table(s) changed, sent %d message(s)%s, took %s)",
			s.checkTag(), displayVer(res.OldResVer), res.NewResVer, len(res.Diff.Tables), len(res.SentMessages), appSuffix, elapsed)
	default:
		s.logger.Printf("%s RES-VER=%s unchanged%s (took %s)", s.checkTag(), res.NewResVer, appSuffix, elapsed)
	}
}

func formatAppCheckSummarySuffix(appRes *AppVersionCheckResult) string {
	if appRes == nil {
		return ""
	}
	var parts []string
	if len(appRes.Updates) > 0 {
		parts = append(parts, fmt.Sprintf("%d app update(s)", len(appRes.Updates)))
	}
	if len(appRes.Initialized) > 0 {
		parts = append(parts, fmt.Sprintf("%d app baseline(s) initialized", len(appRes.Initialized)))
	}
	if appRes.SavedAppVer != "" {
		parts = append(parts, fmt.Sprintf("savedata app_ver=%s", appRes.SavedAppVer))
	}
	if len(appRes.Errors) > 0 {
		parts = append(parts, fmt.Sprintf("%d app check error(s)", len(appRes.Errors)))
	}
	if len(parts) == 0 {
		return ""
	}
	return ", " + strings.Join(parts, ", ")
}

// RunOnce performs a single update check, diffing and notifying when a new RES-VER is found.
func (s *Service) RunOnce(ctx context.Context) (*CheckResult, error) {
	checkedAt := s.now().UTC()
	st, err := s.loadState()
	if err != nil {
		return nil, err
	}
	tag := s.checkTag()
	s.logger.Printf("%s starting update check (last_res_ver=%s, baseline_db=%q)",
		tag, displayVer(st.LastResVer), s.cfg.MasterDBPath)

	// Capture savedata RES-VER prior to CheckResourceVersion updating savedata.Store.
	prevSavedResVer := s.store.Data().ResVer
	seeded, err := s.ensureBaselineFromSeed()
	if err != nil {
		return nil, err
	}
	if seeded {
		if st.LastResVer == "" && st.PendingOldResVer == "" && prevSavedResVer != "" {
			st.PendingOldResVer = prevSavedResVer
			if err := s.saveState(st); err != nil {
				return nil, err
			}
		}
		s.logger.Printf("%s seeded initial baseline %q from %q (pending_old_res_ver=%s)",
			tag, s.cfg.MasterDBPath, s.cfg.SeedMasterDBPath, displayVer(st.PendingOldResVer))
	}

	appRes, appSent := s.checkAppVersions(ctx, &st, checkedAt)

	s.logger.Printf("%s checking latest RES-VER...", tag)
	rv, err := s.fetcher.CheckResourceVersion(ctx)
	if err != nil {
		return nil, fmt.Errorf("check resource version: %w", err)
	}
	s.logger.Printf("%s server returned RES-VER=%s", tag, rv.ResourceVersion)

	hasBaseline, err := fileExists(s.cfg.MasterDBPath)
	if err != nil {
		return nil, err
	}
	if hasBaseline && st.LastResVer != "" && rv.ResourceVersion == st.LastResVer {
		manifestRes, err := s.syncManifestDBIfNeeded(ctx, rv)
		if err != nil {
			return nil, err
		}
		if manifestRes == nil {
			s.logger.Printf("%s RES-VER=%s matches local baseline; skipping manifest and database fetches",
				tag, rv.ResourceVersion)
		}
		return &CheckResult{
			CheckedAt:       checkedAt,
			OldResVer:       st.LastResVer,
			NewResVer:       rv.ResourceVersion,
			Updated:         false,
			ManifestSync:    manifestRes,
			AppVersionCheck: appRes,
			SentMessages:    appSent,
		}, nil
	}

	if !hasBaseline {
		s.logger.Printf("%s no baseline master.mdb at %q; downloading initial baseline...", tag, s.cfg.MasterDBPath)
		if _, err := s.resolveAndDownload(ctx, rv, s.cfg.MasterDBPath); err != nil {
			return nil, fmt.Errorf("download initial baseline master.mdb: %w", err)
		}
		st.LastResVer = rv.ResourceVersion
		st.PendingOldResVer = ""
		if err := s.saveState(st); err != nil {
			return nil, err
		}
		s.logger.Printf("%s baseline saved to %q and state updated (%s = %s)",
			tag, s.cfg.MasterDBPath, s.stateDisplayPath(), rv.ResourceVersion)
		manifestRes, err := s.syncManifestDBIfNeeded(ctx, rv)
		if err != nil {
			return nil, err
		}
		return &CheckResult{
			CheckedAt:           checkedAt,
			NewResVer:           rv.ResourceVersion,
			BaselineInitialized: true,
			ManifestSync:        manifestRes,
			AppVersionCheck:     appRes,
			SentMessages:        appSent,
		}, nil
	}

	oldResVer := st.LastResVer
	if oldResVer == "" {
		oldResVer = st.PendingOldResVer
	}

	stagingPath := s.cfg.MasterDBPath + ".new"
	defer func() {
		_ = os.Remove(stagingPath)
	}()

	s.logger.Printf("%s new RES-VER detected (%s -> %s)", tag, displayVer(oldResVer), rv.ResourceVersion)
	info, err := s.resolveAndDownload(ctx, rv, stagingPath)
	if err != nil {
		return nil, fmt.Errorf("download new master.mdb: %w", err)
	}

	s.logger.Printf("%s download complete; computing diff (%q vs %q)...",
		tag, s.cfg.MasterDBPath, stagingPath)
	diff, err := mdbdiff.DiffFiles(s.cfg.MasterDBPath, stagingPath)
	if err != nil {
		return nil, fmt.Errorf("diff master.mdb: %w", err)
	}
	s.logger.Printf("%s diff complete: %d table(s) changed, campaign_data (+%d / -%d / ~%d), announce_data (+%d / -%d / ~%d), single_mode_scenario (+%d / -%d / ~%d), champions_schedule (+%d / -%d / ~%d), story_event_data (+%d / -%d / ~%d)",
		tag,
		len(diff.Tables),
		len(diff.Campaign.Added), len(diff.Campaign.Deleted), len(diff.Campaign.Changed),
		len(diff.Announce.Added), len(diff.Announce.Deleted), len(diff.Announce.Changed),
		len(diff.Scenario.Added), len(diff.Scenario.Deleted), len(diff.Scenario.Changed),
		len(diff.Champions.Added), len(diff.Champions.Deleted), len(diff.Champions.Changed),
		len(diff.StoryEvent.Added), len(diff.StoryEvent.Deleted), len(diff.StoryEvent.Changed))
	if s.cfg.Verbose {
		for _, td := range diff.Tables {
			s.logger.Printf("%s   table %s: +%d / -%d / ~%d", tag, td.Table, td.Added, td.Deleted, td.Changed)
		}
	}

	manifestRes, err := s.syncManifestDBIfNeeded(ctx, rv)
	if err != nil {
		return nil, err
	}

	sent := append([]string(nil), appSent...)
	summaryMsg := notify.FormatSummaryMessageForServer(s.cfg.Server, oldResVer, info.ResourceVersion, diff)
	s.logger.Printf("%s sending summary notification (%d chars)...", tag, len(summaryMsg))
	if err := s.notifier.SendMessage(ctx, summaryMsg); err != nil {
		return nil, fmt.Errorf("send summary notification: %w", err)
	}
	sent = append(sent, summaryMsg)

	sendOptional := func(label, msg string, ok bool) error {
		if !ok {
			s.logger.Printf("%s no %s changes; skipping notification", tag, label)
			return nil
		}
		s.logger.Printf("%s sending %s notification (%d chars)...", tag, label, len(msg))
		if err := s.notifier.SendMessage(ctx, msg); err != nil {
			return fmt.Errorf("send %s notification: %w", label, err)
		}
		sent = append(sent, msg)
		return nil
	}

	campaignMsg, campaignOK := notify.FormatCampaignAndAnnounceMessageForServer(s.cfg.Server, diff.Campaign, diff.Announce, checkedAt)
	if err := sendOptional("active campaign_data/announce_data", campaignMsg, campaignOK); err != nil {
		return nil, err
	}

	scheduleMsg, scheduleOK := notify.FormatScheduleMessageForServer(s.cfg.Server, diff.Scenario, diff.Champions, diff.StoryEvent, checkedAt)
	if err := sendOptional("single_mode_scenario/champions_schedule", scheduleMsg, scheduleOK); err != nil {
		return nil, err
	}

	if s.onUpdate != nil {
		s.onUpdate(ctx, oldResVer, info.ResourceVersion, diff, checkedAt)
	}

	if err := os.Rename(stagingPath, s.cfg.MasterDBPath); err != nil {
		return nil, fmt.Errorf("promote new master.mdb to %q: %w", s.cfg.MasterDBPath, err)
	}
	st.LastResVer = info.ResourceVersion
	st.PendingOldResVer = ""
	if err := s.saveState(st); err != nil {
		return nil, err
	}
	s.logger.Printf("%s promoted %q -> %q and saved state (%s = %s)",
		tag, stagingPath, s.cfg.MasterDBPath, s.stateDisplayPath(), info.ResourceVersion)

	return &CheckResult{
		CheckedAt:       checkedAt,
		OldResVer:       oldResVer,
		NewResVer:       info.ResourceVersion,
		Updated:         true,
		Diff:            diff,
		ManifestSync:    manifestRes,
		AppVersionCheck: appRes,
		SentMessages:    sent,
	}, nil
}

func (s *Service) checkAppVersions(ctx context.Context, st *State, checkedAt time.Time) (*AppVersionCheckResult, []string) {
	if s.appChecker == nil {
		return nil, nil
	}

	appTag := s.appCheckTag()
	s.logger.Printf("%s checking app versions across %s...", appTag, strings.Join(appver.SupportedPlatforms, ", "))
	check := s.appChecker.CheckAll(ctx)
	if check == nil {
		return nil, nil
	}

	out := &AppVersionCheckResult{}
	if len(check.Errors) > 0 {
		out.Errors = make(map[string]error, len(check.Errors))
		for _, platform := range appver.SupportedPlatforms {
			if err, ok := check.Errors[platform]; ok && err != nil {
				out.Errors[platform] = err
				s.logger.Printf("%s %s check failed: %v", appTag, platform, err)
			}
		}
		for platform, err := range check.Errors {
			if err == nil {
				continue
			}
			if _, seen := out.Errors[platform]; !seen {
				out.Errors[platform] = err
				s.logger.Printf("%s %s check failed: %v", appTag, platform, err)
			}
		}
	}

	// Auto-sync client.app_ver forward from the highest Android/iOS semver only when enabled (EN).
	// Disabled for JP where Coneshell 0x74 APP-VER stays strictly pinned to JP_APP_VER in .env.
	if s.autoSyncAppVer {
		var semverCandidates []string
		if info, ok := check.Versions[appver.PlatformAndroid]; ok && strings.TrimSpace(info.Version) != "" {
			semverCandidates = append(semverCandidates, info.Version)
		}
		if info, ok := check.Versions[appver.PlatformIOS]; ok && strings.TrimSpace(info.Version) != "" {
			semverCandidates = append(semverCandidates, info.Version)
		}
		if highest := appver.HighestSemVer(semverCandidates...); highest != "" {
			curAppVer := strings.TrimSpace(s.store.Data().AppVer)
			cmp, ok := appver.CompareSemVer(highest, curAppVer)
			if (ok && cmp > 0) || (!ok && curAppVer == "") {
				if err := s.store.Update(func(d *savedata.Data) error {
					d.AppVer = highest
					return nil
				}); err != nil {
					s.logger.Printf("%s failed to update savedata app_ver to %s: %v", appTag, highest, err)
				} else {
					out.SavedAppVer = highest
					s.logger.Printf("%s updated savedata app_ver: %s -> %s", appTag, displayVer(curAppVer), highest)
				}
			}
		}
	}

	initStates := make(map[string]AppVersionState)
	updatedStates := make(map[string]AppVersionState)
	var updates []appver.Update

	for _, platform := range appver.SupportedPlatforms {
		info, ok := check.Versions[platform]
		if !ok || info.Identifier() == "" {
			continue
		}
		if info.Platform == "" {
			info.Platform = platform
		}

		prev, existed := st.AppVersions[platform]
		prevID := appStateIdentifier(platform, prev)
		nextState := appVersionStateFromInfo(info)

		if !existed || prevID == "" {
			initStates[platform] = nextState
			out.Initialized = append(out.Initialized, platform)
			s.logger.Printf("%s initialized %s baseline at %s", appTag, platform, info.DisplayVersion())
			continue
		}

		if platform == appver.PlatformWindows {
			if info.BuildID == prev.BuildID {
				continue
			}
			if prev.UpdatedAt > 0 && !info.UpdatedAt.IsZero() && info.UpdatedAt.Unix() < prev.UpdatedAt {
				s.logger.Printf("%s ignoring older Windows build %s (updated %d < stored %d)",
					appTag, info.BuildID, info.UpdatedAt.Unix(), prev.UpdatedAt)
				continue
			}
			updates = append(updates, appver.Update{
				Platform:   platform,
				OldVersion: prev.BuildID,
				NewInfo:    info,
			})
			updatedStates[platform] = nextState
			continue
		}

		if info.Version == prev.Version {
			continue
		}
		if cmp, valid := appver.CompareSemVer(info.Version, prev.Version); valid {
			if cmp < 0 {
				s.logger.Printf("%s ignoring older %s version %s < stored %s",
					appTag, platform, info.Version, prev.Version)
				continue
			}
			if cmp == 0 {
				continue
			}
		}
		updates = append(updates, appver.Update{
			Platform:   platform,
			OldVersion: prev.Version,
			NewInfo:    info,
		})
		updatedStates[platform] = nextState
	}

	if len(initStates) > 0 {
		if st.AppVersions == nil {
			st.AppVersions = make(map[string]AppVersionState, len(initStates))
		}
		for platform, next := range initStates {
			st.AppVersions[platform] = next
		}
	}

	var sent []string
	if len(updates) > 0 {
		msg, ok := notify.FormatAppVersionUpdateMessageForServer(s.cfg.Server, updates)
		if ok {
			s.logger.Printf("%s sending app update notification for %d platform(s) (%d chars)...",
				appTag, len(updates), len(msg))
			if err := s.notifier.SendMessage(ctx, msg); err != nil {
				s.logger.Printf("%s failed to send app update notification: %v", appTag, err)
				if len(initStates) > 0 {
					if saveErr := s.saveState(*st); saveErr != nil {
						s.logger.Printf("%s failed to save initialized app baselines: %v", appTag, saveErr)
					}
				}
				return out, nil
			}
			sent = append(sent, msg)
		}

		out.Updates = updates
		if s.onAppUpdate != nil {
			s.onAppUpdate(ctx, updates, checkedAt)
		}

		if st.AppVersions == nil {
			st.AppVersions = make(map[string]AppVersionState, len(updatedStates))
		}
		for platform, next := range updatedStates {
			st.AppVersions[platform] = next
		}
		if err := s.saveState(*st); err != nil {
			s.logger.Printf("%s failed to persist updated app versions: %v", appTag, err)
		}
		return out, sent
	}

	if len(initStates) > 0 {
		if err := s.saveState(*st); err != nil {
			s.logger.Printf("%s failed to persist initialized app baselines: %v", appTag, err)
		}
	}

	return out, nil
}

func appVersionStateFromInfo(info appver.VersionInfo) AppVersionState {
	var updatedUnix int64
	if !info.UpdatedAt.IsZero() {
		updatedUnix = info.UpdatedAt.UTC().Unix()
	}
	return AppVersionState{
		Version:     strings.TrimSpace(info.Version),
		BuildID:     strings.TrimSpace(info.BuildID),
		ManifestGID: strings.TrimSpace(info.ManifestGID),
		UpdatedAt:   updatedUnix,
	}
}

func appStateIdentifier(platform string, st AppVersionState) string {
	if platform == appver.PlatformWindows {
		return strings.TrimSpace(st.BuildID)
	}
	return strings.TrimSpace(st.Version)
}

type manifestSizeBackfiller interface {
	EnsureSizeBreakdown(ctx context.Context, dbPath string) (bool, *manifestdb.SizeBreakdown, error)
}

func (s *Service) syncManifestDBIfNeeded(ctx context.Context, rv *masterdb.ResourceVersionInfo) (*manifestdb.SyncResult, error) {
	if s.manifestSyncer == nil {
		return nil, nil
	}
	needs, err := s.manifestSyncer.NeedsSync(s.manifestDBPath, rv.ResourceVersion)
	if err != nil {
		return nil, fmt.Errorf("check manifest db %q: %w", s.manifestDBPath, err)
	}
	if !needs {
		if bf, ok := s.manifestSyncer.(manifestSizeBackfiller); ok {
			backfilled, bd, err := bf.EnsureSizeBreakdown(ctx, s.manifestDBPath)
			if err != nil {
				return nil, fmt.Errorf("backfill manifest size breakdown %q: %w", s.manifestDBPath, err)
			}
			if backfilled {
				s.logger.Printf("%s backfilled manifest size breakdown in %q%s",
					s.checkTag(), s.manifestDBPath, formatManifestSizeSummarySuffix(bd))
			}
		}
		return nil, nil
	}
	s.logger.Printf("%s syncing manifest database %q for RES-VER=%s...", s.checkTag(), s.manifestDBPath, rv.ResourceVersion)
	res, err := s.manifestSyncer.Sync(ctx, s.manifestDBPath, rv)
	if err != nil {
		return nil, fmt.Errorf("sync manifest db %q: %w", s.manifestDBPath, err)
	}
	if res != nil {
		s.logger.Printf("%s manifest database synced (res_ver=%s, created=%v, manifests=%d fetched/%d skipped, rows +%d / ~%d / -%d%s)",
			s.checkTag(), res.ResourceVersion, res.Created, res.FetchedManifests, res.SkippedManifests, res.Added, res.Updated, res.Deleted,
			formatManifestSizeSummarySuffix(res.SizeBreakdown))
	}
	return res, nil
}

func formatManifestSizeSummarySuffix(bd *manifestdb.SizeBreakdown) string {
	if bd == nil || len(bd.Summary) == 0 {
		return ""
	}
	var parts []string
	for _, platform := range manifestdb.SupportedPlatforms {
		first, okFirst := manifestdb.FindSummaryForPlatform(bd.Summary, platform, manifestdb.CategoryFirstTimeDownload)
		full, okFull := manifestdb.FindSummaryForPlatform(bd.Summary, platform, manifestdb.CategoryFullDownload)
		all, okAll := manifestdb.FindSummaryForPlatform(bd.Summary, platform, manifestdb.CategoryAllEntries)
		if !okFirst && !okFull && !okAll {
			continue
		}
		fmtOpt := func(ds manifestdb.DownloadSummary, ok bool) string {
			if !ok {
				return "-"
			}
			return manifestdb.FormatBinarySize(ds.TotalBytes)
		}
		parts = append(parts, fmt.Sprintf("%s=%s/%s/%s",
			platform, fmtOpt(first, okFirst), fmtOpt(full, okFull), fmtOpt(all, okAll)))
	}
	if len(parts) == 0 {
		return ""
	}
	return ", " + strings.Join(parts, ", ")
}

func (s *Service) resolveAndDownload(ctx context.Context, rv *masterdb.ResourceVersionInfo, dstPath string) (*masterdb.MasterInfo, error) {
	tag := s.checkTag()
	s.logger.Printf("%s resolving manifest chain for RES-VER=%s...", tag, rv.ResourceVersion)
	info, err := s.fetcher.ResolveManifest(ctx, rv)
	if err != nil {
		return nil, err
	}
	s.logger.Printf("%s manifest resolved (platform=%s, compressed_size=%d bytes); downloading to %q...",
		tag, info.Platform, info.CompressedSize, dstPath)
	if s.cfg.Verbose && info.URL != "" {
		s.logger.Printf("%s master.mdb.lz4 hash=%s url=%s", tag, info.HashName, info.URL)
	}
	if err := s.fetcher.DownloadMasterInfo(ctx, info, dstPath); err != nil {
		return nil, err
	}
	return info, nil
}

func displayVer(v string) string {
	if v == "" {
		return "<none>"
	}
	return v
}

func (s *Service) ensureBaselineFromSeed() (bool, error) {
	if s.cfg.SeedMasterDBPath == "" {
		return false, nil
	}
	exists, err := fileExists(s.cfg.MasterDBPath)
	if err != nil || exists {
		return false, err
	}
	if err := copyFileAtomic(s.cfg.SeedMasterDBPath, s.cfg.MasterDBPath); err != nil {
		return false, fmt.Errorf("seed baseline master.mdb from %q: %w", s.cfg.SeedMasterDBPath, err)
	}
	return true, nil
}

func fileExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func copyFileAtomic(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	dir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".seed-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
