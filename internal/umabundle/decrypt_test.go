package umabundle

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestDeriveKeyAndSymmetricXOR(t *testing.T) {
	// Zero key -> unencrypted (nil derived key).
	if k := DeriveKey(0); k != nil {
		t.Fatalf("DeriveKey(0) = %v, want nil", k)
	}
	if _, err := DeriveKeyWithBase(123, nil); err == nil {
		t.Fatalf("expected error for empty base key with non-zero encryption key")
	}

	// Verify exact bit-level key derivation with a high-bit uint64 key (negative int64 in SQLite).
	rawKey := int64(-5104767304539619447)
	encKey := uint64(rawKey)
	derived := DeriveKey(encKey)
	if len(derived) != 88 {
		t.Fatalf("len(DeriveKey) = %d, want 88", len(derived))
	}

	var kb [8]byte
	binary.LittleEndian.PutUint64(kb[:], encKey)
	base := DefaultBaseKey()
	for i := 0; i < len(base); i++ {
		for j := 0; j < 8; j++ {
			want := base[i] ^ kb[j]
			if derived[i*8+j] != want {
				t.Fatalf("derived[%d] = 0x%02x, want 0x%02x", i*8+j, derived[i*8+j], want)
			}
		}
	}

	// Build payload spanning across 256-byte plaintext header and multiple 88-byte key wraps
	// (256 % 88 == 80, wraps back to 0 at offset 264).
	plain := make([]byte, 1000)
	for i := range plain {
		plain[i] = byte((i*31 + 7) & 0xFF)
	}

	encrypted := Decrypt(plain, encKey)
	// First 256 bytes MUST be untouched.
	if !bytes.Equal(encrypted[:HeaderPlaintextSize], plain[:HeaderPlaintextSize]) {
		t.Fatalf("first %d bytes were modified", HeaderPlaintextSize)
	}
	// Byte 256 uses derived[256 % 88] == derived[80]; byte 264 uses derived[264 % 88] == derived[0].
	if encrypted[256] != (plain[256] ^ derived[80]) {
		t.Fatalf("offset 256 mismatch: got 0x%02x, want 0x%02x", encrypted[256], plain[256]^derived[80])
	}
	if encrypted[264] != (plain[264] ^ derived[0]) {
		t.Fatalf("offset 264 mismatch: got 0x%02x, want 0x%02x", encrypted[264], plain[264]^derived[0])
	}

	// Symmetric round-trip (Decrypt(encrypted) == plain).
	decrypted := Decrypt(encrypted, encKey)
	if !bytes.Equal(decrypted, plain) {
		t.Fatalf("round-trip decrypt mismatch")
	}

	// DecryptFile check.
	p := filepath.Join(t.TempDir(), "enc.bin")
	if err := os.WriteFile(p, encrypted, 0o644); err != nil {
		t.Fatalf("write enc file: %v", err)
	}
	fromFile, err := DecryptFile(p, encKey)
	if err != nil || !bytes.Equal(fromFile, plain) {
		t.Fatalf("DecryptFile failed: err=%v equal=%v", err, bytes.Equal(fromFile, plain))
	}
}

func TestStreamingReaderAndReaderAt(t *testing.T) {
	encKey := uint64(0x9E3779B97F4A7C15)
	plain := make([]byte, 1024)
	for i := range plain {
		plain[i] = byte(i & 0xFF)
	}
	encrypted := Decrypt(plain, encKey)

	// Verify NewReader produces identical bytes across arbitrary read chunk sizes crossing offset 256.
	for _, chunk := range []int{1, 7, 17, 255, 256, 257, 512, 1024} {
		rd := NewReader(bytes.NewReader(encrypted), encKey)
		var out bytes.Buffer
		buf := make([]byte, chunk)
		for {
			n, err := rd.Read(buf)
			if n > 0 {
				out.Write(buf[:n])
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("chunk=%d Read error: %v", chunk, err)
			}
		}
		if !bytes.Equal(out.Bytes(), plain) {
			t.Fatalf("NewReader mismatch for chunk=%d", chunk)
		}
	}

	// Verify NewReaderAt at arbitrary offsets (before, spanning, and after 256 & 88-byte boundaries).
	ra := NewReaderAt(bytes.NewReader(encrypted), encKey)
	for _, tc := range []struct {
		off int64
		n   int
	}{
		{0, 100},
		{250, 20},
		{256, 16},
		{257, 100},
		{343, 32},
		{344, 64},
		{900, 124},
	} {
		buf := make([]byte, tc.n)
		n, err := ra.ReadAt(buf, tc.off)
		if err != nil && err != io.EOF {
			t.Fatalf("ReadAt(%d,%d) err: %v", tc.off, tc.n, err)
		}
		if !bytes.Equal(buf[:n], plain[tc.off:tc.off+int64(n)]) {
			t.Fatalf("ReadAt(%d,%d) content mismatch", tc.off, tc.n)
		}
	}
}
