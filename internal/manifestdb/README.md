# internal/manifestdb

## Summary

`internal/manifestdb` maintains an unencrypted local SQLite index (`data/manifest.db`, schema v2) of Uma Musume asset manifests across `Windows`, `Android`, and `iOS`. It performs incremental, checkpoint-aware synchronization against the CDN and calculates per-platform game download size summaries (`First-time`, `Full`, `Remaining`, and `All`) using `AssetBundleGroup` bitflags and transitive dependency expansion.

---

## Responsibilities

- Store unified multi-platform asset manifest entries (`Windows`, `Android`, `iOS`) in a single SQLite database.
- Skip unchanged `(platform, manifest_type)` category manifests via checkpoints and deduplicate identical sub-manifest hashes across platforms before fetching.
- Perform all CDN network fetches concurrently prior to opening the SQLite database read-write so network errors never leave partial writes on disk.
- Migrate legacy v1 single-platform databases to the v2 multi-platform schema automatically inside a single transaction.
- Recompute and persist per-category (`manifest_type_sizes`) and download-tier (`download_size_summary`) byte/file totals, with local zero-network backfill support.

---

## Files

| File | Role |
|---|---|
| [store.go](./store.go) | Schema v2 DDL, `Store` lifecycle & queries (`Open`, `ResourceVersion`, `ListCheckpoints`, `ListByManifestType`, `GetEntry`, `GetEntryByName`, `CountEntries`), and `NeedsSync` |
| [sync.go](./sync.go) | `ManifestSource` interface, concurrent `Syncer`, incremental checkpoint diffing, v1→v2 migration, dependency precedence reconciliation, and batched writes |
| [size.go](./size.go) | `AssetBundleGroup` bitflags, transitive dependency graph traversal, `RecomputeSizeBreakdown`, `EnsureSizeBreakdown`, `ReadDownloadSummary`, and size/count formatters |
| [tree.go](./tree.go) | Read-only `*fstree.Dir` directory tree builders (`LoadTree`, `(*Store).BuildTree`, `BuildTreeFromEntries`) with optional `platform` and `manifest_type` filters |
| [manifestdb_test.go](./manifestdb_test.go) | Unit tests for sync creation, incremental updates, v1→v2 migration, size calculations, and read-only queries |
| [tree_test.go](./tree_test.go) | Unit tests for manifest tree loading, platform/manifest-type filtering, `GetEntryByName` round-trips, and `testing/fstest.TestFS` compliance |

---

## Core Types & API

### Store & Queries (`store.go`)
- Constants & vars: `DefaultDBPath = "data/manifest.db"`, `PlatformWindows`, `PlatformAndroid`, `PlatformIOS`, `SupportedPlatforms = ["Windows", "Android", "iOS"]`.
- Models: `PlatformAsset` (`BundleGroup`, `Length`, `Checksum`, `AssetKind`, `EncryptionKey`), `Entry` (`Name`, `ManifestType`, `Dependencies`, `Windows`/`Android`/`IOS`, `Platform(string)`), `CheckpointKey`, `Checkpoint`.
- `Store`: `Open(dbPath)`, `Close()`, `ResourceVersion(ctx)`, `SchemaVersion(ctx)`, `ListCheckpoints(ctx)`, `ListByManifestType(ctx, manifestType)`, `GetEntry(ctx, manifestType, name)`, `GetEntryByName(ctx, name)`, `CountEntries(ctx)`.
- `NeedsSync(dbPath, targetResVer) (bool, error)` — Read-only check returning `true` if the DB is missing, empty, older than schema v2, or on a different `resource_version`.

### Syncer (`sync.go`)
- `ManifestSource` interface (`FetchPlatformManifests`, `FetchSubManifest`) — satisfied by `*masterdb.Receiver`.
- `SyncResult` — Reports `ResourceVersion`, `Created`, `Migrated`, `FetchedManifests`, `SkippedManifests`, `Added`, `Updated`, `Deleted`, and `SizeBreakdown`.
- `SyncOption`: `WithLogger`, `WithConcurrency` (default `6`), `WithClock`.
- `NewSyncer(src, opts...)`, `Sync(ctx, dbPath, rv, src, opts...)`, `(*Syncer).Sync`, `(*Syncer).NeedsSync`, `(*Syncer).EnsureSizeBreakdown`.

