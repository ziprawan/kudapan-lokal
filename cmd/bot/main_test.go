package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"kudapan_lokal/internal/appdb"
	"kudapan_lokal/internal/appver"
	"kudapan_lokal/internal/discordbot"
	"kudapan_lokal/internal/manifestdb"
	"kudapan_lokal/internal/savedata"
	"kudapan_lokal/internal/server"
	"kudapan_lokal/internal/webhook"
)

type recordingChatSender struct {
	messages []struct {
		chatID string
		text   string
	}
}

func (s *recordingChatSender) SendMessageToChat(_ context.Context, chatID, text string) error {
	s.messages = append(s.messages, struct {
		chatID string
		text   string
	}{chatID: chatID, text: text})
	return nil
}

func TestLoadDotEnv(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	content := "\uFEFF# Telegram credentials\n" +
		"TELEGRAM_BOT_TOKEN=\"123456:ABC-xyz\"\n" +
		"export TELEGRAM_CHAT_ID='-100987654321'\n" +
		"EXISTING_KEY=from_file\n" +
		"INLINE_COMMENT=hello # trailing comment\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	_ = os.Unsetenv("TELEGRAM_BOT_TOKEN")
	t.Setenv("TELEGRAM_CHAT_ID", "")
	_ = os.Unsetenv("TELEGRAM_CHAT_ID")
	t.Setenv("EXISTING_KEY", "already_set")
	t.Setenv("INLINE_COMMENT", "")
	_ = os.Unsetenv("INLINE_COMMENT")

	loaded, err := loadDotEnv(envPath, true)
	if err != nil || !loaded {
		t.Fatalf("loadDotEnv() = (%v, %v), want (true, nil)", loaded, err)
	}

	if got := os.Getenv("TELEGRAM_BOT_TOKEN"); got != "123456:ABC-xyz" {
		t.Errorf("TELEGRAM_BOT_TOKEN = %q, want 123456:ABC-xyz", got)
	}
	if got := os.Getenv("TELEGRAM_CHAT_ID"); got != "-100987654321" {
		t.Errorf("TELEGRAM_CHAT_ID = %q, want -100987654321", got)
	}
	if got := os.Getenv("EXISTING_KEY"); got != "already_set" {
		t.Errorf("EXISTING_KEY = %q, want already_set (OS env precedence)", got)
	}
	if got := os.Getenv("INLINE_COMMENT"); got != "hello" {
		t.Errorf("INLINE_COMMENT = %q, want hello", got)
	}
}

func TestLoadDotEnvMissingAndErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.env")
	loaded, err := loadDotEnv(missing, false)
	if err != nil || loaded {
		t.Fatalf("expected missing optional .env -> (false, nil), got (%v, %v)", loaded, err)
	}
	if _, err := loadDotEnv(missing, true); err == nil {
		t.Fatal("expected error for missing required .env")
	}

	bad := filepath.Join(t.TempDir(), "bad.env")
	if err := os.WriteFile(bad, []byte("NO_EQUALS_SIGN\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := loadDotEnv(bad, true); err == nil {
		t.Fatal("expected error on malformed line")
	}
}

func TestSetupLogger(t *testing.T) {
	var console bytes.Buffer
	logPath := filepath.Join(t.TempDir(), "logs", "bot.log")

	logger, closeLog, err := setupLogger(logPath, &console)
	if err != nil {
		t.Fatalf("setupLogger(with file) error = %v", err)
	}
	logger.Printf("hello %s", "bot")
	if err := closeLog(); err != nil {
		t.Fatalf("closeLog() error = %v", err)
	}

	if !strings.Contains(console.String(), "hello bot") {
		t.Errorf("console output missing message: %q", console.String())
	}
	fileBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v", logPath, err)
	}
	if !strings.Contains(string(fileBytes), "hello bot") {
		t.Errorf("log file missing message: %q", string(fileBytes))
	}

	var consoleOnly bytes.Buffer
	logger2, closeLog2, err := setupLogger("", &consoleOnly)
	if err != nil {
		t.Fatalf("setupLogger(console only) error = %v", err)
	}
	logger2.Printf("console only")
	if err := closeLog2(); err != nil {
		t.Fatalf("closeLog2() error = %v", err)
	}
	if !strings.Contains(consoleOnly.String(), "console only") {
		t.Errorf("consoleOnly missing message: %q", consoleOnly.String())
	}
}

