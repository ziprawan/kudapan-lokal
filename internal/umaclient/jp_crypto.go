package umaclient

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"

	"github.com/google/uuid"
	"github.com/pierrec/lz4/v4"
)

const (
	// JPSalt is appended to viewer_id + udid_str when deriving the JP SID digest.
	JPSalt = "r!I@mt8e5i="
	// JPBoundaryMarker is the Coneshell 0x74 (BOUNDARY) unauthenticated envelope marker.
	JPBoundaryMarker uint32 = 0x74
	// JPPubKeySize is the byte length of the JP server's Curve25519 public key (big-endian).
	JPPubKeySize = 32
	// JPTail20Size is the byte length of the per-build JP KDF constant pre52[32:52].
	JPTail20Size = 20
	// JPEnvelopeHeaderSize is the byte length of the plaintext 0x74 header before body_mp.
	JPEnvelopeHeaderSize = 0x78

	jpPCGMult uint64 = 0x5851F42D4C957F2D
)

var (
	curve25519P   = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 255), big.NewInt(19))
	curve25519PM2 = new(big.Int).Sub(curve25519P, big.NewInt(2))
	curve25519A24 = big.NewInt(121665)
	curve25519G   = big.NewInt(9)
)

// ComputeJPSID derives the 16-byte JP SID digest: md5(viewerID + udidStr + JPSalt).
func ComputeJPSID(viewerID, udidStr string) [16]byte {
	return md5.Sum([]byte(viewerID + udidStr + JPSalt))
}

func pcgKeystream(env []byte, n int) []byte {
	inc := (binary.BigEndian.Uint64(env[0x60:0x68]) << 1) | 1
	st := binary.BigEndian.Uint64(env[0x58:0x60]) + inc
	st = st*jpPCGMult + inc
	warmup := int(env[0x38] & 0xF)
	for i := 0; i < warmup; i++ {
		st = st*jpPCGMult + inc
	}
	out := make([]byte, n)
	for i := 0; i < n; i++ {
		old := st
		st = old*jpPCGMult + inc
		xsh := uint32((old >> 0x2D) ^ (old >> 0x1B))
		rot := uint((old >> 0x3B) & 0x1F)
		lo := xsh & 0xFF
		out[i] = byte(((lo << ((32 - rot) & 0x1F)) & 0xFF) | ((xsh >> rot) & 0xFF))
	}
	return out
}

func modAdd(a, b *big.Int) *big.Int {
	r := new(big.Int).Add(a, b)
	if r.Cmp(curve25519P) >= 0 {
		r.Sub(r, curve25519P)
	}
	return r
}

func modSub(a, b *big.Int) *big.Int {
	r := new(big.Int).Sub(a, b)
	if r.Sign() < 0 {
		r.Add(r, curve25519P)
	}
	return r
}

func modMul(a, b *big.Int) *big.Int {
	r := new(big.Int).Mul(a, b)
	r.Mod(r, curve25519P)
	return r
}

// x25519Ladder computes scalar multiplication k*u on Curve25519 over p = 2^255 - 19.
// It expects u already reduced modulo p (matching int.from_bytes(pubkey_be, "big") % p).
func x25519Ladder(k, u *big.Int) *big.Int {
	x1 := new(big.Int).Mod(u, curve25519P)
	x2 := big.NewInt(1)
	z2 := big.NewInt(0)
	x3 := new(big.Int).Set(x1)
	z3 := big.NewInt(1)
	swap := uint(0)

	for t := 254; t >= 0; t-- {
		kt := k.Bit(t)
		swap ^= kt
		if swap != 0 {
			x2, x3 = x3, x2
			z2, z3 = z3, z2
		}
		swap = kt

		A := modAdd(x2, z2)
		AA := modMul(A, A)
		B := modSub(x2, z2)
		BB := modMul(B, B)
		E := modSub(AA, BB)
		C := modAdd(x3, z3)
		D := modSub(x3, z3)
		DA := modMul(D, A)
		CB := modMul(C, B)
		x3 = modAdd(DA, CB)
		x3 = modMul(x3, x3)
		z3 = modSub(DA, CB)
		z3 = modMul(z3, z3)
		z3 = modMul(x1, z3)
		x2 = modMul(AA, BB)
		z2 = modMul(E, modAdd(AA, modMul(curve25519A24, E)))
	}
	if swap != 0 {
		x2, x3 = x3, x2
		z2, z3 = z3, z2
	}

	z2Inv := new(big.Int).Exp(z2, curve25519PM2, curve25519P)
	return modMul(x2, z2Inv)
}

