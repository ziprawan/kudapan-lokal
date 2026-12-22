// Command bot polls the Uma Musume API (Global EN and optional Japan JP) hourly
// for master.mdb and app storefront updates, broadcasts diffs to subscribed
// Telegram chats and Discord guilds persisted in ${DATA_PATH}/app.db, and
// optionally serves HTTP webhook endpoints for Telegram and Discord.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"kudapan_lokal/internal/appdb"
	"kudapan_lokal/internal/appver"
	"kudapan_lokal/internal/discordbot"
	"kudapan_lokal/internal/manifestdb"
	"kudapan_lokal/internal/masterdb"
	"kudapan_lokal/internal/mdbdiff"
	"kudapan_lokal/internal/notify"
	"kudapan_lokal/internal/savedata"
	"kudapan_lokal/internal/server"
	"kudapan_lokal/internal/telegrambot"
	"kudapan_lokal/internal/umaclient"
	"kudapan_lokal/internal/watcher"
	"kudapan_lokal/internal/webhook"
)

const defaultEnvPath = ".env"

type stdoutNotifier struct{}

func (stdoutNotifier) SendMessage(_ context.Context, text string) error {
	fmt.Println("----- TELEGRAM MESSAGE -----")
	fmt.Println(text)
	fmt.Println("----------------------------")
	return nil
}

func (stdoutNotifier) SendMessageToChat(_ context.Context, chatID, text string) error {
	fmt.Printf("----- TELEGRAM MESSAGE (chat_id=%s) -----\n", chatID)
	fmt.Println(text)
	fmt.Println("-----------------------------------------")
	return nil
}

type noopNotifier struct{}

func (noopNotifier) SendMessage(context.Context, string) error { return nil }

type stdoutDiscordSender struct{}

func (stdoutDiscordSender) SendChannelMessage(_ context.Context, channelID, content, roleID string) error {
	fmt.Printf("----- DISCORD MESSAGE (channel_id=%s, role_id=%s) -----\n", channelID, roleID)
	fmt.Println(content)
	fmt.Println("---------------------------------------------------------")
	return nil
}

type webhookConfig struct {
	ListenAddr            string
	TelegramWebhookSecret string
	DiscordPublicKey      string
	DiscordAppID          string
	DiscordBotToken       string
	AppDBPath             string
}

func resolveFlagOrEnv(flagVal, envKey string) string {
	if trimmed := strings.TrimSpace(flagVal); trimmed != "" {
		return trimmed
	}
	return strings.TrimSpace(os.Getenv(envKey))
}

func parseScheduleOffsetSeconds(raw string) (time.Duration, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return watcher.DefaultAlignmentOffset, nil
	}
	secs, err := strconv.Atoi(trimmed)
	if err != nil {
		return 0, fmt.Errorf("parse schedule offset seconds %q: %w", trimmed, err)
	}
	if secs < 0 || secs >= 3600 {
		return 0, fmt.Errorf("schedule offset %d must be between 0 and 3599 seconds", secs)
	}
	return time.Duration(secs) * time.Second, nil
}

type statusConfig struct {
	StartedAt       time.Time
	StateFile       *savedata.StateFile
	EnabledServers  map[server.ID]bool
	ManifestDBPaths map[server.ID]string
	JPPinnedAppVer  string
	Interval        time.Duration
	ScheduleOffset  time.Duration
}

func newMultiServerStatusProvider(cfg statusConfig) discordbot.StatusProvider {
	return func() discordbot.BotStatus {
		servers := make([]discordbot.ServerStatus, 0, len(server.Supported))
		var enResVer, enAppVer string
		var enSizes []manifestdb.DownloadSummary

		for _, srv := range server.Supported {
			enabled := cfg.EnabledServers == nil || cfg.EnabledServers[srv]
			st := discordbot.ServerStatus{
				Server:  srv,
				Enabled: enabled,
			}

			if enabled && cfg.StateFile != nil {
				srvState := cfg.StateFile.ServerState(srv)
				resVer := strings.TrimSpace(srvState.LastResVer)
				if resVer == "" {
					resVer = strings.TrimSpace(srvState.Client.ResVer)
				}
				st.ResourceVersion = resVer

				if srv == server.JP {
					st.AppVersion = strings.TrimSpace(cfg.JPPinnedAppVer)
					st.AppVerPinned = st.AppVersion != ""
					var storeCandidates []string
					if v := strings.TrimSpace(srvState.AppVersions[appver.PlatformAndroid].Version); v != "" {
						storeCandidates = append(storeCandidates, v)
					}
					if v := strings.TrimSpace(srvState.AppVersions[appver.PlatformIOS].Version); v != "" {
						storeCandidates = append(storeCandidates, v)
					}
					st.StoreAppVersion = appver.HighestSemVer(storeCandidates...)
				} else {
					st.AppVersion = strings.TrimSpace(srvState.Client.AppVer)
				}
			}

			if enabled && cfg.ManifestDBPaths != nil {
				if mp := strings.TrimSpace(cfg.ManifestDBPaths[srv]); mp != "" {
					if summary, err := manifestdb.ReadDownloadSummary(mp); err == nil {
						st.DownloadSizes = summary
					}
				}
			}

			if srv == server.EN {
				enResVer = st.ResourceVersion
				enAppVer = st.AppVersion
				enSizes = st.DownloadSizes
			}
			servers = append(servers, st)
		}

		return discordbot.BotStatus{
			StartedAt:       cfg.StartedAt,
			ResourceVersion: enResVer,
			AppVersion:      enAppVer,
			CheckInterval:   cfg.Interval,
			ScheduleOffset:  cfg.ScheduleOffset,
			DownloadSizes:   enSizes,
			Servers:         servers,
		}
	}
}

