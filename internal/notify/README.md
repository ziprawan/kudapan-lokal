# internal/notify

## Summary

`internal/notify` formats `master.mdb` database diffs and multi-platform app version updates into Telegram HTML messages and delivers them via the Telegram Bot API. It abstracts delivery behind the `Notifier` interface and splits long reports on newline boundaries to stay within Telegram's 4096-rune message limit.

---

## Responsibilities

- Format `mdbdiff.DiffResult` into up to three structured HTML messages (summary table counts, campaigns/announcements, and schedules).
- Format `appver.Update` slices into HTML notifications ordered canonically across `Windows`, `Android`, and `iOS`.
- Escape all untrusted text safely for Telegram `parse_mode: "HTML"` and disable web page previews.
- Split oversized messages cleanly at newline boundaries (falling back to rune slicing only for single lines exceeding 4096 runes) and send them sequentially via `POST /bot<token>/sendMessage`.

---

## Files

| File | Role |
|---|---|
| [telegram.go](./telegram.go) | `Notifier` interface, `TelegramClient`, `Option`s, `SendMessage`/`SendMessageToChat`, and `SplitMessage` |
| [format.go](./format.go) | HTML report formatters (`FormatSummaryMessage`, `FormatCampaign*`, `FormatSchedule*`, `FormatAppVersionUpdateMessage`, `FormatCountdown`) |
| [notify_test.go](./notify_test.go) | Unit tests for Telegram API requests/errors, chunk splitting, HTML escaping, countdowns, and all message formatters |

---

## Core Types & API

### Delivery (`telegram.go`)
- Constants: `DefaultTelegramAPIBase = "https://api.telegram.org"`, `MaxTelegramMessageRunes = 4096`.
- `Notifier` interface: `SendMessage(ctx context.Context, text string) error`.
- `TelegramClient`:
  - `NewTelegramClient(token, chatID string, opts ...Option) (*TelegramClient, error)` (default HTTP timeout: 20s).
  - `Option`s: `WithBaseURL`, `WithHTTPClient`.
  - `SendMessage(ctx, text) error` — Sends to the configured default chat ID.
  - `SendMessageToChat(ctx, chatID, text) error` — Sends to an arbitrary chat ID (also satisfies `webhook.ChatSender`).
- `SplitMessage(text string, maxRunes int) []string`.

### Message Formatters (`format.go`)
- `FormatSummaryMessage(oldResVer, newResVer string, diff *mdbdiff.DiffResult) string`
- `FormatCampaignDiffMessage(diff mdbdiff.CampaignDiff, now time.Time) (string, bool)`
- `FormatCampaignAndAnnounceMessage(campaign mdbdiff.CampaignDiff, announce mdbdiff.AnnounceDiff, now time.Time) (string, bool)`
- `FormatScenarioAndChampionsMessage(scenario mdbdiff.ScenarioDiff, champions mdbdiff.ChampionsDiff, now time.Time) (string, bool)`
- `FormatScheduleMessage(scenario mdbdiff.ScenarioDiff, champions mdbdiff.ChampionsDiff, story mdbdiff.StoryEventDiff, now time.Time) (string, bool)`
- `FormatAppVersionUpdateMessage(updates []appver.Update) (string, bool)`
- `FormatCountdown(d time.Duration) string`

---

## Formatting & Delivery Details

### Three-Message `master.mdb` Report Layout
1. **Message 1 (`FormatSummaryMessage`)**: Always sent on `RES-VER` updates; shows `oldResVer -> newResVer` and compact single-line entries (`+ table`, `- table`, or `~ table (+A, -D, ~C)` omitting zero row counts, or `"No changes in master.mdb."`).
2. **Message 2 (`FormatCampaignAndAnnounceMessage`)**: Sent only when non-empty; groups `[Added]`, `[Deleted]`, and `[Changed]` entries for `campaign_data` (using `CampaignEvent.DisplayText()`) and `announce_data` (with banner type).
3. **Message 3 (`FormatScheduleMessage`)**: Sent only when non-empty; renders `single_mode_scenario` (with max stat cap bonuses), `champions_schedule` (with formatted course details), and `story_event_data`.

All timestamps are rendered in UTC (`2006-01-02 15:04:05 UTC`) with inline countdowns (`Starts`/`Ends ... (in X days Y hours)`) for future timestamps on added and changed entries.

### App Version Updates
`FormatAppVersionUpdateMessage` sorts updates by `appver.SupportedPlatforms` (`Windows`, `Android`, `iOS`), displays old → new identifiers, UTC update timestamp, download/installed byte sizes, and release notes truncated to 500 runes (`maxAppNotesRunes`).

### Chunking & Transport
`TelegramClient` sends JSON payloads with `parse_mode: "HTML"` and `disable_web_page_preview: true`. `SplitMessage` prefers splitting at `\n` boundaries so single-line HTML tags (`<b>`, `<code>`) remain balanced across chunks.

---

## Dependencies & Consumers

- **Internal dependencies**: [internal/appver](../appver/README.md), [internal/mdbdiff](../mdbdiff/README.md)
- **External dependencies**: *(standard library only)*
- **Consumed by**:
  - [internal/watcher](../watcher/README.md) — Formats and sends resource diff and app version alerts via `Notifier`.
  - [cmd/bot/main.go](../../cmd/bot/main.go) — Instantiates `TelegramClient` (or a dry-run stdout notifier) and also passes it as `webhook.ChatSender`.
- **Module index**: [internal/README.md](../README.md)

---

## Testing

```bash
go test ./internal/notify/...
```