### Download Size Breakdown (`size.go`)
- `AssetBundleGroup` bitflags: `GroupDeleteOnLogin` (`1<<0`), `GroupDownloadLogin` (`1<<1`), `GroupTutorial` (`1<<2`), `GroupHomeLogin` (`1<<3`), `GroupRequiredTutorialStart` (`1<<4`), `GroupDelayRelease` (`1<<5`), `GroupRealFanfare` (`1<<6`), `GroupWithRealFanfare` (`1<<7`), `GroupDataManagementTarget` (`1<<8`), `GroupDeleteOnLoginWithCondition*` (`1<<16..20`), and `GroupExcludedFromDownload = GroupDeleteOnLogin | GroupDelayRelease`.
- Summary category keys: `CategoryFirstTimeDownload`, `CategoryFullDownload`, `CategoryFullDownloadRemaining`, `CategoryAllEntries`.
- Models: `TypeSize`, `DownloadSummary`, `SizeBreakdown`.
- Functions/Methods: `(*Store).RecomputeSizeBreakdown`, `(*Store).ListTypeSizes`, `(*Store).ListDownloadSummary`, `ReadDownloadSummary(dbPath)` (read-only, with legacy v1 fallback as `Windows`), `EnsureSizeBreakdown(ctx, dbPath)`, `FindSummary`, `FindSummaryForPlatform`, `FormatBinarySize`, `FormatCount`.

### Manifest Directory Tree (`tree.go`)
- `TreeOption`: `WithTreePlatform(platform)` (filters to entries present on `Windows`, `Android`, or `iOS`), `WithTreeManifestTypes(types...)` (filters to specific `manifest_type` categories).
- `LoadTree(ctx, dbPath, opts...) (*fstree.Dir, error)` — Opens `dbPath` strictly read-only (`mode=ro`, returning an error without creating a file if missing) and streams manifest `name` keys using covering-index queries directly into an immutable `*fstree.Dir`.
- `(*Store).BuildTree(ctx, opts...) (*fstree.Dir, error)` — Builds an immutable `*fstree.Dir` from an already-open `*Store`.
- `BuildTreeFromEntries(entries, opts...) (*fstree.Dir, error)` — Builds an immutable `*fstree.Dir` from an in-memory `[]Entry` slice with the same filter options.
- Tree nodes store basenames only; reconstruct a manifest key with `dir.FilePath(name)` and resolve full entry metadata via `(*Store).GetEntryByName`.

---

## Schema, Sync & Size Calculation Details

### SQLite v2 Schema (`data/manifest.db`)
Opened with `MaxOpenConns(1)`, `PRAGMA busy_timeout = 5000`, `PRAGMA journal_mode = WAL`, and `PRAGMA synchronous = NORMAL`.

| Table | Primary Key | Purpose |
|---|---|---|
| `manifest_meta` | `key` | Stores `schema_version` (`"2"`), `resource_version`, and `updated_at` (Unix seconds) |
| `manifest_checkpoints` | `(platform, manifest_type)` | Stores 3-column `(length, checksum)` pointers to skip unchanged categories |
| `manifest_entries` | `(manifest_type, name)` | Asset rows with shared `dependencies` and 5 per-platform columns each for Windows, Android, and iOS; indexed via `idx_manifest_entries_name` |
| `manifest_type_sizes` | `(platform, manifest_type)` | File and byte totals across total, first-time, and full download subsets |
| `download_size_summary` | `(platform, category)` | Top-level download tier summary rows per platform |

### Incremental Sync & Reconciliation
1. Fetches `root -> platform` manifests for all `SupportedPlatforms` before touching the DB file.
2. Inspects any existing DB in read-only mode to load `schema_version`, `resource_version`, and v2 checkpoints.
3. Deduplicates changed sub-manifest hashes across platforms (`masterdb.CalHName`) and fetches them concurrently (default 6 workers, cancelling on first error).
4. Inside a single SQLite transaction: migrates v1 tables if needed, reconciles added/updated/deleted rows per affected `manifest_type` (batch-inserting 400 rows per statement; shared `dependencies` resolved with `Windows -> Android -> iOS` precedence), recomputes size tables, and updates `manifest_meta`.

### Download Tier Calculation
For each platform independently:
- **`full_download`**: All assets present on the platform whose `bundle_group & GroupExcludedFromDownload == 0` (excluding `DeleteOnLogin` and `DelayRelease`).
- **`first_time_download`**: Active assets seeded from `GroupDownloadLogin` or `manifest_type == "master"`, expanded transitively along `;`-delimited `dependencies`.
- **`full_download_remaining`**: `full_download - first_time_download`.
- **`all_entries`**: Every asset entry present on the platform, including excluded flags.

---

## Dependencies & Consumers

- **Internal dependencies**: [internal/fstree](../fstree/README.md), [internal/masterdb](../masterdb/README.md)
- **External dependencies**: `modernc.org/sqlite`
- **Consumed by**:
  - [internal/watcher](../watcher/README.md) — Triggers `NeedsSync`/`Sync` and `EnsureSizeBreakdown` during hourly checks.
  - [internal/discordbot](../discordbot/README.md) — Displays per-platform game sizes in `/ping` (`BotStatus.DownloadSizes`).
  - [cmd/bot/main.go](../../cmd/bot/main.go) — Constructs `Syncer` and reads `ReadDownloadSummary` for Telegram/Discord `/ping`.
- **Module index**: [internal/README.md](../README.md)

---

## Testing

```bash
go test ./internal/manifestdb/...
```
