# internal/watcher

## Summary

`internal/watcher` orchestrates the periodic update polling loop for `kudapan_lokal`. Each cycle checks multi-platform app versions, polls the latest `RES-VER`, manages cached baseline `master.mdb` and `data/state.json` persistence, triggers `manifest.db` synchronization, and dispatches Telegram notifications and optional downstream callbacks (such as Discord broadcasts).

---

## Responsibilities

- Persist watcher baselines (`last_res_ver`, `pending_old_res_ver`, and per-platform `app_versions`) atomically in `data/state.json`.
- Align whole-hour polling loops to `HH:00:00 + alignmentOffset` (default 60s → `:01:00`) so upstream top-of-the-hour updates are live when queried.
- Check Windows/Android/iOS app versions, auto-advance `savedata.json` `app_ver` forward from the highest Android/iOS semver, guard against stale/older store responses, and notify on concrete updates.
- Initialize or seed baseline `master.mdb`, download new snapshots into `master.mdb.new`, diff via `mdbdiff`, sync/backfill `manifest.db`, dispatch notifications, and promote `.new` → `master.mdb` only after primary notifications succeed.

---

## Files

| File | Role |
|---|---|
| [watcher.go](./watcher.go) | `Service`, `Config`, testability interfaces, `Option`s, schedule alignment helpers, `Run`, `RunOnce`, app-version check logic, and `LogCheckResult` |
| [state.go](./state.go) | `DefaultStatePath`, `State`, `AppVersionState`, `LoadState`, and atomic `SaveStateAtomic` (`0o600`) |
| [watcher_test.go](./watcher_test.go) | Unit tests for schedule alignment, baseline seeding/init, diff & promotion ordering, manifest sync hooks, and app version downgrade guards |

---

## Core Types & API

### State (`state.go`)
- `DefaultStatePath = "data/state.json"`
- `AppVersionState` (`Version`, `BuildID`, `ManifestGID`, `UpdatedAt`).
- `State` (`LastResVer`, `PendingOldResVer`, `AppVersions map[string]AppVersionState`).
- `LoadState(path string) (State, error)` / `SaveStateAtomic(path string, s State) error`.

### Service & Configuration (`watcher.go`)
- Constants: `DefaultMasterDBPath = "data/master.mdb"`, `DefaultInterval = time.Hour`, `DefaultAlignmentOffsetSeconds = 60`, `DefaultAlignmentOffset = 60 * time.Second`.
- Testability interfaces:
  - `MasterFetcher` (`CheckResourceVersion`, `ResolveManifest`, `DownloadMasterInfo`) — satisfied by `*masterdb.Receiver`.
  - `ManifestSyncer` (`NeedsSync`, `Sync`) — satisfied by `*manifestdb.Syncer` (with optional `EnsureSizeBreakdown` backfill detection).
  - `AppVersionChecker` (`CheckAll`) — satisfied by `*appver.Checker`.
- Callbacks:
  - `UpdateCallback func(ctx, oldResVer, newResVer, diff, checkedAt)`
  - `AppUpdateCallback func(ctx, updates, checkedAt)`
- `Config` (`StatePath`, `MasterDBPath`, `SeedMasterDBPath`, `Interval`, `CheckOnStart`, `Verbose`).
- `CheckResult` & `AppVersionCheckResult`.
- `New(cfg, store, fetcher, notifier, opts...) (*Service, error)`.
- `Option`s: `WithLogger`, `WithClock`, `WithOnUpdate`, `WithOnAppUpdate`, `WithAlignmentOffset`, `WithManifestSync`, `WithAppVersionChecker`.
- Schedule helpers: `NextAlignedTime(now, interval)`, `NextAlignedTimeWithOffset(now, interval, offset)`.
- Methods: `Run(ctx)`, `RunOnce(ctx) (*CheckResult, error)`, `LogCheckResult(res, elapsed)`.

---

## Check Cycle & Scheduling Details

### Schedule Alignment
- For whole-hour intervals (`interval >= 1h && interval%1h == 0`), `NextAlignedTimeWithOffset` aligns to `HH:00:00 + offset` in `now`'s local timezone (e.g., `:01:00` by default). Sub-hour intervals use `now.Truncate(interval).Add(interval)`.
- `alignmentOffset` must be in `[0, 1h)`.

### `RunOnce` Execution Sequence
1. **Load state & optional seed**: Loads `data/state.json`. If `SeedMasterDBPath` is set and `MasterDBPath` does not yet exist, copies the seed DB atomically and records `savedata.json`'s prior `ResVer` in `PendingOldResVer`.
2. **App version check (if configured)**: Calls `appChecker.CheckAll(ctx)`. Automatically updates `savedata.json` `app_ver` forward when the highest Android/iOS semver exceeds the stored value. Initializes missing platform baselines silently; rejects older Windows `UpdatedAt` timestamps or lower Android/iOS semvers to guard against stale CDN caches; sends Telegram + `onAppUpdate` notifications before persisting updated `AppVersions`.
3. **Check `RES-VER`**: Calls `fetcher.CheckResourceVersion(ctx)`.
4. **Unchanged fast-path**: If `MasterDBPath` exists and `rv.ResourceVersion == st.LastResVer`, only checks whether `manifest.db` needs syncing or local size-breakdown backfilling, then returns.
5. **Initial baseline**: If no `MasterDBPath` exists, downloads `master.mdb` directly, saves `LastResVer`, syncs `manifest.db`, and returns without sending a diff notification.
6. **Staged update & promotion**: Downloads the new database to `<MasterDBPath>.new` (cleaned up on error), computes `mdbdiff.DiffFiles(old, staging)`, syncs `manifest.db`, sends Telegram Messages 1–3, invokes `onUpdate`, and only then atomically renames `.new` → `MasterDBPath` and writes `state.json`.

---

## Dependencies & Consumers

- **Internal dependencies**: [internal/appver](../appver/README.md), [internal/manifestdb](../manifestdb/README.md), [internal/masterdb](../masterdb/README.md), [internal/mdbdiff](../mdbdiff/README.md), [internal/notify](../notify/README.md), [internal/savedata](../savedata/README.md)
- **External dependencies**: *(standard library only)*
- **Consumed by**:
  - [internal/discordbot](../discordbot/README.md) — Reuses `NextAlignedTimeWithOffset`, `DefaultMasterDBPath`, and `DefaultAlignmentOffset`.
  - [cmd/bot/main.go](../../cmd/bot/main.go) — Configures and runs `Service` (`-once` or continuous loop) and reads `LoadState` for `/ping`.
- **Module index**: [internal/README.md](../README.md)

---

## Testing

```bash
go test ./internal/watcher/...
```