func formatTelegramPingMessage(status discordbot.BotStatus, filter server.ID, now time.Time) string {
	var sb strings.Builder
	sb.WriteString("<b>Pong!</b>")

	if !status.StartedAt.IsZero() {
		uptime := now.Sub(status.StartedAt)
		if uptime < 0 {
			uptime = 0
		}
		fmt.Fprintf(&sb, "\nUptime: <code>%s</code>", discordbot.FormatUptime(uptime))
	}

	if len(status.Servers) > 0 {
		if status.CheckInterval > 0 {
			nextAt := watcher.NextAlignedTimeWithOffset(now, status.CheckInterval, status.ScheduleOffset)
			wait := nextAt.Sub(now)
			fmt.Fprintf(&sb, "\nNext Check: %s (in %s)",
				nextAt.UTC().Format("2006-01-02 15:04:05 UTC"),
				discordbot.FormatUptime(wait),
			)
		}

		matched := 0
		for _, srvSt := range status.Servers {
			if filter.Valid() && srvSt.Server != filter {
				continue
			}
			matched++
			fmt.Fprintf(&sb, "\n\n<b>%s</b>", html.EscapeString(srvSt.Server.Label()))
			if !srvSt.Enabled {
				sb.WriteString(" <i>(disabled)</i>")
				continue
			}

			resVer := strings.TrimSpace(srvSt.ResourceVersion)
			if resVer == "" {
				resVer = "unknown"
			}
			fmt.Fprintf(&sb, "\nResource Version: <code>%s</code>", html.EscapeString(resVer))

			if appLine := formatTelegramAppVersionField(srvSt); appLine != "" {
				fmt.Fprintf(&sb, "\nApp Version: %s", appLine)
			}

			writeTelegramDownloadSizes(&sb, srvSt.DownloadSizes, false)
		}
		if matched == 0 && filter.Valid() {
			fmt.Fprintf(&sb, "\n\n<b>%s</b> <i>(not configured)</i>", html.EscapeString(filter.Label()))
		}
		return sb.String()
	}

	// Legacy single-server fallback.
	resVer := strings.TrimSpace(status.ResourceVersion)
	if resVer == "" {
		resVer = "unknown"
	}
	fmt.Fprintf(&sb, "\nResource Version: <code>%s</code>", html.EscapeString(resVer))

	if appVer := strings.TrimSpace(status.AppVersion); appVer != "" {
		fmt.Fprintf(&sb, "\nApp Version: <code>%s</code>", html.EscapeString(appVer))
	}

	if status.CheckInterval > 0 {
		nextAt := watcher.NextAlignedTimeWithOffset(now, status.CheckInterval, status.ScheduleOffset)
		wait := nextAt.Sub(now)
		fmt.Fprintf(&sb, "\nNext Check: %s (in %s)",
			nextAt.UTC().Format("2006-01-02 15:04:05 UTC"),
			discordbot.FormatUptime(wait),
		)
	}

	writeTelegramDownloadSizes(&sb, status.DownloadSizes, true)
	return sb.String()
}

func formatTelegramAppVersionField(st discordbot.ServerStatus) string {
	appVer := strings.TrimSpace(st.AppVersion)
	storeVer := strings.TrimSpace(st.StoreAppVersion)
	if appVer == "" {
		if storeVer != "" {
			return fmt.Sprintf("<code>%s</code>", html.EscapeString(storeVer))
		}
		return ""
	}
	if st.AppVerPinned {
		if storeVer != "" && storeVer != appVer {
			return fmt.Sprintf("<code>%s</code> (pinned; store: <code>%s</code>)",
				html.EscapeString(appVer), html.EscapeString(storeVer))
		}
		return fmt.Sprintf("<code>%s</code> (pinned)", html.EscapeString(appVer))
	}
	return fmt.Sprintf("<code>%s</code>", html.EscapeString(appVer))
}

