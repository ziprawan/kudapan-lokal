# internal/umabundle

## Summary

`internal/umabundle` implements Uma Musume: Pretty Derby's `EncryptionKey`-based AssetBundle XOR decryption and provides an automatic local cache + CDN download-if-missing `Loader` backed by `MANIFEST_DB_PATH` and `DOWNLOAD_BUNDLE_PATH` that stores **pre-decrypted** UnityFS bundles on disk and parses them via [internal/unityfs](../unityfs/README.md).

---

## Responsibilities

- Derive the 88-byte repeating AssetBundle XOR key from a manifest row's `encryption_key_windows` (`uint64`) and Uma Musume's 11-byte base key (`ABKey`).
- Decrypt encrypted AssetBundle byte buffers, files, `io.Reader` streams, and `io.ReaderAt` random-access sources (preserving bytes `[0, 256)` verbatim and XORing bytes `[256, ∞)` with `derivedKey[absOffset % len(derivedKey)]`).
- Resolve asset names against `MANIFEST_DB_PATH` (`manifest_entries`), check `<DOWNLOAD_BUNDLE_PATH>/<hash[:2]>/<hash>` for an existing pre-decrypted file matching `length_windows`, download & decrypt missing bundles atomically via [internal/umaclient](../umaclient/README.md), and parse them via [internal/unityfs](../unityfs/README.md).

---

## Files

| File | Role |
|---|---|
| [decrypt.go](./decrypt.go) | `HeaderPlaintextSize`, `DefaultBaseKey`, `DeriveKey`, `Decrypt`/`DecryptInPlace`/`DecryptFile`, `NewReader`, `NewReaderAt` |
| [loader.go](./loader.go) | `Loader`, `LoaderOption`s, `AssetDownloader` interface, `EnsureFile`, `ReadBytes`, `LoadBundle`, and env-backed defaults |
| [decrypt_test.go](./decrypt_test.go) | Unit tests for key expansion (including high-bit `uint64`), 256-byte prefix preservation, wraparound, and streaming readers |
| [loader_test.go](./loader_test.go) | End-to-end tests with synthetic encrypted UnityFS bundles, mock CDN, pre-decrypted disk cache hits, and `unityfs.Parse` |
| [live_test.go](./live_test.go) | Opt-in live test (`UMA_LIVE_TEST=1`) downloading, decrypting, and parsing a real Windows AssetBundle from `data/manifest.db` |

---

## Core Types & API

### Decryption (`decrypt.go`)
- `HeaderPlaintextSize = 256`
- `DefaultBaseKey() []byte` — Fresh copy of `{0x53, 0x2B, 0x46, 0x31, 0xE4, 0xA7, 0xB9, 0x47, 0x3E, 0x7C, 0xFB}`.
- `DeriveKey(encryptionKey uint64) []byte` / `DeriveKeyWithBase(encryptionKey uint64, baseKey []byte) ([]byte, error)` — Returns `nil` when `encryptionKey == 0`.
- Buffer helpers: `Decrypt`, `DecryptWithBase`, `DecryptInPlace`, `DecryptInPlaceWithBase`, `DecryptFile`.
- Streaming wrappers: `NewReader` / `NewReaderWithBase` (`io.Reader`), `NewReaderAt` / `NewReaderAtWithBase` (`io.ReaderAt`).

### Pre-Decrypted Cache Loader (`loader.go`)
- Env vars & defaults:
  - `DOWNLOAD_BUNDLE_PATH` -> default `data/en/dat`
  - `MANIFEST_DB_PATH` -> default `data/manifest.db`
- `ErrCacheMiss` — Returned when the file is missing and `WithAutoDownload(false)` is set.
- `NewLoader(opts ...LoaderOption) *Loader` with `WithBundleDir`, `WithManifestDBPath`, `WithDownloader`, `WithBaseKey`, `WithAutoDownload`, `WithUnityFSOptions`.
- Methods: `LocalPath(hashName)`, `Resolve(ctx, name)`, `EnsureFile(ctx, name)`, `ReadBytes(ctx, name)`, `LoadBundle(ctx, name, opts...)`.
- Convenience functions using default env config: `EnsureFile`, `ReadBytes`, `LoadBundle`.

> [!NOTE]
> `Loader` stores **pre-decrypted** files at `<DOWNLOAD_BUNDLE_PATH>/<hash[:2]>/<hash>` so cache hits require zero re-decryption and cached files can be opened directly by `unityfs.ParseFile`, UnityPy, or AssetStudio. Do **not** point `DOWNLOAD_BUNDLE_PATH` at a live Uma Musume game client's encrypted `dat/` folder; use `DecryptFile` or `NewReader` to read raw game-client files directly.

---

## Dependencies & Consumers

- **Internal dependencies**: [internal/umaclient](../umaclient/README.md), [internal/unityfs](../unityfs/README.md)
- **External dependencies**: *(none directly)*
- **Module index**: [internal/README.md](../README.md)

---

## Testing

```bash
go test -v -race ./internal/umabundle/...
```

Opt-in live CDN test:

```bash
UMA_LIVE_TEST=1 go test -v ./internal/umabundle/... -run TestLive
```
