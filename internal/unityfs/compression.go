package unityfs

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"

	"github.com/pierrec/lz4/v4"
	"github.com/ulikunitz/xz/lzma"
)

// CompressionType identifies the compression codec encoded in UnityFS archive or block flags (bits 0..5).
type CompressionType uint8

const (
	CompressionNone  CompressionType = 0
	CompressionLZMA  CompressionType = 1
	CompressionLZ4   CompressionType = 2
	CompressionLZ4HC CompressionType = 3
	CompressionLZHAM CompressionType = 4
)

// String returns the human-readable compression algorithm name.
func (c CompressionType) String() string {
	switch c {
	case CompressionNone:
		return "None"
	case CompressionLZMA:
		return "LZMA"
	case CompressionLZ4:
		return "LZ4"
	case CompressionLZ4HC:
		return "LZ4HC"
	case CompressionLZHAM:
		return "LZHAM"
	default:
		return fmt.Sprintf("Unknown(%d)", uint8(c))
	}
}

// Decompressor decodes a compressed UnityFS block into exactly uncompressedSize bytes.
type Decompressor func(src []byte, uncompressedSize int) ([]byte, error)

func decompressBlock(comp CompressionType, src []byte, uncompressedSize int, cfg *parseConfig) ([]byte, error) {
	if uncompressedSize < 0 {
		return nil, fmt.Errorf("negative uncompressed size %d", uncompressedSize)
	}
	if uncompressedSize == 0 {
		return []byte{}, nil
	}
	if cfg != nil && cfg.customDecompressors != nil {
		if fn, ok := cfg.customDecompressors[comp]; ok && fn != nil {
			out, err := fn(src, uncompressedSize)
			if err != nil {
				return nil, fmt.Errorf("custom decompress %s: %w", comp, err)
			}
			if len(out) != uncompressedSize {
				return nil, fmt.Errorf("custom decompress %s returned %d bytes, want %d", comp, len(out), uncompressedSize)
			}
			return out, nil
		}
	}

	switch comp {
	case CompressionNone:
		if len(src) != uncompressedSize {
			return nil, fmt.Errorf("uncompressed block size mismatch: got %d bytes, want %d", len(src), uncompressedSize)
		}
		out := make([]byte, uncompressedSize)
		copy(out, src)
		return out, nil

	case CompressionLZ4, CompressionLZ4HC:
		dst := make([]byte, uncompressedSize)
		n, err := lz4.UncompressBlock(src, dst)
		if err != nil {
			return nil, fmt.Errorf("decompress %s block: %w", comp, err)
		}
		if n != uncompressedSize {
			return nil, fmt.Errorf("decompress %s block: got %d bytes, want %d", comp, n, uncompressedSize)
		}
		return dst, nil

	case CompressionLZMA:
		return decompressLZMA(src, uncompressedSize, cfg.maxLZMADictSize)

	case CompressionLZHAM:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedCompression, comp)

	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedCompression, comp)
	}
}

func decompressLZMA(src []byte, uncompressedSize int, maxDictSize uint32) ([]byte, error) {
	if len(src) < 5 {
		return nil, fmt.Errorf("lzma block too short (%d bytes): %w", len(src), io.ErrUnexpectedEOF)
	}
	dictSize := binary.LittleEndian.Uint32(src[1:5])
	if maxDictSize > 0 && dictSize > maxDictSize {
		return nil, fmt.Errorf("lzma dictionary size %d exceeds limit %d: %w", dictSize, maxDictSize, ErrSizeLimitExceeded)
	}

	// UnityFS stores a 5-byte LZMA properties header (props + dictSize LE) without the
	// 8-byte uncompressed size field expected by classic .lzma readers.
	var hdr [13]byte
	copy(hdr[0:5], src[0:5])
	binary.LittleEndian.PutUint64(hdr[5:13], uint64(uncompressedSize))

	dictCap := int(dictSize)
	if dictCap < lzma.MinDictCap {
		dictCap = lzma.MinDictCap
	}
	rc := lzma.ReaderConfig{DictCap: dictCap}
	lr, err := rc.NewReader(io.MultiReader(bytes.NewReader(hdr[:]), bytes.NewReader(src[5:])))
	if err != nil {
		return nil, fmt.Errorf("init lzma reader: %w", err)
	}

	dst := make([]byte, uncompressedSize)
	if _, err := io.ReadFull(lr, dst); err != nil {
		return nil, fmt.Errorf("decompress lzma block: %w", err)
	}
	return dst, nil
}
