package discordbot

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"kudapan_lokal/internal/appver"
	"kudapan_lokal/internal/manifestdb"
	"kudapan_lokal/internal/mdbdiff"
	"kudapan_lokal/internal/server"
	"kudapan_lokal/internal/webhook"
)

type fakeVerifier struct {
	err       error
	calls     int
	lastGuild string
	lastChan  string
	lastRole  string
}

func (f *fakeVerifier) VerifyNotifyPermissions(_ context.Context, guildID, channelID, roleID string, _ webhook.DiscordInteraction) error {
	f.calls++
	f.lastGuild = guildID
	f.lastChan = channelID
	f.lastRole = roleID
	return f.err
}

type sentMessage struct {
	channelID string
	content   string
	roleID    string
}

type fakeSender struct {
	messages []sentMessage
	failOn   int
	attempts int
}

func (f *fakeSender) SendChannelMessage(_ context.Context, channelID, content, roleID string) error {
	f.attempts++
	if f.failOn > 0 && f.attempts == f.failOn {
		return errors.New("simulated discord send error")
	}
	f.messages = append(f.messages, sentMessage{
		channelID: channelID,
		content:   content,
		roleID:    roleID,
	})
	return nil
}

func TestStoreGuildsAndEventTracker(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "sub", "discord.db")
	now := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)

	store, err := OpenStore(dbPath, WithStoreClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()

	if _, ok, err := store.LastNotifiedID(context.Background(), server.EN, EventTypeChampionsMeeting); err != nil || ok {
		t.Fatalf("expected unset event_tracker, got ok=%v err=%v", ok, err)
	}

	seeded, err := store.EnsureLastNotifiedID(context.Background(), server.EN, EventTypeChampionsMeeting, 42)
	if err != nil || seeded != 42 {
		t.Fatalf("EnsureLastNotifiedID(42) = (%d, %v), want (42, nil)", seeded, err)
	}
	// Second EnsureLastNotifiedID does not overwrite existing row.
	seeded2, err := store.EnsureLastNotifiedID(context.Background(), server.EN, EventTypeChampionsMeeting, 99)
	if err != nil || seeded2 != 42 {
		t.Fatalf("EnsureLastNotifiedID(99) = (%d, %v), want (42, nil)", seeded2, err)
	}

	if err := store.SetLastNotifiedID(context.Background(), server.EN, EventTypeChampionsMeeting, 55); err != nil {
		t.Fatalf("SetLastNotifiedID(55) error = %v", err)
	}
	gotID, ok, err := store.LastNotifiedID(context.Background(), server.EN, EventTypeChampionsMeeting)
	if err != nil || !ok || gotID != 55 {
		t.Fatalf("LastNotifiedID() = (%d, %v, %v), want (55, true, nil)", gotID, ok, err)
	}

	if _, err := store.UpsertGuild(context.Background(), "g2", "c2", ""); err != nil {
		t.Fatalf("UpsertGuild(g2) error = %v", err)
	}
	if _, err := store.UpsertGuild(context.Background(), "g1", "c1", "r1"); err != nil {
		t.Fatalf("UpsertGuild(g1) error = %v", err)
	}
	if _, err := store.UpsertGuild(context.Background(), "g1", "c1-new", "r1-new"); err != nil {
		t.Fatalf("UpsertGuild(g1 update) error = %v", err)
	}

	guilds, err := store.ListGuilds(context.Background())
	if err != nil {
		t.Fatalf("ListGuilds() error = %v", err)
	}
	if len(guilds) != 2 || guilds[0].GuildID != "g1" || guilds[0].ChannelID != "c1-new" || guilds[0].RoleID != "r1-new" || guilds[1].GuildID != "g2" {
		t.Fatalf("unexpected ListGuilds(): %+v", guilds)
	}

	if _, err := store.UpsertResourceGuild(context.Background(), "g1", "rc1", "rr1"); err != nil {
		t.Fatalf("UpsertResourceGuild(g1) error = %v", err)
	}
	resGuilds, err := store.ListResourceGuilds(context.Background())
	if err != nil || len(resGuilds) != 1 || resGuilds[0].ChannelID != "rc1" || resGuilds[0].RoleID != "rr1" {
		t.Fatalf("unexpected ListResourceGuilds(): (%+v, %v)", resGuilds, err)
	}
	// Ensure resource guilds did not alter event guilds.
	if guildsAfter, _ := store.ListGuilds(context.Background()); len(guildsAfter) != 2 || guildsAfter[0].ChannelID != "c1-new" {
		t.Fatalf("expected discord_guilds to remain independent, got %+v", guildsAfter)
	}
}

