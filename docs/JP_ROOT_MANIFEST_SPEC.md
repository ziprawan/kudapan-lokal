# JP Root Manifest Fetch & Parse Spec

End-to-end specification for obtaining the JP server's current root manifest starting from scratch (no account required): calling `tool/get_pre_download_resource_version` via JP Coneshell `0x74` (`BOUNDARY`), decrypting the response, decoding `data.resource_version` (`<number>:<base64_data>` via big-endian VLQ + fixed 8-byte checksum), deriving the `name="root"` CDN `hashname`, downloading the manifest from `data_headers.server_list.resource_server`, and decompressing the LZ4-frame BSV file.

---

## End-to-End Pipeline

```text
1. POST https://api.games.umamusume.jp/umamusume/tool/get_pre_download_resource_version
     └─ JP Coneshell 0x74 (BOUNDARY) + Gallop.RequestCommon (MsgPack)
2. Decrypt AES-128-GCM reply -> unpack MsgPack
     ├─ data_headers.server_list.resource_server  ->  "prd-storage-app-umamusume.akamaized.net/dl/"
     └─ data.resource_version                     ->  "10021510:TXjBqNhXf4Q6"
3. Split on ":" -> "<number>:<base64_data>" -> Base64-decode to bytes
     ├─ length   = read_vlq(raw)                  ->  77
     └─ checksum = read_int64_be(raw[off:off+8])  ->  8701421602190885946
4. Compute root hashname (name="root"):
     to_hash  = checksum.to_bytes(8, "big", signed=True) + length.to_bytes(8, "big") + b"root"
     hashname = base32(sha1(to_hash))             ->  "ZQFWDCIVBSFX3CQRW6QLC2SY7BCYN6N5"
5. GET https://{resource_server}resources/Manifest/{hashname[:2]}/{hashname}
     └─ LZ4 Frame (04 22 4d 18) -> BSV (bf 11) listing Windows / iOS / Android manifests
```

---

## 1. Live JP `2.33.2` Constants & Prerequisites

- **API Endpoint**: `POST https://api.games.umamusume.jp/umamusume/tool/get_pre_download_resource_version`
- **Envelope Type**: `0x74` (`BOUNDARY`) — pre-login/pre-signup call requiring **no account**, **no `viewer_id`**, and **no `auth_key`/`tail50`**.
- **SID Salt**: `JP_SALT = b"r!I@mt8e5i="`
- **Live JP `2.33.2` Android Constants**:
  - `pubkey_be` (32 bytes, **big-endian** Curve25519 public key):
    `7db3ffcff1124fe569fc84f28c032b6375348d1c3dbadbdcf2f25d0b04b7dd86`
  - `tail20` (20 bytes, per-build KDF constant `pre52[32:52]`):
    `2e0826bc4cd8ca10575758e92d2cbc41b8ba3b39`
  - `APP-VER`: `"2.33.2"`
  - `RES-VER`: `"10021510:TXjBqNhXf4Q6"` (or any current/recent `resource_version`)

> **Important (`APP-VER` + Platform ↔ `pre52` coupling):** The server selects the X25519 keypair and `tail20` from plaintext HTTP headers (`APP-VER` and `Device`) before decrypting the body. If `APP-VER` or the target platform (e.g., Windows/Steam vs. Android) does not match the build whose `pubkey_be` and `tail20` you sealed with, the server derives a different `sbox` and returns an error reply you cannot decrypt (typically a 113-byte wire failing AES-128-GCM auth).

---

## 2. Calling `tool/get_pre_download_resource_version` (`0x74` BOUNDARY)

### Step 1 — Generate `udid` and Compute `sid`

1. Generate a random UUID v4:
   - `udid_str`: lowercase hyphenated string, e.g. `"01234567-89ab-4cde-8f01-23456789abcd"`
   - `udid`: raw **16 bytes** (`uuid.UUID(udid_str).bytes`)
