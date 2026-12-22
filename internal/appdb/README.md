# internal/appdb

Unified SQLite store (`${DATA_PATH}/app.db`, WAL mode) persisting multi-server Discord guild subscriptions, per-server Champions Meeting event cursors, dynamic Telegram chat subscriptions, and one-time seeding metadata.

## Schema (v2)
- `app_meta(key, value)` — tracks one-time seeding (`seeded_telegram_chat_id`) so explicit `/unfollow` persists across restarts.
- `discord_guilds(guild_id, server, channel_id, role_id, updated_at)`
- `discord_resource_guilds(guild_id, server, channel_id, role_id, updated_at)`
- `event_tracker(server, event_type, last_notified_id, updated_at)`
- `telegram_subscriptions(chat_id, server, chat_type, title, updated_at)`

Opening a legacy v1 `discord.db` automatically upgrades all three Discord tables transactionally under `server = 'en'` without data loss.
