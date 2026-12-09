// Package umabundle provides Uma Musume AssetBundle EncryptionKey XOR decryption
// and an automatic pre-decrypted bundle cache loader backed by MANIFEST_DB_PATH and
// DOWNLOAD_BUNDLE_PATH.
package umabundle

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

// HeaderPlaintextSize is the leading byte count left unencrypted in Uma Musume AssetBundles.
// Every byte at offset >= HeaderPlaintextSize is XORed with derivedKey[offset % len(derivedKey)].
const HeaderPlaintextSize = 256

var defaultBaseKey = [11]byte{
	0x53, 0x2B, 0x46, 0x31, 0xE4, 0xA7, 0xB9, 0x47, 0x3E, 0x7C, 0xFB,
}

// DefaultBaseKey returns a fresh copy of Uma Musume's 11-byte AssetBundle base XOR key.
func DefaultBaseKey() []byte {
	out := make([]byte, len(defaultBaseKey))
	copy(out, defaultBaseKey[:])
	return out
}

// DeriveKey expands encryptionKey with DefaultBaseKey into an 88-byte repeating XOR key.
// Returns nil when encryptionKey == 0 (indicating an unencrypted asset).
func DeriveKey(encryptionKey uint64) []byte {
	keys, _ := DeriveKeyWithBase(encryptionKey, defaultBaseKey[:])
	return keys
}

// DeriveKeyWithBase expands encryptionKey (encoded as 8-byte little-endian) against baseKey
// into a len(baseKey)*8 repeating XOR key: keys[i*8+j] = baseKey[i] ^ keyBytesLE[j].
// Returns (nil, nil) when encryptionKey == 0.
func DeriveKeyWithBase(encryptionKey uint64, baseKey []byte) ([]byte, error) {
	if encryptionKey == 0 {
		return nil, nil
	}
	if len(baseKey) == 0 {
		return nil, errors.New("umabundle: base key cannot be empty")
	}

	var kb [8]byte
	binary.LittleEndian.PutUint64(kb[:], encryptionKey)

	keys := make([]byte, len(baseKey)*8)
	for i, b := range baseKey {
		off := i << 3
		for j := 0; j < 8; j++ {
			keys[off+j] = b ^ kb[j]
		}
	}
	return keys, nil
}

// Decrypt returns a decrypted copy of data using DefaultBaseKey and encryptionKey.
// Bytes [0, 256) are preserved verbatim; bytes [256, len(data)) are XORed when encryptionKey != 0.
func Decrypt(data []byte, encryptionKey uint64) []byte {
	out, _ := DecryptWithBase(data, encryptionKey, defaultBaseKey[:])
	return out
}

// DecryptWithBase returns a decrypted copy of data using a custom baseKey and encryptionKey.
func DecryptWithBase(data []byte, encryptionKey uint64, baseKey []byte) ([]byte, error) {
	out := make([]byte, len(data))
	copy(out, data)
	if err := DecryptInPlaceWithBase(out, encryptionKey, baseKey); err != nil {
		return nil, err
	}
	return out, nil
}

// DecryptInPlace XOR-decrypts data in place using DefaultBaseKey and encryptionKey.
// It is a no-op when encryptionKey == 0 or len(data) <= HeaderPlaintextSize.
func DecryptInPlace(data []byte, encryptionKey uint64) {
	_ = DecryptInPlaceWithBase(data, encryptionKey, defaultBaseKey[:])
}

// DecryptInPlaceWithBase XOR-decrypts data in place using a custom baseKey and encryptionKey.
func DecryptInPlaceWithBase(data []byte, encryptionKey uint64, baseKey []byte) error {
	keys, err := DeriveKeyWithBase(encryptionKey, baseKey)
	if err != nil {
		return err
	}
	xorAtOffset(data, 0, keys)
	return nil
}

// DecryptFile reads the encrypted bundle file at path and returns its decrypted bytes.
func DecryptFile(path string, encryptionKey uint64) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read encrypted bundle %q: %w", path, err)
	}
	DecryptInPlace(raw, encryptionKey)
	return raw, nil
}

// NewReader wraps r in a streaming XOR decryptor using DefaultBaseKey and encryptionKey.
// If encryptionKey == 0, r is returned unchanged.
func NewReader(r io.Reader, encryptionKey uint64) io.Reader {
	rd, _ := NewReaderWithBase(r, encryptionKey, defaultBaseKey[:])
	return rd
}

// NewReaderWithBase wraps r in a streaming XOR decryptor using baseKey and encryptionKey.
func NewReaderWithBase(r io.Reader, encryptionKey uint64, baseKey []byte) (io.Reader, error) {
	if r == nil {
		return nil, errors.New("umabundle: reader cannot be nil")
	}
	keys, err := DeriveKeyWithBase(encryptionKey, baseKey)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return r, nil
	}
	return &xorReader{r: r, keys: keys}, nil
}

type xorReader struct {
	r    io.Reader
	keys []byte
	pos  int64
}

func (xr *xorReader) Read(p []byte) (int, error) {
	n, err := xr.r.Read(p)
	if n > 0 {
		xorAtOffset(p[:n], xr.pos, xr.keys)
		xr.pos += int64(n)
	}
	return n, err
}

// NewReaderAt wraps ra in a stateless random-access XOR decryptor using DefaultBaseKey.
// If encryptionKey == 0, ra is returned unchanged.
func NewReaderAt(ra io.ReaderAt, encryptionKey uint64) io.ReaderAt {
	out, _ := NewReaderAtWithBase(ra, encryptionKey, defaultBaseKey[:])
	return out
}

// NewReaderAtWithBase wraps ra in a stateless random-access XOR decryptor using baseKey.
func NewReaderAtWithBase(ra io.ReaderAt, encryptionKey uint64, baseKey []byte) (io.ReaderAt, error) {
	if ra == nil {
		return nil, errors.New("umabundle: readerAt cannot be nil")
	}
	keys, err := DeriveKeyWithBase(encryptionKey, baseKey)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return ra, nil
	}
	return &xorReaderAt{ra: ra, keys: keys}, nil
}

type xorReaderAt struct {
	ra   io.ReaderAt
	keys []byte
}

func (xra *xorReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := xra.ra.ReadAt(p, off)
	if n > 0 {
		xorAtOffset(p[:n], off, xra.keys)
	}
	return n, err
}

// xorAtOffset XORs buf whose first byte corresponds to absolute file offset startOffset.
// Bytes with absolute offset < HeaderPlaintextSize are untouched.
func xorAtOffset(buf []byte, startOffset int64, keys []byte) {
	if len(buf) == 0 || len(keys) == 0 {
		return
	}
	begin := 0
	if startOffset < HeaderPlaintextSize {
		rem := HeaderPlaintextSize - startOffset
		if rem >= int64(len(buf)) {
			return
		}
		begin = int(rem)
	}

	keyLen := len(keys)
	keyIdx := int((startOffset + int64(begin)) % int64(keyLen))
	if keyIdx < 0 {
		keyIdx += keyLen
	}
	for i := begin; i < len(buf); i++ {
		buf[i] ^= keys[keyIdx]
		keyIdx++
		if keyIdx == keyLen {
			keyIdx = 0
		}
	}
}
