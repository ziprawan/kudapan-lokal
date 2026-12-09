// Package masterdb resolves Uma Musume asset manifests and retrieves master.mdb.
package masterdb

import "kudapan_lokal/internal/umaclient"

// CalHName computes the CDN resource hashname for a manifest entry:
// uppercase unpadded Base32(SHA-1(bigEndian(checksum) || bigEndian(length) || name)).
// Signed int64 inputs preserve exact 64-bit two's-complement bit representation.
func CalHName(checksum, length int64, name string) string {
	return umaclient.CalHName(checksum, length, name)
}

// CalHNameBytes is the byte-slice variant of CalHName.
func CalHNameBytes(checksum, length int64, name []byte) string {
	return umaclient.CalHNameBytes(checksum, length, name)
}