func TestNotifyChannelCommandAdminAndPermissions(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "discord.db"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()

	masterPath := filepath.Join(dir, "master.mdb")
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	createChampionsScheduleTestDB(t, masterPath, now)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519.GenerateKey() error = %v", err)
	}

	verifier := &fakeVerifier{}
	dcHandler, err := webhook.NewDiscordHandler(webhook.DiscordConfig{
		PublicKey: pub,
		Logger:    log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatalf("NewDiscordHandler() error = %v", err)
	}
	RegisterCommands(dcHandler, store, verifier, masterPath, func() time.Time { return now })

	sendInteraction := func(ix webhook.DiscordInteraction) webhook.DiscordInteractionResponse {
		body, err := json.Marshal(ix)
		if err != nil {
			t.Fatalf("marshal interaction: %v", err)
		}
		ts := "1700000000"
		sig := hex.EncodeToString(ed25519.Sign(priv, append([]byte(ts), body...)))
		req := httptest.NewRequest(http.MethodPost, "/api/webhook/discord", bytes.NewReader(body))
		req.Header.Set("X-Signature-Ed25519", sig)
		req.Header.Set("X-Signature-Timestamp", ts)
		rec := httptest.NewRecorder()
		dcHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		var resp webhook.DiscordInteractionResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		return resp
	}

	// Non-admin user is rejected before permission check or DB write.
	nonAdminResp := sendInteraction(webhook.DiscordInteraction{
		ID:      "ix1",
		Type:    webhook.DiscordInteractionApplicationCommand,
		GuildID: "guild-1",
		Member:  &webhook.DiscordInteractionMember{Permissions: strconv.FormatUint(PermViewChannel|PermSendMessages, 10)},
		Data: &webhook.DiscordInteractionData{
			Name:    "notify-event",
			Options: []webhook.DiscordInteractionOption{{Name: "channel", Type: 7, Value: "chan-1"}},
		},
	})
	if nonAdminResp.Data == nil || !strings.Contains(nonAdminResp.Data.Content, "Only server administrators") {
		t.Fatalf("expected admin rejection, got: %+v", nonAdminResp)
	}
	if verifier.calls != 0 {
		t.Errorf("expected verifier not to run for non-admin, got %d calls", verifier.calls)
	}

	// Bot permission failure rejects cleanly without writing guild to SQLite.
	verifier.err = errors.New("bot lacks Send Messages permission in <#chan-1>")
	permFailResp := sendInteraction(webhook.DiscordInteraction{
		ID:      "ix2",
		Type:    webhook.DiscordInteractionApplicationCommand,
		GuildID: "guild-1",
		Member:  &webhook.DiscordInteractionMember{Permissions: strconv.FormatUint(PermAdministrator, 10)},
		Data: &webhook.DiscordInteractionData{
			Name:    "notify-event",
			Options: []webhook.DiscordInteractionOption{{Name: "channel", Type: 7, Value: "chan-1"}},
		},
	})
	if permFailResp.Data == nil || !strings.Contains(permFailResp.Data.Content, "Permission check failed") {
		t.Fatalf("expected permission failure reply, got: %+v", permFailResp)
	}
	if guilds, _ := store.ListGuilds(context.Background()); len(guilds) != 0 {
		t.Fatalf("expected no guilds saved on permission failure, got %+v", guilds)
	}

	// Admin + passing permission check saves guild and seeds event_tracker.
	verifier.err = nil
	okResp := sendInteraction(webhook.DiscordInteraction{
		ID:      "ix3",
		Type:    webhook.DiscordInteractionApplicationCommand,
		GuildID: "guild-1",
		Member:  &webhook.DiscordInteractionMember{Permissions: strconv.FormatUint(PermAdministrator, 10)},
		Data: &webhook.DiscordInteractionData{
			Name: "notify-event",
			Options: []webhook.DiscordInteractionOption{
				{Name: "channel", Type: 7, Value: "chan-1"},
				{Name: "role", Type: 8, Value: "role-1"},
			},
		},
	})
	if okResp.Data == nil || !strings.Contains(okResp.Data.Content, "<#chan-1>") || !strings.Contains(okResp.Data.Content, "<@&role-1>") {
		t.Fatalf("unexpected success reply: %+v", okResp)
	}
	guilds, err := store.ListGuilds(context.Background())
	if err != nil || len(guilds) != 1 || guilds[0].ChannelID != "chan-1" || guilds[0].RoleID != "role-1" {
		t.Fatalf("saved guilds = (%+v, %v)", guilds, err)
	}
	// Seeded to ID 2 (Round 1 already started at now-1h).
	lastID, ok, err := store.LastNotifiedID(context.Background(), server.EN, EventTypeChampionsMeeting)
	if err != nil || !ok || lastID != 2 {
		t.Fatalf("event_tracker = (%d, %v, %v), want (2, true, nil)", lastID, ok, err)
	}
}

