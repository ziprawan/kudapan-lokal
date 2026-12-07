package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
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

	"kudapan_lokal/internal/discordbot"
	"kudapan_lokal/internal/manifestdb"
	"kudapan_lokal/internal/savedata"
	"kudapan_lokal/internal/watcher"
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
	disabledSrv, err := buildWebhookServer(webhookConfig{}, stdoutNotifier{}, nil, nil, "", nil, nil, log.New(io.Discard, "", 0))
	if err != nil || disabledSrv != nil {
		t.Fatalf("expected (nil, nil) for disabled webhook server, got (%v, %v)", disabledSrv, err)
	}

	// Invalid Discord public key fails fast.
	if _, err := buildWebhookServer(webhookConfig{
		ListenAddr:       "127.0.0.1:0",
		DiscordPublicKey: "invalid-hex",
	}, stdoutNotifier{}, nil, nil, "", nil, nil, log.New(io.Discard, "", 0)); err == nil {
		t.Fatal("expected error for invalid DISCORD_PUBLIC_KEY")
	}

	// Valid wiring with empty DISCORD_PUBLIC_KEY serves /api/webhook/telegram and returns 503 on /api/webhook/discord.
	noDiscordSrv, err := buildWebhookServer(webhookConfig{
		ListenAddr:            "127.0.0.1:0",
		TelegramWebhookSecret: cfg.TelegramWebhookSecret,
	}, stdoutNotifier{}, nil, nil, "", nil, nil, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("buildWebhookServer(no discord) error = %v", err)
	}
	rec503 := httptest.NewRecorder()
	noDiscordSrv.Handler().ServeHTTP(rec503, httptest.NewRequest(http.MethodPost, "/api/webhook/discord", strings.NewReader("{}")))
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when DISCORD_PUBLIC_KEY omitted, got %d", rec503.Code)
	}

	// Full wiring with discordbot.Store serves /api/webhook/telegram, /api/webhook/discord, and /notify-event.
	dcStore, err := discordbot.OpenStore(filepath.Join(dir, "discord.db"))
	if err != nil {
		t.Fatalf("discordbot.OpenStore() error = %v", err)
	}
	defer dcStore.Close()

	startedAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	now := time.Date(2026, 11, 29, 11, 5, 30, 0, time.UTC)
	statusProvider := func() discordbot.BotStatus {
		return discordbot.BotStatus{
			StartedAt:       startedAt,
			ResourceVersion: "10008950",
			AppVersion:      "1.35.3",
			CheckInterval:   time.Hour,
			ScheduleOffset:  60 * time.Second,
			DownloadSizes: []manifestdb.DownloadSummary{
				{Platform: manifestdb.PlatformWindows, Category: manifestdb.CategoryFirstTimeDownload, FileCount: 167795, TotalBytes: 15193433369},
				{Platform: manifestdb.PlatformWindows, Category: manifestdb.CategoryFullDownload, FileCount: 187401, TotalBytes: 30850810232},
				{Platform: manifestdb.PlatformWindows, Category: manifestdb.CategoryAllEntries, FileCount: 191029, TotalBytes: 35755399620},
				{Platform: manifestdb.PlatformAndroid, Category: manifestdb.CategoryFirstTimeDownload, FileCount: 167787, TotalBytes: 14624363520},
				{Platform: manifestdb.PlatformAndroid, Category: manifestdb.CategoryFullDownload, FileCount: 187390, TotalBytes: 29828547584},
				{Platform: manifestdb.PlatformAndroid, Category: manifestdb.CategoryAllEntries, FileCount: 191017, TotalBytes: 34746286080},
				{Platform: manifestdb.PlatformIOS, Category: manifestdb.CategoryFirstTimeDownload, FileCount: 167787, TotalBytes: 15096809472},
				{Platform: manifestdb.PlatformIOS, Category: manifestdb.CategoryFullDownload, FileCount: 187390, TotalBytes: 30580167680},
				{Platform: manifestdb.PlatformIOS, Category: manifestdb.CategoryAllEntries, FileCount: 191017, TotalBytes: 35540852736},
			},
		}
	}
	tgRecorder := &recordingChatSender{}

	fullSrv, err := buildWebhookServer(cfg, tgRecorder, dcStore, nil, "", statusProvider, func() time.Time { return now }, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("buildWebhookServer(full) error = %v", err)
	}
	tgReq := httptest.NewRequest(http.MethodPost, "/api/webhook/telegram", strings.NewReader(`{"update_id":1,"message":{"message_id":1,"chat":{"id":999,"type":"private"},"date":1700000000,"text":"/ping"}}`))
	tgReq.Header.Set("X-Telegram-Bot-Api-Secret-Token", "flag-secret")
	tgRec := httptest.NewRecorder()
	fullSrv.Handler().ServeHTTP(tgRec, tgReq)
	if tgRec.Code != http.StatusOK {
		t.Fatalf("POST /api/webhook/telegram status = %d, want 200", tgRec.Code)
	}
	if len(tgRecorder.messages) != 1 || tgRecorder.messages[0].chatID != "999" {
		t.Fatalf("expected 1 telegram /ping reply, got %+v", tgRecorder.messages)
	}
	for _, want := range []string{
		"<b>Pong!</b>", "1h 5m 30s", "10008950", "1.35.3", "2026-11-29 12:01:00 UTC",
		"<b>Game Size</b> (First-time / Full / All)",
		"Windows: <code>14.15 GB</code> / <code>28.73 GB</code> / <code>33.30 GB</code>",
		"Android: <code>13.62 GB</code> / <code>27.78 GB</code> / <code>32.36 GB</code>",
		"iOS: <code>14.06 GB</code> / <code>28.48 GB</code> / <code>33.10 GB</code>",
	} {
		if !strings.Contains(tgRecorder.messages[0].text, want) {
			t.Errorf("telegram /ping reply missing %q;\ngot:\n%s", want, tgRecorder.messages[0].text)
		}
	}
	if strings.Contains(tgRecorder.messages[0].text, "Remaining After First-time") {
		t.Errorf("telegram /ping reply should omit Remaining After First-time;\ngot:\n%s", tgRecorder.messages[0].text)
	}

	body := []byte(`{"type":1}`)
	ts := "1700000000"
	sig := hex.EncodeToString(ed25519.Sign(priv, append([]byte(ts), body...)))
	dcReq := httptest.NewRequest(http.MethodPost, "/api/webhook/discord", bytes.NewReader(body))
	dcReq.Header.Set("X-Signature-Ed25519", sig)
	dcReq.Header.Set("X-Signature-Timestamp", ts)
	dcRec := httptest.NewRecorder()
	fullSrv.Handler().ServeHTTP(dcRec, dcReq)
	if dcRec.Code != http.StatusOK || !strings.Contains(dcRec.Body.String(), `"type":1`) {
		t.Fatalf("POST /api/webhook/discord status=%d body=%s", dcRec.Code, dcRec.Body.String())
	}

	pingBody := []byte(`{"id":"ix-ping","type":2,"data":{"id":"cmd-ping","name":"ping","type":1}}`)
	pingSig := hex.EncodeToString(ed25519.Sign(priv, append([]byte(ts), pingBody...)))
	pingReq := httptest.NewRequest(http.MethodPost, "/api/webhook/discord", bytes.NewReader(pingBody))
	pingReq.Header.Set("X-Signature-Ed25519", pingSig)
	pingReq.Header.Set("X-Signature-Timestamp", ts)
	pingRec := httptest.NewRecorder()
	fullSrv.Handler().ServeHTTP(pingRec, pingReq)
	var pingResp webhook.DiscordInteractionResponse
	if err := json.Unmarshal(pingRec.Body.Bytes(), &pingResp); err != nil {
		t.Fatalf("unmarshal /ping response: %v (body=%s)", err, pingRec.Body.String())
	}
	if pingRec.Code != http.StatusOK || pingResp.Data == nil {
		t.Fatalf("POST /ping status=%d body=%s", pingRec.Code, pingRec.Body.String())
	}
	for _, want := range []string{
		"**Pong!**", "1h 5m 30s", "10008950", "1.35.3", "Next Check:",
		"**Game Size** (First-time / Full / All)",
		"Windows: `14.15 GB` / `28.73 GB` / `33.30 GB`",
		"Android: `13.62 GB` / `27.78 GB` / `32.36 GB`",
		"iOS: `14.06 GB` / `28.48 GB` / `33.10 GB`",
	} {
		if !strings.Contains(pingResp.Data.Content, want) {
			t.Errorf("discord /ping reply missing %q;\ngot:\n%s", want, pingResp.Data.Content)
		}
	}
	if strings.Contains(pingResp.Data.Content, "Remaining After First-time") {
		t.Errorf("discord /ping reply should omit Remaining After First-time;\ngot:\n%s", pingResp.Data.Content)
	}

	notifyBody := []byte(`{"id":"ix1","type":2,"guild_id":"guild-1","member":{"permissions":"8"},"data":{"name":"notify-event","options":[{"name":"channel","type":7,"value":"chan-99"}]}}`)
	notifySig := hex.EncodeToString(ed25519.Sign(priv, append([]byte(ts), notifyBody...)))
	notifyReq := httptest.NewRequest(http.MethodPost, "/api/webhook/discord", bytes.NewReader(notifyBody))
	notifyReq.Header.Set("X-Signature-Ed25519", notifySig)
	notifyReq.Header.Set("X-Signature-Timestamp", ts)
	notifyRec := httptest.NewRecorder()
	fullSrv.Handler().ServeHTTP(notifyRec, notifyReq)
	var notifyResp webhook.DiscordInteractionResponse
	if err := json.Unmarshal(notifyRec.Body.Bytes(), &notifyResp); err != nil {
		t.Fatalf("unmarshal /notify-event response: %v (body=%s)", err, notifyRec.Body.String())
	}
	if notifyRec.Code != http.StatusOK || notifyResp.Data == nil || !strings.Contains(notifyResp.Data.Content, "<#chan-99>") {
		t.Fatalf("POST /notify-event status=%d body=%s", notifyRec.Code, notifyRec.Body.String())
	}

	resBody := []byte(`{"id":"ix2","type":2,"guild_id":"guild-1","member":{"permissions":"8"},"data":{"name":"notify-resource","options":[{"name":"channel","type":7,"value":"chan-100"}]}}`)
	resSig := hex.EncodeToString(ed25519.Sign(priv, append([]byte(ts), resBody...)))
	resReq := httptest.NewRequest(http.MethodPost, "/api/webhook/discord", bytes.NewReader(resBody))
	resReq.Header.Set("X-Signature-Ed25519", resSig)
	resReq.Header.Set("X-Signature-Timestamp", ts)
	resRec := httptest.NewRecorder()
	fullSrv.Handler().ServeHTTP(resRec, resReq)
	var resResp webhook.DiscordInteractionResponse
	if err := json.Unmarshal(resRec.Body.Bytes(), &resResp); err != nil {
		t.Fatalf("unmarshal /notify-resource response: %v (body=%s)", err, resRec.Body.String())
	}
	if resRec.Code != http.StatusOK || resResp.Data == nil || !strings.Contains(resResp.Data.Content, "<#chan-100>") {
		t.Fatalf("POST /notify-resource status=%d body=%s", resRec.Code, resRec.Body.String())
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
	if def, err := parseScheduleOffsetSeconds(""); err != nil || def != watcher.DefaultAlignmentOffset {
		t.Fatalf("empty offset = (%s, %v), want (%s, nil)", def, err, watcher.DefaultAlignmentOffset)
	}

	for _, bad := range []string{"-1", "3600", "abc", "60s", "1.5"} {
		if _, err := parseScheduleOffsetSeconds(bad); err == nil {
			t.Errorf("parseScheduleOffsetSeconds(%q) expected error, got nil", bad)
		}
	}

	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte("WATCHER_SCHEDULE_OFFSET_SECONDS=90\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	t.Setenv("WATCHER_SCHEDULE_OFFSET_SECONDS", "")
	_ = os.Unsetenv("WATCHER_SCHEDULE_OFFSET_SECONDS")

	loaded, err := loadDotEnv(envPath, true)
	if err != nil || !loaded {
		t.Fatalf("loadDotEnv() = (%v, %v), want (true, nil)", loaded, err)
	}

	fromEnv, err := parseScheduleOffsetSeconds(resolveFlagOrEnv("", "WATCHER_SCHEDULE_OFFSET_SECONDS"))
	if err != nil || fromEnv != 90*time.Second {
		t.Fatalf("offset from .env = (%s, %v), want (1m30s, nil)", fromEnv, err)
	}

	fromFlag, err := parseScheduleOffsetSeconds(resolveFlagOrEnv("0", "WATCHER_SCHEDULE_OFFSET_SECONDS"))
	if err != nil || fromFlag != 0 {
		t.Fatalf("offset from flag override = (%s, %v), want (0s, nil)", fromFlag, err)
	}
}

func TestNewStatusProvider(t *testing.T) {
	dir := t.TempDir()
	store, err := savedata.LoadOrInit(filepath.Join(dir, "savedata.json"))
	if err != nil {
		t.Fatalf("LoadOrInit() error = %v", err)
	}
	statePath := filepath.Join(dir, "state.json")
	manifestDBPath := filepath.Join(dir, "manifest.db")
	startedAt := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)

	provider := newStatusProvider(startedAt, store, statePath, manifestDBPath, time.Hour, 60*time.Second)

	// Missing state.json falls back to savedata.Store ResVer.
	st1 := provider()
	if st1.ResourceVersion != savedata.DefaultResVer || st1.AppVersion != savedata.DefaultAppVer || !st1.StartedAt.Equal(startedAt) {
		t.Fatalf("unexpected initial status from savedata fallback: %+v", st1)
	}

	// Empty LastResVer in state.json also falls back to savedata.Store ResVer.
	if err := watcher.SaveStateAtomic(statePath, watcher.State{PendingOldResVer: "10008320"}); err != nil {
		t.Fatalf("SaveStateAtomic(empty) error = %v", err)
	}
	st2 := provider()
	if st2.ResourceVersion != savedata.DefaultResVer {
		t.Fatalf("expected fallback to savedata ResVer when state.LastResVer is empty, got %q", st2.ResourceVersion)
	}

	// Non-empty LastResVer in state.json takes precedence and reflects live updates.
	if err := watcher.SaveStateAtomic(statePath, watcher.State{LastResVer: "10009111"}); err != nil {
		t.Fatalf("SaveStateAtomic(updated) error = %v", err)
	}
	st3 := provider()
	if st3.ResourceVersion != "10009111" {
		t.Fatalf("expected state.LastResVer precedence 10009111, got %q", st3.ResourceVersion)
	}
}

func TestManifestDBPathResolution(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte("MANIFEST_DB_PATH=custom/manifest.sqlite\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	t.Setenv("MANIFEST_DB_PATH", "")
	_ = os.Unsetenv("MANIFEST_DB_PATH")

	if got := resolveFlagOrEnv("", "MANIFEST_DB_PATH"); got != "" {
		t.Fatalf("unset MANIFEST_DB_PATH = %q, want empty (falls back to %q)", got, manifestdb.DefaultDBPath)
	}

	loaded, err := loadDotEnv(envPath, true)
	if err != nil || !loaded {
		t.Fatalf("loadDotEnv() = (%v, %v), want (true, nil)", loaded, err)
	}
	if got := resolveFlagOrEnv("", "MANIFEST_DB_PATH"); got != "custom/manifest.sqlite" {
		t.Fatalf("MANIFEST_DB_PATH from .env = %q, want custom/manifest.sqlite", got)
	}
	if got := resolveFlagOrEnv("flag/override.db", "MANIFEST_DB_PATH"); got != "flag/override.db" {
		t.Fatalf("MANIFEST_DB_PATH flag override = %q, want flag/override.db", got)
	}
}