2. Compute the 16-byte `sid` digest (`viewer_id = 0` pre-login):
   ```python
   sid = hashlib.md5((str(viewer_id) + udid_str).encode("ascii") + b"r!I@mt8e5i=").digest()
   ```
   - Raw `sid` (16 bytes) goes into the binary envelope and KDF.
   - `sid.hex()` (32 lowercase hex chars) goes into the HTTP `SID` header.

### Step 2 — Build & Pack `Gallop.RequestCommon` (MsgPack)

`ToolGetPreDownloadResourceVersionRequest` inherits directly from `RequestCommon` and adds **no extra fields**. Pack the 15-key map with MsgPack (`use_bin_type=True`):

```json
{
  "viewer_id": 0,
  "device": 2,
  "device_id": "00112233445566778899aabbccddeeff",
  "device_name": "Google Pixel 8",
  "graphics_device_name": "Mali-G715",
  "ip_address": "192.168.1.42",
  "platform_os_version": "Android OS 14 / API-34 (UQ1A.240205.004/11269751)",
  "carrier": "",
  "keychain": 0,
  "locale": "JPN",
  "button_info": "",
  "dmm_viewer_id": null,
  "dmm_onetime_token": null,
  "steam_id": null,
  "steam_session_auth_ticket": null
}
```

- **`DeviceType`** (`device` field & `Device` HTTP header): `1` = `IPHONE`, `2` = `ANDROID`, `3` = `WINDOWS` (DMM), `4` = `STEAM`.
- **`DeviceSubType`** (`Device-SubType` HTTP header): `1` = `NORMAL`, `2` = `PC`.
- On Android (`device == 2`), `device_id` is 32 lowercase hex chars (no hyphens), while Windows/Steam use 40 lowercase hex chars; real hardware strings are not required (synthetic or blank `""` optional strings work).

Let `body_mp = msgpack.packb(payload, use_bin_type=True)`.

### Step 3 — Construct the Plaintext `0x74` Envelope (`env`)

Generate a random 32-byte `seed = os.urandom(32)` and assemble the `0x78`-byte (120-byte) header + `body_mp`:

| Offset | Length | Field | Value / Notes |
|---|---:|---|---|
| `0x00..0x04` | 4 | Marker | `74 00 00 00` (`0x74` boundary type) |
| `0x04..0x24` | 32 | `ec_u` (`pubkey_be`) | Server X25519 public key (**big-endian**) |
| `0x24..0x38` | 20 | `tail20` | Per-build KDF constant (`pre52[32:52]`) |
| `0x38..0x48` | 16 | `sid` | Raw MD5 SID digest |
| `0x48..0x58` | 16 | `udid` | Raw 16-byte UUID v4 |
| `0x58..0x78` | 32 | `seed` | Fresh random per-request seed |
| `0x78..` | var | `body_mp` | MsgPack-encoded `RequestCommon` |

### Step 4 — Ephemeral X25519 Key Derivation (`ec_export`, `sbox`)

1. Derive the PCG64-XSH-RR keystream from `seed` (`env[0x58:0x68]`) and `env[0x38]`:

   ```python
   _PCG_MULT = 0x5851F42D4C957F2D
   _U64 = (1 << 64) - 1

   def pcg_keystream(env: bytes, n: int) -> bytes:
       inc = ((int.from_bytes(env[0x60:0x68], "big") << 1) | 1) & _U64
       st = (int.from_bytes(env[0x58:0x60], "big") + inc) & _U64
       st = (st * _PCG_MULT + inc) & _U64
       for _ in range(env[0x38] & 0xF):
           st = (st * _PCG_MULT + inc) & _U64
       out = bytearray()
       for _ in range(n):
           old = st
           st = (old * _PCG_MULT + inc) & _U64
           xsh = ((old >> 0x2D) ^ (old >> 0x1B)) & 0xFFFFFFFF
           rot = (old >> 0x3B) & 0x1F
           lo = xsh & 0xFF
           out.append((((lo << ((-rot) & 0x1F)) & 0xFF) | ((xsh >> rot) & 0xFF)) & 0xFF)
       return bytes(out)
   ```

