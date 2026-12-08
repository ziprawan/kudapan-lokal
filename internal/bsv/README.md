# internal/bsv

## Summary

`internal/bsv` is a zero-dependency Go reader and strict reflection-based struct decoder for Cygames Binary Separated Values (BSV) manifest files (`0xBF 0x11`). It supports both streaming row-by-row iteration (`Reader.Next`, `Reader.NextInto`) and full-table parsing (`Parse`, `Unmarshal`, `Decode[T]`) with upfront schema validation.

---

## Responsibilities

- Decode low-level BSV binary primitives (big-endian 7-bit VLQ integers, fixed-width big-endian integers, NUL-terminated/fixed UTF-8 strings, and VLQ/fixed byte blobs).
- Parse and validate BSV headers (`Magic`, `HeaderSize`, `RowCount`, `MaxRowSize`, `SchemaVersion`, and per-column `ColumnSchema` definitions).
- Stream or load rows into typed `Value` / `Row` / `Table` structures with JSON serialization support.
- Map rows into Go structs via reflection and `bsv:"..."` struct tags with strict column-coverage and integer bit-width verification.

---

## Files

| File / Directory | Role |
|---|---|
| [bsv.go](./bsv.go) | `Magic`, `SchemaType` enum, `ColumnSchema`, `Header`, `Value`/`Row`/`Table`, streaming `Reader`, and `Parse`/`ParseReader`/`ParseFile` |
| [codec.go](./codec.go) | Low-level binary decoders (`ReadVLQ`, `ReadUNum`, `ReadText`, `ReadFixedText`, `ReadBlob`, `ReadFixedBlob`) |
| [mapper.go](./mapper.go) | Reflection struct planner, `bsv` tag parser, type/width validator, `Unmarshal`, `Decode[T]`, `DecodeFile[T]`, `(*Reader).NextInto`, `(Row).Scan` |
| [bsv_test.go](./bsv_test.go) | Unit tests covering codecs, schema parsing, struct mapping, JSON output, error cases, and fixture comparisons |
| `testdata/` | Real manifest fixtures used by tests: `root.manifest.bsv`, `root.manifest.json`, `Windows.manifest.bsv`, `Windows.manifest.json`, `master.manifest.bz4`, `story.manifest.bz4` |

---

## Core Types & API

### Parsing & Streaming (`bsv.go`)
- `Magic = [2]byte{0xBF, 0x11}`
- `SchemaType` (`uint8`) with `String()`, `IsValid()`, and `HasFixedSize()`.
- `ColumnSchema` (`Type`, `FixedSize`), `Header` (`HeaderSize`, `RowCount`, `MaxRowSize`, `SchemaVersion`, `Schemas`).
- `ValueKind` (`KindUint`, `KindString`, `KindBytes`) and `Value` (`Kind`, `Type`, `FixedSize`, `AsString`, `AsUint64`, `AsInt64`, `AsBytes`, `Raw`, `MarshalJSON`).
- `Row` (`[]Value`, `AnySlice`, `Scan`, `MarshalJSON`) and `Table` (`Header`, `Rows`, `MarshalJSON`).
- `Reader`: `NewReader(data []byte)`, `Header()`, `RowCount()`, `Next()`, `NextInto(dst any)`, `ReadAll()`.
- Convenience parsers: `Parse(data []byte)`, `ParseReader(io.Reader)`, `ParseFile(path string)`.

### Low-Level Codecs (`codec.go`)
- `ReadVLQ(buf, offset, maxBytes)` — Big-endian 7-bit continuation-bit variable-length unsigned integer (up to 10 bytes).
- `ReadUNum(buf, offset, size)` — Fixed-width big-endian unsigned integer (`1..8` bytes).
- `ReadText(buf, offset)` / `ReadFixedText(buf, offset, size)` — NUL-terminated or fixed-length UTF-8 string.
- `ReadBlob(buf, offset)` / `ReadFixedBlob(buf, offset, size)` — VLQ-length-prefixed or fixed-length byte slice.

### Struct Mapping (`mapper.go`)
- `Unmarshal(data []byte, dst any) error` — Decodes into `*[]T` or `*[]*T`.
- `Decode[T any](data []byte) ([]T, error)` / `DecodeFile[T any](path string) ([]T, error)`.
- `(*Reader).NextInto(dst any) (bool, error)` — Streaming decode reusing a cached `structPlan`.
- `(Row).Scan(schemas []ColumnSchema, dst any) error`.

---

## Binary Format & Struct Tag Details

### BSV Wire Layout
1. **Magic**: `0xBF 0x11` (2 bytes).
2. **Header Size**: `uint16` big-endian (2 bytes).
3. **Header Body** (`HeaderSize` bytes): VLQ `RowCount`, VLQ `MaxRowSize`, VLQ `SchemaVersion`, VLQ `SchemaCount`, followed by `SchemaCount` column definitions (1-byte `SchemaType`, plus VLQ `FixedSize` when `HasFixedSize()` is true).
4. **Rows**: `RowCount` consecutive records starting at offset `4 + HeaderSize`. `Reader.Next()` verifies no trailing bytes remain after the final row.

### Supported `SchemaType` Encodings

| Type | Byte | Encoding |
|---|---|---|
| `TypeUShort` | `0x10` (16) | VLQ unsigned integer (16-bit logical width) |
| `TypeUInt` | `0x11` (17) | VLQ unsigned integer (32-bit logical width) |
| `TypeULong` | `0x12` (18) | VLQ unsigned integer (64-bit logical width) |
| `TypeUInt64` | `0x13` (19) | Fixed 8-byte big-endian unsigned integer |
| `TypeUNum` | `0x20` (32) | VLQ unsigned integer |
| `TypeUNumFixed` | `0x21` (33) | Fixed-width (`1..8` bytes) big-endian integer |
| `TypeBlob` | `0x30` (48) | VLQ-length-prefixed byte slice |
| `TypeBlobFixed` | `0x31` (49) | Fixed-length byte slice |
| `TypeText` | `0x40` (64) | NUL-terminated UTF-8 string |
| `TypeTextFixed` | `0x41` (65) | Fixed-length UTF-8 string |

### Struct Tags & Validation (`bsv:"..."`)
- `bsv:"-"` skips an exported struct field; unexported fields are ignored automatically.
- Optional leading integer sets an explicit 0-based column index (otherwise columns are assigned sequentially).
- Optional `type=<name>` and `size=<bytes>` enforce exact schema type and fixed width.
- Every schema column must be mapped exactly once (no missing or duplicate mappings), and Go integer fields must be wide enough to avoid silent truncation. 8-byte `UNumFixed` and `UInt64` columns sign-extend via two's complement when assigned to `int64` (matching C# `(long)` casts and manifest JSON checksums).

---

## Dependencies & Consumers

- **Internal dependencies**: *(none)*
- **External dependencies**: *(standard library only)*
- **Consumed by**:
  - [internal/masterdb](../masterdb/README.md) — Decodes 3-, 6-, and 7-column BSV asset manifests.
  - [scripts/compare_manifests/main.go](../../scripts/compare_manifests/main.go) — Utility script comparing BSV manifests.
- **Module index**: [internal/README.md](../README.md)

---

## Testing

```bash
go test ./internal/bsv/...
```
