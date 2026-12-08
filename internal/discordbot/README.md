# internal/discordbot

## Summary

`internal/discordbot` implements full Discord bot functionality on top of `internal/webhook`. It persists per-guild notification targets and event cursors in SQLite (`data/discord.db`), manages Discord REST API v10 calls (slash command syncing, channel/role permission verification, and chunked message delivery), handles `/ping`, `/notify-event`, and `/notify-resource` commands, broadcasts resource and app updates, and schedules Champions Meeting round start alerts.

---

## Responsibilities

- Persist separate guild channel/role subscriptions for event alerts (`discord_guilds`) and resource/app updates (`discord_resource_guilds`) plus global event cursors (`event_tracker`) in `data/discord.db`.
- Sync global Discord slash commands (`/ping`, Administrator-only `/notify-event` and `/notify-resource`) via Discord REST API v10.
- Verify guild Administrator access on configuration commands and confirm the bot has `View Channel`, `Send Messages`, and role-mention permissions in the chosen channel before saving.
- Format and broadcast `master.mdb` resource updates, multi-platform app version updates, and hourly-scheduled Champions Meeting round start milestones with 2000-rune message chunking and scoped `allowed_mentions`.

---

## Files

| File | Role |
|---|---|
| [store.go](./store.go) | SQLite schema (`discord_guilds`, `discord_resource_guilds`, `event_tracker`), `GuildConfig`, `Store`, and cursor/guild CRUD methods |
| [client.go](./client.go) | Discord REST API v10 `Client`, permission bitflags & `ComputeChannelPermissions`, `SyncCommands`, `VerifyNotifyPermissions`, and chunked `SendChannelMessage` |
| [commands.go](./commands.go) | `BotStatus`/`StatusProvider`, `FormatUptime`, `FormatPingMessage`, `RegisterPingCommand`, `PermissionVerifier`, and `RegisterCommands` |
| [scheduler.go](./scheduler.go) | Hourly aligned `Scheduler` for Champions Meeting round start milestones and `FormatChampionsRoundMessage` |
| [resource_notify.go](./resource_notify.go) | `FormatResourceUpdateMessage` and `BroadcastResourceUpdate` for `master.mdb` diffs |
| [app_notify.go](./app_notify.go) | `FormatAppVersionUpdateMessage` and `BroadcastAppVersionUpdate` for Windows/Android/iOS app updates |
| [discordbot_test.go](./discordbot_test.go) | Unit and mock-HTTP tests for SQLite persistence, permission math, slash commands, resource/app formatting, chunking, and scheduler cursor behavior |

---

## Core Types & API

### Persistence (`store.go`)
- Constants: `DefaultDBPath = "data/discord.db"`, `EventTypeChampionsMeeting = "champions_meeting"`.
- `GuildConfig` (`GuildID`, `ChannelID`, `RoleID`, `UpdatedAt`).
- `Store`: `OpenStore(dbPath, opts...)`, `Close()`, `UpsertGuild`, `ListGuilds`, `UpsertResourceGuild`, `ListResourceGuilds`, `LastNotifiedID`, `EnsureLastNotifiedID`, `SetLastNotifiedID`; option `WithStoreClock`.

### Discord REST Client & Permissions (`client.go`)
- Constants: `DefaultDiscordAPIBase = "https://discord.com/api/v10"`, `MaxDiscordMessageRunes = 2000`, `PermAdministrator` (`1<<3`), `PermViewChannel` (`1<<10`), `PermSendMessages` (`1<<11`), `PermMentionEveryone` (`1<<17`).
- Permission helpers: `ParsePermissionBits`, `HasAdminPermission`, `ComputeChannelPermissions`, `DiscordRole`, `DiscordPermissionOverwrite`.
- `Client`: `NewClient(appID, botToken, opts...)`, `WithBaseURL`, `WithHTTPClient`, `SyncCommands(ctx)`, `VerifyNotifyPermissions(ctx, guildID, channelID, roleID, ix)`, `SendChannelMessage(ctx, channelID, content, roleID)`.

### Slash Commands (`commands.go`)
- `BotStatus` (`StartedAt`, `ResourceVersion`, `AppVersion`, `CheckInterval`, `ScheduleOffset`, `DownloadSizes`), `StatusProvider`, `PermissionVerifier`.
- Functions: `FormatUptime`, `FormatPingMessage`, `RegisterPingCommand`, `RegisterCommands`.