2. Clamp the ephemeral scalar `k` and compute X25519 over $p = 2^{255} - 19$:

   ```python
   k = int.from_bytes(pcg_keystream(env, 32), "big") >> 1
   k |= 1 << 254
   k &= ~0b111

   ec_export = x25519_ladder(k, 9).to_bytes(32, "little")
   sbox = x25519_ladder(k, int.from_bytes(ec_u, "big") % ((1 << 255) - 19)).to_bytes(32, "little")
   ```

### Step 5 — Encrypt `ctr_header` (36 bytes)

Encrypt the 36-byte header with **AES-256-CTR** (`key = sbox`, `iv = ec_export[0:16]`):

```python
ctr_plain = b"\x00\x00" + udid + pcg_keystream(env, 130)[96:114]
ctr_header = AES_256_CTR(key=sbox, iv=ec_export[0:16]).encrypt(ctr_plain)
```

### Step 6 — SPN Whitening & AES-128-GCM Seal

```python
def spn_whiten(sbox32: bytes, md5hdr: bytes, keyfb16: bytes) -> bytes:
    state = bytearray(sbox32[0:16])
    for p in range(16):
        c = md5hdr[p]
        a = c ^ state[p]
        n1 = a & 0xF
        b = (c ^ sbox32[n1]) & 0xFF
        n2 = b & 0xF
        old = state[n2]
        state[n2] = (old ^ a) & 0xFF
        cc = (old ^ c) & 0xFF
        state[cc & 0xF] = (state[cc & 0xF] ^ b) & 0xFF
        c = (c ^ keyfb16[cc & 0xF]) & 0xFF
        state[c & 0xF] = (state[c & 0xF] ^ cc) & 0xFF
        state[n1] = (state[n1] ^ c) & 0xFF
    return bytes(state)
```

- `key = MD5(spn_whiten(sbox, udid, tail20[0:16]) + sbox + udid + tail20).digest()` (16 bytes)
- `iv  = MD5(ec_export + sid + udid).digest()` (16 bytes — **16-byte** GCM IV)
- `aad = tail20 + sid + udid` (52 bytes = `env[0x24:0x58]`)
- `ct, tag = AES_128_GCM(key).encrypt(iv, body_mp, aad)` (16-byte `tag`)

### Step 7 — Final Wire & HTTP Request Framing

```text
wire = LE32(len(ct) + 0x54) || ec_export(32B) || ctr_header(36B) || tag(16B) || ct
http_body = base64.b64encode(wire)   # plain ASCII Base64 (NOT gzipped)
```

Send `POST https://api.games.umamusume.jp/umamusume/tool/get_pre_download_resource_version` with:

```http
User-Agent: UnityPlayer/2022.3.62f2 (UnityWebRequest/1.0, libcurl/8.10.1-DEV)
Accept: */*
Accept-Encoding: deflate, gzip
SID: <sid.hex(), 32 lowercase hex chars>
APP-VER: 2.33.2
RES-VER: 10021510:TXjBqNhXf4Q6
Content-Type: application/x-msgpack
ViewerID: 0
Device: 2
Device-SubType: 1
X-Unity-Version: 2022.3.62f2
```

---

## 3. Reading & Decrypting the Response

1. **HTTP decode**: If the response is still gzipped (`raw_body[:2] == b"\x1f\x8b"`), call `gzip.decompress(raw_body)`. Base64-decode the ASCII body into `reply_wire`.
2. **Binary layout**:
   ```text
   [0x00..0x04]  out_size  (4 B, little-endian uint32; 0 = raw, >0 = LZ4 block uncompressed size)
   [0x04..0x14]  iv        (16 B, GCM IV)
   [0x14..0x24]  tag       (16 B, AES-128-GCM tag)
   [0x24..    ]  ct        (ciphertext)
   ```
