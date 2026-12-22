package masterdb

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"

	"kudapan_lokal/internal/bsv"
)

// DefaultJPCDNBaseURL is the fallback JP CDN base URL when server_list is empty.
const DefaultJPCDNBaseURL = "https://prd-storage-app-umamusume.akamaized.net/dl/"

// ParseJPResourceVersion parses a JP resource_version string of the form
// "<number>:<base64_data>" where the decoded bytes consist of a big-endian
// 7-bit VLQ length followed by a fixed 8-byte big-endian signed int64 checksum.
func ParseJPResourceVersion(resourceVersion string) (verNum string, length int64, checksum int64, err error) {
	trimmed := strings.TrimSpace(resourceVersion)
	parts := strings.SplitN(trimmed, ":", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return "", 0, 0, fmt.Errorf("invalid JP resource_version %q: expected <number>:<base64_data>", resourceVersion)
	}
	verNum = strings.TrimSpace(parts[0])
	b64Data := strings.TrimSpace(parts[1])

	raw, err := base64.StdEncoding.DecodeString(b64Data)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(b64Data)
		if err != nil {
			return "", 0, 0, fmt.Errorf("base64 decode JP resource_version %q: %w", resourceVersion, err)
		}
	}

	off := 0
	lenU64, err := bsv.ReadVLQ(raw, &off, 10)
	if err != nil {
		return "", 0, 0, fmt.Errorf("read JP resource_version VLQ length: %w", err)
	}
	if off+8 != len(raw) {
		return "", 0, 0, fmt.Errorf("invalid JP resource_version checksum bytes: expected 8 bytes at offset %d, got %d", off, len(raw)-off)
	}

	checksum = int64(binary.BigEndian.Uint64(raw[off : off+8]))
	if lenU64 == 0 {
		return "", 0, 0, errors.New("invalid JP resource_version: root manifest length is 0")
	}
	return verNum, int64(lenU64), checksum, nil
}

// JPRootManifestHashName computes the 32-character Base32 SHA-1 CDN hashname
// for the JP root manifest (name = "root") and returns it together with its
// expected compressed byte length.
func JPRootManifestHashName(resourceVersion string) (hashName string, length int64, err error) {
	var checksum int64
	_, length, checksum, err = ParseJPResourceVersion(resourceVersion)
	if err != nil {
		return "", 0, err
	}
	return CalHName(checksum, length, "root"), length, nil
}