func bigIntToLE32(v *big.Int) [32]byte {
	var be [32]byte
	v.FillBytes(be[:])
	var le [32]byte
	for i := 0; i < 32; i++ {
		le[i] = be[31-i]
	}
	return le
}

func spnWhiten(sbox32, md5hdr, keyfb16 []byte) [16]byte {
	var state [16]byte
	copy(state[:], sbox32[:16])
	for p := 0; p < 16; p++ {
		c := md5hdr[p]
		a := c ^ state[p]
		n1 := a & 0xF
		b := c ^ sbox32[n1]
		n2 := b & 0xF
		old := state[n2]
		state[n2] = old ^ a
		cc := old ^ c
		state[cc&0xF] ^= b
		c ^= keyfb16[cc&0xF]
		state[c&0xF] ^= cc
		state[n1] ^= c
	}
	return state
}

// JPSealedRequest holds the sealed Coneshell 0x74 wire payload and derived key material
// needed to decrypt the corresponding server reply.
type JPSealedRequest struct {
	Wire       []byte
	ECExport   [32]byte
	SBox       [32]byte
	CTRHeader  [36]byte
	GCMTag     [16]byte
	Ciphertext []byte
}

// SealJPRequest encrypts bodyMP into a JP Coneshell 0x74 (BOUNDARY) wire payload.
func SealJPRequest(pubKey [JPPubKeySize]byte, tail20 [JPTail20Size]byte, sid [16]byte, udid uuid.UUID, seed [32]byte, bodyMP []byte) (*JPSealedRequest, error) {
	// Step 3: construct plaintext 0x74 envelope header (120 bytes) + body_mp.
	env := make([]byte, JPEnvelopeHeaderSize+len(bodyMP))
	binary.LittleEndian.PutUint32(env[0x00:0x04], JPBoundaryMarker)
	copy(env[0x04:0x24], pubKey[:])
	copy(env[0x24:0x38], tail20[:])
	copy(env[0x38:0x48], sid[:])
	copy(env[0x48:0x58], udid[:])
	copy(env[0x58:0x78], seed[:])
	copy(env[0x78:], bodyMP)

	// Step 4: PCG64-XSH-RR ephemeral scalar k and X25519 key derivation.
	ks130 := pcgKeystream(env, 130)
	k := new(big.Int).SetBytes(ks130[:32])
	k.Rsh(k, 1)
	k.SetBit(k, 254, 1)
	k.SetBit(k, 0, 0)
	k.SetBit(k, 1, 0)
	k.SetBit(k, 2, 0)

	ecExport := bigIntToLE32(x25519Ladder(k, curve25519G))
	ecU := new(big.Int).SetBytes(pubKey[:])
	ecU.Mod(ecU, curve25519P)
	sbox := bigIntToLE32(x25519Ladder(k, ecU))

	// Step 5: AES-256-CTR encrypt 36-byte ctr_header.
	var ctrPlain [36]byte
	ctrPlain[0] = 0x00
	ctrPlain[1] = 0x00
	copy(ctrPlain[2:18], udid[:])
	copy(ctrPlain[18:36], ks130[96:114])

	ctrBlock, err := aes.NewCipher(sbox[:])
	if err != nil {
		return nil, fmt.Errorf("init aes-256-ctr cipher: %w", err)
	}
	var ctrHeader [36]byte
	cipher.NewCTR(ctrBlock, ecExport[:16]).XORKeyStream(ctrHeader[:], ctrPlain[:])

	// Step 6: SPN whitening & AES-128-GCM seal with 16-byte IV.
	whitened := spnWhiten(sbox[:], udid[:], tail20[:16])

	keyInput := make([]byte, 0, 16+32+16+20)
	keyInput = append(keyInput, whitened[:]...)
	keyInput = append(keyInput, sbox[:]...)
	keyInput = append(keyInput, udid[:]...)
	keyInput = append(keyInput, tail20[:]...)
	gcmKey := md5.Sum(keyInput)

	ivInput := make([]byte, 0, 32+16+16)
	ivInput = append(ivInput, ecExport[:]...)
	ivInput = append(ivInput, sid[:]...)
	ivInput = append(ivInput, udid[:]...)
	gcmIV := md5.Sum(ivInput)

	aad := make([]byte, 0, 20+16+16)
	aad = append(aad, tail20[:]...)
	aad = append(aad, sid[:]...)
	aad = append(aad, udid[:]...)

	gcmBlock, err := aes.NewCipher(gcmKey[:])
	if err != nil {
		return nil, fmt.Errorf("init aes-128-gcm cipher: %w", err)
	}
	gcm, err := cipher.NewGCMWithNonceSize(gcmBlock, 16)
	if err != nil {
		return nil, fmt.Errorf("init 16-byte-iv aes-128-gcm: %w", err)
	}
	sealed := gcm.Seal(nil, gcmIV[:], bodyMP, aad)
	if len(sealed) < 16 {
		return nil, errors.New("aes-128-gcm produced truncated output")
	}
	ct := append([]byte(nil), sealed[:len(sealed)-16]...)
	var tag [16]byte
	copy(tag[:], sealed[len(sealed)-16:])

	// Step 7: wire = LE32(len(ct)+0x54) || ec_export(32) || ctr_header(36) || tag(16) || ct.
	wire := make([]byte, 4+32+36+16+len(ct))
	binary.LittleEndian.PutUint32(wire[0:4], uint32(len(ct)+0x54))
	copy(wire[4:36], ecExport[:])
	copy(wire[36:72], ctrHeader[:])
	copy(wire[72:88], tag[:])
	copy(wire[88:], ct)

	return &JPSealedRequest{
		Wire:       wire,
		ECExport:   ecExport,
		SBox:       sbox,
		CTRHeader:  ctrHeader,
		GCMTag:     tag,
		Ciphertext: ct,
	}, nil
}