3. **AES-128-GCM decrypt** using the request's `sbox`, `sid`, and `udid`:
   - `key = MD5(sbox + sid + udid).digest()`
   - `aad = sid + udid` (32 bytes)
   - `pt = AES_128_GCM(key).decrypt(iv, ct + tag, aad)`
4. **Conditional LZ4 block decompress & MsgPack unpack**:
   - `mp_bytes = lz4.block.decompress(pt, uncompressed_size=out_size) if out_size > 0 else pt`
   - `resp = msgpack.unpackb(mp_bytes, raw=False)`

Decoded payload example (with synthetic `servertime`):

```json
{
  "response_code": 1,
  "data_headers": {
    "viewer_id": 0,
    "sid": "",
    "servertime": 1700000000,
    "result_code": 1,
    "server_list": {
      "resource_server": "prd-storage-app-umamusume.akamaized.net/dl/",
      "resource_server_cf": "prd-storage-app-umamusume.akamaized.net/dl/",
      "resource_server_login": "prd-storage-app-umamusume.akamaized.net/dl/",
      "resource_server_ingame": "prd-storage-game-umamusume.akamaized.net/dl/"
    }
  },
  "data": {
    "resource_version": "10021510:TXjBqNhXf4Q6"
  }
}
```

Extract these two values for the manifest download:
- **`resource_server`** = `resp["data_headers"]["server_list"]["resource_server"]` (`"prd-storage-app-umamusume.akamaized.net/dl/"`)
- **`resource_version`** = `resp["data"]["resource_version"]` (`"10021510:TXjBqNhXf4Q6"`)

---

## 4. Decoding `data.resource_version` (`<number>:<base64_data>`)

`data.resource_version` has the format `<number>:<base64_data>`. Split on `":"` and Base64-decode `<base64_data>`:

```python
ver_num, b64_data = resource_version.split(":", 1)
raw = base64.b64decode(b64_data)
```

The decoded byte buffer holds **two fields back-to-back**:
1. **`length`** (`ulong` — byte size of the compressed root manifest on the CDN), encoded with **big-endian 7-bit VLQ**.
2. **`checksum`** (fixed **8-byte** big-endian integer — read directly, **not** VLQ).

### Step 1 — Read `length` via Big-Endian VLQ

Matching `BSVReader.ReadVLQ` (reference: `UmaViewer/Assets/Scripts/Manifest/BSVReader.cs#L33-L54` and `Cyan.Utility.BSVReader.ReadVLQ`):

- Each byte contributes its lower 7 bits (`b & 0x7F`) in **most-significant-group-first (big-endian)** order — this is **not** LEB128.
- Bit 7 (`b & 0x80`): `1` means shift accumulator left by 7 (`n <<= 7`) and read the next byte; `0` ends the integer (max 10 bytes).

```python
def read_vlq(buf: bytes, offset: int = 0, max_bytes: int = 10) -> tuple[int, int]:
    """Read Cyan/BSV big-endian 7-bit VLQ unsigned integer."""
    n = 0
    for count in range(max_bytes):
        if offset >= len(buf):
            raise ValueError(f"VLQ truncated at offset {offset}")
        b = buf[offset]
        offset += 1
        n |= b & 0x7F
        if (b & 0x80) == 0:
            return n, offset
        if count == max_bytes - 1:
            raise ValueError(f"VLQ exceeded max {max_bytes} bytes")
        n <<= 7
    return n, offset
```

- **1-byte example** (`0x4d` from `TXjBqNhXf4Q6`): `01001101` (MSB is `0`) → `length = 77` (`offset = 1`).
- **2-byte example** (`0x85 0x2c`): `0x85` has MSB `1` (`0x05 << 7 = 640`) + `0x2c` (`44`) → `length = 684`.

### Step 2 — Read Fixed 8-Byte `checksum` (Non-VLQ)

