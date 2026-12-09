package unityfs

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// VersionType represents the Unity release channel suffix (a, b, c, f, p, x, u).
type VersionType uint8

const (
	VersionAlpha        VersionType = 0
	VersionBeta         VersionType = 1
	VersionChina        VersionType = 2
	VersionFinal        VersionType = 3
	VersionPatch        VersionType = 4
	VersionExperimental VersionType = 5
	VersionUnknown      VersionType = 255
)

// String returns the single-letter Unity release type marker.
func (t VersionType) String() string {
	switch t {
	case VersionAlpha:
		return "a"
	case VersionBeta:
		return "b"
	case VersionChina:
		return "c"
	case VersionFinal:
		return "f"
	case VersionPatch:
		return "p"
	case VersionExperimental:
		return "x"
	default:
		return "u"
	}
}

func parseVersionType(s string) VersionType {
	switch strings.ToLower(s) {
	case "a":
		return VersionAlpha
	case "b":
		return VersionBeta
	case "c":
		return VersionChina
	case "f":
		return VersionFinal
	case "p":
		return VersionPatch
	case "x":
		return VersionExperimental
	default:
		return VersionUnknown
	}
}

var unityVersionPattern = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)([a-zA-Z]+)?(\d+)?(.*)$`)

// UnityVersion represents a parsed Unity engine version string (e.g. "2022.3.62f2").
type UnityVersion struct {
	Major      int
	Minor      int
	Build      int
	Type       VersionType
	TypeNumber int
	TypeStr    string
	Postfix    string
	Raw        string
}

// ParseUnityVersion parses a Unity engine version string such as "2020.3.37f1" or "5.6.7".
func ParseUnityVersion(s string) (UnityVersion, error) {
	trimmed := strings.TrimSpace(s)
	m := unityVersionPattern.FindStringSubmatch(trimmed)
	if m == nil {
		return UnityVersion{}, fmt.Errorf("invalid unity version string %q", s)
	}
	major, err := strconv.Atoi(m[1])
	if err != nil {
		return UnityVersion{}, fmt.Errorf("parse unity major version %q: %w", s, err)
	}
	minor, err := strconv.Atoi(m[2])
	if err != nil {
		return UnityVersion{}, fmt.Errorf("parse unity minor version %q: %w", s, err)
	}
	build, err := strconv.Atoi(m[3])
	if err != nil {
		return UnityVersion{}, fmt.Errorf("parse unity build version %q: %w", s, err)
	}

	v := UnityVersion{
		Major:   major,
		Minor:   minor,
		Build:   build,
		Type:    VersionFinal,
		TypeStr: "f",
		Raw:     trimmed,
	}
	if m[4] != "" {
		v.Type = parseVersionType(m[4])
		if v.Type == VersionUnknown {
			v.TypeStr = m[4]
		} else {
			v.TypeStr = v.Type.String()
		}
	}
	if m[5] != "" {
		n, err := strconv.Atoi(m[5])
		if err != nil {
			return UnityVersion{}, fmt.Errorf("parse unity version type number %q: %w", s, err)
		}
		v.TypeNumber = n
	}
	v.Postfix = m[6]
	return v, nil
}

// String returns the canonical string representation of v.
func (v UnityVersion) String() string {
	if v.Raw != "" {
		return v.Raw
	}
	if v.TypeStr == "" && v.Type == VersionFinal && v.TypeNumber == 0 {
		return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Build)
	}
	ts := v.TypeStr
	if ts == "" {
		ts = v.Type.String()
	}
	return fmt.Sprintf("%d.%d.%d%s%d%s", v.Major, v.Minor, v.Build, ts, v.TypeNumber, v.Postfix)
}

// Compare compares v with other chronologically, returning -1, 0, or +1.
func (v UnityVersion) Compare(other UnityVersion) int {
	pairs := [5][2]int{
		{v.Major, other.Major},
		{v.Minor, other.Minor},
		{v.Build, other.Build},
		{int(v.Type), int(other.Type)},
		{v.TypeNumber, other.TypeNumber},
	}
	for _, p := range pairs {
		if p[0] < p[1] {
			return -1
		}
		if p[0] > p[1] {
			return 1
		}
	}
	return 0
}

// LessThan reports whether (v.Major, v.Minor, v.Build) < (major, minor, build).
func (v UnityVersion) LessThan(major, minor, build int) bool {
	if v.Major != major {
		return v.Major < major
	}
	if v.Minor != minor {
		return v.Minor < minor
	}
	return v.Build < build
}

// AtLeast reports whether (v.Major, v.Minor, v.Build) >= (major, minor, build).
func (v UnityVersion) AtLeast(major, minor, build int) bool {
	return !v.LessThan(major, minor, build)
}

// UsesOldArchiveFlags reports whether this Unity version uses the pre-alignment ArchiveFlagsOld
// bit definitions where 0x200 indicates Unity CN encryption rather than BlockInfoNeedPaddingAtStart.
// Matches K0lb3/UnityPy BundleFile.read_fs thresholds.
func (v UnityVersion) UsesOldArchiveFlags() bool {
	return v.Major < 2020 ||
		(v.Major == 2020 && v.LessThan(2020, 3, 34)) ||
		(v.Major == 2021 && v.LessThan(2021, 3, 2)) ||
		(v.Major == 2022 && v.LessThan(2022, 1, 1))
}

// NeedsHeaderBlockAlignment reports whether a 16-byte alignment padding is required
// immediately after the UnityFS header (bundle version >= 7 or Unity 2019.4.15+).
func (v UnityVersion) NeedsHeaderBlockAlignment(bundleVersion uint32) bool {
	return bundleVersion >= 7 || (v.Major == 2019 && v.AtLeast(2019, 4, 15))
}
