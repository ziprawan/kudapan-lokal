# internal

## Summary

The `internal/` directory houses the 13 private Go packages of the `kudapan_lokal` module (`go 1.27.4`). Together, these packages implement the Uma Musume: Pretty Derby (Global) update watcher, CDN asset manifest indexer, UnityFS asset parser, pre-decrypted bundle cache loader, `master.mdb` SQLite differ, multi-platform app version monitor, and Telegram/Discord notification and webhook services orchestrated by [cmd/bot/main.go](../cmd/bot/main.go).

---

## Module Overview

| Package | Summary | Persistence / External Integration | Internal Dependencies |
|---|---|---|---|
| [appver](./appver/README.md) | Checks published client versions across Windows (Steam), Android (Google Play), and iOS (App Store) | SteamCMD JSON API, Google Play HTML, Apple iTunes Lookup API | *(none)* |
| [bsv](./bsv/README.md) | Streaming reader and reflection struct decoder for Cygames Binary Separated Values (`0xBF 0x11`) manifests | *(pure Go / stdlib only)* | *(none)* |
| [discordbot](./discordbot/README.md) | Discord REST v10 client, slash commands, resource/app broadcasters, and Champions Meeting round scheduler | SQLite `data/discord.db`, Discord REST API v10 | `appver`, `manifestdb`, `mdbdiff`, `watcher`, `webhook` |
| [manifestdb](./manifestdb/README.md) | Unencrypted multi-platform (`Windows`, `Android`, `iOS`) SQLite asset manifest index and game download size calculator | SQLite `data/manifest.db` (schema v2) | `masterdb` |
| [masterdb](./masterdb/README.md) | Resolves `RES-VER` and CDN manifest chains to download, LZ4-decompress, and validate `master.mdb` | Uma Musume API & Akamai CDN | `bsv`, `savedata`, `umaclient` |
| [mdbdiff](./mdbdiff/README.md) | Read-only SQLite differ for `master.mdb` snapshots plus enriched event diffs and Champions Meeting round queries | Read-only `master.mdb` SQLite files | *(none)* |
| [notify](./notify/README.md) | Formats `master.mdb` diffs and app updates into Telegram HTML and sends via Bot API with 4096-rune chunking | Telegram Bot API | `appver`, `mdbdiff` |
| [savedata](./savedata/README.md) | Thread-safe atomic JSON store for client identity and version headers (`APP-VER`, `RES-VER`, `ViewerID`, `UDID`) | JSON `savedata.json` | *(none)* |
| [umabundle](./umabundle/README.md) | Uma Musume `EncryptionKey` AssetBundle XOR decryptor and automatic pre-decrypted bundle cache loader | `DOWNLOAD_BUNDLE_PATH` (`data/en/dat/`), `MANIFEST_DB_PATH` | `umaclient`, `unityfs` |
| [umaclient](./umaclient/README.md) | Uma Musume Global API wire framing, AES-256-CBC/PKCS#7 crypto, salted MD5 SID, MessagePack, HTTP client, `CalHName`, and manifest-name CDN downloader | `api.games.umamusume.com`, Akamai CDN, SQLite `manifest.db` | `savedata` |
| [unityfs](./unityfs/README.md) | Pure-Go, game-agnostic UnityFS container, `SerializedFile`, and TypeTree object parser (`None`, `LZ4`, `LZ4HC`, `LZMA`) | *(pure Go / LZ4 + LZMA)* | *(none)* |
| [watcher](./watcher/README.md) | Coordinates the hourly aligned polling loop, baseline `master.mdb` promotion, `state.json` persistence, and dispatch | JSON `data/state.json`, baseline `data/master.mdb` | `appver`, `manifestdb`, `masterdb`, `mdbdiff`, `notify`, `savedata` |
| [webhook](./webhook/README.md) | HTTP server exposing health checks, Telegram webhooks, and Ed25519-verified Discord HTTP Interactions | HTTP listener (`WEBHOOK_LISTEN_ADDR`) | *(none)* |

---

## Architecture & Dependency Graph

```mermaid
flowchart TD
    Bot["cmd/bot"]
    Watcher["internal/watcher"]
    Webhook["internal/webhook"]
    Discord["internal/discordbot"]
    Notify["internal/notify"]
    MDBDiff["internal/mdbdiff"]
    ManifestDB["internal/manifestdb"]
    MasterDB["internal/masterdb"]
    AppVer["internal/appver"]
    UmaBundle["internal/umabundle"]
    UnityFS["internal/unityfs"]
    UmaClient["internal/umaclient"]
    BSV["internal/bsv"]
    SaveData["internal/savedata"]

    Bot --> Watcher
    Bot --> Webhook
    Bot --> Discord
    Bot --> Notify
    Bot --> MasterDB
    Bot --> ManifestDB
    Bot --> AppVer
    Bot --> UmaClient
    Bot --> SaveData
    Bot --> MDBDiff

    Watcher --> SaveData
    Watcher --> MasterDB
    Watcher --> ManifestDB
    Watcher --> MDBDiff
    Watcher --> Notify
    Watcher --> AppVer

    Discord --> Webhook
    Discord --> Watcher
    Discord --> MDBDiff
    Discord --> ManifestDB
    Discord --> AppVer

    Notify --> MDBDiff
    Notify --> AppVer

    ManifestDB --> MasterDB
    MasterDB --> BSV
    MasterDB --> UmaClient
    MasterDB --> SaveData
    UmaClient --> SaveData
    UmaBundle --> UmaClient
    UmaBundle --> UnityFS
```

---