Immediately after the VLQ `length` (`offset`), read the next **8 bytes** directly as a big-endian 64-bit integer:

```python
if offset + 8 != len(raw):
    raise ValueError(f"Expected 8 checksum bytes after VLQ at {offset}, got {len(raw) - offset}")

# Signed big-endian 64-bit int (matches BSV UNumFixed(8) and checksum.to_bytes(8, "big", signed=True))
checksum = struct.unpack_from(">q", raw, offset)[0]
# Equivalent: checksum = int.from_bytes(raw[offset : offset + 8], "big", signed=True)
```

*(Because checksums are arbitrary 64-bit hashes, bit 63 may be `1`, which produces a negative signed `int64`. Using `signed=True` in both decode and `to_bytes(8, "big", signed=True)` preserves the exact 8 bytes — or using unsigned `>Q` + `signed=False` yields the identical byte sequence.)*

---

## 5. Computing `hashname` and Fetching the Root Manifest

Compute `hashname` with `name = "root"`, `length`, and `checksum` from Section 4:

```python
import base64
import hashlib

def make_hashname(checksum: int, length: int, name: str) -> str:
    to_hash = (
        checksum.to_bytes(8, "big", signed=True)
        + length.to_bytes(8, "big")
        + name.encode("utf-8")
    )
    return base64.b32encode(hashlib.sha1(to_hash).digest()).decode("ascii")
```

- Always pass `"big"` explicitly (Python `<3.11` requires the `byteorder` argument; Python `3.11+` defaults to `"big"`).
- SHA-1 produces 20 bytes (160 bits), which encodes to **32 uppercase Base32 characters** with no `=` padding.

Construct the CDN GET URL from `data_headers.server_list.resource_server` and `hashname`:

```text
https://{resource_server}resources/Manifest/{hashname[:2]}/{hashname}
```

Ensure a single `"/"` between `resource_server` and `resources/Manifest/...`, and prepend `https://` when `resource_server` does not already include a scheme.

### Worked Verification Example (`10021510:TXjBqNhXf4Q6`)

- `resource_server`: `prd-storage-app-umamusume.akamaized.net/dl/`
- `resource_version`: `10021510:TXjBqNhXf4Q6` → `ver_num = "10021510"`, `b64_data = "TXjBqNhXf4Q6"`
- `raw` (`9` bytes, hex): `4d78c1a8d8577f843a`
- `length` (`read_vlq`, `1` byte `0x4d`): **`77`** (`0x000000000000004d`), leaving `offset = 1`
- `checksum` (`>q` on `78c1a8d8577f843a`): **`8701421602190885946`** (`0x78c1a8d8577f843a`)
- `to_hash` (`20` bytes, hex): `78c1a8d8577f843a000000000000004d726f6f74`
- `SHA-1(to_hash)` (`20` bytes, hex): `cc0b6189150c8b7d8a11b7a0b16a58f84586f9bd`
- **`hashname`**: `ZQFWDCIVBSFX3CQRW6QLC2SY7BCYN6N5`
- **Root Manifest URL**:
  `https://prd-storage-app-umamusume.akamaized.net/dl/resources/Manifest/ZQ/ZQFWDCIVBSFX3CQRW6QLC2SY7BCYN6N5`

---

## 6. Decompressing & Reading the Downloaded Root Manifest

1. Download the binary body via `HTTP GET` (check `len(resp.content) == length`).
2. **Decompress as LZ4 Frame** (magic `04 22 4d 18`) using `lz4.frame.decompress(resp.content)`.
   *(Important: CDN manifest files use **LZ4 Frame**, whereas Coneshell API replies use **raw LZ4 block** `lz4.block.decompress`.)*
3. The decompressed payload is a **BSV** file (magic `bf 11`) with 3 columns `[Text, ULong, UNumFixed(8)]` listing the platform sub-manifests (`Windows`, `iOS`, `Android`), each with its own `(name, length, checksum)` that feeds into the exact same `make_hashname()` + `resources/Manifest/{hashname[:2]}/{hashname}` URL pattern.
   - Example: in the local `parse_bsv.py` parser, decompressing the 77-byte root manifest yields a 62-byte BSV containing 3 platform rows (`Windows`, `iOS`, `Android`, each `length = 684` in that build).

