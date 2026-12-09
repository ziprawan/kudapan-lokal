# internal/unityfs

## Summary

`internal/unityfs` is a pure-Go, game-agnostic, read-only parser for **UnityFS** AssetBundle containers, **SerializedFile** (`CAB-*` / `.assets`) object databases, and **TypeTree**-driven object deserialization, modeled on [K0lb3/UnityPy](https://github.com/K0lb3/UnityPy).

---

## Responsibilities

- Parse UnityFS (and `UnityWeb` / `UnityRaw` v6) headers, version-aware `ArchiveFlags` / `ArchiveFlagsOld` alignment rules, `BlocksInfo`, `StorageBlock` tables (including `v9+` per-block offsets), and `DirectoryNode` virtual file tables.
- Decompress UnityFS storage blocks compressed with `None`, `LZ4`, `LZ4HC` (`github.com/pierrec/lz4/v4` raw block mode), and pure-Go `LZMA` (`github.com/ulikunitz/xz/lzma`), with configurable allocation/dictionary guardrails and custom decompressor hooks.
- Reconstruct virtual files (`CAB-*` as `SerializedFile`, `.resS` / `.resource` streaming files, nested bundles, and raw payloads) with streaming resource lookup (`ReadResource`).
- Parse `SerializedFile` metadata across Unity format versions (including `v9`, `v10/v12+` blob TypeTrees with `CommonStrings`, `v14+` 64-bit `PathID`s, `v19+` `RefTypeHash`, `v20+` `RefTypes`, `v22+` 64-bit offsets/sizes, `v23+` `mhtt` TypeTree handlers, and `v26+` `SharedSubtrees`).
- Deserialize serialized object payloads via `DecodeTypeTree` / `ObjectInfo.ReadTypeTree` into JSON-ready Go structures (`map[string]any`, typed primitive slices, `Pair`, `ReferencedObject`, `ManagedReferencesRegistry`), plus lightweight helpers for `PPtr`, `StreamingInfo`, `AssetBundle`, `TextAsset`, and `MonoBehaviour` headers.

---

## Files

| File | Role |
|---|---|
| [bundle.go](./bundle.go) | `BundleFile`, `BundleHeader`, `StorageBlock`, `DirectoryNode`, `VirtualFile`, functional `Option`s, `Parse`/`ParseReader`/`ParseFile`, and `ReadResource` |
| [serialized.go](./serialized.go) | `SerializedFile`, `SerializedFileHeader`, `SerializedType`, `ObjectInfo`, `LocalSerializedObjectIdentifier`, `FileIdentifier`, `ParseSerializedFile`, `IsSerializedFile`, `ResolvePPtr` |
| [typetree.go](./typetree.go) | `TypeTreeNode`, blob/legacy/`v23`/`v26` TypeTree parsing, `SharedSubtrees` resolution, `DumpStructure`, `DecodeTypeTree`, `PeekName` |
| [assets.go](./assets.go) | Lightweight typed helpers: `PPtr`, `StreamingInfo`, `AssetBundleInfo`, `TextAssetInfo`, and `MonoBehaviourHeader` (with stripped-TypeTree fallback) |
| [compression.go](./compression.go) | `CompressionType`, `Decompressor`, and `None`/`LZ4`/`LZ4HC`/`LZMA` block decompression |
| [enums.go](./enums.go) | `ArchiveFlags`, `BuildTarget`, `ClassIDType`, and the 114-entry `CommonStrings` table |
| [version.go](./version.go) | `UnityVersion` parser/comparator and UnityPy version-gated flag/alignment checks |
| [reader.go](./reader.go) | Bounds-checked `binaryReader` with switchable byte order and 4-/16-byte stream alignment |
| [errors.go](./errors.go) | Typed sentinel errors (`ErrInvalidSignature`, `ErrUnsupportedCompression`, `ErrNoTypeTree`, etc.) |
| [unityfs_test.go](./unityfs_test.go) | Offline unit tests using synthetic UnityFS and `SerializedFile` binary builders |

---

## Core Types & API

### Bundle Parsing (`bundle.go`)
- Entry points: `Parse(data []byte, opts ...Option)`, `ParseReader(r io.Reader, opts ...Option)`, `ParseFile(path string, opts ...Option)`.
- Options: `WithFallbackUnityVersion`, `WithMaxUncompressedSize` (default `512 MiB`), `WithMaxLZMADictSize` (default `128 MiB`), `WithCustomDecompressor`, `WithSkipSerializedFiles`.
- Query helpers on `*BundleFile`: `File(pathOrName)`, `SerializedFiles()`, `ResourceFiles()`, `Objects()`, `Container()`, `ReadResource(resPath, offset, size)`.

### SerializedFile & Object Inspection (`serialized.go`, `typetree.go`)
- Standalone entry points: `ParseSerializedFile(data []byte, opts ...Option)`, `IsSerializedFile(data []byte)`.
- Query helpers on `*SerializedFile`: `Object(pathID)`, `ObjectsByClass(classID)`, `ResolvePPtr(p)`, `ReadResource(resPath, offset, size)`, `AssetBundle()`.
- Object helpers on `*ObjectInfo`: `RawData()`, `TypeTree()`, `ReadTypeTree(opts...)`, `ReadTypeTreeWith(root, opts...)`, `PeekName()`.
- TypeTree options: `WithCheckRead(bool)` (default `true`), `WithMaxDepth(int)`, `WithMaxArrayLen(int)`.

### Lightweight Asset Helpers (`assets.go`)
- `PPtr`, `ParsePPtr`
- `StreamingInfo`, `ParseStreamingInfo` (handles both `m_StreamData` and `AudioClip.m_Resource`), `(*StreamingInfo).ReadFrom`
- `AssetBundleInfo`, `ParseAssetBundle`, `(*AssetBundleInfo).ContainerMap`
- `TextAssetInfo`, `ParseTextAsset`, `(*TextAssetInfo).Text`
- `MonoBehaviourHeader`, `ParseMonoBehaviourHeader` (works even when TypeTrees are stripped)

---

## Dependencies & Consumers

- **Internal dependencies**: *(none — pure game-agnostic library)*
- **External dependencies**: `github.com/pierrec/lz4/v4`, `github.com/ulikunitz/xz/lzma`
- **Consumed by**:
  - [internal/umabundle](../umabundle/README.md) — Parses decrypted Uma Musume AssetBundles into `*unityfs.BundleFile`.
- **Module index**: [internal/README.md](../README.md)

---

## Testing

```bash
go test -v -race ./internal/unityfs/...
```
