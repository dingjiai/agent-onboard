package catalog

import (
	"cmp"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

var (
	reSemVerToken = regexp.MustCompile(`v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?)`)
	// reGitWindowsVersion matches Git for Windows version strings such as
	// "git version 2.56.1.windows.2" or "2.56.1.windows.1".
	reGitWindowsVersion = regexp.MustCompile(`\b(\d+)\.(\d+)\.(\d+)\.windows\.(\d+)\b`)
	// reFourPartVersion matches 4-part dot versions such as "2.56.1.2" or "1.22.10352.0".
	reFourPartVersion = regexp.MustCompile(`\bv?(\d+)\.(\d+)\.(\d+)\.(\d+)\b`)
)

// ExtractSemVer extracts the first valid SemVer 2.0.0 substring from noisy CLI
// version output (e.g. "2.1.337 (Claude Code)" or "codex-cli 0.175.0").
func ExtractSemVer(raw string) (string, bool) {
	for _, m := range reSemVerToken.FindAllStringSubmatch(strings.TrimSpace(raw), -1) {
		if len(m) >= 2 {
			if sv, err := ParseSemVer(m[1]); err == nil {
				return sv.String(), true
			}
		}
	}
	return "", false
}

// SemVer represents a strictly validated 3-part Semantic Version 2.0.0 value.
type SemVer struct {
	Major      uint64
	Minor      uint64
	Patch      uint64
	Prerelease string
	Build      string
}

func (v SemVer) IsPrerelease() bool { return v.Prerelease != "" }
func (v SemVer) IsStable() bool     { return v.Prerelease == "" }

func (v SemVer) String() string {
	s := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.Prerelease != "" {
		s += "-" + v.Prerelease
	}
	if v.Build != "" {
		s += "+" + v.Build
	}
	return s
}

func (v SemVer) Compare(other SemVer) int {
	if c := cmp.Compare(v.Major, other.Major); c != 0 {
		return c
	}
	if c := cmp.Compare(v.Minor, other.Minor); c != 0 {
		return c
	}
	if c := cmp.Compare(v.Patch, other.Patch); c != 0 {
		return c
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
	sa, sb := strings.Split(v.Prerelease, "."), strings.Split(other.Prerelease, ".")
	for i := 0; i < len(sa) && i < len(sb); i++ {
		if sa[i] == sb[i] {
			continue
		}
		na, nb := isASCIIAllDigits(sa[i]), isASCIIAllDigits(sb[i])
		switch {
		case na && nb:
			if c := cmp.Compare(len(sa[i]), len(sb[i])); c != 0 {
				return c
			}
			return cmp.Compare(sa[i], sb[i])
		case na && !nb:
			return -1
		case !na && nb:
			return 1
		default:
			return cmp.Compare(sa[i], sb[i])
		}
	}
	return cmp.Compare(len(sa), len(sb))
}

func ParseSemVer(raw string) (SemVer, error) {
	if raw == "" {
		return SemVer{}, fmt.Errorf(i18n.T("无效的语义化版本号 %q：版本不能为空", "invalid semantic version %q: version cannot be empty"), raw)
	}
	s := strings.TrimPrefix(raw, "v")
	if s == "" {
		return SemVer{}, fmt.Errorf(i18n.T("无效的语义化版本号 %q：缺少主次修订号", "invalid semantic version %q: missing MAJOR.MINOR.PATCH"), raw)
	}
	beforeBuild, build, hasBuild := strings.Cut(s, "+")
	if hasBuild && !validDotSegments(build, false) {
		return SemVer{}, fmt.Errorf(i18n.T("无效的语义化版本号 %q：构建元数据非法", "invalid semantic version %q: invalid build metadata"), raw)
	}
	core, pre, hasPre := strings.Cut(beforeBuild, "-")
	if hasPre && !validDotSegments(pre, true) {
		return SemVer{}, fmt.Errorf(i18n.T("无效的语义化版本号 %q：预发布标识非法", "invalid semantic version %q: invalid prerelease identifier"), raw)
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return SemVer{}, fmt.Errorf(i18n.T("无效的语义化版本号 %q：必须为 MAJOR.MINOR.PATCH 三段数字", "invalid semantic version %q: must be three numeric segments MAJOR.MINOR.PATCH"), raw)
	}
	var nums [3]uint64
	for i, p := range parts {
		if !isASCIIAllDigits(p) || (len(p) > 1 && p[0] == '0') {
			return SemVer{}, fmt.Errorf(i18n.T("无效的语义化版本号 %q：数字段 %q 非法", "invalid semantic version %q: invalid numeric segment %q"), raw, p)
		}
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return SemVer{}, fmt.Errorf(i18n.T("无效的语义化版本号 %q：%w", "invalid semantic version %q: %w"), raw, err)
		}
		nums[i] = n
	}
	return SemVer{Major: nums[0], Minor: nums[1], Patch: nums[2], Prerelease: pre, Build: build}, nil
}

func CompareSemVer(a, b string) (int, error) {
	va, err := ParseSemVer(a)
	if err != nil {
		return 0, err
	}
	vb, err := ParseSemVer(b)
	if err != nil {
		return 0, err
	}
	return va.Compare(vb), nil
}

func validDotSegments(s string, rejectLeadingZero bool) bool {
	if s == "" {
		return false
	}
	for _, id := range strings.Split(s, ".") {
		if id == "" {
			return false
		}
		for i := 0; i < len(id); i++ {
			if !isIdentChar(id[i]) {
				return false
			}
		}
		if rejectLeadingZero && isASCIIAllDigits(id) && len(id) > 1 && id[0] == '0' {
			return false
		}
	}
	return true
}

func isASCIIAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isIdentChar(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-'
}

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
	va, errA := ParseSemVer(fmt.Sprintf("%d.%d.%d-%s", v.Parts[0], v.Parts[1], v.Parts[2], v.Prerelease))
	vb, errB := ParseSemVer(fmt.Sprintf("%d.%d.%d-%s", other.Parts[0], other.Parts[1], other.Parts[2], other.Prerelease))
	if errA == nil && errB == nil {
		return va.Compare(vb)
	}
	return cmp.Compare(v.Prerelease, other.Prerelease)
}

// ParseVersion extracts and normalizes a version string from raw CLI/registry output.
// It preserves all 4 numeric segments for Git for Windows ("2.56.1.windows.2" -> "2.56.1.2")
// and MSIX/Appx packages ("1.22.10352.0"), while parsing 3-part SemVer tokens via ParseSemVer.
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

	if svStr, ok := ExtractSemVer(s); ok {
		if sv, err := ParseSemVer(svStr); err == nil {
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

// ParseDotParts parses a dot-separated unsigned numeric version string (e.g. "13.2.1",
// "1.22.10352.0", or "43690") into its numeric segments. Callers requiring at least two
// segments should check len(parts) >= 2.
func ParseDotParts(raw string) ([]uint64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, false
	}
	segs := strings.Split(s, ".")
	out := make([]uint64, len(segs))
	for i, seg := range segs {
		if !isASCIIAllDigits(seg) {
			return nil, false
		}
		n, err := strconv.ParseUint(seg, 10, 64)
		if err != nil {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}

// CompareDotParts compares two parsed numeric version segment slices,
// treating missing trailing segments as 0.
func CompareDotParts(a, b []uint64) int {
	n := max(len(a), len(b))
	for i := 0; i < n; i++ {
		var ai, bi uint64
		if i < len(a) {
			ai = a[i]
		}
		if i < len(b) {
			bi = b[i]
		}
		if c := cmp.Compare(ai, bi); c != 0 {
			return c
		}
	}
	return 0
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