---

## 7. Complete Python Helper & Synthetic `0x74` Vector

### Python Manifest URL & Fetch Helper

```python
import base64
import hashlib
import struct
import lz4.frame
import requests

def read_vlq(buf: bytes, offset: int = 0, max_bytes: int = 10) -> tuple[int, int]:
    n = 0
    for count in range(max_bytes):
        b = buf[offset]
        offset += 1
        n |= b & 0x7F
        if (b & 0x80) == 0:
            return n, offset
        if count == max_bytes - 1:
            raise ValueError("VLQ too long")
        n <<= 7
    return n, offset

def parse_resource_version(resource_version: str) -> tuple[str, int, int]:
    ver_num, b64_data = resource_version.split(":", 1)
    raw = base64.b64decode(b64_data)
    length, off = read_vlq(raw, 0)
    if off + 8 != len(raw):
        raise ValueError(f"Expected 8 checksum bytes at offset {off}, got {len(raw) - off}")
    checksum = struct.unpack_from(">q", raw, off)[0]
    return ver_num, length, checksum

def make_hashname(checksum: int, length: int, name: str) -> str:
    to_hash = (
        checksum.to_bytes(8, "big", signed=True)
        + length.to_bytes(8, "big")
        + name.encode("utf-8")
    )
    return base64.b32encode(hashlib.sha1(to_hash).digest()).decode("ascii")

def build_manifest_url(resource_server: str, hashname: str) -> str:
    base = resource_server if "://" in resource_server else f"https://{resource_server}"
    return f"{base.rstrip('/')}/resources/Manifest/{hashname[:2]}/{hashname}"

def fetch_root_manifest(resource_server: str, resource_version: str) -> bytes:
    _, length, checksum = parse_resource_version(resource_version)
    hashname = make_hashname(checksum, length, "root")
    url = build_manifest_url(resource_server, hashname)
    resp = requests.get(url, timeout=15)
    resp.raise_for_status()
    if len(resp.content) != length:
        raise ValueError(f"Root manifest size mismatch: got {len(resp.content)}, expected {length}")
    return lz4.frame.decompress(resp.content)
```

### Synthetic `0x74` Request/Reply Test Vector

Redacted synthetic vector (no personal device data) matching Section 2–5 end-to-end:

- **Inputs**:
  - `pubkey_be`: `7db3ffcff1124fe569fc84f28c032b6375348d1c3dbadbdcf2f25d0b04b7dd86`
  - `tail20`: `2e0826bc4cd8ca10575758e92d2cbc41b8ba3b39`
  - `udid_str`: `01234567-89ab-4cde-8f01-23456789abcd` → `udid`: `0123456789ab4cde8f0123456789abcd`
  - `sid`: `f03cfccee75fe7060c04bb38390950bd`
  - `seed`: `000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f`
  - `body_mp` (`331` B, hex):
    `8fa97669657765725f696400a664657669636502a96465766963655f6964d9203030313132323333343435353636373738383939616162626363646465656666ab6465766963655f6e616d65ae476f6f676c6520506978656c2038b467726170686963735f6465766963655f6e616d65a94d616c692d47373135aa69705f61646472657373ac3139322e3136382e312e3432b3706c6174666f726d5f6f735f76657273696f6ed931416e64726f6964204f53203134202f204150492d33342028555131412e3234303230352e3030342f313132363937353129a763617272696572a0a86b6579636861696e00a66c6f63616c65a34a504eab627574746f6e5f696e666fa0ad646d6d5f7669657765725f6964c0b1646d6d5f6f6e6574696d655f746f6b656ec0a8737465616d5f6964c0b9737465616d5f73657373696f6e5f617574685f7469636b6574c0`
