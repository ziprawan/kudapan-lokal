// Package appdb provides the unified SQLite database (${DATA_PATH}/app.db)
// storing multi-server Discord guild subscriptions, Champions Meeting event
// cursors, Telegram chat subscriptions, and one-time seeding metadata.
package appdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"kudapan_lokal/internal/server"
)

const (
	// DefaultDBPath is the default location for the unified application SQLite database.
	DefaultDBPath = "data/app.db"
	// EventTypeChampionsMeeting identifies the Champions Meeting tracker entry.
	EventTypeChampionsMeeting = "champions_meeting"

	metaKeySeededTelegramChatID = "seeded_telegram_chat_id"

	tableDiscordGuilds         = "discord_guilds"
	tableDiscordResourceGuilds = "discord_resource_guilds"
	tableEventTracker          = "event_tracker"
)

// DiscordGuildConfig represents a Discord guild's notification destination for one game server.
type DiscordGuildConfig struct {
	GuildID   string
	Server    server.ID
	ChannelID string
	RoleID    string
	UpdatedAt time.Time
}

// TelegramSubscription represents a Telegram chat subscribed to a game server.
type TelegramSubscription struct {
	ChatID    string
	Server    server.ID
	ChatType  string
	Title     string
	UpdatedAt time.Time
}

// Store persists Discord guild configurations, event cursors, and Telegram subscriptions in SQLite.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Option configures a Store instance.
type Option func(*Store)

// WithClock overrides the clock used for updated_at timestamps.
func WithClock(now func() time.Time) Option {
	return func(s *Store) {
		if now != nil {
			s.now = now
		}
	}
}