func writeTelegramDownloadSizes(sb *strings.Builder, sizes []manifestdb.DownloadSummary, leadingBlankLine bool) {
	if len(sizes) == 0 {
		return
	}
	var lines []string
	for _, platform := range manifestdb.SupportedPlatforms {
		first, hasFirst := manifestdb.FindSummaryForPlatform(sizes, platform, manifestdb.CategoryFirstTimeDownload)
		full, hasFull := manifestdb.FindSummaryForPlatform(sizes, platform, manifestdb.CategoryFullDownload)
		all, hasAll := manifestdb.FindSummaryForPlatform(sizes, platform, manifestdb.CategoryAllEntries)
		if !hasFirst && !hasFull && !hasAll {
			continue
		}
		fmtTier := func(ds manifestdb.DownloadSummary, ok bool) string {
			if !ok {
				return "<code>-</code>"
			}
			return "<code>" + manifestdb.FormatBinarySize(ds.TotalBytes) + "</code>"
		}
		lines = append(lines, fmt.Sprintf("%s: %s / %s / %s",
			platform,
			fmtTier(first, hasFirst),
			fmtTier(full, hasFull),
			fmtTier(all, hasAll),
		))
	}
	if len(lines) == 0 {
		return
	}
	if leadingBlankLine {
		sb.WriteString("\n\n<b>Game Size</b> (First-time / Full / All)")
	} else {
		sb.WriteString("\n<b>Game Size</b> (First-time / Full / All)")
	}
	for _, line := range lines {
		sb.WriteByte('\n')
		sb.WriteString(line)
	}
}

type webhookDeps struct {
	AppStore       *appdb.Store
	TGSender       telegrambot.ChatSender
	TGAdminChecker telegrambot.AdminChecker
	DCVerifier     discordbot.PermissionVerifier
	MasterDBPaths  map[server.ID]string
	EnabledServers map[server.ID]bool
	StatusProvider discordbot.StatusProvider
	NowFn          func() time.Time
	Logger         *log.Logger
}

func buildWebhookServer(cfg webhookConfig, deps webhookDeps) (*webhook.Server, error) {
	listenAddr := strings.TrimSpace(cfg.ListenAddr)
	if listenAddr == "" {
		return nil, nil
	}
	nowFn := deps.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := deps.Logger
	if logger == nil {
		logger = log.Default()
	}

	var tgPingFn telegrambot.PingStatusFunc
	if deps.StatusProvider != nil {
		tgPingFn = func(filter server.ID) string {
			return formatTelegramPingMessage(deps.StatusProvider(), filter, nowFn())
		}
	}

	var tgHandler http.Handler
	if deps.AppStore != nil {
		tgHandler = webhook.NewTelegramHandler(webhook.TelegramConfig{
			SecretToken: cfg.TelegramWebhookSecret,
			Sender:      deps.TGSender,
			OnUpdate: telegrambot.NewUpdateHandler(telegrambot.Config{
				Store:          deps.AppStore,
				Sender:         deps.TGSender,
				AdminChecker:   deps.TGAdminChecker,
				PingMessage:    tgPingFn,
				EnabledServers: deps.EnabledServers,
				Logger:         logger,
			}),
			Logger: logger,
		})
	} else {
		var legacyPing func() string
		if tgPingFn != nil {
			legacyPing = func() string { return tgPingFn("") }
		}
		tgHandler = webhook.NewTelegramHandler(webhook.TelegramConfig{
			SecretToken: cfg.TelegramWebhookSecret,
			Sender:      deps.TGSender,
			PingMessage: legacyPing,
			Logger:      logger,
		})
	}

	var dcHandler http.Handler
	if strings.TrimSpace(cfg.DiscordPublicKey) != "" {
		h, err := webhook.NewDiscordHandler(webhook.DiscordConfig{
			PublicKeyHex: cfg.DiscordPublicKey,
			Logger:       logger,
		})
		if err != nil {
			return nil, err
		}
		if deps.StatusProvider != nil {
			discordbot.RegisterPingCommand(h, deps.StatusProvider, nowFn)
		}
		if deps.AppStore != nil {
			discordbot.RegisterMultiServerCommands(h, deps.AppStore, deps.DCVerifier, deps.MasterDBPaths, deps.EnabledServers, nowFn)
		}
		dcHandler = h
	} else {
		logger.Printf("discord webhook disabled (/api/webhook/discord returns 503): DISCORD_PUBLIC_KEY not set")
	}

	if cfg.DiscordAppID != "" || cfg.DiscordBotToken != "" {
		logger.Printf("discord app metadata loaded (app_id_set=%v, bot_token_set=%v)",
			cfg.DiscordAppID != "", cfg.DiscordBotToken != "")
	}

	return webhook.NewServer(webhook.Config{
		ListenAddr:      listenAddr,
		TelegramHandler: tgHandler,
		DiscordHandler:  dcHandler,
		Logger:          logger,
	})
}