- **Sealed Request** (`419` bytes, `len_le4 = 9f010000`):
  - `ec_export`: `01313c887428b703041052763e30e88545d4fadbe5296c704cc79a9d67142d6c`
  - `sbox`: `4f864d281536349ad732a18f022ad57f8acedf2f163c2b2c37b8232d1951d53f`
  - `ctr_header`: `52082a10cb1d2e5627fc3b2bb757384ecb73062370f3bf09386bec79c466312900ea7e34`
  - `gcm_tag`: `25fa1291c76d3eb8952f23204f3be208`
  - `ct[:16]`: `33fef65c1fb80bf0c4416dbe3f8cce2a`
- **Synthetic Sealed Reply** (`430` bytes, `out_size = 0`, `iv = 101112131415161718191a1b1c1d1e1f`, `reply_key = 289d59be25369bd85e7862dd6fcd24dc`):
  `AAAAABAREhMUFRYXGBkaGxwdHh/MKWKWqPSB0mScdZYz/nbugBTF9Qzh636TBxIV/qQdGKJ1HbNzmnamsDm/6o2d5gndWWw8/nJc7RCrcZuFXrsddbflAQnAE17vrigY8RE78GE1FCLXkAr/JPEVLHgg95N9/VapaNCu+dBSBszE1JQfSBwgqFlLgRYvApIhMuf8sr+jftOLbcFuV9nOwfu+FqRwHdBrrQpQYctO+la0iznGiUr73FLS/mvAnRBe6OoCEe+0iwH8GHqWqZnBayU2Kb3DL+ZSQokryiNTk+TS9n6V+L3SKpIuKrIL94nhi2CMM1Ps2D7ijtprwzzyIFBu8hkLqyZDgn8Q5Fg/3Egb6v9ZFxzPvUTPBJB6dwUS0c4tBU5nwf0/iffLIsDVKKInKlCGblUE27/BRvuAAL0139EkrGstud24rmEZeCVrhKnsO6o5o1WFhHvIImZoAI/7dFzw2oAcdBrd5jyZqeIy7XGibti8Cmu8Em06vro4VZ8N2Jg3nikUbsLcALK5zBj3lGb4ClsfzRE0bKrYmhxUOu5BAQCcF8YsvsrlVw==`
  - Decrypts to `data_headers.server_list.resource_server = "prd-storage-app-umamusume.akamaized.net/dl/"` and `data.resource_version = "10021510:TXjBqNhXf4Q6"`, producing root manifest URL `https://prd-storage-app-umamusume.akamaized.net/dl/resources/Manifest/ZQ/ZQFWDCIVBSFX3CQRW6QLC2SY7BCYN6N5`.

---

## 8. Pitfalls Checklist

1. **VLQ byte order is big-endian (MSB-first)**: Multi-byte `length` values shift left `(n << 7)` as bytes are read; do **not** use little-endian LEB128.
2. **Fixed 8-byte checksum (not VLQ)**: Always read the 8 bytes after the `length` VLQ directly as big-endian `int64` (`>q`) and call `.to_bytes(8, "big", signed=True)` with explicit `"big"` byteorder.
3. **LZ4 Block vs. LZ4 Frame**: Coneshell API replies (`tool/get_pre_download_resource_version`) use **raw LZ4 block** (`lz4.block.decompress` when `out_size > 0`), whereas downloaded manifest files use **LZ4 Frame** (`04 22 4d 18`, `lz4.frame.decompress`).
4. **`resource_server` has no scheme**: Prepend `https://` to `data_headers.server_list.resource_server` before issuing the manifest `GET`.
5. **Coneshell `0x74` pitfalls**: `pubkey_be` is big-endian while `ec_export` and `sbox` are little-endian; AES-128-GCM uses a **16-byte IV**; `APP-VER` + `Device` must match `pubkey_be` + `tail20`; `make_sid` always hashes the hyphenated `udid_str`.