// Open opens (or initializes) the unified SQLite database at dbPath, upgrades any
// legacy discord.db v1 tables transactionally under server = 'en', and ensures
// the schema v2 tables and indexes exist.
func Open(dbPath string, opts ...Option) (*Store, error) {
	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" {
		dbPath = DefaultDBPath
	}

	dir := filepath.Dir(dbPath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create app db directory %q: %w", dir, err)
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open app db %q: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping app db %q: %w", dbPath, err)
	}

	pragmas := []string{
		`PRAGMA busy_timeout = 5000`,
		`PRAGMA journal_mode = WAL`,
		`PRAGMA synchronous = NORMAL`,
	}
	for _, stmt := range pragmas {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("configure app db pragma (%s): %w", stmt, err)
		}
	}

	if err := upgradeLegacyDiscordSchema(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("upgrade legacy discord schema: %w", err)
	}

	schemaStmts := []string{
		`CREATE TABLE IF NOT EXISTS app_meta (
			key   TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS discord_guilds (
			guild_id   TEXT    NOT NULL,
			server     TEXT    NOT NULL DEFAULT 'en',
			channel_id TEXT    NOT NULL,
			role_id    TEXT    NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (guild_id, server)
		)`,
		`CREATE TABLE IF NOT EXISTS discord_resource_guilds (
			guild_id   TEXT    NOT NULL,
			server     TEXT    NOT NULL DEFAULT 'en',
			channel_id TEXT    NOT NULL,
			role_id    TEXT    NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (guild_id, server)
		)`,
		`CREATE TABLE IF NOT EXISTS event_tracker (
			server           TEXT    NOT NULL DEFAULT 'en',
			event_type       TEXT    NOT NULL,
			last_notified_id INTEGER NOT NULL,
			updated_at       INTEGER NOT NULL,
			PRIMARY KEY (server, event_type)
		)`,
		`CREATE TABLE IF NOT EXISTS telegram_subscriptions (
			chat_id    TEXT    NOT NULL,
			server     TEXT    NOT NULL,
			chat_type  TEXT    NOT NULL DEFAULT '',
			title      TEXT    NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (chat_id, server)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_telegram_subscriptions_server
			ON telegram_subscriptions (server)`,
	}
	for _, stmt := range schemaStmts {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("init app db schema: %w", err)
		}
	}

	s := &Store{
		db:  db,
		now: time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s, nil
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func upgradeLegacyDiscordSchema(db *sql.DB) error {
	legacyGuilds, err := tableNeedsServerColumn(db, tableDiscordGuilds)
	if err != nil {
		return err
	}
	legacyResourceGuilds, err := tableNeedsServerColumn(db, tableDiscordResourceGuilds)
	if err != nil {
		return err
	}
	legacyEventTracker, err := tableNeedsServerColumn(db, tableEventTracker)
	if err != nil {
		return err
	}
	if !legacyGuilds && !legacyResourceGuilds && !legacyEventTracker {
		return nil
	}

	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin migration tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if legacyGuilds {
		stmts := []string{
			`CREATE TABLE discord_guilds_v2 (
				guild_id   TEXT    NOT NULL,
				server     TEXT    NOT NULL DEFAULT 'en',
				channel_id TEXT    NOT NULL,
				role_id    TEXT    NOT NULL DEFAULT '',
				updated_at INTEGER NOT NULL,
				PRIMARY KEY (guild_id, server)
			)`,
			`INSERT INTO discord_guilds_v2 (guild_id, server, channel_id, role_id, updated_at)
				SELECT guild_id, 'en', channel_id, role_id, updated_at FROM discord_guilds`,
			`DROP TABLE discord_guilds`,
			`ALTER TABLE discord_guilds_v2 RENAME TO discord_guilds`,
		}
		for _, stmt := range stmts {
			if _, err := tx.Exec(stmt); err != nil {
				return fmt.Errorf("upgrade %s: %w", tableDiscordGuilds, err)
			}
		}
	}

	if legacyResourceGuilds {
		stmts := []string{
			`CREATE TABLE discord_resource_guilds_v2 (
				guild_id   TEXT    NOT NULL,
				server     TEXT    NOT NULL DEFAULT 'en',
				channel_id TEXT    NOT NULL,
				role_id    TEXT    NOT NULL DEFAULT '',
				updated_at INTEGER NOT NULL,
				PRIMARY KEY (guild_id, server)
			)`,
			`INSERT INTO discord_resource_guilds_v2 (guild_id, server, channel_id, role_id, updated_at)
				SELECT guild_id, 'en', channel_id, role_id, updated_at FROM discord_resource_guilds`,
			`DROP TABLE discord_resource_guilds`,
			`ALTER TABLE discord_resource_guilds_v2 RENAME TO discord_resource_guilds`,
		}
		for _, stmt := range stmts {
			if _, err := tx.Exec(stmt); err != nil {
				return fmt.Errorf("upgrade %s: %w", tableDiscordResourceGuilds, err)
			}
		}
	}

	if legacyEventTracker {
		stmts := []string{
			`CREATE TABLE event_tracker_v2 (
				server           TEXT    NOT NULL DEFAULT 'en',
				event_type       TEXT    NOT NULL,
				last_notified_id INTEGER NOT NULL,
				updated_at       INTEGER NOT NULL,
				PRIMARY KEY (server, event_type)
			)`,
			`INSERT INTO event_tracker_v2 (server, event_type, last_notified_id, updated_at)
				SELECT 'en', event_type, last_notified_id, updated_at FROM event_tracker`,
			`DROP TABLE event_tracker`,
			`ALTER TABLE event_tracker_v2 RENAME TO event_tracker`,
		}
		for _, stmt := range stmts {
			if _, err := tx.Exec(stmt); err != nil {
				return fmt.Errorf("upgrade %s: %w", tableEventTracker, err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration tx: %w", err)
	}
	return nil
}

func tableNeedsServerColumn(db *sql.DB, table string) (bool, error) {
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", table, err)
	}
	defer rows.Close()

	colCount := 0
	hasServer := false
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, fmt.Errorf("scan table_info(%s): %w", table, err)
		}
		colCount++
		if strings.EqualFold(name, "server") {
			hasServer = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return colCount > 0 && !hasServer, nil
}

func normalizeServer(srv server.ID) (server.ID, error) {
	if srv == "" {
		return server.EN, nil
	}
	if !srv.Valid() {
		return "", fmt.Errorf("unsupported server %q", srv)
	}
	return srv, nil
}

// UpsertDiscordEventGuild saves or replaces the event notification destination for (guildID, srv).
func (s *Store) UpsertDiscordEventGuild(ctx context.Context, srv server.ID, guildID, channelID, roleID string) (DiscordGuildConfig, error) {
	return s.upsertDiscordGuildTable(ctx, tableDiscordGuilds, srv, guildID, channelID, roleID)
}

// ListDiscordEventGuilds returns all Discord guilds configured for event notifications on srv.
func (s *Store) ListDiscordEventGuilds(ctx context.Context, srv server.ID) ([]DiscordGuildConfig, error) {
	return s.listDiscordGuildTable(ctx, tableDiscordGuilds, srv)
}

// UpsertDiscordResourceGuild saves or replaces the resource/app update notification destination for (guildID, srv).
func (s *Store) UpsertDiscordResourceGuild(ctx context.Context, srv server.ID, guildID, channelID, roleID string) (DiscordGuildConfig, error) {
	return s.upsertDiscordGuildTable(ctx, tableDiscordResourceGuilds, srv, guildID, channelID, roleID)
}

// ListDiscordResourceGuilds returns all Discord guilds configured for resource/app notifications on srv.
func (s *Store) ListDiscordResourceGuilds(ctx context.Context, srv server.ID) ([]DiscordGuildConfig, error) {
	return s.listDiscordGuildTable(ctx, tableDiscordResourceGuilds, srv)
}

func (s *Store) upsertDiscordGuildTable(ctx context.Context, table string, srv server.ID, guildID, channelID, roleID string) (DiscordGuildConfig, error) {
	if table != tableDiscordGuilds && table != tableDiscordResourceGuilds {
		return DiscordGuildConfig{}, fmt.Errorf("unsupported guild table %q", table)
	}
	srv, err := normalizeServer(srv)
	if err != nil {
		return DiscordGuildConfig{}, err
	}
	guildID = strings.TrimSpace(guildID)
	channelID = strings.TrimSpace(channelID)
	roleID = strings.TrimSpace(roleID)
	if guildID == "" {
		return DiscordGuildConfig{}, errors.New("guild_id cannot be empty")
	}
	if channelID == "" {
		return DiscordGuildConfig{}, errors.New("channel_id cannot be empty")
	}

	nowUTC := s.now().UTC()
	query := fmt.Sprintf(`
		INSERT INTO %s (guild_id, server, channel_id, role_id, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(guild_id, server) DO UPDATE SET
			channel_id = excluded.channel_id,
			role_id    = excluded.role_id,
			updated_at = excluded.updated_at`, table)
	if _, err := s.db.ExecContext(ctx, query, guildID, string(srv), channelID, roleID, nowUTC.Unix()); err != nil {
		return DiscordGuildConfig{}, fmt.Errorf("upsert %s (%s, %s): %w", table, guildID, srv, err)
	}

	return DiscordGuildConfig{
		GuildID:   guildID,
		Server:    srv,
		ChannelID: channelID,
		RoleID:    roleID,
		UpdatedAt: nowUTC,
	}, nil
}

func (s *Store) listDiscordGuildTable(ctx context.Context, table string, srv server.ID) ([]DiscordGuildConfig, error) {
	if table != tableDiscordGuilds && table != tableDiscordResourceGuilds {
		return nil, fmt.Errorf("unsupported guild table %q", table)
	}
	srv, err := normalizeServer(srv)
	if err != nil {
		return nil, err
	}
	query := fmt.Sprintf(`
		SELECT guild_id, server, channel_id, role_id, updated_at
		FROM %s
		WHERE server = ?
		ORDER BY guild_id ASC`, table)
	rows, err := s.db.QueryContext(ctx, query, string(srv))
	if err != nil {
		return nil, fmt.Errorf("list %s (%s): %w", table, srv, err)
	}
	defer rows.Close()

	var out []DiscordGuildConfig
	for rows.Next() {
		var g DiscordGuildConfig
		var srvRaw string
		var updatedUnix int64
		if err := rows.Scan(&g.GuildID, &srvRaw, &g.ChannelID, &g.RoleID, &updatedUnix); err != nil {
			return nil, err
		}
		g.Server = server.ID(srvRaw)
		g.UpdatedAt = time.Unix(updatedUnix, 0).UTC()
		out = append(out, g)
	}
	return out, rows.Err()
}

// LastNotifiedID returns the stored cursor for (srv, eventType), or (0, false, nil) if unset.
func (s *Store) LastNotifiedID(ctx context.Context, srv server.ID, eventType string) (int64, bool, error) {
	srv, err := normalizeServer(srv)
	if err != nil {
		return 0, false, err
	}
	eventType = strings.TrimSpace(eventType)
	if eventType == "" {
		return 0, false, errors.New("event_type cannot be empty")
	}

	var id int64
	err = s.db.QueryRowContext(ctx, `
		SELECT last_notified_id
		FROM event_tracker
		WHERE server = ? AND event_type = ?`, string(srv), eventType).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("query event_tracker (%s, %q): %w", srv, eventType, err)
	}
	return id, true, nil
}

// EnsureLastNotifiedID initializes (srv, eventType) with seedID if no cursor exists yet,
// returning the resulting stored cursor value.
func (s *Store) EnsureLastNotifiedID(ctx context.Context, srv server.ID, eventType string, seedID int64) (int64, error) {
	srv, err := normalizeServer(srv)
	if err != nil {
		return 0, err
	}
	eventType = strings.TrimSpace(eventType)
	if eventType == "" {
		return 0, errors.New("event_type cannot be empty")
	}

	nowUnix := s.now().UTC().Unix()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO event_tracker (server, event_type, last_notified_id, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(server, event_type) DO NOTHING`,
		string(srv), eventType, seedID, nowUnix,
	); err != nil {
		return 0, fmt.Errorf("seed event_tracker (%s, %q): %w", srv, eventType, err)
	}

	id, _, err := s.LastNotifiedID(ctx, srv, eventType)
	return id, err
}

// SetLastNotifiedID updates or inserts the cursor for (srv, eventType).
func (s *Store) SetLastNotifiedID(ctx context.Context, srv server.ID, eventType string, id int64) error {
	srv, err := normalizeServer(srv)
	if err != nil {
		return err
	}
	eventType = strings.TrimSpace(eventType)
	if eventType == "" {
		return errors.New("event_type cannot be empty")
	}

	nowUnix := s.now().UTC().Unix()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO event_tracker (server, event_type, last_notified_id, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(server, event_type) DO UPDATE SET
			last_notified_id = excluded.last_notified_id,
			updated_at       = excluded.updated_at`,
		string(srv), eventType, id, nowUnix,
	); err != nil {
		return fmt.Errorf("update event_tracker (%s, %q): %w", srv, eventType, err)
	}
	return nil
}

// FollowTelegram subscribes chatID to notifications for srv.
func (s *Store) FollowTelegram(ctx context.Context, chatID string, srv server.ID, chatType, title string) (TelegramSubscription, error) {
	srv, err := normalizeServer(srv)
	if err != nil {
		return TelegramSubscription{}, err
	}
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return TelegramSubscription{}, errors.New("chat_id cannot be empty")
	}
	chatType = strings.TrimSpace(chatType)
	title = strings.TrimSpace(title)
	nowUTC := s.now().UTC()

	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO telegram_subscriptions (chat_id, server, chat_type, title, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(chat_id, server) DO UPDATE SET
			chat_type  = excluded.chat_type,
			title      = excluded.title,
			updated_at = excluded.updated_at`,
		chatID, string(srv), chatType, title, nowUTC.Unix(),
	); err != nil {
		return TelegramSubscription{}, fmt.Errorf("follow telegram (%s, %s): %w", chatID, srv, err)
	}

	return TelegramSubscription{
		ChatID:    chatID,
		Server:    srv,
		ChatType:  chatType,
		Title:     title,
		UpdatedAt: nowUTC,
	}, nil
}

// UnfollowTelegram removes chatID's subscription for srv. It returns true if a row was removed.
func (s *Store) UnfollowTelegram(ctx context.Context, chatID string, srv server.ID) (bool, error) {
	srv, err := normalizeServer(srv)
	if err != nil {
		return false, err
	}
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return false, errors.New("chat_id cannot be empty")
	}

	res, err := s.db.ExecContext(ctx, `
		DELETE FROM telegram_subscriptions
		WHERE chat_id = ? AND server = ?`,
		chatID, string(srv),
	)
	if err != nil {
		return false, fmt.Errorf("unfollow telegram (%s, %s): %w", chatID, srv, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ListTelegramChatsForServer returns all Telegram subscriptions for srv ordered by chat_id.
func (s *Store) ListTelegramChatsForServer(ctx context.Context, srv server.ID) ([]TelegramSubscription, error) {
	srv, err := normalizeServer(srv)
	if err != nil {
		return nil, err
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT chat_id, server, chat_type, title, updated_at
		FROM telegram_subscriptions
		WHERE server = ?
		ORDER BY chat_id ASC`, string(srv))
	if err != nil {
		return nil, fmt.Errorf("list telegram chats (%s): %w", srv, err)
	}
	defer rows.Close()

	var out []TelegramSubscription
	for rows.Next() {
		var sub TelegramSubscription
		var srvRaw string
		var updatedUnix int64
		if err := rows.Scan(&sub.ChatID, &srvRaw, &sub.ChatType, &sub.Title, &updatedUnix); err != nil {
			return nil, err
		}
		sub.Server = server.ID(srvRaw)
		sub.UpdatedAt = time.Unix(updatedUnix, 0).UTC()
		out = append(out, sub)
	}
	return out, rows.Err()
}

// ListTelegramServersForChat returns all servers followed by chatID in canonical order.
func (s *Store) ListTelegramServersForChat(ctx context.Context, chatID string) ([]server.ID, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return nil, errors.New("chat_id cannot be empty")
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT server
		FROM telegram_subscriptions
		WHERE chat_id = ?
		ORDER BY server ASC`, chatID)
	if err != nil {
		return nil, fmt.Errorf("list telegram servers (%s): %w", chatID, err)
	}
	defer rows.Close()

	var out []server.ID
	for rows.Next() {
		var srvRaw string
		if err := rows.Scan(&srvRaw); err != nil {
			return nil, err
		}
		out = append(out, server.ID(srvRaw))
	}
	return out, rows.Err()
}

// SeedDefaultTelegramChat subscribes chatID to srv once, guarding with app_meta
// so that an explicit /unfollow persists across subsequent restarts.
// Returns true if a seed was performed on this call.
func (s *Store) SeedDefaultTelegramChat(ctx context.Context, chatID string, srv server.ID) (bool, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return false, nil
	}
	srv, err := normalizeServer(srv)
	if err != nil {
		return false, err
	}

	var existing string
	err = s.db.QueryRowContext(ctx, `SELECT value FROM app_meta WHERE key = ?`, metaKeySeededTelegramChatID).Scan(&existing)
	if err == nil && existing == chatID {
		return false, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("query app_meta %q: %w", metaKeySeededTelegramChatID, err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin seed telegram tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	nowUnix := s.now().UTC().Unix()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO telegram_subscriptions (chat_id, server, chat_type, title, updated_at)
		VALUES (?, ?, '', '', ?)
		ON CONFLICT(chat_id, server) DO NOTHING`,
		chatID, string(srv), nowUnix,
	); err != nil {
		return false, fmt.Errorf("seed telegram subscription: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO app_meta (key, value)
		VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		metaKeySeededTelegramChatID, chatID,
	); err != nil {
		return false, fmt.Errorf("record seeded telegram chat meta: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit seed telegram tx: %w", err)
	}
	return true, nil
}
