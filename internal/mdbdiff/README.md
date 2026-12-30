# internal/mdbdiff

## Summary

`internal/mdbdiff` performs read-only row-level diffs between two Uma Musume `master.mdb` SQLite databases and extracts enriched domain diffs for campaigns, gacha announcements, scenarios, Champions Meetings, and story events. It also provides read-only queries for Champions Meeting round start milestones used by the Discord event scheduler.

---

## Responsibilities

- Compute per-table Added/Deleted/Changed row counts across all user tables in `master.mdb` with a SHA-256 fast-path when files are identical.
- Extract detailed, `text_data`-enriched diffs for `campaign_data`, `announce_data`, `single_mode_scenario`, `champions_schedule`, and `story_event_data`.
- Format human-readable Champions Meeting course labels (track, surface, distance, turn, layout, season, weather, ground condition, and time of day) and campaign effect descriptions.
- Query upcoming and past Champions Meeting round milestones from `champions_round_schedule`.

---

## Files

| File | Role |
|---|---|
| [diff.go](./diff.go) | `DiffFiles`, `DiffResult`, `TableStatus`, `TableDiff`, SHA-256 equality check, read-only SQLite URI opener, and keyed/keyless table diffing |
| [campaign.go](./campaign.go) | `CampaignEvent`, `CampaignChange`, `CampaignDiff`, `effect_type_1` custom label templates, and Star Piece reward joins |
| [announce.go](./announce.go) | `AnnounceEvent`, `AnnounceDiff`, character/support card banner type labels, and `gacha_available` pickup resolution |
| [schedule.go](./schedule.go) | Generic `EntryDiff[T]`/`EntryChange[T]`, `ScenarioEvent`, `ChampionsScheduleEvent`, `StoryEvent`, course label formatting, and `ChampionsRoundMilestone` queries |
| [diff_test.go](./diff_test.go) | Unit tests covering table diffing, campaign/announce/schedule enrichment, course enum formatting, and round milestone queries |

---

## Core Types & API

### General Diffing (`diff.go`)
- `TableStatus` (`TableChanged`, `TableAdded`, `TableRemoved`).
- `TableDiff` (`Table`, `Status`, `Added`, `Deleted`, `Changed`; `HasChanges() bool` returns `true` for `TableAdded`/`TableRemoved` even with 0 rows, or when any row count is non-zero).
- `DiffResult` (`Tables`, `Campaign`, `Announce`, `Scenario`, `Champions`, `StoryEvent`; `HasTableChanges() bool`).
- `DiffFiles(oldPath, newPath string) (*DiffResult, error)`.

### Generic & Domain Diffs (`campaign.go`, `announce.go`, `schedule.go`)
- `EntryChange[T]` (`Old`, `New`) and `EntryDiff[T]` (`Added`, `Deleted`, `Changed`; `IsEmpty() bool`).
- `CampaignEvent` (`CustomText() (string, bool)`, `DisplayText() string`), `CampaignChange`, `CampaignDiff` (`IsEmpty() bool`).
- `AnnounceTypeCharacter = 1`, `AnnounceTypeSupportCard = 2`, `AnnounceEvent` (`TypeLabel() string`), `AnnounceDiff`.
- `ScenarioEvent` (`HasStatBonuses() bool`), `ScenarioDiff`.
- `ChampionsScheduleEvent` (`ID`, `Title`, `Course`, `StartTime`, `EndTime`), `ChampionsDiff`.
- `StoryEvent`, `StoryEventDiff`.

### Champions Meeting Milestones (`schedule.go`)
- `ChampionsRoundMilestone` (`ID`, `ChampionsID`, `Title`, `Course`, `Round`, `RoundDetail`, `StartTime`, `EndTime`; `RoundLabel() string`).
- `LoadChampionsRoundMilestonesAfter(dbPath string, afterID int64) ([]ChampionsRoundMilestone, error)`
- `MaxPastChampionsRoundMilestoneID(dbPath string, now time.Time) (int64, error)`

---

## Diffing & Domain Enrichment Details

