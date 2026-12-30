# internal

## Summary

The `internal/` directory houses the 17 private Go packages of the `kudapan_lokal` module. Together, these packages implement the multi-server (**Global `en` + Japan `jp`**) Uma Musume: Pretty Derby update watcher, CDN asset manifest indexer, UnityFS asset parser, pre-decrypted bundle cache loader, `master.mdb` SQLite differ, multi-platform app storefront monitor, and dynamic Telegram/Discord subscription and webhook services orchestrated by [cmd/bot/main.go](../cmd/bot/main.go).

---

## Module Overview

| Package | Summary | Persistence / External Integration | Internal Dependencies |
|---|---|---|---|
| [server](./server/README.md) | Canonical server IDs (`en`, `jp`), display labels/tags, and `${DATA_PATH}` layout resolver | *(pure Go / stdlib only)* | *(none)* |
| [appdb](./appdb/README.md) | Unified SQLite store (`app.db`) for multi-server Discord guilds, event cursors, and Telegram subscriptions with legacy `discord.db` v1→v2 upgrade | SQLite `${DATA_PATH}/app.db` (WAL) | `server` |
| [savedata](./savedata/README.md) | Unified mutex-guarded atomic JSON store (`${DATA_PATH}/state.json`) merging per-server client identity (`app_ver`, `res_ver`, `viewer_id`, `udid`) and watcher baselines | JSON `${DATA_PATH}/state.json` | `server` |
| [umaclient](./umaclient/README.md) | Global AES-256-CBC/PKCS#7 client, JP Coneshell `0x74` (`BOUNDARY`) X25519/AES-256-CTR/AES-128-GCM client, shared `Caller` interface, `CalHName`, and CDN downloader | `api.games.umamusume.com`, `api.games.umamusume.jp`, Akamai CDN | `savedata`, `server` |
| [bsv](./bsv/README.md) | Streaming reader and reflection struct decoder for Cygames Binary Separated Values (`0xBF 0x11`) manifests | *(pure Go / stdlib only)* | *(none)* |
| [unityfs](./unityfs/README.md) | Pure-Go, game-agnostic UnityFS container, `SerializedFile`, and TypeTree object parser (`None`, `LZ4`, `LZ4HC`, `LZMA`) | *(pure Go / LZ4 + LZMA)* | *(none)* |
| [fstree](./fstree/README.md) | Immutable, 4-slab arena-packed read-only directory tree for write-once initialization, fast sorted listings, and `io/fs.ReadDirFS`/`StatFS` support | *(pure Go / stdlib only)* | *(none)* |
| [masterdb](./masterdb/README.md) | Resolves EN & JP `RES-VER` (including JP big-endian VLQ + 8B checksum hashed root manifests) and downloads/validates `master.mdb` | Uma Musume EN/JP APIs & Akamai CDN | `bsv`, `savedata`, `server`, `umaclient` |
| [manifestdb](./manifestdb/README.md) | Unencrypted multi-platform (`Windows`, `Android`, `iOS`) SQLite asset manifest index, read-only directory tree loader, and game download size calculator | SQLite `${DATA_PATH}/{en,jp}/manifest.db` | `fstree`, `masterdb` |
| [umabundle](./umabundle/README.md) | Uma Musume `EncryptionKey` AssetBundle XOR decryptor and automatic pre-decrypted bundle cache loader | `${DATA_PATH}/{en,jp}/dat`, `manifest.db` | `server`, `umaclient`, `unityfs` |
| [appver](./appver/README.md) | Checks published EN and JP client versions across Windows (Steam), Android (Google Play), and iOS (App Store) | SteamCMD JSON API, Google Play HTML, Apple iTunes Lookup API | `server` |
| [mdbdiff](./mdbdiff/README.md) | Read-only SQLite differ for `master.mdb` snapshots plus enriched event diffs and Champions Meeting round queries | Read-only `master.mdb` SQLite files | *(none)* |
| [notify](./notify/README.md) | Formats server-tagged (`[EN]`/`[JP]`) `master.mdb` diffs and app updates into Telegram HTML and calls Telegram Bot API (`sendMessage`, `setMyCommands`, `getChatMember`) | Telegram Bot API | `appver`, `mdbdiff`, `server` |
| [watcher](./watcher/README.md) | Coordinates per-server hourly aligned polling loops, storefront version tracking (auto-sync EN `app_ver`, pinned `.env` JP `APP-VER`), and atomic `master.mdb`/`state.json` promotion | `${DATA_PATH}/state.json`, `${DATA_PATH}/{en,jp}/master.mdb` | `appver`, `manifestdb`, `masterdb`, `mdbdiff`, `notify`, `savedata`, `server` |
| [webhook](./webhook/README.md) | HTTP server exposing health checks, Telegram webhooks, and Ed25519-verified Discord HTTP Interactions | HTTP listener (`WEBHOOK_LISTEN_ADDR`) | *(none)* |
| [telegrambot](./telegrambot/README.md) | Dynamic Telegram slash commands (`/ping`, `/follow`, `/unfollow`, `/following`, `/help`) with group-admin checks and per-server chat broadcasting | `app.db`, Telegram Bot API | `appdb`, `notify`, `server`, `webhook` |
| [discordbot](./discordbot/README.md) | Multi-server Discord REST v10 client, `/ping`/`/notify-event`/`/notify-resource` (`server` choice), resource/app broadcasters, and per-server Champions Meeting schedulers | `app.db`, Discord REST API v10 | `appdb`, `appver`, `manifestdb`, `mdbdiff`, `server`, `watcher`, `webhook` |

---

## Testing

Run offline unit tests across `internal/` and `cmd/`:

```bash
go test ./internal/... ./cmd/bot/... ./cmd/downloader/...
```
