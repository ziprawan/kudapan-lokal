# internal/savedata

## Summary

`internal/savedata` manages persistent Uma Musume client session identity and version metadata (`app_ver`, `res_ver`, `viewer_id`, and `udid`) backed by `savedata.json`. It provides thread-safe reads and atomic, validated updates so HTTP API calls and background watchers share a consistent client identity across restarts.

---

## Responsibilities

- Load `savedata.json` on startup or initialize it with sensible defaults and a freshly generated UUIDv4 `UDID` when absent.
- Normalize and validate stored metadata (such as canonical UUID formatting) before persisting or committing in-memory updates.
- Persist updates atomically via temporary file, restrictive permissions (`0o600`), and rename so partial writes cannot corrupt the file.
- Provide concurrent read/write access via an internal `sync.RWMutex`.

---

## Files

| File | Role |
|---|---|
| [savedata.go](./savedata.go) | `Data` model, default constants, thread-safe `Store`, UUIDv4 initialization/validation, and atomic JSON persistence |
| [savedata_test.go](./savedata_test.go) | Unit tests for initialization, defaults, UUID canonicalization, atomic updates, and validation failures |

---

## Core Types & API

### Constants
- `DefaultFilePath = "savedata.json"`
- `DefaultAppVer = "1.36.0"`
- `DefaultResVer = "10008810"`
- `DefaultViewerID = "0"`

### Types & Methods
- `Data` — JSON-serialized metadata struct (`AppVer`, `ResVer`, `ViewerID`, `UDID`).
- `Store` — Thread-safe wrapper around `Data` and its backing file path:
  - `LoadOrInit(path string) (*Store, error)` — Reads `path` (defaulting to `DefaultFilePath`), backfills missing fields or generates a new UUIDv4 `UDID`, persists any changes atomically, and returns a `Store`.
  - `(*Store).Path() string` — Returns the backing file path.
  - `(*Store).Data() Data` — Returns a thread-safe snapshot copy of the stored metadata.
  - `(*Store).Save() error` — Validates and atomically writes the current in-memory state to disk.
  - `(*Store).Update(fn func(*Data) error) error` — Mutates a copy under a write lock, validates it, persists atomically to disk, and commits in memory only if persistence succeeds.

---

## Persistence & Validation Details

- **Initialization**: If the target file does not exist, `LoadOrInit` creates parent directories (`0o755`), populates `DefaultAppVer`, `DefaultResVer`, `DefaultViewerID`, and a new UUIDv4 `UDID`, and writes the JSON file atomically.
- **Validation**: Non-empty `UDID` values are parsed via `github.com/google/uuid` and normalized to canonical lowercase hyphenated form. Invalid UUIDs fail `LoadOrInit`, `Save`, and `Update`.
- **Atomic writes**: `writeJSONAtomic` writes pretty-printed JSON (2-space indent + trailing newline) to a sibling `.savedata-*.tmp` file, applies `chmod 0o600`, closes it, and atomically replaces the destination with `os.Rename`. If any step fails, the temporary file is removed and in-memory state remains unchanged.

---

## Dependencies & Consumers

- **Internal dependencies**: *(none)*
- **External dependencies**: `github.com/google/uuid`
- **Consumed by**:
  - [internal/umaclient](../umaclient/README.md) — Reads `APP-VER`, `RES-VER`, `ViewerID`, and `UDID` for request headers, SID hashing, and IV derivation.
  - [internal/masterdb](../masterdb/README.md) — Updates `ResVer` when `tool/get_pre_download_resource_version` returns a newer resource version.
  - [internal/watcher](../watcher/README.md) — Reads baseline `ResVer` and auto-advances `AppVer` from the highest Android/iOS store semver.
  - [cmd/bot/main.go](../../cmd/bot/main.go) — Loads the shared store at startup and reads `AppVer`/`ResVer` for `/ping` status.
- **Module index**: [internal/README.md](../README.md)

---

## Testing

```bash
go test ./internal/savedata/...
```