## Runtime Flows

[cmd/bot/main.go](../cmd/bot/main.go) wires these packages into up to three concurrent background loops:

1. **Hourly Watcher Loop (`watcher.Service`)**: Runs on a whole-hour schedule shifted by a configurable offset (default `60s`, i.e., `:01:00`). Each cycle checks multi-platform app versions via `appver`, polls the latest `RES-VER` through `masterdb` + `umaclient`, downloads new `master.mdb` snapshots to a `.new` staging file, computes diffs via `mdbdiff.DiffFiles`, incrementally syncs/backfills `data/manifest.db` via `manifestdb`, sends Telegram reports via `notify`, triggers `discordbot` broadcast callbacks, and atomically promotes the new baseline `data/master.mdb` and `data/state.json`.
2. **HTTP Webhook Server (`webhook.Server`)**: Serves `GET /api/healthz`, `POST /api/webhook/telegram` (handling `/ping` status replies via `notify.TelegramClient`), and `POST /api/webhook/discord` (verifying Ed25519 signatures and dispatching `/ping`, `/notify-event`, and `/notify-resource` commands registered by `discordbot`).
3. **Discord Event Scheduler (`discordbot.Scheduler`)**: Runs on the same hourly aligned schedule to inspect `champions_round_schedule` milestones in `data/master.mdb` via `mdbdiff` and broadcast active Champions Meeting round starts to guilds registered in `data/discord.db`.

---

## Modules

### Layer 1: Protocol & Storage Foundations

- **[savedata](./savedata/README.md)** — Manages persistent Uma Musume client session metadata (`app_ver`, `res_ver`, `viewer_id`, and canonical UUIDv4 `udid`) in `savedata.json` with thread-safe, atomic writes.
- **[umaclient](./umaclient/README.md)** — Implements the Uma Musume Global API binary request/response envelope, salted MD5 SID derivation, AES-256-CBC/PKCS#7 encryption, MessagePack marshaling, HTTP client, `CalHName` hashing, and manifest-name Windows CDN asset downloader.
- **[bsv](./bsv/README.md)** — Zero-dependency parser, streaming reader, and strict reflection-based struct mapper for Cygames Binary Separated Values (`0xBF 0x11`) manifest payloads.
- **[unityfs](./unityfs/README.md)** — Pure-Go, game-agnostic UnityFS container, `SerializedFile`, and TypeTree object parser with `None`, `LZ4`, `LZ4HC`, and `LZMA` decompression plus lightweight helpers (`AssetBundle`, `TextAsset`, `PPtr`, `StreamingInfo`, `MonoBehaviourHeader`).

### Layer 2: Upstream Ingestion & Indexing

- **[masterdb](./masterdb/README.md)** — Queries `tool/get_pre_download_resource_version`, traverses `root -> platform -> master` CDN manifests using SHA-1/Base32 hashnames (`CalHName`), and downloads/LZ4-decompresses `master.mdb`.
- **[manifestdb](./manifestdb/README.md)** — Maintains an unencrypted SQLite v2 index (`data/manifest.db`) of `Windows`, `Android`, and `iOS` manifests with incremental checkpoint skipping, name/category lookups, and transitive dependency download-size breakdowns.
- **[umabundle](./umabundle/README.md)** — Implements Uma Musume's `EncryptionKey` AssetBundle XOR decryption and an automatic pre-decrypted bundle cache loader (`DOWNLOAD_BUNDLE_PATH`) that downloads missing files via `umaclient` and parses them with `unityfs`.
- **[appver](./appver/README.md)** — Concurrently queries SteamCMD, Google Play HTML, and Apple iTunes Lookup to detect new Umamusume Global client releases and compare numeric semantic versions.

### Layer 3: Diff Analysis & Formatting

- **[mdbdiff](./mdbdiff/README.md)** — Performs read-only table- and row-level diffs between `master.mdb` files, enriches campaign/gacha/scenario/Champions Meeting/story-event diffs with `text_data` lookups, and queries Champions Meeting round milestones.
- **[notify](./notify/README.md)** — Formats `master.mdb` update reports (split into up to three messages) and multi-platform app version alerts into Telegram HTML, delivering them via the Telegram Bot API with 4096-rune newline-aware chunking.

### Layer 4: Orchestration, Webhooks & Discord Integration

- **[watcher](./watcher/README.md)** — Drives the periodic update check loop, seed-DB initialization, store version baseline tracking (plus forward `savedata.json` `app_ver` sync), atomic `master.mdb` promotion, and `data/state.json` persistence.
- **[webhook](./webhook/README.md)** — Provides the HTTP server, 1 MiB body limits, graceful shutdown, constant-time Telegram secret verification, and Ed25519-authenticated Discord HTTP Interactions router.
- **[discordbot](./discordbot/README.md)** — Implements Discord guild/cursor SQLite persistence (`data/discord.db`), REST API v10 command syncing and permission verification, `/ping`/`/notify-event`/`/notify-resource` handlers, resource/app broadcasters, and the Champions Meeting round scheduler.

---

## Testing

Run all offline unit tests across `internal/`:

```bash
go test ./internal/...
```

Live integration tests against real upstream endpoints (Uma Musume API/CDN and app storefronts) are skipped by default and can be enabled with `UMA_LIVE_TEST=1` in [appver](./appver/README.md), [masterdb](./masterdb/README.md), and [umaclient](./umaclient/README.md):

```bash
UMA_LIVE_TEST=1 go test -v ./internal/appver/... ./internal/masterdb/... ./internal/umaclient/... -run TestLive
```
