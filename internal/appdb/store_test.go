package appdb

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"kudapan_lokal/internal/server"
)

func TestOpenFreshAndMultiServerIsolation(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "nested", "app.db")
	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	store, err := Open(dbPath, WithClock(func() time.Time { return fixedNow }))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer store.Close()

	// Discord event guilds isolated by server.
	if _, err := store.UpsertDiscordEventGuild(ctx, server.EN, "g1", "c-en", "r-en"); err != nil {
		t.Fatalf("UpsertDiscordEventGuild(EN) error = %v", err)
	}
	if _, err := store.UpsertDiscordEventGuild(ctx, server.JP, "g1", "c-jp", "r-jp"); err != nil {
		t.Fatalf("UpsertDiscordEventGuild(JP) error = %v", err)
	}

	enGuilds, err := store.ListDiscordEventGuilds(ctx, server.EN)
	if err != nil {
		t.Fatalf("ListDiscordEventGuilds(EN) error = %v", err)
	}
	jpGuilds, err := store.ListDiscordEventGuilds(ctx, server.JP)
	if err != nil {
		t.Fatalf("ListDiscordEventGuilds(JP) error = %v", err)
	}
	if len(enGuilds) != 1 || enGuilds[0].ChannelID != "c-en" || enGuilds[0].Server != server.EN {
		t.Fatalf("unexpected EN event guilds: %+v", enGuilds)
	}
	if len(jpGuilds) != 1 || jpGuilds[0].ChannelID != "c-jp" || jpGuilds[0].Server != server.JP {
		t.Fatalf("unexpected JP event guilds: %+v", jpGuilds)
	}

	// Discord resource guilds isolated by server.
	if _, err := store.UpsertDiscordResourceGuild(ctx, server.JP, "g2", "res-jp", ""); err != nil {
		t.Fatalf("UpsertDiscordResourceGuild(JP) error = %v", err)
	}
	if resEN, err := store.ListDiscordResourceGuilds(ctx, server.EN); err != nil || len(resEN) != 0 {
		t.Fatalf("ListDiscordResourceGuilds(EN) = %+v, err=%v; want empty", resEN, err)
	}
	if resJP, err := store.ListDiscordResourceGuilds(ctx, server.JP); err != nil || len(resJP) != 1 || resJP[0].ChannelID != "res-jp" {
		t.Fatalf("ListDiscordResourceGuilds(JP) = %+v, err=%v", resJP, err)
	}

	// Event tracker cursors isolated by server.
	if id, err := store.EnsureLastNotifiedID(ctx, server.EN, EventTypeChampionsMeeting, 100); err != nil || id != 100 {
		t.Fatalf("EnsureLastNotifiedID(EN) = %d, err=%v; want 100", id, err)
	}
	if id, err := store.EnsureLastNotifiedID(ctx, server.JP, EventTypeChampionsMeeting, 900); err != nil || id != 900 {
		t.Fatalf("EnsureLastNotifiedID(JP) = %d, err=%v; want 900", id, err)
	}
	if err := store.SetLastNotifiedID(ctx, server.JP, EventTypeChampionsMeeting, 905); err != nil {
		t.Fatalf("SetLastNotifiedID(JP) error = %v", err)
	}
	enID, okEN, err := store.LastNotifiedID(ctx, server.EN, EventTypeChampionsMeeting)
	if err != nil || !okEN || enID != 100 {
		t.Fatalf("LastNotifiedID(EN) = (%d, %v, %v); want (100, true, nil)", enID, okEN, err)
	}
	jpID, okJP, err := store.LastNotifiedID(ctx, server.JP, EventTypeChampionsMeeting)
	if err != nil || !okJP || jpID != 905 {
		t.Fatalf("LastNotifiedID(JP) = (%d, %v, %v); want (905, true, nil)", jpID, okJP, err)
	}
}

