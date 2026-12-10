package selfupdate

import (
	"cmp"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

var reSemVerToken = regexp.MustCompile(`v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?)`)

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

func IsDevVersion(ver string) bool {
	if ver == "dev" {
		return true
	}
	if !strings.HasSuffix(ver, "-dev") || len(ver) <= 4 {
		return false
	}
	prefix := ver[:len(ver)-4]
	for i := 0; i < len(prefix); i++ {
		if !isIdentChar(prefix[i]) && prefix[i] != '.' {
			return false
		}
	}
	return true
}

func EvaluateUpdate(currentVer, remoteVer string, allowPrerelease bool) (bool, error) {
	rem, err := ParseSemVer(remoteVer)
	if err != nil {
		return false, fmt.Errorf(i18n.T("远端更新清单版本号无效：%w", "invalid remote update manifest version: %w"), err)
	}
	if IsDevVersion(currentVer) {
		if rem.IsPrerelease() && !allowPrerelease {
			return false, nil
		}
		if IsDevVersion(remoteVer) {
			if cur, curErr := ParseSemVer(currentVer); curErr == nil {
				return rem.Compare(cur) > 0, nil
			}
		}
		return true, nil
	}
	cur, err := ParseSemVer(currentVer)
	if err != nil {
		return false, fmt.Errorf(i18n.T("当前程序版本号无效：%w", "invalid current program version: %w"), err)
	}
	if cur.IsStable() && rem.IsPrerelease() && !allowPrerelease {
		return false, nil
	}
	return rem.Compare(cur) > 0, nil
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