### Broadcasts & Scheduler (`scheduler.go`, `resource_notify.go`, `app_notify.go`)
- `DefaultInterval = time.Hour`, `MessageSender` interface (`SendChannelMessage`).
- `SchedulerConfig`, `SchedulerOption` (`WithLogger`, `WithClock`, `WithAlignmentOffset`), `NewScheduler`, `(*Scheduler).Run`, `(*Scheduler).RunOnce`, `FormatChampionsRoundMessage`.
- `FormatResourceUpdateMessage(diff, roleID)`, `BroadcastResourceUpdate(ctx, store, sender, diff, logger)`.
- `FormatAppVersionUpdateMessage(updates, roleID)`, `BroadcastAppVersionUpdate(ctx, store, sender, updates, logger)`.

---

## Storage, Permissions & Notification Details

### SQLite Schema (`data/discord.db`)
Opened with `MaxOpenConns(1)` and `PRAGMA busy_timeout = 5000`:

| Table | Primary Key | Purpose |
|---|---|---|
| `discord_guilds` | `guild_id` | Target `channel_id` and optional `role_id` for `/notify-event` (Champions Meeting alerts) |
| `discord_resource_guilds` | `guild_id` | Target `channel_id` and optional `role_id` for `/notify-resource` (game resource & app updates) |
| `event_tracker` | `event_type` | Global `last_notified_id` milestone cursor (e.g., `champions_meeting`) |

### Slash Commands & Permission Checks
- **`/ping`**: Public status reply displaying uptime, started timestamp (`<t:...:f>`), `RES-VER`, `APP-VER`, next scheduled check (`<t:...:R>`), and per-platform game download sizes (`First-time / Full / All`).
- **`/notify-event` & `/notify-resource`**: Guild-only and Administrator-only, returning ephemeral replies (`flags = 1<<6`). `VerifyNotifyPermissions` uses `ix.AppPermissions` when invoked in the target channel, or fetches the channel, guild roles, and bot guild member via REST and computes effective overwrites (`@everyone` → role overwrites → member overwrite). If `role` is specified, verifies the bot has `PermAdministrator`/`PermMentionEveryone` or the role is `Mentionable`. `/notify-event` also initializes `event_tracker` to `mdbdiff.MaxPastChampionsRoundMilestoneID` so historical milestones are not replayed.

### Formatting, Chunking & Scheduling
- **Chunking & Mentions**: `SendChannelMessage` splits messages at 2000 runes preferring `\n\n` paragraph blocks, then `\n` lines, then raw rune slices. `allowed_mentions` sets `parse: []` and includes `roles: [roleID]` only on the first chunk to avoid duplicate pings.
- **Resource Updates (`resource_notify.go`)**: Combines Added and Changed entries (marking updates with ` (Updated)`) sorted by `StartTime` ascending across five sections: `Scenario`, `Champions Meeting` (including formatted course details), `Gacha Banner` (grouped by `[Character]`, `[Support Card]`, and other types), `Event Story`, and `Campaign`.
- **App Updates (`app_notify.go`)**: Broadcasts Windows/Android/iOS store version changes to `/notify-resource` guilds with Discord timestamps, byte sizes, and quoted release notes truncated to 500 runes.
- **Event Scheduler (`scheduler.go`)**: Runs aligned via `watcher.NextAlignedTimeWithOffset`. Seeds the `champions_meeting` cursor on first run, skips past expired milestones (`now >= EndTime`) by advancing the cursor, stops at future milestones (`now < StartTime`), and broadcasts active milestones (`StartTime <= now < EndTime`) before advancing the cursor.

---

## Dependencies & Consumers

- **Internal dependencies**: [internal/appver](../appver/README.md), [internal/manifestdb](../manifestdb/README.md), [internal/mdbdiff](../mdbdiff/README.md), [internal/watcher](../watcher/README.md), [internal/webhook](../webhook/README.md)
- **External dependencies**: `modernc.org/sqlite`
- **Consumed by**:
  - [cmd/bot/main.go](../../cmd/bot/main.go) — Opens `Store`, syncs slash commands, registers `/ping`/`/notify-event`/`/notify-resource`, wires `watcher` update callbacks, and runs `Scheduler`.
- **Module index**: [internal/README.md](../README.md)

---

## Testing

```bash
go test ./internal/discordbot/...
```

> Note: Tests covering REST API calls and broadcast chunking use `httptest.NewServer` and bind local loopback sockets.