func main() {
	var (
		envPath               = flag.String("env", defaultEnvPath, "Path to .env file")
		dataPathFlag          = flag.String("data-path", "", "Root data directory (default data; overrides DATA_PATH)")
		token                 = flag.String("token", "", "Telegram bot token (overrides TELEGRAM_BOT_TOKEN in .env/env)")
		chatID                = flag.String("chat-id", "", "Optional initial Telegram chat ID seeded once for EN (overrides TELEGRAM_CHAT_ID)")
		listenAddr            = flag.String("listen", "", "HTTP listen address for webhook server (e.g. :8080; empty disables webhook server; overrides WEBHOOK_LISTEN_ADDR)")
		telegramWebhookSecret = flag.String("telegram-webhook-secret", "", "Optional secret token for /api/webhook/telegram (overrides TELEGRAM_WEBHOOK_SECRET)")
		discordPublicKey      = flag.String("discord-public-key", "", "Discord application Ed25519 public key (hex) for /api/webhook/discord (overrides DISCORD_PUBLIC_KEY)")
		discordAppID          = flag.String("discord-app-id", "", "Optional Discord application ID (overrides DISCORD_APP_ID)")
		discordBotToken       = flag.String("discord-bot-token", "", "Optional Discord bot token (overrides DISCORD_BOT_TOKEN)")
		appDBPath             = flag.String("app-db", "", "Path to unified SQLite database (defaults to ${DATA_PATH}/app.db; overrides APP_DB_PATH)")
		discordDBPath         = flag.String("discord-db", "", "Deprecated alias for -app-db (overrides DISCORD_DB_PATH)")
		manifestDBPath        = flag.String("manifest-db", "", "Path to EN manifest SQLite database (defaults to ${DATA_PATH}/en/manifest.db; overrides MANIFEST_DB_PATH)")
		savedataPath          = flag.String("savedata", savedata.DefaultFilePath, "Legacy savedata.json path imported into unified state.json on first run")
		statePath             = flag.String("state", "", "Path to unified multi-server state.json (defaults to ${DATA_PATH}/state.json)")
		dbPath                = flag.String("db", "", "Path to EN cached baseline master.mdb (defaults to ${DATA_PATH}/en/master.mdb)")
		seedDBPath            = flag.String("seed-db", "", "Optional path to seed initial EN baseline master.mdb")
		serverFlag            = flag.String("server", "", "Optional server filter for -once (en, jp, or all; empty runs all enabled servers)")
		interval              = flag.Duration("interval", watcher.DefaultInterval, "Check interval (e.g. 1h)")
		scheduleOffsetSeconds = flag.String("schedule-offset-seconds", "", "Hourly version check schedule offset in seconds past the hour (0-3599, default 60; overrides WATCHER_SCHEDULE_OFFSET_SECONDS)")
		once                  = flag.Bool("once", false, "Run a single check and exit")
		dryRun                = flag.Bool("dry-run", false, "Print formatted messages to stdout instead of sending to Telegram/Discord")
		logFilePath           = flag.String("log-file", "", "Path to append logs alongside console output (defaults to ${DATA_PATH}/bot.log; pass -log-file=\"\" to disable)")
		verbose               = flag.Bool("verbose", false, "Enable verbose logs (manifest resolution steps, URLs, per-table diffs)")
	)
	flag.Parse()

	startedAt := time.Now()

	explicitFlags := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) {
		explicitFlags[f.Name] = true
	})

	// Load .env BEFORE initializing the logger so DATA_PATH from .env controls default ${DATA_PATH}/bot.log.
	envLoaded, err := loadDotEnv(*envPath, explicitFlags["env"])
	if err != nil {
		fmt.Fprintf(os.Stderr, "load env file %q: %v\n", *envPath, err)
		os.Exit(1)
	}

	resolvedDataPath := resolveFlagOrEnv(*dataPathFlag, "DATA_PATH")
	paths := server.NewPaths(resolvedDataPath)

	resolvedLogFile := paths.LogFile
	if explicitFlags["log-file"] {
		resolvedLogFile = *logFilePath
	}
	logger, closeLog, err := setupLogger(resolvedLogFile, os.Stderr)
	if err != nil {
		log.Fatalf("init logger %q: %v", resolvedLogFile, err)
	}
	defer func() {
		if err := closeLog(); err != nil {
			fmt.Fprintf(os.Stderr, "close log file %q: %v\n", resolvedLogFile, err)
		}
	}()
	log.SetOutput(logger.Writer())
	log.SetFlags(log.LstdFlags)

	resolvedToken := resolveFlagOrEnv(*token, "TELEGRAM_BOT_TOKEN")
	resolvedChatID := resolveFlagOrEnv(*chatID, "TELEGRAM_CHAT_ID")
	resolvedScheduleOffset, err := parseScheduleOffsetSeconds(resolveFlagOrEnv(*scheduleOffsetSeconds, "WATCHER_SCHEDULE_OFFSET_SECONDS"))
	if err != nil {
		logger.Fatalf("invalid WATCHER_SCHEDULE_OFFSET_SECONDS: %v", err)
	}

	resolvedState := paths.State
	if explicitFlags["state"] && strings.TrimSpace(*statePath) != "" {
		resolvedState = strings.TrimSpace(*statePath)
	}
	resolvedAppDB := resolveFlagOrEnv(*appDBPath, "APP_DB_PATH")
	if resolvedAppDB == "" {
		if deprecated := resolveFlagOrEnv(*discordDBPath, "DISCORD_DB_PATH"); deprecated != "" {
			resolvedAppDB = deprecated
			logger.Printf("warning: DISCORD_DB_PATH / -discord-db is deprecated; prefer APP_DB_PATH / -app-db (%q)", resolvedAppDB)
		} else {
			resolvedAppDB = paths.AppDB
		}
	}
	enMasterDB := paths.MasterDB(server.EN)
	if explicitFlags["db"] && strings.TrimSpace(*dbPath) != "" {
		enMasterDB = strings.TrimSpace(*dbPath)
	}
	jpMasterDB := paths.MasterDB(server.JP)

	enManifestDB := resolveFlagOrEnv(*manifestDBPath, "MANIFEST_DB_PATH")
	if enManifestDB == "" {
		enManifestDB = paths.ManifestDB(server.EN)
	}
	jpManifestDB := paths.ManifestDB(server.JP)

	whCfg := webhookConfig{
		ListenAddr:            resolveFlagOrEnv(*listenAddr, "WEBHOOK_LISTEN_ADDR"),
		TelegramWebhookSecret: resolveFlagOrEnv(*telegramWebhookSecret, "TELEGRAM_WEBHOOK_SECRET"),
		DiscordPublicKey:      resolveFlagOrEnv(*discordPublicKey, "DISCORD_PUBLIC_KEY"),
		DiscordAppID:          resolveFlagOrEnv(*discordAppID, "DISCORD_APP_ID"),
		DiscordBotToken:       resolveFlagOrEnv(*discordBotToken, "DISCORD_BOT_TOKEN"),
		AppDBPath:             resolvedAppDB,
	}

	// Validate JP Coneshell configuration before starting any background work.
	jpCfg, jpEnabled, err := umaclient.ParseJPConfig(
		os.Getenv("JP_PUBKEY"),
		os.Getenv("JP_TAIL20"),
		os.Getenv("JP_APP_VER"),
		os.Getenv("JP_DEVICE"),
		os.Getenv("JP_DEVICE_SUBTYPE"),
	)
	if err != nil {
		logger.Fatalf("invalid JP configuration: %v", err)
	}

	logger.Printf(
		"starting kudapan_lokal bot (env=%q loaded=%v, data_path=%q, state=%q, app_db=%q, en_db=%q, en_manifest_db=%q, jp_enabled=%v, interval=%s, schedule_offset=%s, once=%v, dry_run=%v, verbose=%v, log_file=%q, webhook_listen=%q)",
		*envPath, envLoaded, paths.Root, resolvedState, resolvedAppDB, enMasterDB, enManifestDB, jpEnabled, *interval, resolvedScheduleOffset, *once, *dryRun, *verbose, resolvedLogFile, whCfg.ListenAddr,
	)

	// Run non-destructive legacy migration into ${DATA_PATH} before opening app.db / state.json.
	migratePaths := paths
	migratePaths.State = resolvedState
	migratePaths.AppDB = resolvedAppDB
	if err := migrateLegacyData(migratePaths, *savedataPath, logger); err != nil {
		logger.Fatalf("legacy data migration failed: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	appStore, err := appdb.Open(resolvedAppDB)
	if err != nil {
		logger.Fatalf("open app db %q: %v", resolvedAppDB, err)
	}
	defer func() {
		if err := appStore.Close(); err != nil {
			logger.Printf("close app db %q: %v", resolvedAppDB, err)
		}
	}()

	if resolvedChatID != "" {
		seeded, err := appStore.SeedDefaultTelegramChat(ctx, resolvedChatID, server.EN)
		if err != nil {
			logger.Fatalf("seed default TELEGRAM_CHAT_ID: %v", err)
		}
		if seeded {
			logger.Printf("seeded default TELEGRAM_CHAT_ID=%s for Global (EN) in %q", resolvedChatID, resolvedAppDB)
		}
	}

	stateFile, err := savedata.LoadOrInitState(resolvedState)
	if err != nil {
		logger.Fatalf("load state file %q: %v", resolvedState, err)
	}
	enClientStore := stateFile.ClientStore(server.EN)
	logger.Printf("loaded EN state (app_ver=%s, res_ver=%s, viewer_id=%s)",
		enClientStore.Data().AppVer, enClientStore.Data().ResVer, enClientStore.Data().ViewerID)

	discordEnabled := whCfg.DiscordPublicKey != "" || (whCfg.DiscordAppID != "" && whCfg.DiscordBotToken != "")

	var (
		enNotifier     notify.Notifier
		jpNotifier     notify.Notifier
		tgSender       telegrambot.ChatSender
		tgAdminChecker telegrambot.AdminChecker
	)
	if *dryRun {
		logger.Printf("dry-run mode enabled: formatted notifications will print to stdout instead of Telegram/Discord")
		dry := stdoutNotifier{}
		enNotifier = dry
		jpNotifier = dry
		tgSender = dry
	} else if resolvedToken != "" {
		tgBot, err := notify.NewTelegramBot(resolvedToken)
		if err != nil {
			logger.Fatalf("init telegram bot: %v", err)
		}
		if !*once {
			syncCtx, cancelSync := context.WithTimeout(ctx, 20*time.Second)
			if err := tgBot.SetMyCommands(syncCtx, telegrambot.DefaultBotCommands()); err != nil {
				logger.Printf("warning: failed to sync telegram bot commands: %v", err)
			} else {
				logger.Printf("synced telegram bot commands (/ping, /follow, /unfollow, /following, /help)")
			}
			cancelSync()
		}
		enNotifier = telegrambot.NewServerBroadcaster(server.EN, appStore, tgBot, logger)
		jpNotifier = telegrambot.NewServerBroadcaster(server.JP, appStore, tgBot, logger)
		tgSender = tgBot
		tgAdminChecker = tgBot
	} else if discordEnabled {
		logger.Printf("telegram disabled: TELEGRAM_BOT_TOKEN not set (running in Discord-only mode)")
		enNotifier = noopNotifier{}
		jpNotifier = noopNotifier{}
	} else {
		logger.Fatalf("TELEGRAM_BOT_TOKEN is required (unless using -dry-run or configuring Discord)")
	}

	var (
		dcClient   *discordbot.Client
		dcVerifier discordbot.PermissionVerifier
		dcSender   discordbot.MessageSender
	)
	if discordEnabled {
		if whCfg.DiscordAppID != "" && whCfg.DiscordBotToken != "" {
			dcClient, err = discordbot.NewClient(whCfg.DiscordAppID, whCfg.DiscordBotToken)
			if err != nil {
				logger.Fatalf("init discord client: %v", err)
			}
			dcVerifier = dcClient
			if !*once && !*dryRun {
				syncCtx, cancelSync := context.WithTimeout(ctx, 20*time.Second)
				if err := dcClient.SyncCommands(syncCtx); err != nil {
					logger.Printf("warning: failed to sync discord slash commands: %v", err)
				} else {
					logger.Printf("synced discord global slash commands (/ping, /notify-event, /notify-resource)")
				}
				cancelSync()
			}
		}
		if *dryRun {
			dcSender = stdoutDiscordSender{}
		} else if dcClient != nil {
			dcSender = dcClient
		}
	}

	// Build EN watcher.
	enClient, err := umaclient.New(enClientStore)
	if err != nil {
		logger.Fatalf("init EN umaclient: %v", err)
	}
	var enRecvOpts []masterdb.Option
	enRecvOpts = append(enRecvOpts, masterdb.WithServer(server.EN))
	if *verbose {
		enRecvOpts = append(enRecvOpts, masterdb.WithLogger(logger))
	}
	enRecv, err := masterdb.NewWithCaller(enClientStore, enClient, enRecvOpts...)
	if err != nil {
		logger.Fatalf("init EN masterdb receiver: %v", err)
	}
	var enManifestOpts []manifestdb.SyncOption
	if *verbose {
		enManifestOpts = append(enManifestOpts, manifestdb.WithLogger(logger))
	}
	enManifestSyncer, err := manifestdb.NewSyncer(enRecv, enManifestOpts...)
	if err != nil {
		logger.Fatalf("init EN manifestdb syncer: %v", err)
	}
	var appCheckerOpts []appver.Option
	if *verbose {
		appCheckerOpts = append(appCheckerOpts, appver.WithLogger(logger))
	}
	enAppChecker := appver.NewCheckerForServer(server.EN, appCheckerOpts...)

	enSvcOpts := []watcher.Option{
		watcher.WithStateFile(stateFile),
		watcher.WithAutoSyncAppVer(true),
		watcher.WithLogger(logger),
		watcher.WithAlignmentOffset(resolvedScheduleOffset),
		watcher.WithManifestSync(enManifestDB, enManifestSyncer),
		watcher.WithAppVersionChecker(enAppChecker),
	}
	if dcSender != nil {
		enSvcOpts = append(enSvcOpts,
			watcher.WithOnUpdate(func(cbCtx context.Context, _, _ string, diff *mdbdiff.DiffResult, _ time.Time) {
				discordbot.BroadcastResourceUpdateForServer(cbCtx, server.EN, appStore, dcSender, diff, logger)
			}),
			watcher.WithOnAppUpdate(func(cbCtx context.Context, updates []appver.Update, _ time.Time) {
				discordbot.BroadcastAppVersionUpdateForServer(cbCtx, server.EN, appStore, dcSender, updates, logger)
			}),
		)
	}
	enSvc, err := watcher.New(watcher.Config{
		Server:           server.EN,
		StatePath:        resolvedState,
		MasterDBPath:     enMasterDB,
		SeedMasterDBPath: *seedDBPath,
		Interval:         *interval,
		CheckOnStart:     true,
		Verbose:          *verbose,
	}, enClientStore, enRecv, enNotifier, enSvcOpts...)
	if err != nil {
		logger.Fatalf("init EN watcher: %v", err)
	}

	// Build optional JP watcher.
	var (
		jpSvc          *watcher.Service
		jpPinnedAppVer string
	)
	if jpEnabled {
		jpPinnedAppVer = jpCfg.AppVer
		jpClientStore := stateFile.ClientStore(server.JP)
		logger.Printf("JP watcher enabled (pinned app_ver=%s, device=%d, sub_type=%d, res_ver=%s)",
			jpCfg.AppVer, jpCfg.Device, jpCfg.DeviceSubType, jpClientStore.Data().ResVer)

		jpClient, err := umaclient.NewJP(jpClientStore, *jpCfg)
		if err != nil {
			logger.Fatalf("init JP umaclient: %v", err)
		}
		var jpRecvOpts []masterdb.Option
		jpRecvOpts = append(jpRecvOpts, masterdb.WithServer(server.JP))
		if *verbose {
			jpRecvOpts = append(jpRecvOpts, masterdb.WithLogger(logger))
		}
		jpRecv, err := masterdb.NewWithCaller(jpClientStore, jpClient, jpRecvOpts...)
		if err != nil {
			logger.Fatalf("init JP masterdb receiver: %v", err)
		}
		var jpManifestOpts []manifestdb.SyncOption
		if *verbose {
			jpManifestOpts = append(jpManifestOpts, manifestdb.WithLogger(logger))
		}
		jpManifestSyncer, err := manifestdb.NewSyncer(jpRecv, jpManifestOpts...)
		if err != nil {
			logger.Fatalf("init JP manifestdb syncer: %v", err)
		}
		jpAppChecker := appver.NewCheckerForServer(server.JP, appCheckerOpts...)

		jpSvcOpts := []watcher.Option{
			watcher.WithStateFile(stateFile),
			watcher.WithAutoSyncAppVer(false), // JP API APP-VER stays strictly pinned to JP_APP_VER in .env
			watcher.WithLogger(logger),
			watcher.WithAlignmentOffset(resolvedScheduleOffset),
			watcher.WithManifestSync(jpManifestDB, jpManifestSyncer),
			watcher.WithAppVersionChecker(jpAppChecker),
		}
		if dcSender != nil {
			jpSvcOpts = append(jpSvcOpts,
				watcher.WithOnUpdate(func(cbCtx context.Context, _, _ string, diff *mdbdiff.DiffResult, _ time.Time) {
					discordbot.BroadcastResourceUpdateForServer(cbCtx, server.JP, appStore, dcSender, diff, logger)
				}),
				watcher.WithOnAppUpdate(func(cbCtx context.Context, updates []appver.Update, _ time.Time) {
					discordbot.BroadcastAppVersionUpdateForServer(cbCtx, server.JP, appStore, dcSender, updates, logger)
				}),
			)
		}
		jpSvc, err = watcher.New(watcher.Config{
			Server:       server.JP,
			StatePath:    resolvedState,
			MasterDBPath: jpMasterDB,
			Interval:     *interval,
			CheckOnStart: true,
			Verbose:      *verbose,
		}, jpClientStore, jpRecv, jpNotifier, jpSvcOpts...)
		if err != nil {
			logger.Fatalf("init JP watcher: %v", err)
		}
	} else {
		logger.Printf("JP watcher disabled (JP_PUBKEY / JP_TAIL20 / JP_APP_VER not configured)")
	}

	if *once {
		runEN, runJP := true, jpEnabled
		if raw := strings.TrimSpace(*serverFlag); raw != "" {
			targets, err := server.ParseFollowTargets(raw)
			if err != nil {
				logger.Fatalf("invalid -server flag: %v", err)
			}
			runEN, runJP = false, false
			for _, t := range targets {
				if t == server.EN {
					runEN = true
				}
				if t == server.JP {
					if !jpEnabled {
						logger.Fatalf("cannot run -once -server jp: JP watcher is disabled (configure JP_PUBKEY, JP_TAIL20, JP_APP_VER)")
					}
					runJP = true
				}
			}
		}

		runSingle := func(label string, s *watcher.Service) {
			started := time.Now()
			checkCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
			defer cancel()
			res, err := s.RunOnce(checkCtx)
			if err != nil {
				logger.Fatalf("[%s] check failed (after %s): %v", label, time.Since(started).Round(time.Millisecond), err)
			}
			s.LogCheckResult(res, time.Since(started).Round(time.Millisecond))
		}
		if runEN {
			runSingle("en", enSvc)
		}
		if runJP && jpSvc != nil {
			runSingle("jp", jpSvc)
		}
		return
	}

	enabledServers := map[server.ID]bool{
		server.EN: true,
		server.JP: jpEnabled,
	}
	masterDBPaths := map[server.ID]string{
		server.EN: enMasterDB,
		server.JP: jpMasterDB,
	}
	manifestDBPaths := map[server.ID]string{
		server.EN: enManifestDB,
		server.JP: jpManifestDB,
	}

	var dcScheds []*discordbot.Scheduler
	if dcSender != nil {
		enSched, err := discordbot.NewScheduler(discordbot.SchedulerConfig{
			Server:       server.EN,
			MasterDBPath: enMasterDB,
			Interval:     *interval,
			CheckOnStart: true,
		}, appStore, dcSender,
			discordbot.WithLogger(logger),
			discordbot.WithAlignmentOffset(resolvedScheduleOffset),
		)
		if err != nil {
			logger.Fatalf("init EN discord scheduler: %v", err)
		}
		dcScheds = append(dcScheds, enSched)

		if jpEnabled {
			jpSched, err := discordbot.NewScheduler(discordbot.SchedulerConfig{
				Server:       server.JP,
				MasterDBPath: jpMasterDB,
				Interval:     *interval,
				CheckOnStart: true,
			}, appStore, dcSender,
				discordbot.WithLogger(logger),
				discordbot.WithAlignmentOffset(resolvedScheduleOffset),
			)
			if err != nil {
				logger.Fatalf("init JP discord scheduler: %v", err)
			}
			dcScheds = append(dcScheds, jpSched)
		}
	}

	statusProvider := newMultiServerStatusProvider(statusConfig{
		StartedAt:       startedAt,
		StateFile:       stateFile,
		EnabledServers:  enabledServers,
		ManifestDBPaths: manifestDBPaths,
		JPPinnedAppVer:  jpPinnedAppVer,
		Interval:        *interval,
		ScheduleOffset:  resolvedScheduleOffset,
	})

	webhookSrv, err := buildWebhookServer(whCfg, webhookDeps{
		AppStore:       appStore,
		TGSender:       tgSender,
		TGAdminChecker: tgAdminChecker,
		DCVerifier:     dcVerifier,
		MasterDBPaths:  masterDBPaths,
		EnabledServers: enabledServers,
		StatusProvider: statusProvider,
		NowFn:          time.Now,
		Logger:         logger,
	})
	if err != nil {
		logger.Fatalf("init webhook server: %v", err)
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	var wg sync.WaitGroup
	errCh := make(chan error, 6)

	startLoop := func(name string, fn func(context.Context) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(runCtx); err != nil && !errors.Is(err, context.Canceled) {
				errCh <- fmt.Errorf("%s exited with error: %w", name, err)
				cancelRun()
			}
		}()
	}

	startLoop("en watcher", enSvc.Run)
	if jpSvc != nil {
		startLoop("jp watcher", jpSvc.Run)
	}
	if webhookSrv != nil {
		startLoop("webhook server", webhookSrv.Run)
	}
	for i, sched := range dcScheds {
		startLoop(fmt.Sprintf("discord scheduler #%d", i+1), sched.Run)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			logger.Fatalf("%v", err)
		}
	}
	logger.Printf("bot shutdown complete")
}

