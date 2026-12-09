# internal/umaclient

## Summary

`internal/umaclient` implements the Uma Musume: Pretty Derby (Global) API wire protocol, cryptography, MessagePack marshaling, and HTTP POST client. Backed by `savedata.Store`, it encodes encrypted request envelopes with exact-cased Unity HTTP headers and decrypts server responses into raw MessagePack bytes, maps, or typed Go structs.

---

## Responsibilities

- Derive salted MD5 `SID` digests and UDID-based AES-256-CBC initialization vectors.
- Encrypt and decrypt MessagePack request/response bodies with PKCS#7 padding and trailing 32-byte AES keys.
- Serialize and parse the binary in-game request header (`Prefix || SID || UDID || ResponseKey [|| AuthKey]`) and Base64 wire packet.
- Execute HTTP POST calls against `api.games.umamusume.com/umamusume/<function>` with exact-cased Unity headers and bounded response reads.

---

## Files

| File | Role |
|---|---|
| [client.go](./client.go) | `Client`, functional `Option`/`RequestOption` types, HTTP execution with exact header casing, and `Call`/`CallInto`/`CallRaw` |
| [hash.go](./hash.go) | `CalHName` and `CalHNameBytes` CDN resource hashname derivation (`Base32NoPad(SHA-1(...))`) |
| [downloader.go](./downloader.go) | `AssetDownloader`, 41-category `AssetEndpoint`/`BuildAssetURL` table, read-only SQLite `ResolveAsset`, and `DownloadByName`/`DownloadByNameToFile` |
| [crypto.go](./crypto.go) | Salted MD5 (`MD5Game`, `ComputeInitialSID`), `DeriveIV`, AES-256-CBC + PKCS#7 `EncryptBody` and `DecryptBody` |
| [packet.go](./packet.go) | Binary header framing (`HeaderParams`, `BuildHeader`, `ParseHeader`), `EncodePayloadMap`, `EncodeRequest`, and `DecodeResponse*` helpers |
| [client_test.go](./client_test.go) | Unit tests for HTTP client headers, options, error handling, and round-trip calls |
| [downloader_test.go](./downloader_test.go) | Unit tests for `CalHName`, endpoint mapping, URL formatting, SQLite manifest lookup, and CDN asset downloads |
| [crypto_test.go](./crypto_test.go) | Unit tests for SID hashing, IV derivation, PKCS#7 padding, and AES-256-CBC encryption/decryption |
| [packet_test.go](./packet_test.go) | Unit tests for binary header layout and Base64 packet encoding/decoding |
| [live_test.go](./live_test.go) | Opt-in live API test (`UMA_LIVE_TEST=1`) calling `tool/get_pre_download_resource_version` |

---

## Core Types & API

### Client (`client.go`)
- Defaults:
  - `DefaultBaseURL = "https://api.games.umamusume.com/umamusume"`
  - `DefaultUserAgent = "UnityPlayer/2022.3.62f2 (UnityWebRequest/1.0, libcurl/8.10.1-DEV)"`
  - `DefaultUnityVersion = "2022.3.62f2"`
  - `DefaultDevice = "4"`, `DefaultDeviceSubType = "1"`
  - `ContentTypeMsgPack = "application/x-msgpack"`
- `New(store *savedata.Store, opts ...Option) (*Client, error)`
- Client `Option`s: `WithBaseURL`, `WithHTTPClient`, `WithUserAgent`, `WithUnityVersion`, `WithDevice`.
- Per-call `RequestOption`s: `WithAuthKey([]byte)`, `WithSIDOverride([16]byte)`.
- Methods:
  - `Call(ctx, function, payload, reqOpts...) (map[string]any, error)`
  - `CallInto(ctx, function, payload, dst, reqOpts...) error`
  - `CallRaw(ctx, function, payload, reqOpts...) ([]byte, error)`

### Crypto (`crypto.go`)
- Constants: `Salt = "co!=Y;(UQCGxJ_n82"`, `AESKeySize = 32`.
- Functions: `MD5Game`, `ComputeInitialSID`, `DeriveIV`, `EncryptBody`, `DecryptBody`.