func TestMigrateLegacyDataWALSafeAndSavedataMerge(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	// 1. Legacy root savedata.json
	legacySavePath := filepath.Join(root, "savedata.json")
	if err := os.WriteFile(legacySavePath, []byte(`{"app_ver":"1.36.0","res_ver":"10008810","viewer_id":"0","udid":"795da39f-b7c7-4719-98f7-26c2faa8ec72"}`), 0o600); err != nil {
		t.Fatalf("write legacy savedata.json: %v", err)
	}

	// 2. Legacy flat data/state.json
	flatStatePath := filepath.Join(dataDir, "state.json")
	if err := os.WriteFile(flatStatePath, []byte(`{"last_res_ver":"10008810","app_versions":{"Android":{"version":"1.36.0","updated_at":1795511878}}}`), 0o600); err != nil {
		t.Fatalf("write legacy state.json: %v", err)
	}

	// 3. Legacy data/master.mdb
	if err := os.WriteFile(filepath.Join(dataDir, "master.mdb"), []byte("SQLite format 3\x00dummy"), 0o644); err != nil {
		t.Fatalf("write legacy master.mdb: %v", err)
	}

	// 4. Legacy WAL-mode data/manifest.db
	legacyManifest := filepath.Join(dataDir, "manifest.db")
	mdb, err := sql.Open("sqlite", legacyManifest)
	if err != nil {
		t.Fatalf("open legacy manifest.db: %v", err)
	}
	for _, stmt := range []string{
		`PRAGMA journal_mode = WAL`,
		`CREATE TABLE manifest_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`INSERT INTO manifest_meta VALUES ('resource_version', '10008810')`,
	} {
		if _, err := mdb.Exec(stmt); err != nil {
			t.Fatalf("seed legacy manifest.db: %v", err)
		}
	}
	_ = mdb.Close()

	// 5. Legacy v1 WAL-mode data/discord.db
	legacyDiscord := filepath.Join(dataDir, "discord.db")
	ddb, err := sql.Open("sqlite", legacyDiscord)
	if err != nil {
		t.Fatalf("open legacy discord.db: %v", err)
	}
	for _, stmt := range []string{
		`PRAGMA journal_mode = WAL`,
		`CREATE TABLE discord_guilds (guild_id TEXT PRIMARY KEY, channel_id TEXT NOT NULL, role_id TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL)`,
		`CREATE TABLE discord_resource_guilds (guild_id TEXT PRIMARY KEY, channel_id TEXT NOT NULL, role_id TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL)`,
		`CREATE TABLE event_tracker (event_type TEXT PRIMARY KEY, last_notified_id INTEGER NOT NULL, updated_at INTEGER NOT NULL)`,
		`INSERT INTO discord_guilds VALUES ('g1', 'ch1', 'r1', 1700000001)`,
		`INSERT INTO event_tracker VALUES ('champions_meeting', 77, 1700000002)`,
	} {
		if _, err := ddb.Exec(stmt); err != nil {
			t.Fatalf("seed legacy discord.db: %v", err)
		}
	}
	_ = ddb.Close()

	paths := server.NewPaths(dataDir)
	if err := migrateLegacyData(paths, legacySavePath, log.New(io.Discard, "", 0)); err != nil {
		t.Fatalf("migrateLegacyData(1) error = %v", err)
	}

	// Verify legacy savedata.json removed & merged into nested state.json.
	if pathExists(legacySavePath) {
		t.Fatalf("expected legacy %q to be removed after merge", legacySavePath)
	}
	sf, err := savedata.LoadOrInitState(paths.State)
	if err != nil {
		t.Fatalf("LoadOrInitState() after migration: %v", err)
	}
	en := sf.ServerState(server.EN)
	if en.Client.UDID != "795da39f-b7c7-4719-98f7-26c2faa8ec72" || en.Client.AppVer != "1.36.0" || en.LastResVer != "10008810" || en.AppVersions["Android"].Version != "1.36.0" {
		t.Fatalf("unexpected merged EN state: %+v", en)
	}

	// Verify master.mdb and manifest.db moved to data/en/.
	if !pathExists(paths.MasterDB(server.EN)) || pathExists(filepath.Join(dataDir, "master.mdb")) {
		t.Fatalf("master.mdb was not moved to %q", paths.MasterDB(server.EN))
	}
	if !pathExists(paths.ManifestDB(server.EN)) || pathExists(legacyManifest) {
		t.Fatalf("manifest.db was not moved to %q", paths.ManifestDB(server.EN))
	}
	mCheck, err := sql.Open("sqlite", paths.ManifestDB(server.EN))
	if err != nil {
		t.Fatalf("open migrated manifest.db: %v", err)
	}
	var resVer string
	if err := mCheck.QueryRow(`SELECT value FROM manifest_meta WHERE key = 'resource_version'`).Scan(&resVer); err != nil || resVer != "10008810" {
		t.Fatalf("migrated manifest.db query = (%q, %v), want 10008810", resVer, err)
	}
	_ = mCheck.Close()

	// Verify discord.db moved to app.db and upgrades cleanly via appdb.Open.
	if !pathExists(paths.AppDB) || pathExists(legacyDiscord) {
		t.Fatalf("discord.db was not moved to %q", paths.AppDB)
	}
	appStore, err := appdb.Open(paths.AppDB)
	if err != nil {
		t.Fatalf("appdb.Open(migrated app.db): %v", err)
	}
	defer appStore.Close()
	guilds, err := appStore.ListDiscordEventGuilds(context.Background(), server.EN)
	if err != nil || len(guilds) != 1 || guilds[0].GuildID != "g1" {
		t.Fatalf("migrated discord guilds = (%+v, %v)", guilds, err)
	}
	cursor, ok, err := appStore.LastNotifiedID(context.Background(), server.EN, appdb.EventTypeChampionsMeeting)
	if err != nil || !ok || cursor != 77 {
		t.Fatalf("migrated cursor = (%d, %v, %v), want (77, true, nil)", cursor, ok, err)
	}

	// Running migration a second time must be a strict no-op.
	if err := migrateLegacyData(paths, legacySavePath, log.New(io.Discard, "", 0)); err != nil {
		t.Fatalf("migrateLegacyData(2) error = %v", err)
	}
}

func TestWebhookEnvAndServerWiring(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519.GenerateKey() error = %v", err)
	}
	pubHex := hex.EncodeToString(pub)

	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	content := "WEBHOOK_LISTEN_ADDR=:9090\n" +
		"TELEGRAM_WEBHOOK_SECRET=secret-tg\n" +
		"DISCORD_PUBLIC_KEY=" + pubHex + "\n" +
		"DISCORD_APP_ID=123456789\n" +
		"DISCORD_BOT_TOKEN=bot-token\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	for _, k := range []string{
		"WEBHOOK_LISTEN_ADDR",
		"TELEGRAM_WEBHOOK_SECRET",
		"DISCORD_PUBLIC_KEY",
		"DISCORD_APP_ID",
		"DISCORD_BOT_TOKEN",
	} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}

	loaded, err := loadDotEnv(envPath, true)
	if err != nil || !loaded {
		t.Fatalf("loadDotEnv() = (%v, %v), want (true, nil)", loaded, err)
	}

	cfg := webhookConfig{
		ListenAddr:            resolveFlagOrEnv("", "WEBHOOK_LISTEN_ADDR"),
		TelegramWebhookSecret: resolveFlagOrEnv("flag-secret", "TELEGRAM_WEBHOOK_SECRET"),
		DiscordPublicKey:      resolveFlagOrEnv("", "DISCORD_PUBLIC_KEY"),
		DiscordAppID:          resolveFlagOrEnv("", "DISCORD_APP_ID"),
		DiscordBotToken:       resolveFlagOrEnv("", "DISCORD_BOT_TOKEN"),
	}
	if cfg.ListenAddr != ":9090" || cfg.TelegramWebhookSecret != "flag-secret" || cfg.DiscordPublicKey != pubHex {
		t.Fatalf("unexpected resolved webhookConfig: %+v", cfg)
	}

	// Empty ListenAddr disables server creation cleanly.
	disabledSrv, err := buildWebhookServer(webhookConfig{}, webhookDeps{Logger: log.New(io.Discard, "", 0)})
	if err != nil || disabledSrv != nil {
		t.Fatalf("expected (nil, nil) for disabled webhook server, got (%v, %v)", disabledSrv, err)
	}

	// Invalid Discord public key fails fast.
	if _, err := buildWebhookServer(webhookConfig{
		ListenAddr:       "127.0.0.1:0",
		DiscordPublicKey: "invalid-hex",
	}, webhookDeps{Logger: log.New(io.Discard, "", 0)}); err == nil {
		t.Fatal("expected error for invalid DISCORD_PUBLIC_KEY")
	}

	// Full wiring with appdb.Store serves Telegram (/ping, /follow) and multi-server Discord commands.
	appStore, err := appdb.Open(filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatalf("appdb.Open() error = %v", err)
	}
	defer appStore.Close()

	startedAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	now := time.Date(2026, 11, 29, 11, 5, 30, 0, time.UTC)
	statusProvider := func() discordbot.BotStatus {
		return discordbot.BotStatus{
			StartedAt:      startedAt,
			CheckInterval:  time.Hour,
			ScheduleOffset: 60 * time.Second,
			Servers: []discordbot.ServerStatus{
				{
					Server:          server.EN,
					Enabled:         true,
					ResourceVersion: "10008950",
					AppVersion:      "1.36.0",
					DownloadSizes: []manifestdb.DownloadSummary{
						{Platform: manifestdb.PlatformWindows, Category: manifestdb.CategoryFirstTimeDownload, FileCount: 167795, TotalBytes: 15193433369},
						{Platform: manifestdb.PlatformWindows, Category: manifestdb.CategoryFullDownload, FileCount: 187401, TotalBytes: 30850810232},
						{Platform: manifestdb.PlatformWindows, Category: manifestdb.CategoryAllEntries, FileCount: 191029, TotalBytes: 35755399620},
					},
				},
				{
					Server:          server.JP,
					Enabled:         true,
					ResourceVersion: "10021510:TXjBqNhXf4Q6",
					AppVersion:      "2.33.2",
					AppVerPinned:    true,
					StoreAppVersion: "2.34.0",
				},
			},
		}
	}
	tgRecorder := &recordingChatSender{}

	fullSrv, err := buildWebhookServer(cfg, webhookDeps{
		AppStore: appStore,
		TGSender: tgRecorder,
		EnabledServers: map[server.ID]bool{
			server.EN: true,
			server.JP: true,
		},
		StatusProvider: statusProvider,
		NowFn:          func() time.Time { return now },
		Logger:         log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatalf("buildWebhookServer(full) error = %v", err)
	}

	// Telegram /ping
	tgReq := httptest.NewRequest(http.MethodPost, "/api/webhook/telegram", strings.NewReader(`{"update_id":1,"message":{"message_id":1,"chat":{"id":999,"type":"private"},"date":1700000000,"text":"/ping"}}`))
	tgReq.Header.Set("X-Telegram-Bot-Api-Secret-Token", "flag-secret")
	tgRec := httptest.NewRecorder()
	fullSrv.Handler().ServeHTTP(tgRec, tgReq)
	if tgRec.Code != http.StatusOK || len(tgRecorder.messages) != 1 {
		t.Fatalf("POST /api/webhook/telegram /ping status=%d msgs=%+v", tgRec.Code, tgRecorder.messages)
	}
	for _, want := range []string{
		"<b>Pong!</b>", "1h 5m 30s", "<b>Global (EN)</b>", "10008950", "1.36.0",
		"<b>Japan (JP)</b>", "10021510:TXjBqNhXf4Q6", "<code>2.33.2</code> (pinned; store: <code>2.34.0</code>)",
		"Windows: <code>14.15 GB</code> / <code>28.73 GB</code> / <code>33.30 GB</code>",
	} {
		if !strings.Contains(tgRecorder.messages[0].text, want) {
			t.Errorf("telegram /ping reply missing %q;\ngot:\n%s", want, tgRecorder.messages[0].text)
		}
	}

	// Telegram /follow jp
	tgRecorder.messages = nil
	followReq := httptest.NewRequest(http.MethodPost, "/api/webhook/telegram", strings.NewReader(`{"update_id":2,"message":{"message_id":2,"chat":{"id":999,"type":"private"},"from":{"id":999},"date":1700000001,"text":"/follow jp"}}`))
	followReq.Header.Set("X-Telegram-Bot-Api-Secret-Token", "flag-secret")
	followRec := httptest.NewRecorder()
	fullSrv.Handler().ServeHTTP(followRec, followReq)
	if followRec.Code != http.StatusOK {
		t.Fatalf("POST /follow jp status=%d", followRec.Code)
	}
	followed, err := appStore.ListTelegramServersForChat(context.Background(), "999")
	if err != nil || len(followed) != 1 || followed[0] != server.JP {
		t.Fatalf("followed servers for chat 999 = (%v, %v), want [jp]", followed, err)
	}

	// Discord /notify-resource with server=jp
	ts := "1700000000"
	resBody := []byte(`{"id":"ix2","type":2,"guild_id":"guild-1","member":{"permissions":"8"},"data":{"name":"notify-resource","options":[{"name":"channel","type":7,"value":"chan-jp"},{"name":"server","type":3,"value":"jp"}]}}`)
	resSig := hex.EncodeToString(ed25519.Sign(priv, append([]byte(ts), resBody...)))
	resReq := httptest.NewRequest(http.MethodPost, "/api/webhook/discord", bytes.NewReader(resBody))
	resReq.Header.Set("X-Signature-Ed25519", resSig)
	resReq.Header.Set("X-Signature-Timestamp", ts)
	resRec := httptest.NewRecorder()
	fullSrv.Handler().ServeHTTP(resRec, resReq)
	var resResp webhook.DiscordInteractionResponse
	if err := json.Unmarshal(resRec.Body.Bytes(), &resResp); err != nil {
		t.Fatalf("unmarshal /notify-resource response: %v", err)
	}
	if resRec.Code != http.StatusOK || resResp.Data == nil || !strings.Contains(resResp.Data.Content, "[JP]") || !strings.Contains(resResp.Data.Content, "<#chan-jp>") {
		t.Fatalf("POST /notify-resource jp status=%d body=%s", resRec.Code, resRec.Body.String())
	}
}

func TestParseScheduleOffsetSeconds(t *testing.T) {
	validCases := []struct {
		raw  string
		want time.Duration
	}{
		{raw: "", want: 60 * time.Second},
		{raw: "   ", want: 60 * time.Second},
		{raw: "0", want: 0},
		{raw: "30", want: 30 * time.Second},
		{raw: " 120 ", want: 2 * time.Minute},
		{raw: "3599", want: 3599 * time.Second},
	}
	for _, tc := range validCases {
		got, err := parseScheduleOffsetSeconds(tc.raw)
		if err != nil {
			t.Fatalf("parseScheduleOffsetSeconds(%q) unexpected error: %v", tc.raw, err)
		}
		if got != tc.want {
			t.Errorf("parseScheduleOffsetSeconds(%q) = %s, want %s", tc.raw, got, tc.want)
		}
	}
	for _, bad := range []string{"-1", "3600", "abc", "60s", "1.5"} {
		if _, err := parseScheduleOffsetSeconds(bad); err == nil {
			t.Errorf("parseScheduleOffsetSeconds(%q) expected error, got nil", bad)
		}
	}
}

func TestNewMultiServerStatusProvider(t *testing.T) {
	dir := t.TempDir()
	sf, err := savedata.LoadOrInitState(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("LoadOrInitState: %v", err)
	}
	_ = sf.UpdateServerState(server.EN, func(st *savedata.ServerState) error {
		st.LastResVer = "10009111"
		return nil
	})
	_ = sf.UpdateServerState(server.JP, func(st *savedata.ServerState) error {
		st.LastResVer = "10021599:TXjBqNhXf4Q6"
		st.AppVersions = map[string]savedata.AppVersionState{
			appver.PlatformAndroid: {Version: "2.34.0"},
		}
		return nil
	})

	startedAt := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	provider := newMultiServerStatusProvider(statusConfig{
		StartedAt:      startedAt,
		StateFile:      sf,
		EnabledServers: map[server.ID]bool{server.EN: true, server.JP: true},
		JPPinnedAppVer: "2.33.2",
		Interval:       time.Hour,
		ScheduleOffset: 60 * time.Second,
	})

	st := provider()
	if len(st.Servers) != 2 {
		t.Fatalf("len(Servers) = %d, want 2", len(st.Servers))
	}
	if st.Servers[0].Server != server.EN || st.Servers[0].ResourceVersion != "10009111" || st.Servers[0].AppVersion != savedata.DefaultAppVer {
		t.Fatalf("unexpected EN status: %+v", st.Servers[0])
	}
	if st.Servers[1].Server != server.JP || st.Servers[1].ResourceVersion != "10021599:TXjBqNhXf4Q6" ||
		st.Servers[1].AppVersion != "2.33.2" || !st.Servers[1].AppVerPinned || st.Servers[1].StoreAppVersion != "2.34.0" {
		t.Fatalf("unexpected JP status: %+v", st.Servers[1])
	}
}