func setupLogger(logFilePath string, console io.Writer) (*log.Logger, func() error, error) {
	if console == nil {
		console = os.Stderr
	}
	path := strings.TrimSpace(logFilePath)
	if path == "" {
		return log.New(console, "", log.LstdFlags), func() error { return nil }, nil
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, fmt.Errorf("create log directory %q: %w", dir, err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, nil, fmt.Errorf("open log file %q: %w", path, err)
	}

	return log.New(io.MultiWriter(console, f), "", log.LstdFlags), f.Close, nil
}

func loadDotEnv(path string, required bool) (bool, error) {
	if strings.TrimSpace(path) == "" {
		return false, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !required {
			return false, nil
		}
		return false, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if lineNo == 1 {
			line = strings.TrimPrefix(line, "\uFEFF")
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
			line = strings.TrimSpace(line[len("export"):])
		}

		key, rawVal, ok := strings.Cut(line, "=")
		if !ok {
			return false, fmt.Errorf("line %d: missing '='", lineNo)
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return false, fmt.Errorf("line %d: empty key", lineNo)
		}

		val, err := parseEnvValue(rawVal)
		if err != nil {
			return false, fmt.Errorf("line %d (%s): %w", lineNo, key, err)
		}

		if _, exists := os.LookupEnv(key); !exists {
			if err := os.Setenv(key, val); err != nil {
				return false, fmt.Errorf("set env %q: %w", key, err)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return false, err
	}
	return true, nil
}

func parseEnvValue(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if s[0] == '"' {
		unquoted, err := strconv.Unquote(s)
		if err != nil {
			return "", fmt.Errorf("invalid double-quoted value: %w", err)
		}
		return unquoted, nil
	}
	if s[0] == '\'' {
		if len(s) < 2 || s[len(s)-1] != '\'' {
			return "", errors.New("unterminated single-quoted value")
		}
		return s[1 : len(s)-1], nil
	}
	if idx := strings.Index(s, " #"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return s, nil
}