### Read-Only SQLite Diffing (`diff.go`)
- Short-circuits immediately if both files share the same SHA-256 hash.
- Opens databases read-only via `file:///...?mode=ro` (ensuring a leading `/` before drive letters for Windows compatibility).
- Inspects `sqlite_master` (`name NOT LIKE 'sqlite_%'`). Tables with matching primary keys diff row-by-row by primary key (`Added`, `Deleted`, `Changed`); tables without matching primary keys diff as row multisets (`Added`, `Deleted`).
- Row fingerprints encode columns sorted by column name with type tags so column reordering alone does not produce false diffs.

### `text_data` Categories Joined

| Category | Meaning | Used For |
|---|---|---|
| `4` | Character card title | `announce_data` pickups, Star Piece campaign rewards |
| `35` | Race track name | `champions_schedule` & round milestone courses |
| `75` | Support card title | `announce_data` support card banners |
| `119` | Scenario title | `single_mode_scenario` |
| `187` / `188` | Campaign title / description | `campaign_data` |
| `189` | Story event title | `story_event_data` |
| `206` | Champions Meeting cup title | `champions_schedule`, `champions_round_schedule` |
| `237` | Campaign target title | `campaign_data` (`target_type = 1`) |

### Domain Rules
- **Campaigns (`campaign.go`)**: Filters `campaign_data` to active rows (`effect_type_1 != 0`). Generates custom labels for `effect_type_1` values `1, 2, 4, 5, 7, 8, 9, 11, 12, 13` (resolving targets like `"All Scenario"`, `"Daily Race"`, `"Team Trial"`, and joining `campaign_single_race_add_reward` where `reward_type = 1` for Star Piece rewards on type `9`), falling back to `text_data` category `187` or `Campaign #<id>`.
- **Announcements (`announce.go`)**: Resolves featured Character banners (`announce_type = 1`) via `announce_character.movie_id` -> `gacha_available` (`is_pickup = 1`) and Support Card banners (`announce_type = 2`) via `announce_support_card` (`support_card_id_a/b/c`) with fallback to `gacha_available`.
- **Champions Meeting Courses (`schedule.go`)**: Joins `champions_race_condition -> race_instance -> race -> race_course_set` (plus optional `race_condition`, gracefully tolerating minimal schemas lacking `inout`, `turn`, `time`, or `race_condition`). Formats as:
  ```text
  <Track> <Turf|Dirt> <Distance>m <Right|Left|Straight> (<CourseAround> / <Season> / <Weather> / <Ground> / <Time>)
  ```
  - `CourseAround`: `1` (`None`, omitted), `2` (`Inner`), `3` (`Outer`), `4` (`Outer to Inner`).
  - `Season`: `1`/`5` (`Spring`), `2` (`Summer`), `3` (`Fall`), `4` (`Winter`).
  - `Weather` / `SubWeather`: `1` (`Sunny`), `2` (`Cloudy`), `3` (`Rainy`), `4` (`Snowy`), `5` (`Slightly Cloudy`).
  - `GroundCondition`: `1` (`Firm`), `2` (`Good`), `3` (`Soft`), `4` (`Heavy`).
  - `race_instance.time`: `1` (`Morning`), `2` (`Afternoon`), `3` (`Evening`), `4` (`Night`).
  - Any `None`/`0` condition is omitted.
- **Round Milestones (`schedule.go`)**: Filters `champions_round_schedule` to Round 1 (`1.0`), Round 2 (`2.0`), Round 3 Registration (`3.1`), and Round 3 Finals (`3.3`).

---

## Dependencies & Consumers

- **Internal dependencies**: *(none)*
- **External dependencies**: `modernc.org/sqlite`
- **Consumed by**:
  - [internal/notify](../notify/README.md) — Formats `DiffResult` into Telegram HTML messages.
  - [internal/watcher](../watcher/README.md) — Calls `DiffFiles` whenever a new `RES-VER` is downloaded.
  - [internal/discordbot](../discordbot/README.md) — Formats resource update broadcasts and queries Champions Meeting round milestones.
  - [cmd/bot/main.go](../../cmd/bot/main.go) — Passes `*mdbdiff.DiffResult` from `watcher` update callbacks to `discordbot`.
- **Module index**: [internal/README.md](../README.md)

---

## Testing

```bash
go test ./internal/mdbdiff/...
```
