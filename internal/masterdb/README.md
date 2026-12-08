# internal/masterdb

## Summary

`internal/masterdb` resolves the latest Uma Musume `RES-VER` via the game API, traverses the CDN asset manifest chain (`root -> platform -> master`), and downloads, LZ4-decompresses, validates, and atomically writes `master.mdb`. It also exposes reusable manifest fetching, decoding, and CDN hashname computation (`CalHName`) used by `internal/manifestdb`.

---

## Responsibilities

- Query `tool/get_pre_download_resource_version` to fetch the latest `RES-VER` and CDN base URL, persisting `RES-VER` updates back to `savedata.Store`.
- Compute CDN resource hashnames (`CalHName`) from `(checksum, length, name)` using SHA-1 and unpadded Base32.
- Download and decompress raw BSV or LZ4-frame-compressed manifests (`root`, per-platform, and category sub-manifests) and decode 0-, 3-, 6-, and 7-column schemas.
- Stream-decompress `master.mdb.lz4`, verify the `SQLite format 3\x00` header, and atomically write the database to disk.

---

## Files

| File | Role |
|---|---|
| [receiver.go](./receiver.go) | `Receiver`, `Option` constructors, `RES-VER` polling, manifest traversal/fetching, `DecodeManifest`, and `DownloadMaster*` |
| [hash.go](./hash.go) | `CalHName` and `CalHNameBytes` CDN hashname computation (`Base32NoPad(SHA-1(...))`) |
| [lz4.go](./lz4.go) | `DecompressMaybeLZ4` manifest decompression and atomic SQLite stream decompression (`decompressSQLiteAtomic`) |
| [receiver_test.go](./receiver_test.go) | Unit tests for hashname derivation, LZ4/BSV decompression, manifest decoding, and mock CDN download flows |
| [live_test.go](./live_test.go) | Opt-in live test (`UMA_LIVE_TEST=1`) resolving and downloading a real `master.mdb` from the Uma Musume CDN |

---

## Core Types & API

### Defaults (`receiver.go`)
- `DefaultCDNBaseURL = "https://assets-umamusume-en.akamaized.net/dl/vertical/"`
- `DefaultPlatform = "Windows"`
- `DefaultOutputPath = "master.mdb"`
- `DefaultDevice = 4`

### Data Models
- `ResourceVersionInfo` — `ResourceVersion`, `CDNBaseURL`.
- `MasterInfo` — Resolved download metadata (`ResourceVersion`, `CDNBaseURL`, `Platform`, `HashName`, `URL`, `CompressedSize`, `Checksum`).
- `ManifestEntry` — Unified row representation across 3-, 6-, and 7-column BSV manifests (`Name`, `Dependencies`, `BundleGroup`, `AssetKind`, `Length`, `Checksum`, `EncryptionKey`).

### Receiver & Helpers
- `New(store *savedata.Store, client *umaclient.Client, opts ...Option) (*Receiver, error)` — Creates a default `umaclient.Client` if `client` is nil.
- `Option`s: `WithLogger`, `WithCDNBaseURL`, `WithHTTPClient`, `WithPlatform`, `WithDevice`.
- Methods:
  - `CheckResourceVersion(ctx) (*ResourceVersionInfo, error)`
  - `FetchPlatformManifests(ctx, rv, platforms) (map[string][]ManifestEntry, error)`
  - `FetchWindowsManifest(ctx, rv) ([]ManifestEntry, error)`
  - `FetchSubManifest(ctx, cdnBase, hashName) ([]ManifestEntry, error)`
  - `ResolveManifest(ctx, rv) (*MasterInfo, error)`
  - `ResolveMaster(ctx) (*MasterInfo, error)` / `ResolveMasterURL(ctx) (string, error)`
  - `DownloadMaster(ctx, dstPath) (*MasterInfo, error)` / `DownloadMasterInfo(ctx, info, dstPath) error`
- Standalone functions: `DecodeManifest(bsvData []byte)`, `CalHName(checksum, length int64, name string)`, `CalHNameBytes(checksum, length int64, name []byte)`, `DecompressMaybeLZ4(data []byte)`.

---

## Manifest Resolution & Decompression Details

### Resolution Chain
1. `POST tool/get_pre_download_resource_version` with `viewer_id` and `device` -> returns `resource_version` and `server_list.resource_server` (persists new `RES-VER` to `savedata.Store`).
2. `GET <cdn><res_ver>/manifests/manifestdat/root.manifest.bsv` -> locates platform entry (default `"Windows"`, case-insensitive fallback).
3. `GET <cdn>resources/Manifest/<hash[:2]>/<hash>` -> downloads platform pointer manifest and locates `"master"`.
4. `GET <cdn>resources/Manifest/<hash[:2]>/<hash>` -> downloads `master` category manifest and locates `"master.mdb.lz4"`.
5. `GET <cdn>resources/Generic/<hash[:2]>/<hash>` -> downloads `master.mdb.lz4`.

### CDN Hashname (`CalHName`)
Computes uppercase unpadded Base32 of:
```text
SHA-1( bigEndian(uint64(checksum)) || bigEndian(uint64(length)) || []byte(name) )
```
Signed `int64` inputs preserve exact 64-bit two's-complement bit representation.

### Decompression & Atomic Writes
- `DecompressMaybeLZ4` returns payloads starting with BSV magic (`0xBF 0x11`) as-is, or decompresses LZ4 frames (`0x04 0x22 0x4D 0x18`) up to 256 MiB.
- `DecodeManifest` uses `bsv.NewReader` + `NextInto` and accepts 0-row manifests as well as 3-column pointer, 6-column asset, and 7-column asset (with `EncryptionKey`) layouts.
- `decompressSQLiteAtomic` peeks the first 16 bytes (transparently handling raw SQLite or LZ4-compressed streams), verifies `"SQLite format 3\x00"`, writes to a temp file (`.master-*.tmp`), chmods `0o644`, and atomically renames into place.

---

## Dependencies & Consumers

- **Internal dependencies**: [internal/bsv](../bsv/README.md), [internal/savedata](../savedata/README.md), [internal/umaclient](../umaclient/README.md)
- **External dependencies**: `github.com/pierrec/lz4/v4`
- **Consumed by**:
  - [internal/manifestdb](../manifestdb/README.md) — Uses `CalHName`, `ManifestEntry`, `ResourceVersionInfo`, and `Receiver` (via `ManifestSource`).
  - [internal/watcher](../watcher/README.md) — Polls `RES-VER` and downloads `master.mdb` via `MasterFetcher`.
  - [cmd/bot/main.go](../../cmd/bot/main.go) — Instantiates `Receiver` at startup.
- **Module index**: [internal/README.md](../README.md)

---

## Testing

Run unit tests:

```bash
go test ./internal/masterdb/...
```

Run the live CDN resolution and download test:

```bash
UMA_LIVE_TEST=1 go test -v ./internal/masterdb/... -run TestLive
```