// OpenJPReply decrypts a JP Coneshell reply wire payload using the request's sbox, sid, and udid,
// and performs raw LZ4-block decompression when out_size > 0.
func OpenJPReply(replyWire []byte, sbox [32]byte, sid [16]byte, udid uuid.UUID) ([]byte, error) {
	if len(replyWire) < 36 {
		return nil, fmt.Errorf("jp reply wire too short (%d bytes, need at least 36)", len(replyWire))
	}
	outSize := binary.LittleEndian.Uint32(replyWire[0:4])
	iv := replyWire[4:20]
	tag := replyWire[20:36]
	ct := replyWire[36:]

	keyInput := make([]byte, 0, 32+16+16)
	keyInput = append(keyInput, sbox[:]...)
	keyInput = append(keyInput, sid[:]...)
	keyInput = append(keyInput, udid[:]...)
	replyKey := md5.Sum(keyInput)

	aad := make([]byte, 0, 16+16)
	aad = append(aad, sid[:]...)
	aad = append(aad, udid[:]...)

	block, err := aes.NewCipher(replyKey[:])
	if err != nil {
		return nil, fmt.Errorf("init jp reply aes-128-gcm cipher: %w", err)
	}
	gcm, err := cipher.NewGCMWithNonceSize(block, 16)
	if err != nil {
		return nil, fmt.Errorf("init jp reply 16-byte-iv gcm: %w", err)
	}

	ctAndTag := make([]byte, 0, len(ct)+16)
	ctAndTag = append(ctAndTag, ct...)
	ctAndTag = append(ctAndTag, tag...)

	pt, err := gcm.Open(nil, iv, ctAndTag, aad)
	if err != nil {
		return nil, fmt.Errorf("decrypt jp reply aes-128-gcm: %w", err)
	}

	if outSize == 0 {
		return pt, nil
	}
	if uint64(outSize) > uint64(maxResponseBytes) {
		return nil, fmt.Errorf("jp reply uncompressed size %d exceeds max limit %d", outSize, maxResponseBytes)
	}

	dst := make([]byte, int(outSize))
	n, err := lz4.UncompressBlock(pt, dst)
	if err != nil {
		return nil, fmt.Errorf("decompress jp reply lz4 block (out_size=%d): %w", outSize, err)
	}
	return dst[:n], nil
}