### Packet Framing (`packet.go`)
- Constants & vars: `PrefixSize = 52`, `MinHeaderSize = 116`, `DefaultPrefix` (`[52]byte`).
- `HeaderParams` — Binary header struct (`Prefix`, `SID`, `UDID`, `ResponseKey`, optional `AuthKey`).
- Functions: `BuildHeader`, `ParseHeader`, `EncodePayloadMap`, `EncodeRequest`, `DecodeResponseRaw`, `DecodeResponseMap`, `DecodeResponseInto`.

### CDN Hashname & Manifest Asset Downloader (`hash.go`, `downloader.go`)
- Constants: `DefaultResourceURL = "https://assets-umamusume-en.akamaized.net/dl/vertical"`, `DefaultManifestDBPath = "data/manifest.db"`, `EnvManifestDBPath = "MANIFEST_DB_PATH"`.
- Errors: `ErrAssetNotFound`, `ErrUnknownManifestType`, `ErrWindowsAssetMissing`.
- Hash helpers: `CalHName(checksum, length int64, name string) string`, `CalHNameBytes`.
- Endpoint helpers: `AssetEndpoint(manifestType string) (string, bool)`, `BuildAssetURL(resourceURL, manifestType, hashName string) (string, error)`.
- `ManifestAsset` (`Name`, `ManifestType`, `Length`, `Checksum`, `EncryptionKey`, `HashName`, `URL`).
- `AssetDownloader`: `NewAssetDownloader(opts...)` with `WithResourceURL`, `WithManifestDBPath`, `WithDownloadHTTPClient`, `WithDownloadUserAgent`, `WithAssetEndpointOverrides`, `WithMaxDownloadBytes`.
- Methods: `ResolveAsset(ctx, name)`, `DownloadAsset(ctx, asset)`, `DownloadAssetToFile(ctx, asset, dstPath)`, `DownloadByName(ctx, name)`, `DownloadByNameToFile(ctx, name, dstPath)`.

---

## Protocol & Cryptography Details

- **SID & IV Derivation**:
  - `SID = MD5(ViewerID + hyphenatedUDID + Salt)` (16 raw bytes in the binary header; lowercase hex in the `SID` HTTP header).
  - `IV` = first 16 ASCII hex characters of the hyphen-stripped canonical `UDID`.
- **Binary Header Layout (`>= 116` bytes)**:
  ```text
  Prefix (52 B) || SID (16 B) || UDID (16 B) || ResponseKey (32 B) [|| AuthKey (optional)]
  ```
- **Request Envelope**:
  ```text
  base64( uint32LE(len(header)) || header || AES256-CBC(PKCS7(uint32LE(len(msgpack)) || msgpack), key32, iv) || key32 )
  ```
  - Root MessagePack payloads must be a map (`nil` encodes as an empty map `{}`).
  - If `ResponseKey` or `bodyKey` is omitted, random 32-byte keys are generated via `crypto/rand`.
- **Response Decoding**:
  - Responses are capped at 64 MiB (`maxResponseBytes`), Base64-decoded, split into `ciphertext || trailingKey32`, decrypted with AES-256-CBC using the UDID-derived IV, and PKCS#7-unpadded.
  - Accepts both 4-byte little-endian length-prefixed MessagePack and direct MessagePack map payloads.
- **Exact HTTP Headers**: `doCall` assigns directly into `req.Header` (bypassing Go's canonicalization) so keys are transmitted verbatim: `User-Agent`, `SID`, `APP-VER`, `RES-VER`, `Content-Type`, `ViewerID`, `Device`, `Device-SubType`, and `X-Unity-Version`.

---

## Dependencies & Consumers

- **Internal dependencies**: [internal/savedata](../savedata/README.md)
- **External dependencies**: `github.com/google/uuid`, `github.com/vmihailenco/msgpack/v5`, `modernc.org/sqlite`
- **Consumed by**:
  - [internal/masterdb](../masterdb/README.md) — Calls `tool/get_pre_download_resource_version` and forwards `CalHName`.
  - [internal/umabundle](../umabundle/README.md) — Resolves Windows manifest entries and downloads raw bundles via `AssetDownloader`.
  - [cmd/bot/main.go](../../cmd/bot/main.go) — Initializes the API client at startup.
- **Module index**: [internal/README.md](../README.md)

---

## Testing

Run unit tests:

```bash
go test ./internal/umaclient/...
```

Run the live API test against `api.games.umamusume.com`:

```bash
UMA_LIVE_TEST=1 go test -v ./internal/umaclient/... -run TestLive
```
