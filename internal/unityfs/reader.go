package unityfs

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
)

const defaultMaxCStringLen = 32767

// binaryReader is a bounds-checked cursor over an in-memory byte slice with switchable byte order.
type binaryReader struct {
	buf   []byte
	pos   int
	order binary.ByteOrder
}

func newBinaryReader(buf []byte, order binary.ByteOrder) *binaryReader {
	if order == nil {
		order = binary.BigEndian
	}
	return &binaryReader{
		buf:   buf,
		order: order,
	}
}

func (r *binaryReader) position() int          { return r.pos }
func (r *binaryReader) length() int            { return len(r.buf) }
func (r *binaryReader) remaining() int         { return len(r.buf) - r.pos }
func (r *binaryReader) setOrder(o binary.ByteOrder) {
	if o != nil {
		r.order = o
	}
}

func (r *binaryReader) seek(pos int) error {
	if pos < 0 || pos > len(r.buf) {
		return fmt.Errorf("seek offset %d out of range [0,%d]: %w", pos, len(r.buf), io.ErrUnexpectedEOF)
	}
	r.pos = pos
	return nil
}

func (r *binaryReader) align(alignment int) error {
	if alignment <= 1 {
		return nil
	}
	rem := r.pos % alignment
	if rem == 0 {
		return nil
	}
	next := r.pos + (alignment - rem)
	if next > len(r.buf) {
		return fmt.Errorf("align(%d) at offset %d exceeds length %d: %w", alignment, r.pos, len(r.buf), io.ErrUnexpectedEOF)
	}
	r.pos = next
	return nil
}

func (r *binaryReader) readBytesView(n int) ([]byte, error) {
	if n < 0 {
		return nil, fmt.Errorf("negative read length %d", n)
	}
	if n > r.remaining() {
		return nil, fmt.Errorf("read %d bytes at offset %d (remaining %d): %w", n, r.pos, r.remaining(), io.ErrUnexpectedEOF)
	}
	out := r.buf[r.pos : r.pos+n]
	r.pos += n
	return out, nil
}

func (r *binaryReader) readBytes(n int) ([]byte, error) {
	view, err := r.readBytesView(n)
	if err != nil {
		return nil, err
	}
	out := make([]byte, n)
	copy(out, view)
	return out, nil
}

func (r *binaryReader) readBool() (bool, error) {
	b, err := r.readUint8()
	if err != nil {
		return false, err
	}
	return b != 0, nil
}

func (r *binaryReader) readUint8() (uint8, error) {
	if r.remaining() < 1 {
		return 0, io.ErrUnexpectedEOF
	}
	v := r.buf[r.pos]
	r.pos++
	return v, nil
}

func (r *binaryReader) readInt8() (int8, error) {
	v, err := r.readUint8()
	return int8(v), err
}

func (r *binaryReader) readUint16() (uint16, error) {
	b, err := r.readBytesView(2)
	if err != nil {
		return 0, err
	}
	return r.order.Uint16(b), nil
}

func (r *binaryReader) readInt16() (int16, error) {
	v, err := r.readUint16()
	return int16(v), err
}

func (r *binaryReader) readUint32() (uint32, error) {
	b, err := r.readBytesView(4)
	if err != nil {
		return 0, err
	}
	return r.order.Uint32(b), nil
}

func (r *binaryReader) readInt32() (int32, error) {
	v, err := r.readUint32()
	return int32(v), err
}

func (r *binaryReader) readUint64() (uint64, error) {
	b, err := r.readBytesView(8)
	if err != nil {
		return 0, err
	}
	return r.order.Uint64(b), nil
}

func (r *binaryReader) readInt64() (int64, error) {
	v, err := r.readUint64()
	return int64(v), err
}

func (r *binaryReader) readFloat32() (float32, error) {
	v, err := r.readUint32()
	if err != nil {
		return 0, err
	}
	return math.Float32frombits(v), nil
}

func (r *binaryReader) readFloat64() (float64, error) {
	v, err := r.readUint64()
	if err != nil {
		return 0, err
	}
	return math.Float64frombits(v), nil
}

func (r *binaryReader) readCString(maxLen int) (string, error) {
	if maxLen <= 0 {
		maxLen = defaultMaxCStringLen
	}
	rem := r.remaining()
	if rem == 0 {
		return "", fmt.Errorf("unterminated c-string at EOF: %w", io.ErrUnexpectedEOF)
	}
	searchLen := rem
	capped := false
	if searchLen > maxLen {
		searchLen = maxLen
		capped = true
	}
	window := r.buf[r.pos : r.pos+searchLen]
	idx := bytes.IndexByte(window, 0)
	if idx < 0 {
		if capped {
			r.pos += searchLen
			return string(window), nil
		}
		return "", fmt.Errorf("unterminated c-string at offset %d: %w", r.pos, io.ErrUnexpectedEOF)
	}
	s := string(window[:idx])
	r.pos += idx + 1
	return s, nil
}

func (r *binaryReader) readAlignedString() (string, error) {
	n, err := r.readInt32()
	if err != nil {
		return "", err
	}
	if n < 0 {
		return "", fmt.Errorf("negative string length %d", n)
	}
	b, err := r.readBytesView(int(n))
	if err != nil {
		return "", err
	}
	s := string(b)
	if err := r.align(4); err != nil {
		return "", err
	}
	return s, nil
}

func (r *binaryReader) readByteArray() ([]byte, error) {
	n, err := r.readInt32()
	if err != nil {
		return nil, err
	}
	if n < 0 {
		return nil, fmt.Errorf("negative byte array length %d", n)
	}
	return r.readBytes(int(n))
}
