package catalog

import (
	"cmp"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/selfupdate"
)

var (
	// reGitWindowsVersion matches Git for Windows version strings such as
	// "git version 2.56.1.windows.2" or "2.56.1.windows.1".
	reGitWindowsVersion = regexp.MustCompile(`\b(\d+)\.(\d+)\.(\d+)\.windows\.(\d+)\b`)
	// reFourPartVersion matches 4-part dot versions such as "2.56.1.2" or "1.22.10352.0".
	reFourPartVersion = regexp.MustCompile(`\bv?(\d+)\.(\d+)\.(\d+)\.(\d+)\b`)
)

// ParsedVersion represents either a 3-part SemVer 2.0.0 version or a 4-part numeric
// version (used by Git for Windows and Windows MSIX/Appx packages).
type ParsedVersion struct {
	Parts      [4]uint64
	HasFourth  bool
	Prerelease string
	Normalized string
}

// IsPrerelease reports whether this version carries a SemVer prerelease suffix.
func (v ParsedVersion) IsPrerelease() bool {
	return v.Prerelease != ""
}

// Compare compares v against other, returning -1, 0, or +1.
func (v ParsedVersion) Compare(other ParsedVersion) int {
	for i := 0; i < 4; i++ {
		if c := cmp.Compare(v.Parts[i], other.Parts[i]); c != 0 {
			return c
		}
	}
	if v.Prerelease == other.Prerelease {
		return 0
	}
	if v.Prerelease == "" {
		return 1
	}
	if other.Prerelease == "" {
		return -1
	}
	va, errA := selfupdate.ParseSemVer(fmt.Sprintf("%d.%d.%d-%s", v.Parts[0], v.Parts[1], v.Parts[2], v.Prerelease))
	vb, errB := selfupdate.ParseSemVer(fmt.Sprintf("%d.%d.%d-%s", other.Parts[0], other.Parts[1], other.Parts[2], other.Prerelease))
	if errA == nil && errB == nil {
		return va.Compare(vb)
	}
	return cmp.Compare(v.Prerelease, other.Prerelease)
}

// ParseVersion extracts and normalizes a version string from raw CLI/registry output.
// It preserves all 4 numeric segments for Git for Windows ("2.56.1.windows.2" -> "2.56.1.2")
// and MSIX/Appx packages ("1.22.10352.0"), while delegating 3-part SemVer tokens to
// internal/selfupdate.
func ParseVersion(raw string) (ParsedVersion, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ParsedVersion{}, false
	}

	if m := reGitWindowsVersion.FindStringSubmatch(s); len(m) == 5 {
		if parts, ok := parseUintQuad(m[1], m[2], m[3], m[4]); ok {
			return ParsedVersion{
				Parts:      parts,
				HasFourth:  true,
				Normalized: fmt.Sprintf("%d.%d.%d.%d", parts[0], parts[1], parts[2], parts[3]),
			}, true
		}
	}

	if m := reFourPartVersion.FindStringSubmatch(s); len(m) == 5 {
		if parts, ok := parseUintQuad(m[1], m[2], m[3], m[4]); ok {
			return ParsedVersion{
				Parts:      parts,
				HasFourth:  true,
				Normalized: fmt.Sprintf("%d.%d.%d.%d", parts[0], parts[1], parts[2], parts[3]),
			}, true
		}
	}

	if svStr, ok := selfupdate.ExtractSemVer(s); ok {
		if sv, err := selfupdate.ParseSemVer(svStr); err == nil {
			return ParsedVersion{
				Parts:      [4]uint64{sv.Major, sv.Minor, sv.Patch, 0},
				HasFourth:  false,
				Prerelease: sv.Prerelease,
				Normalized: sv.String(),
			}, true
		}
	}

	return ParsedVersion{}, false
}

func parseUintQuad(a, b, c, d string) ([4]uint64, bool) {
	var out [4]uint64
	for i, s := range []string{a, b, c, d} {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return [4]uint64{}, false
		}
		out[i] = n
	}
	return out, true
}

// NormalizeVersion returns the canonical normalized version string (e.g. "2.56.1.2" or "22.14.0")
// when raw can be parsed, or strings.TrimSpace(raw) otherwise.
func NormalizeVersion(raw string) string {
	if pv, ok := ParseVersion(raw); ok {
		return pv.Normalized
	}
	return strings.TrimSpace(raw)
}

// CompareVersion compares two version strings, returning (-1|0|1, true) when both parse.
func CompareVersion(a, b string) (int, bool) {
	va, okA := ParseVersion(a)
	vb, okB := ParseVersion(b)
	if !okA || !okB {
		return 0, false
	}
	return va.Compare(vb), true
}

// MeetsMinVersion reports whether current satisfies current >= minVersion.
// An empty minVersion is always satisfied. Prerelease current versions never satisfy
// a stable minimum version floor.
func MeetsMinVersion(current, minVersion string) bool {
	minStr := strings.TrimSpace(minVersion)
	if minStr == "" {
		return true
	}
	cur, okCur := ParseVersion(current)
	floor, okFloor := ParseVersion(minStr)
	if !okCur || !okFloor {
		return false
	}
	if cur.IsPrerelease() && !floor.IsPrerelease() {
		return false
	}
	return cur.Compare(floor) >= 0
}

// IsUpdateAvailable reports whether remote is strictly newer than current.
// Stable installs never treat a prerelease remote version as an available update.
func IsUpdateAvailable(current, remote string) bool {
	remStr := strings.TrimSpace(remote)
	if remStr == "" {
		return false
	}
	cur, okCur := ParseVersion(current)
	rem, okRem := ParseVersion(remStr)
	if !okCur || !okRem {
		return false
	}
	if !cur.IsPrerelease() && rem.IsPrerelease() {
		return false
	}
	return rem.Compare(cur) > 0
}