func TestUpgradeLegacyDiscordDBv1ToV2(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "app.db")

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open() error = %v", err)
	}
	legacyStmts := []string{
		`CREATE TABLE discord_guilds (
			guild_id   TEXT PRIMARY KEY,
			channel_id TEXT NOT NULL,
			role_id    TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE discord_resource_guilds (
			guild_id   TEXT PRIMARY KEY,
			channel_id TEXT NOT NULL,
			role_id    TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE event_tracker (
			event_type       TEXT PRIMARY KEY,
			last_notified_id INTEGER NOT NULL,
			updated_at       INTEGER NOT NULL
		)`,
		`INSERT INTO discord_guilds VALUES ('g-legacy', 'ch-ev', 'role-ev', 1700000001)`,
		`INSERT INTO discord_resource_guilds VALUES ('g-legacy', 'ch-res', 'role-res', 1700000002)`,
		`INSERT INTO event_tracker VALUES ('champions_meeting', 42, 1700000003)`,
	}
	for _, stmt := range legacyStmts {
		if _, err := rawDB.Exec(stmt); err != nil {
			_ = rawDB.Close()
			t.Fatalf("seed legacy stmt failed: %v", err)
		}
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("rawDB.Close() error = %v", err)
	}

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open() on legacy DB error = %v", err)
	}
	defer store.Close()

	evGuilds, err := store.ListDiscordEventGuilds(ctx, server.EN)
	if err != nil || len(evGuilds) != 1 || evGuilds[0].GuildID != "g-legacy" || evGuilds[0].ChannelID != "ch-ev" || evGuilds[0].RoleID != "role-ev" {
		t.Fatalf("migrated event guilds = %+v, err=%v", evGuilds, err)
	}
	resGuilds, err := store.ListDiscordResourceGuilds(ctx, server.EN)
	if err != nil || len(resGuilds) != 1 || resGuilds[0].GuildID != "g-legacy" || resGuilds[0].ChannelID != "ch-res" || resGuilds[0].RoleID != "role-res" {
		t.Fatalf("migrated resource guilds = %+v, err=%v", resGuilds, err)
	}
	cursor, ok, err := store.LastNotifiedID(ctx, server.EN, EventTypeChampionsMeeting)
	if err != nil || !ok || cursor != 42 {
		t.Fatalf("migrated cursor = (%d, %v, %v); want (42, true, nil)", cursor, ok, err)
	}

	// Ensure same guild can now also register JP independently.
	if _, err := store.UpsertDiscordEventGuild(ctx, server.JP, "g-legacy", "ch-jp", ""); err != nil {
		t.Fatalf("UpsertDiscordEventGuild(JP) after upgrade error = %v", err)
	}
	jpGuilds, err := store.ListDiscordEventGuilds(ctx, server.JP)
	if err != nil || len(jpGuilds) != 1 || jpGuilds[0].ChannelID != "ch-jp" {
		t.Fatalf("JP guilds after upgrade = %+v, err=%v", jpGuilds, err)
	}
}

func TestTelegramSubscriptionsAndSeedIdempotency(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "app.db")

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer store.Close()

	seeded, err := store.SeedDefaultTelegramChat(ctx, "-10012345", server.EN)
	if err != nil || !seeded {
		t.Fatalf("first SeedDefaultTelegramChat = (%v, %v), want (true, nil)", seeded, err)
	}

	// Verify seeded subscription exists.
	servers, err := store.ListTelegramServersForChat(ctx, "-10012345")
	if err != nil || !reflect.DeepEqual(servers, []server.ID{server.EN}) {
		t.Fatalf("ListTelegramServersForChat = %v, err=%v; want [en]", servers, err)
	}

	// User explicitly unfollows EN.
	removed, err := store.UnfollowTelegram(ctx, "-10012345", server.EN)
	if err != nil || !removed {
		t.Fatalf("UnfollowTelegram = (%v, %v), want (true, nil)", removed, err)
	}

	// Restarting and re-running SeedDefaultTelegramChat with the same chatID must NOT re-add it.
	seededAgain, err := store.SeedDefaultTelegramChat(ctx, "-10012345", server.EN)
	if err != nil || seededAgain {
		t.Fatalf("second SeedDefaultTelegramChat = (%v, %v), want (false, nil)", seededAgain, err)
	}
	servers, err = store.ListTelegramServersForChat(ctx, "-10012345")
	if err != nil || len(servers) != 0 {
		t.Fatalf("servers after unfollow + re-seed = %v, err=%v; want empty", servers, err)
	}

	// Follow EN and JP, list per server.
	if _, err := store.FollowTelegram(ctx, "1001", server.EN, "private", "Alice"); err != nil {
		t.Fatalf("FollowTelegram(EN) error = %v", err)
	}
	if _, err := store.FollowTelegram(ctx, "1001", server.JP, "private", "Alice"); err != nil {
		t.Fatalf("FollowTelegram(JP) error = %v", err)
	}
	if _, err := store.FollowTelegram(ctx, "2002", server.JP, "supergroup", "JP Fans"); err != nil {
		t.Fatalf("FollowTelegram(2002, JP) error = %v", err)
	}

	jpChats, err := store.ListTelegramChatsForServer(ctx, server.JP)
	if err != nil || len(jpChats) != 2 || jpChats[0].ChatID != "1001" || jpChats[1].ChatID != "2002" {
		t.Fatalf("ListTelegramChatsForServer(JP) = %+v, err=%v", jpChats, err)
	}
	enChats, err := store.ListTelegramChatsForServer(ctx, server.EN)
	if err != nil || len(enChats) != 1 || enChats[0].ChatID != "1001" {
		t.Fatalf("ListTelegramChatsForServer(EN) = %+v, err=%v", enChats, err)
	}
	both, err := store.ListTelegramServersForChat(ctx, "1001")
	if err != nil || !reflect.DeepEqual(both, []server.ID{server.EN, server.JP}) {
		t.Fatalf("ListTelegramServersForChat(1001) = %v, err=%v; want [en jp]", both, err)
	}
}