func TestClientSyncVerifyPermissionsAndSendMessage(t *testing.T) {
	var syncedBody []applicationCommand
	var sentBody createMessageRequest

	targetChannelOverwrites := []DiscordPermissionOverwrite{}
	targetRoleMentionable := true
	botGuildRoles := []string{"role-bot"}
	botRolePerms := strconv.FormatUint(PermViewChannel|PermSendMessages, 10)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bot bot-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/applications/app-1/commands":
			raw, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(raw, &syncedBody); err != nil {
				t.Fatalf("unmarshal commands: %v", err)
			}
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && r.URL.Path == "/channels/chan-target":
			_ = json.NewEncoder(w).Encode(discordChannel{
				ID:                   "chan-target",
				GuildID:              "guild-1",
				PermissionOverwrites: targetChannelOverwrites,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/guilds/guild-1/roles":
			_ = json.NewEncoder(w).Encode([]DiscordRole{
				{ID: "guild-1", Name: "@everyone", Permissions: "0"},
				{ID: "role-bot", Name: "Bot", Permissions: botRolePerms},
				{ID: "role-ping", Name: "CM Ping", Permissions: "0", Mentionable: targetRoleMentionable},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/guilds/guild-1/members/app-1":
			_ = json.NewEncoder(w).Encode(discordMember{Roles: botGuildRoles})
		case r.Method == http.MethodPost && r.URL.Path == "/channels/chan-target/messages":
			raw, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(raw, &sentBody); err != nil {
				t.Fatalf("unmarshal create message: %v", err)
			}
			_, _ = w.Write([]byte(`{"id":"msg-1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := NewClient("app-1", "bot-secret", WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}

	if err := client.SyncCommands(context.Background()); err != nil {
		t.Fatalf("SyncCommands() error = %v", err)
	}
	if len(syncedBody) != 3 || syncedBody[1].Name != "notify-event" || syncedBody[2].Name != "notify-resource" ||
		syncedBody[1].DefaultMemberPermissions == nil || *syncedBody[1].DefaultMemberPermissions != "8" ||
		syncedBody[2].DefaultMemberPermissions == nil || *syncedBody[2].DefaultMemberPermissions != "8" {
		t.Fatalf("unexpected synced commands: %+v", syncedBody)
	}

	ix := webhook.DiscordInteraction{GuildID: "guild-1", ChannelID: "chan-other"}

	// Case 1: bot has VIEW_CHANNEL | SEND_MESSAGES and role is mentionable -> passes.
	if err := client.VerifyNotifyPermissions(context.Background(), "guild-1", "chan-target", "role-ping", ix); err != nil {
		t.Fatalf("expected mentionable role + send perms to pass, got: %v", err)
	}

	// Case 2: role is NOT mentionable and bot lacks MENTION_EVERYONE -> rejected.
	targetRoleMentionable = false
	if err := client.VerifyNotifyPermissions(context.Background(), "guild-1", "chan-target", "role-ping", ix); err == nil || !strings.Contains(err.Error(), "not mentionable") {
		t.Fatalf("expected unmentionable role rejection, got: %v", err)
	}

	// Case 3: role is NOT mentionable, but bot has MENTION_EVERYONE overwrite -> passes.
	targetChannelOverwrites = []DiscordPermissionOverwrite{
		{ID: "role-bot", Type: 0, Allow: strconv.FormatUint(PermMentionEveryone, 10), Deny: "0"},
	}
	if err := client.VerifyNotifyPermissions(context.Background(), "guild-1", "chan-target", "role-ping", ix); err != nil {
		t.Fatalf("expected MENTION_EVERYONE overwrite to allow role tag, got: %v", err)
	}

	// Case 4: channel member overwrite denies SEND_MESSAGES -> rejected.
	targetChannelOverwrites = []DiscordPermissionOverwrite{
		{ID: "app-1", Type: 1, Allow: "0", Deny: strconv.FormatUint(PermSendMessages, 10)},
	}
	if err := client.VerifyNotifyPermissions(context.Background(), "guild-1", "chan-target", "", ix); err == nil || !strings.Contains(err.Error(), "Send Messages") {
		t.Fatalf("expected denied SEND_MESSAGES rejection, got: %v", err)
	}

	// Verify SendChannelMessage payload and allowed_mentions.
	if err := client.SendChannelMessage(context.Background(), "chan-target", "<@&role-ping>\nHello!", "role-ping"); err != nil {
		t.Fatalf("SendChannelMessage() error = %v", err)
	}
	if sentBody.Content != "<@&role-ping>\nHello!" || sentBody.AllowedMentions == nil ||
		len(sentBody.AllowedMentions.Roles) != 1 || sentBody.AllowedMentions.Roles[0] != "role-ping" ||
		len(sentBody.AllowedMentions.Parse) != 0 {
		t.Fatalf("unexpected createMessage payload: %+v", sentBody)
	}
}

func TestSchedulerRoundsAndGlobalCursorProgression(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "discord.db"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()

	masterPath := filepath.Join(dir, "master.mdb")
	base := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	// Round 1 starts at base+1h, Round 2 at base+25h, Round 3.1 at base+49h, Round 3.2 at base+60h (skipped), Round 3.3 at base+73h.
	createChampionsScheduleTestDB(t, masterPath, base.Add(2*time.Hour))

	if _, err := store.UpsertGuild(context.Background(), "g1", "chan-1", "role-1"); err != nil {
		t.Fatalf("UpsertGuild(g1) error = %v", err)
	}
	if _, err := store.UpsertGuild(context.Background(), "g2", "chan-2", ""); err != nil {
		t.Fatalf("UpsertGuild(g2) error = %v", err)
	}

	curTime := base
	sender := &fakeSender{}
	sched, err := NewScheduler(SchedulerConfig{
		MasterDBPath: masterPath,
		Interval:     time.Hour,
	}, store, sender, WithClock(func() time.Time { return curTime }), WithLogger(log.New(io.Discard, "", 0)))
	if err != nil {
		t.Fatalf("NewScheduler() error = %v", err)
	}

	// First RunOnce initializes cursor at 0 (no rounds started at base) and sends 0 messages.
	sent, err := sched.RunOnce(context.Background())
	if err != nil || sent != 0 {
		t.Fatalf("initial RunOnce() = (%d, %v), want (0, nil)", sent, err)
	}
	if id, ok, _ := store.LastNotifiedID(context.Background(), server.EN, EventTypeChampionsMeeting); !ok || id != 0 {
		t.Fatalf("initial cursor = (%d, %v), want (0, true)", id, ok)
	}

	// At base+1h: Round 1 starts -> sends to both guilds and advances cursor to ID 2.
	curTime = base.Add(1 * time.Hour)
	sent, err = sched.RunOnce(context.Background())
	if err != nil || sent != 2 {
		t.Fatalf("Round 1 RunOnce() = (%d, %v), want (2, nil)", sent, err)
	}
	wantStart := "Start: <t:" + itoa(base.Add(1*time.Hour).Unix()) + ":f> (<t:" + itoa(base.Add(1*time.Hour).Unix()) + ":R>)"
	wantEnd := "End: <t:" + itoa(base.Add(25*time.Hour).Unix()) + ":f> (<t:" + itoa(base.Add(25*time.Hour).Unix()) + ":R>)"
	if !strings.Contains(sender.messages[0].content, "Round 1") ||
		!strings.HasPrefix(sender.messages[0].content, "<@&role-1>") ||
		!strings.Contains(sender.messages[0].content, wantStart) ||
		!strings.Contains(sender.messages[0].content, wantEnd) {
		t.Errorf("unexpected guild 1 Round 1 message:\n%s", sender.messages[0].content)
	}
	if strings.Contains(sender.messages[1].content, "<@&") {
		t.Errorf("guild 2 without role should not include role mention:\n%s", sender.messages[1].content)
	}
	if id, _, _ := store.LastNotifiedID(context.Background(), server.EN, EventTypeChampionsMeeting); id != 2 {
		t.Errorf("cursor after Round 1 = %d, want 2", id)
	}

	// Re-running at base+2h does not duplicate Round 1.
	curTime = base.Add(2 * time.Hour)
	sender.messages = nil
	if sent, err := sched.RunOnce(context.Background()); err != nil || sent != 0 {
		t.Fatalf("duplicate check = (%d, %v), want (0, nil)", sent, err)
	}

	// At base+25h: Round 2 starts -> sends to both guilds, cursor = 3.
	curTime = base.Add(25 * time.Hour)
	sent, err = sched.RunOnce(context.Background())
	if err != nil || sent != 2 || !strings.Contains(sender.messages[0].content, "Round 2") {
		t.Fatalf("Round 2 RunOnce() = (%d, %v), msgs=%+v", sent, err, sender.messages)
	}

	// At base+49h: Round 3.1 Registration starts -> sends, cursor = 4.
	curTime = base.Add(49 * time.Hour)
	sender.messages = nil
	sent, err = sched.RunOnce(context.Background())
	if err != nil || sent != 2 || !strings.Contains(sender.messages[0].content, "Round 3 (Registration)") {
		t.Fatalf("Round 3.1 RunOnce() = (%d, %v), msgs=%+v", sent, err, sender.messages)
	}

	// At base+60h: Round 3.2 Matching starts -> skipped completely (0 messages sent).
	curTime = base.Add(60 * time.Hour)
	sender.messages = nil
	if sent, err := sched.RunOnce(context.Background()); err != nil || sent != 0 {
		t.Fatalf("Round 3.2 RunOnce() = (%d, %v), want (0, nil)", sent, err)
	}

	// At base+73h: Round 3.3 Finals starts -> sends, cursor = 6.
	curTime = base.Add(73 * time.Hour)
	sender.messages = nil
	sent, err = sched.RunOnce(context.Background())
	if err != nil || sent != 2 || !strings.Contains(sender.messages[0].content, "Round 3 (Finals)") {
		t.Fatalf("Round 3.3 RunOnce() = (%d, %v), msgs=%+v", sent, err, sender.messages)
	}
	if id, _, _ := store.LastNotifiedID(context.Background(), server.EN, EventTypeChampionsMeeting); id != 6 {
		t.Errorf("cursor after Round 3.3 = %d, want 6", id)
	}
}

func TestNotifyResourceCommandAdminAndPermissions(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "discord.db"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519.GenerateKey() error = %v", err)
	}
	verifier := &fakeVerifier{}
	dcHandler, err := webhook.NewDiscordHandler(webhook.DiscordConfig{
		PublicKey: pub,
		Logger:    log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatalf("NewDiscordHandler() error = %v", err)
	}
	RegisterCommands(dcHandler, store, verifier, "", time.Now)

	send := func(ix webhook.DiscordInteraction) webhook.DiscordInteractionResponse {
		body, _ := json.Marshal(ix)
		ts := "1700000000"
		sig := hex.EncodeToString(ed25519.Sign(priv, append([]byte(ts), body...)))
		req := httptest.NewRequest(http.MethodPost, "/api/webhook/discord", bytes.NewReader(body))
		req.Header.Set("X-Signature-Ed25519", sig)
		req.Header.Set("X-Signature-Timestamp", ts)
		rec := httptest.NewRecorder()
		dcHandler.ServeHTTP(rec, req)
		var resp webhook.DiscordInteractionResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		return resp
	}

	nonAdmin := send(webhook.DiscordInteraction{
		ID:      "r1",
		Type:    webhook.DiscordInteractionApplicationCommand,
		GuildID: "guild-1",
		Member:  &webhook.DiscordInteractionMember{Permissions: strconv.FormatUint(PermSendMessages, 10)},
		Data: &webhook.DiscordInteractionData{
			Name:    "notify-resource",
			Options: []webhook.DiscordInteractionOption{{Name: "channel", Type: 7, Value: "chan-res"}},
		},
	})
	if nonAdmin.Data == nil || !strings.Contains(nonAdmin.Data.Content, "Only server administrators") {
		t.Fatalf("expected non-admin rejection, got %+v", nonAdmin)
	}

	verifier.err = errors.New("bot lacks View Channel")
	permFail := send(webhook.DiscordInteraction{
		ID:      "r2",
		Type:    webhook.DiscordInteractionApplicationCommand,
		GuildID: "guild-1",
		Member:  &webhook.DiscordInteractionMember{Permissions: strconv.FormatUint(PermAdministrator, 10)},
		Data: &webhook.DiscordInteractionData{
			Name:    "notify-resource",
			Options: []webhook.DiscordInteractionOption{{Name: "channel", Type: 7, Value: "chan-res"}},
		},
	})
	if permFail.Data == nil || !strings.Contains(permFail.Data.Content, "Permission check failed") {
		t.Fatalf("expected permission failure, got %+v", permFail)
	}
	if got, _ := store.ListResourceGuilds(context.Background()); len(got) != 0 {
		t.Fatalf("expected empty resource guilds on permission failure, got %+v", got)
	}

	verifier.err = nil
	okResp := send(webhook.DiscordInteraction{
		ID:      "r3",
		Type:    webhook.DiscordInteractionApplicationCommand,
		GuildID: "guild-1",
		Member:  &webhook.DiscordInteractionMember{Permissions: strconv.FormatUint(PermAdministrator, 10)},
		Data: &webhook.DiscordInteractionData{
			Name: "notify-resource",
			Options: []webhook.DiscordInteractionOption{
				{Name: "channel", Type: 7, Value: "chan-res"},
				{Name: "role", Type: 8, Value: "role-res"},
			},
		},
	})
	if okResp.Data == nil || !strings.Contains(okResp.Data.Content, "<#chan-res>") || !strings.Contains(okResp.Data.Content, "<@&role-res>") {
		t.Fatalf("unexpected success reply: %+v", okResp)
	}
	got, err := store.ListResourceGuilds(context.Background())
	if err != nil || len(got) != 1 || got[0].ChannelID != "chan-res" || got[0].RoleID != "role-res" {
		t.Fatalf("unexpected ListResourceGuilds(): (%+v, %v)", got, err)
	}
	if eventGuilds, _ := store.ListGuilds(context.Background()); len(eventGuilds) != 0 {
		t.Fatalf("expected /notify-event guilds untouched, got %+v", eventGuilds)
	}
}

func TestFormatResourceUpdateMessageAndStartTimeOrder(t *testing.T) {
	if msg, ok := FormatResourceUpdateMessage(nil, ""); ok || msg != "" {
		t.Fatalf("expected nil diff -> empty, got (%q, %v)", msg, ok)
	}

	// Deleted-only diff should produce no notification.
	deletedOnly := &mdbdiff.DiffResult{
		Scenario: mdbdiff.ScenarioDiff{
			Deleted: []mdbdiff.ScenarioEvent{{ID: 1, Title: "Old"}},
		},
		Campaign: mdbdiff.CampaignDiff{
			Deleted: []mdbdiff.CampaignEvent{{CampaignID: 2, Description: "Expired"}},
		},
	}
	if msg, ok := FormatResourceUpdateMessage(deletedOnly, "123"); ok || msg != "" {
		t.Fatalf("expected delete-only diff -> empty, got (%q, %v)", msg, ok)
	}

	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	diff := &mdbdiff.DiffResult{
		Scenario: mdbdiff.ScenarioDiff{
			Added: []mdbdiff.ScenarioEvent{
				{ID: 10, Title: "Later\nScenario", StartTime: t0.Add(48 * time.Hour), EndTime: t0.Add(100 * time.Hour)},
				{ID: 20, Title: "Earlier\nScenario", StartTime: t0.Add(12 * time.Hour), EndTime: t0.Add(100 * time.Hour)},
			},
		},
		Champions: mdbdiff.ChampionsDiff{
			Added: []mdbdiff.ChampionsScheduleEvent{
				{ID: 22, Title: "Aquarius Cup", Course: "Tokyo Dirt 1600m Left (Winter / Snowy / Soft / Afternoon)", StartTime: t0.Add(24 * time.Hour), EndTime: t0.Add(120 * time.Hour)},
			},
		},
		Announce: mdbdiff.AnnounceDiff{
			Added: []mdbdiff.AnnounceEvent{
				{ID: 30010, AnnounceType: mdbdiff.AnnounceTypeCharacter, Title: "[Beyond the Horizon] Tokai Teio", StartTime: t0.Add(30 * time.Hour), EndTime: t0.Add(200 * time.Hour)},
				{ID: 30020, AnnounceType: mdbdiff.AnnounceTypeCharacter, Title: "[Formula R] Maruzensky", StartTime: t0.Add(15 * time.Hour), EndTime: t0.Add(180 * time.Hour)},
				{ID: 30030, AnnounceType: mdbdiff.AnnounceTypeSupportCard, Title: "[Piece of Mind] Super Creek", StartTime: t0.Add(25 * time.Hour), EndTime: t0.Add(190 * time.Hour)},
			},
			Changed: []mdbdiff.EntryChange[mdbdiff.AnnounceEvent]{
				{
					New: mdbdiff.AnnounceEvent{ID: 30005, AnnounceType: mdbdiff.AnnounceTypeSupportCard, Title: "[Fire at My Heels] Kitasan Black", StartTime: t0.Add(10 * time.Hour), EndTime: t0.Add(150 * time.Hour)},
				},
			},
		},
		StoryEvent: mdbdiff.StoryEventDiff{
			Added: []mdbdiff.StoryEvent{
				{ID: 1023, Title: "Leap into a New World!", StartTime: t0.Add(5 * time.Hour), EndTime: t0.Add(300 * time.Hour)},
			},
		},
		Campaign: mdbdiff.CampaignDiff{
			Added: []mdbdiff.CampaignEvent{
				{CampaignID: 50, Title: "Daily Bonus", Description: "Earn 2x rewards in Daily Races!", StartTime: t0.Add(6 * time.Hour), EndTime: t0.Add(72 * time.Hour)},
				{CampaignID: 23, TargetType: 1, EffectType1: 5, EffectValue1: 5, StartTime: t0.Add(7 * time.Hour), EndTime: t0.Add(72 * time.Hour)},
				{CampaignID: 288, TargetType: 1, TargetID: 2, TargetName: "Unity Cup", EffectType1: 7, EffectValue1: 1, StartTime: t0.Add(8 * time.Hour), EndTime: t0.Add(72 * time.Hour)},
				{CampaignID: 97, TargetType: 1, EffectType1: 9, EffectValue1: 1, RewardName: "[Authentic / 1928] Gold City", StartTime: t0.Add(9 * time.Hour), EndTime: t0.Add(72 * time.Hour)},
				{CampaignID: 62, Title: "Showtime Mode", Description: "Ignored 188 desc", EffectType1: 3, EffectValue1: 1001, StartTime: t0.Add(10 * time.Hour), EndTime: t0.Add(72 * time.Hour)},
				{CampaignID: 99, Description: "Ignored 188 fallback", EffectType1: 99, StartTime: t0.Add(11 * time.Hour), EndTime: t0.Add(72 * time.Hour)},
			},
		},
	}

	msg, ok := FormatResourceUpdateMessage(diff, "role-99")
	if !ok {
		t.Fatal("expected ok=true for non-empty diff")
	}

	// Verify role tag, top heading, section aliases, and section order.
	wantOrder := []string{
		"<@&role-99>",
		"# Game Resource Update Detected!",
		"## Scenario",
		"## Champions Meeting",
		"## Gacha Banner",
		"## Event Story",
		"## Campaign",
	}
	lastPos := -1
	for _, token := range wantOrder {
		idx := strings.Index(msg, token)
		if idx <= lastPos {
			t.Fatalf("token %q missing or out of order (idx=%d, lastPos=%d):\n%s", token, idx, lastPos, msg)
		}
		lastPos = idx
	}

	// Verify Scenario sorted by StartTime (Earlier Scenario ID=20 before Later Scenario ID=10) and omits end time.
	idxEarlier := strings.Index(msg, "**Earlier Scenario**")
	idxLater := strings.Index(msg, "**Later Scenario**")
	if idxEarlier < 0 || idxLater <= idxEarlier {
		t.Errorf("Scenario items not sorted by StartTime ascending:\n%s", msg)
	}
	scenarioSection := strings.Split(msg, "## Champions Meeting")[0]
	if strings.Contains(scenarioSection, "–") {
		t.Errorf("Scenario section must only show start time, not end time:\n%s", scenarioSection)
	}

	// Verify Gacha Banner groups Character before Support Card, sorts within each group by StartTime, and marks (Updated).
	gachaSection := strings.Split(strings.Split(msg, "## Gacha Banner")[1], "## Event Story")[0]
	if strings.Contains(gachaSection, "**[Character]**") || strings.Contains(gachaSection, "**[Support Card]**") {
		t.Errorf("Gacha Banner items should not duplicate inline type prefix:\n%s", gachaSection)
	}
	idxCharGroup := strings.Index(gachaSection, "### [Character]")
	idxSuppGroup := strings.Index(gachaSection, "\n\n### [Support Card]")
	if idxCharGroup < 0 || idxSuppGroup <= idxCharGroup {
		t.Fatalf("Gacha Banner missing [Character] -> [Support Card] group headers:\n%s", gachaSection)
	}
	charPart := gachaSection[idxCharGroup:idxSuppGroup]
	suppPart := gachaSection[idxSuppGroup:]

	idxCharEarlier := strings.Index(charPart, "**[Formula R] Maruzensky**")
	idxCharLater := strings.Index(charPart, "**[Beyond the Horizon] Tokai Teio**")
	if idxCharEarlier < 0 || idxCharLater <= idxCharEarlier {
		t.Errorf("Character group items missing or not sorted by StartTime ascending:\n%s", charPart)
	}

	idxSuppEarlier := strings.Index(suppPart, "**[Fire at My Heels] Kitasan Black (Updated)**")
	idxSuppLater := strings.Index(suppPart, "**[Piece of Mind] Super Creek**")
	if idxSuppEarlier < 0 || idxSuppLater <= idxSuppEarlier {
		t.Errorf("Support Card group items missing or not sorted by StartTime ascending:\n%s", suppPart)
	}

	// Verify single-type Gacha Banner diff omits empty Character group.
	suppOnlyDiff := &mdbdiff.DiffResult{
		Announce: mdbdiff.AnnounceDiff{
			Added: []mdbdiff.AnnounceEvent{
				{ID: 30030, AnnounceType: mdbdiff.AnnounceTypeSupportCard, Title: "[Piece of Mind] Super Creek", StartTime: t0, EndTime: t0.Add(24 * time.Hour)},
			},
		},
	}
	suppOnlyMsg, ok := FormatResourceUpdateMessage(suppOnlyDiff, "")
	if !ok || !strings.Contains(suppOnlyMsg, "### [Support Card]") || strings.Contains(suppOnlyMsg, "### [Character]") {
		t.Errorf("expected only ### [Support Card] group for support-only diff:\n%s", suppOnlyMsg)
	}

	// Verify CM course summary, custom campaign text, and category 187 -> Campaign #id fallback (no category 188).
	if !strings.Contains(msg, "Tokyo Dirt 1600m Left (Winter / Snowy / Soft / Afternoon)") {
		t.Errorf("missing expected CM course summary:\n%s", msg)
	}
	for _, want := range []string{
		"**Daily Bonus**",
		"**Increased Parent Borrow to 5**",
		"**Increased Hot Spring Ticket Chances in Unity Cup**",
		"**Star Piece [Authentic / 1928] Gold City**",
		"**Showtime Mode**",
		"**Campaign #99**",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("Campaign section missing %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "Earn 2x rewards in Daily Races!") || strings.Contains(msg, "Ignored 188") {
		t.Errorf("Campaign section must not render category 188 text:\n%s", msg)
	}
}

func TestBroadcastResourceUpdateAndChunking(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "discord.db"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()

	_, _ = store.UpsertResourceGuild(context.Background(), "g1", "c1", "r1")
	_, _ = store.UpsertResourceGuild(context.Background(), "g2", "c2", "")

	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	diff := &mdbdiff.DiffResult{
		StoryEvent: mdbdiff.StoryEventDiff{
			Added: []mdbdiff.StoryEvent{
				{ID: 1023, Title: "Leap into a New World!", StartTime: now, EndTime: now.Add(24 * time.Hour)},
			},
		},
	}

	// Fail first guild delivery and verify second guild still receives notification.
	sender := &fakeSender{failOn: 1}
	sent := BroadcastResourceUpdate(context.Background(), store, sender, diff, log.New(io.Discard, "", 0))
	if sent != 1 || len(sender.messages) != 1 || sender.messages[0].channelID != "c2" {
		t.Fatalf("BroadcastResourceUpdate fault isolation unexpected: sent=%d msgs=%+v", sent, sender.messages)
	}

	// Verify SendChannelMessage chunks payloads > 2000 runes and sends allowed_mentions.roles only on first chunk.
	var requests []createMessageRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req createMessageRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatalf("unmarshal req: %v", err)
		}
		requests = append(requests, req)
		_, _ = w.Write([]byte(`{"id":"m1"}`))
	}))
	defer srv.Close()

	client, err := NewClient("app-1", "bot-secret", WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	var blocks []string
	for i := 0; i < 40; i++ {
		blocks = append(blocks, strings.Repeat("x", 80))
	}
	longContent := strings.Join(blocks, "\n\n")
	if err := client.SendChannelMessage(context.Background(), "c1", longContent, "r1"); err != nil {
		t.Fatalf("SendChannelMessage(long) error = %v", err)
	}
	if len(requests) < 2 {
		t.Fatalf("expected >= 2 chunks for long Discord message, got %d", len(requests))
	}
	for i, req := range requests {
		if len([]rune(req.Content)) > MaxDiscordMessageRunes {
			t.Errorf("chunk %d exceeds %d runes", i, MaxDiscordMessageRunes)
		}
		if i == 0 && (req.AllowedMentions == nil || len(req.AllowedMentions.Roles) != 1 || req.AllowedMentions.Roles[0] != "r1") {
			t.Errorf("chunk 0 missing role mention allowance: %+v", req.AllowedMentions)
		}
		if i > 0 && req.AllowedMentions != nil && len(req.AllowedMentions.Roles) != 0 {
			t.Errorf("chunk %d should not repeat role mentions: %+v", i, req.AllowedMentions)
		}
	}
}

func createChampionsScheduleTestDB(t *testing.T, path string, refNow time.Time) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open() error = %v", err)
	}
	defer db.Close()

	// Note: for TestNotifyChannelCommandAdminAndPermissions, refNow = base + 12h so ID 2 (base-1h? Wait: let's define base = refNow - 2h).
	base := refNow.Add(-2 * time.Hour)
	stmts := []string{
		`CREATE TABLE text_data (id INTEGER NOT NULL, category INTEGER NOT NULL, "index" INTEGER NOT NULL, text TEXT NOT NULL, PRIMARY KEY(category, "index"))`,
		`CREATE TABLE champions_race_condition (champions_id INTEGER NOT NULL, round_id INTEGER NOT NULL, race_instance_id INTEGER NOT NULL, race_condition_id INTEGER NOT NULL, PRIMARY KEY(champions_id, round_id))`,
		`CREATE TABLE race_instance (id INTEGER PRIMARY KEY, race_id INTEGER NOT NULL)`,
		`CREATE TABLE race (id INTEGER PRIMARY KEY, course_set INTEGER NOT NULL)`,
		`CREATE TABLE race_course_set (id INTEGER PRIMARY KEY, race_track_id INTEGER NOT NULL, distance INTEGER NOT NULL, ground INTEGER NOT NULL)`,
		`CREATE TABLE champions_round_schedule (id INTEGER PRIMARY KEY, champions_id INTEGER NOT NULL, round INTEGER NOT NULL, round_detail INTEGER NOT NULL, start_date INTEGER NOT NULL, end_date INTEGER NOT NULL, interval_start_time INTEGER NOT NULL, interval_end_time INTEGER NOT NULL)`,
		`INSERT INTO text_data VALUES (206, 206, 23, 'Pisces Cup'), (35, 35, 10009, 'Hanshin')`,
		`INSERT INTO champions_race_condition VALUES (23, 0, 1, 1)`,
		`INSERT INTO race_instance VALUES (1, 101)`,
		`INSERT INTO race VALUES (101, 201)`,
		`INSERT INTO race_course_set VALUES (201, 10009, 2000, 1)`,
		// id=1 (round 0, pre-entry), id=2 (round 1 at base+1h), id=3 (round 2 at base+25h),
		// id=4 (round 3.1 at base+49h), id=5 (round 3.2 matching at base+60h), id=6 (round 3.3 finals at base+73h).
		`INSERT INTO champions_round_schedule VALUES
			(1, 23, 0, 0, ` + itoa(base.Add(-24*time.Hour).Unix()) + `, ` + itoa(base.Add(1*time.Hour).Unix()) + `, 0, 0),
			(2, 23, 1, 0, ` + itoa(base.Add(1*time.Hour).Unix()) + `, ` + itoa(base.Add(25*time.Hour).Unix()) + `, 0, 0),
			(3, 23, 2, 0, ` + itoa(base.Add(25*time.Hour).Unix()) + `, ` + itoa(base.Add(49*time.Hour).Unix()) + `, 0, 0),
			(4, 23, 3, 1, ` + itoa(base.Add(49*time.Hour).Unix()) + `, ` + itoa(base.Add(60*time.Hour).Unix()) + `, 0, 0),
			(5, 23, 3, 2, ` + itoa(base.Add(60*time.Hour).Unix()) + `, ` + itoa(base.Add(73*time.Hour).Unix()) + `, 0, 0),
			(6, 23, 3, 3, ` + itoa(base.Add(73*time.Hour).Unix()) + `, ` + itoa(base.Add(97*time.Hour).Unix()) + `, 0, 0)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("exec %q: %v", s, err)
		}
	}
}

func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}

func TestFormatUptimeAndPingCommand(t *testing.T) {
	uptimeCases := []struct {
		d    time.Duration
		want string
	}{
		{d: -5 * time.Second, want: "0s"},
		{d: 0, want: "0s"},
		{d: 45 * time.Second, want: "45s"},
		{d: 3*time.Minute + 12*time.Second, want: "3m 12s"},
		{d: 2*time.Hour + 5*time.Second, want: "2h 0m 5s"},
		{d: (3*24+4)*time.Hour + 15*time.Minute + 20*time.Second, want: "3d 4h 15m 20s"},
	}
	for _, tc := range uptimeCases {
		if got := FormatUptime(tc.d); got != tc.want {
			t.Errorf("FormatUptime(%s) = %q, want %q", tc.d, got, tc.want)
		}
	}

	started := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	now := time.Date(2026, 11, 29, 12, 34, 56, 0, time.UTC)
	full := FormatPingMessage(BotStatus{
		StartedAt:       started,
		ResourceVersion: "10008999",
		AppVersion:      "1.36.0",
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
	}, now)
	nextCheck := time.Date(2026, 11, 29, 13, 1, 0, 0, time.UTC).Unix()
	for _, want := range []string{
		"**Pong!**",
		"Uptime: `2h 34m 56s` (started <t:" + itoa(started.Unix()) + ":f>)",
		"Resource Version: `10008999`",
		"App Version: `1.36.0`",
		"Next Check: <t:" + itoa(nextCheck) + ":R> (<t:" + itoa(nextCheck) + ":f>)",
		"**Game Size** (First-time / Full / All)",
		"Windows: `14.15 GB` / `28.73 GB` / `33.30 GB`",
		"Android: `13.62 GB` / `27.78 GB` / `32.36 GB`",
		"iOS: `14.06 GB` / `28.48 GB` / `33.10 GB`",
	} {
		if !strings.Contains(full, want) {
			t.Errorf("FormatPingMessage(full) missing %q;\ngot:\n%s", want, full)
		}
	}
	if strings.Contains(full, "Remaining After First-time") {
		t.Errorf("FormatPingMessage(full) should omit Remaining After First-time;\ngot:\n%s", full)
	}

	minimal := FormatPingMessage(BotStatus{}, now)
	if !strings.Contains(minimal, "**Pong!**") || !strings.Contains(minimal, "Resource Version: `unknown`") {
		t.Fatalf("unexpected minimal FormatPingMessage: %q", minimal)
	}
	if strings.Contains(minimal, "Uptime:") || strings.Contains(minimal, "App Version:") || strings.Contains(minimal, "Next Check:") || strings.Contains(minimal, "Game Size") {
		t.Fatalf("minimal FormatPingMessage should omit optional lines:\n%s", minimal)
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519.GenerateKey() error = %v", err)
	}
	h, err := webhook.NewDiscordHandler(webhook.DiscordConfig{
		PublicKey: pub,
		Logger:    log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatalf("NewDiscordHandler() error = %v", err)
	}
	RegisterPingCommand(h, func() BotStatus {
		return BotStatus{
			StartedAt:       started,
			ResourceVersion: "10009000",
			AppVersion:      "1.36.0",
			CheckInterval:   time.Hour,
			ScheduleOffset:  90 * time.Second,
		}
	}, func() time.Time { return now })

	body := []byte(`{"id":"ping-1","type":2,"data":{"id":"cmd1","name":"ping","type":1}}`)
	ts := "1700000000"
	sig := hex.EncodeToString(ed25519.Sign(priv, append([]byte(ts), body...)))
	req := httptest.NewRequest(http.MethodPost, "/api/webhook/discord", bytes.NewReader(body))
	req.Header.Set("X-Signature-Ed25519", sig)
	req.Header.Set("X-Signature-Timestamp", ts)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/webhook/discord /ping status = %d, want 200", rec.Code)
	}
	var resp webhook.DiscordInteractionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal /ping response: %v", err)
	}
	if resp.Data == nil || resp.Data.Flags != 0 {
		t.Fatalf("expected non-ephemeral /ping response, got %+v", resp.Data)
	}
	for _, want := range []string{"**Pong!**", "2h 34m 56s", "10009000", "1.36.0"} {
		if !strings.Contains(resp.Data.Content, want) {
			t.Errorf("/ping reply missing %q;\ngot:\n%s", want, resp.Data.Content)
		}
	}
}

func TestSchedulerAlignmentOffset(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "discord.db"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()

	sender := &fakeSender{}
	schedTime := time.Date(2026, 12, 6, 14, 50, 12, 0, time.UTC)

	cases := []struct {
		name string
		opts []SchedulerOption
		want string
	}{
		{
			name: "default 60s offset",
			want: "[discord-schedule] next check scheduled at 2026-12-06 15:01:00 UTC (in 10m48s)",
		},
		{
			name: "0s offset",
			opts: []SchedulerOption{WithAlignmentOffset(0)},
			want: "[discord-schedule] next check scheduled at 2026-12-06 15:00:00 UTC (in 9m48s)",
		},
		{
			name: "90s offset",
			opts: []SchedulerOption{WithAlignmentOffset(90 * time.Second)},
			want: "[discord-schedule] next check scheduled at 2026-12-06 15:01:30 UTC (in 11m18s)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			opts := append([]SchedulerOption{
				WithLogger(log.New(&logBuf, "", 0)),
				WithClock(func() time.Time { return schedTime }),
			}, tc.opts...)
			sched, err := NewScheduler(SchedulerConfig{
				MasterDBPath: filepath.Join(dir, "missing.mdb"),
				Interval:     time.Hour,
				CheckOnStart: false,
			}, store, sender, opts...)
			if err != nil {
				t.Fatalf("NewScheduler() error = %v", err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			if err := sched.Run(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Run() error = %v, want context.DeadlineExceeded", err)
			}
			if !strings.Contains(logBuf.String(), tc.want) {
				t.Errorf("logs missing %q;\ngot:\n%s", tc.want, logBuf.String())
			}
		})
	}

	for _, bad := range []time.Duration{-1 * time.Second, time.Hour} {
		if _, err := NewScheduler(SchedulerConfig{
			MasterDBPath: filepath.Join(dir, "missing.mdb"),
		}, store, sender, WithAlignmentOffset(bad)); err == nil {
			t.Fatalf("NewScheduler(WithAlignmentOffset(%s)) expected error, got nil", bad)
		}
	}
}

func TestFormatAppVersionUpdateMessage(t *testing.T) {
	if msg, ok := FormatAppVersionUpdateMessage(nil, "role-1"); ok || msg != "" {
		t.Fatalf("expected empty updates -> (\"\", false), got (%q, %v)", msg, ok)
	}

	updates := []appver.Update{
		{
			Platform:   appver.PlatformIOS,
			OldVersion: "1.36.0",
			NewInfo: appver.VersionInfo{
				Platform:     appver.PlatformIOS,
				Version:      "1.37.0",
				UpdatedAt:    time.Unix(1796022174, 0).UTC(),
				SizeBytes:    397268992,
				ReleaseNotes: "Line 1\nLine 2",
			},
		},
		{
			Platform:   appver.PlatformWindows,
			OldVersion: "26751711",
			NewInfo: appver.VersionInfo{
				Platform:      appver.PlatformWindows,
				BuildID:       "26800123",
				UpdatedAt:     time.Unix(1796022261, 0).UTC(),
				DownloadBytes: 227677872,
				SizeBytes:     475906840,
			},
		},
		{
			Platform:   appver.PlatformAndroid,
			OldVersion: "1.36.0",
			NewInfo: appver.VersionInfo{
				Platform:     appver.PlatformAndroid,
				Version:      "1.37.0",
				UpdatedAt:    time.Unix(1795511878, 0).UTC(),
				ReleaseNotes: "Minor bug fixed.",
			},
		},
	}

	msg, ok := FormatAppVersionUpdateMessage(updates, "role-42")
	if !ok {
		t.Fatal("expected ok=true for non-empty app version updates")
	}

	wantOrder := []string{
		"<@&role-42>\n# App Version Update Detected!",
		"## Windows (Steam)\n`build 26751711` -> `build 26800123`",
		"-# Updated <t:1796022261:f> (<t:1796022261:R>)",
		"-# Size: 217.13 MB download / 453.86 MB installed",
		"## Android (Google Play)\n`1.36.0` -> `1.37.0`",
		"-# Updated <t:1795511878:f> (<t:1795511878:R>)",
		"> Minor bug fixed.",
		"## iOS (App Store)\n`1.36.0` -> `1.37.0`",
		"-# Updated <t:1796022174:f> (<t:1796022174:R>)",
		"-# Size: 378.87 MB",
		"> Line 1\n> Line 2",
	}
	lastIdx := -1
	for _, want := range wantOrder {
		idx := strings.Index(msg, want)
		if idx <= lastIdx {
			t.Fatalf("token %q missing or out of order (idx=%d, lastIdx=%d):\n%s", want, idx, lastIdx, msg)
		}
		lastIdx = idx
	}
}

func TestBroadcastAppVersionUpdate(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "discord.db"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()

	_, _ = store.UpsertResourceGuild(context.Background(), "g1", "c1", "r1")
	_, _ = store.UpsertResourceGuild(context.Background(), "g2", "c2", "")

	updates := []appver.Update{
		{
			Platform:   appver.PlatformAndroid,
			OldVersion: "1.36.0",
			NewInfo: appver.VersionInfo{
				Platform: appver.PlatformAndroid,
				Version:  "1.37.0",
			},
		},
	}

	// Fail first guild delivery and verify second guild still receives notification.
	sender := &fakeSender{failOn: 1}
	sent := BroadcastAppVersionUpdate(context.Background(), store, sender, updates, log.New(io.Discard, "", 0))
	if sent != 1 || len(sender.messages) != 1 || sender.messages[0].channelID != "c2" {
		t.Fatalf("BroadcastAppVersionUpdate fault isolation unexpected: sent=%d msgs=%+v", sent, sender.messages)
	}
	if !strings.Contains(sender.messages[0].content, "# App Version Update Detected!") {
		t.Errorf("unexpected broadcast content:\n%s", sender.messages[0].content)
	}
}

func TestMultiServerDiscordCommandsPingAndRouting(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	dcHandler, err := webhook.NewDiscordHandler(webhook.DiscordConfig{
		PublicKey: pub,
		Logger:    log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatalf("NewDiscordHandler: %v", err)
	}

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	RegisterPingCommand(dcHandler, func() BotStatus {
		return BotStatus{
			StartedAt:      now.Add(-2 * time.Hour),
			CheckInterval:  time.Hour,
			ScheduleOffset: 60 * time.Second,
			Servers: []ServerStatus{
				{Server: server.EN, Enabled: true, ResourceVersion: "10008810", AppVersion: "1.36.0"},
				{Server: server.JP, Enabled: true, ResourceVersion: "10021510:TXjBqNhXf4Q6", AppVersion: "2.33.2", AppVerPinned: true, StoreAppVersion: "2.34.0"},
			},
		}
	}, func() time.Time { return now })

	RegisterMultiServerCommands(dcHandler, store, nil, nil, map[server.ID]bool{
		server.EN: true,
		server.JP: true,
	}, func() time.Time { return now })

	send := func(ix webhook.DiscordInteraction) webhook.DiscordInteractionResponse {
		body, _ := json.Marshal(ix)
		ts := "1700000000"
		sig := hex.EncodeToString(ed25519.Sign(priv, append([]byte(ts), body...)))
		req := httptest.NewRequest(http.MethodPost, "/api/webhook/discord", bytes.NewReader(body))
		req.Header.Set("X-Signature-Ed25519", sig)
		req.Header.Set("X-Signature-Timestamp", ts)
		rec := httptest.NewRecorder()
		dcHandler.ServeHTTP(rec, req)
		var resp webhook.DiscordInteractionResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		return resp
	}

	// 1. /ping with no filter shows both EN and JP (with JP pinned + store annotation).
	pingAll := send(webhook.DiscordInteraction{
		ID:   "p1",
		Type: webhook.DiscordInteractionApplicationCommand,
		Data: &webhook.DiscordInteractionData{Name: "ping"},
	})
	for _, want := range []string{"**Global (EN)**", "10008810", "**Japan (JP)**", "10021510:TXjBqNhXf4Q6", "`2.33.2` (pinned; store: `2.34.0`)"} {
		if !strings.Contains(pingAll.Data.Content, want) {
			t.Errorf("/ping all missing %q:\n%s", want, pingAll.Data.Content)
		}
	}

	// 2. /ping server=jp filters to JP only.
	pingJP := send(webhook.DiscordInteraction{
		ID:   "p2",
		Type: webhook.DiscordInteractionApplicationCommand,
		Data: &webhook.DiscordInteractionData{
			Name:    "ping",
			Options: []webhook.DiscordInteractionOption{{Name: "server", Type: 3, Value: "jp"}},
		},
	})
	if !strings.Contains(pingJP.Data.Content, "**Japan (JP)**") || strings.Contains(pingJP.Data.Content, "**Global (EN)**") {
		t.Errorf("/ping jp unexpected content:\n%s", pingJP.Data.Content)
	}

	// 3. /notify-resource with server=jp routes only to JP guild list.
	resJP := send(webhook.DiscordInteraction{
		ID:      "nr-jp",
		Type:    webhook.DiscordInteractionApplicationCommand,
		GuildID: "guild-1",
		Member:  &webhook.DiscordInteractionMember{Permissions: strconv.FormatUint(PermAdministrator, 10)},
		Data: &webhook.DiscordInteractionData{
			Name: "notify-resource",
			Options: []webhook.DiscordInteractionOption{
				{Name: "channel", Type: 7, Value: "chan-jp"},
				{Name: "server", Type: 3, Value: "jp"},
			},
		},
	})
	if !strings.Contains(resJP.Data.Content, "[JP]") || !strings.Contains(resJP.Data.Content, "<#chan-jp>") {
		t.Errorf("unexpected /notify-resource jp reply: %+v", resJP.Data)
	}

	sender := &fakeSender{}
	BroadcastAppVersionUpdateForServer(ctx, server.JP, store, sender, []appver.Update{
		{Platform: appver.PlatformAndroid, OldVersion: "2.33.2", NewInfo: appver.VersionInfo{Platform: appver.PlatformAndroid, Version: "2.34.0"}},
	}, log.New(io.Discard, "", 0))
	if len(sender.messages) != 1 || sender.messages[0].channelID != "chan-jp" || !strings.Contains(sender.messages[0].content, "# [JP] App Version Update Detected!") {
		t.Fatalf("unexpected JP app broadcast: %+v", sender.messages)
	}
	// EN has no registered resource guilds -> 0 sends.
	sender.messages = nil
	BroadcastAppVersionUpdateForServer(ctx, server.EN, store, sender, []appver.Update{
		{Platform: appver.PlatformAndroid, OldVersion: "1.36.0", NewInfo: appver.VersionInfo{Platform: appver.PlatformAndroid, Version: "1.37.0"}},
	}, log.New(io.Discard, "", 0))
	if len(sender.messages) != 0 {
		t.Fatalf("expected 0 EN broadcasts, got %+v", sender.messages)
	}
}
