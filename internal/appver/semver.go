package appver

import (
	"strconv"
	"strings"
)

// CompareSemVer compares two dot-separated numeric version strings (e.g. "1.35.3"
// vs "1.36.0"), stripping an optional leading "v"/"V" and zero-padding shorter
// segment lists. It returns (-1, true), (0, true), or (1, true) when both inputs
// are valid numeric versions, or (0, false) if either is invalid.
func CompareSemVer(a, b string) (int, bool) {
	pa, ok := parseSemVer(a)
	if !ok {
		return 0, false
	}
	pb, ok := parseSemVer(b)
	if !ok {
		return 0, false
	}

	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var va, vb int
		if i < len(pa) {
			va = pa[i]
		}
		if i < len(pb) {
			vb = pb[i]
		}
		if va < vb {
			return -1, true
		}
		if va > vb {
			return 1, true
		}
	}
	return 0, true
}

// HighestSemVer returns the highest valid semantic version among versions
// (trimmed, stripping any leading "v"/"V"), or "" if none are valid.
func HighestSemVer(versions ...string) string {
	best := ""
	for _, raw := range versions {
		cleaned := strings.TrimSpace(raw)
		if cleaned == "" {
			continue
		}
		if strings.HasPrefix(cleaned, "v") || strings.HasPrefix(cleaned, "V") {
			cleaned = strings.TrimSpace(cleaned[1:])
		}
		if _, ok := parseSemVer(cleaned); !ok {
			continue
		}
		if best == "" {
			best = cleaned
			continue
		}
		if cmp, ok := CompareSemVer(cleaned, best); ok && cmp > 0 {
			best = cleaned
		}
	}
	return best
}

func parseSemVer(s string) ([]int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, false
	}
	if s[0] == 'v' || s[0] == 'V' {
		s = s[1:]
		if s == "" {
			return nil, false
		}
	}

	parts := strings.Split(s, ".")
	out := make([]int, len(parts))
	for i, part := range parts {
		if part == "" {
			return nil, false
		}
		for j := 0; j < len(part); j++ {
			if part[j] < '0' || part[j] > '9' {
				return nil, false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}
