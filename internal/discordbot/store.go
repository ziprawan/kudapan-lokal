// Package discordbot implements Discord Champions Meeting round schedule
// notifications, guild configuration persistence in SQLite (backed by appdb),
// slash command handlers, and Discord REST API integration.
package discordbot

import (
	"context"
	"time"

	"kudapan_lokal/internal/appdb"
	"kudapan_lokal/internal/server"
)

const (
	// DefaultDBPath is the default path for the unified application SQLite database.
	DefaultDBPath = appdb.DefaultDBPath
	// EventTypeChampionsMeeting identifies the Champions Meeting tracker entry.
	EventTypeChampionsMeeting = appdb.EventTypeChampionsMeeting
)

// GuildConfig represents a Discord server's configured notification destination.
type GuildConfig = appdb.DiscordGuildConfig

// GuildStore defines the multi-server Discord persistence contract satisfied by
// both *appdb.Store and *discordbot.Store.
type GuildStore interface {
	UpsertDiscordEventGuild(ctx context.Context, srv server.ID, guildID, channelID, roleID string) (appdb.DiscordGuildConfig, error)
	ListDiscordEventGuilds(ctx context.Context, srv server.ID) ([]appdb.DiscordGuildConfig, error)
	UpsertDiscordResourceGuild(ctx context.Context, srv server.ID, guildID, channelID, roleID string) (appdb.DiscordGuildConfig, error)
	ListDiscordResourceGuilds(ctx context.Context, srv server.ID) ([]appdb.DiscordGuildConfig, error)
	LastNotifiedID(ctx context.Context, srv server.ID, eventType string) (int64, bool, error)
	EnsureLastNotifiedID(ctx context.Context, srv server.ID, eventType string, seedID int64) (int64, error)
	SetLastNotifiedID(ctx context.Context, srv server.ID, eventType string, id int64) error
}

// Store wraps *appdb.Store with convenience helpers for single-server (EN) callers.
type Store struct {
	*appdb.Store
}

var (
	_ GuildStore = (*appdb.Store)(nil)
	_ GuildStore = (*Store)(nil)
)

// StoreOption configures a Store instance.
type StoreOption func(*storeConfig)

type storeConfig struct {
	appOpts []appdb.Option
}

// WithStoreClock overrides the clock used for updated_at timestamps.
func WithStoreClock(now func() time.Time) StoreOption {
	return func(c *storeConfig) {
		if now != nil {
			c.appOpts = append(c.appOpts, appdb.WithClock(now))
		}
	}
}

// OpenStore opens (or initializes) the SQLite database at dbPath via appdb.Open.
func OpenStore(dbPath string, opts ...StoreOption) (*Store, error) {
	var cfg storeConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	base, err := appdb.Open(dbPath, cfg.appOpts...)
	if err != nil {
		return nil, err
	}
	return &Store{Store: base}, nil
}

// UpsertGuild saves or replaces the EN event notification channel and optional role for guildID.
func (s *Store) UpsertGuild(ctx context.Context, guildID, channelID, roleID string) (GuildConfig, error) {
	return s.UpsertDiscordEventGuild(ctx, server.EN, guildID, channelID, roleID)
}

// ListGuilds returns all EN event notification Discord guilds ordered by guild_id.
func (s *Store) ListGuilds(ctx context.Context) ([]GuildConfig, error) {
	return s.ListDiscordEventGuilds(ctx, server.EN)
}

// UpsertResourceGuild saves or replaces the EN resource notification channel and optional role for guildID.
func (s *Store) UpsertResourceGuild(ctx context.Context, guildID, channelID, roleID string) (GuildConfig, error) {
	return s.UpsertDiscordResourceGuild(ctx, server.EN, guildID, channelID, roleID)
}

// ListResourceGuilds returns all EN resource notification Discord guilds ordered by guild_id.
func (s *Store) ListResourceGuilds(ctx context.Context) ([]GuildConfig, error) {
	return s.ListDiscordResourceGuilds(ctx, server.EN)
}
