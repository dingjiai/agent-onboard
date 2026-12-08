package selfupdate

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
)

// SemVer represents a strictly validated 3-part Semantic Version 2.0.0 value.
type SemVer struct {
	Major      uint64
	Minor      uint64
	Patch      uint64
	Prerelease string
	Build      string
}

// IsPrerelease reports whether v carries a pre-release identifier.
func (v SemVer) IsPrerelease() bool {
	return v.Prerelease != ""
}

// IsStable reports whether v is a normal (non-prerelease) release.
func (v SemVer) IsStable() bool {
	return v.Prerelease == ""
}

// String formats v in canonical MAJOR.MINOR.PATCH[-PRERELEASE][+BUILD] form without a leading 'v'.
func (v SemVer) String() string {
	var b strings.Builder
	b.WriteString(strconv.FormatUint(v.Major, 10))
	b.WriteByte('.')
	b.WriteString(strconv.FormatUint(v.Minor, 10))
	b.WriteByte('.')
	b.WriteString(strconv.FormatUint(v.Patch, 10))
	if v.Prerelease != "" {
		b.WriteByte('-')
		b.WriteString(v.Prerelease)
	}
	if v.Build != "" {
		b.WriteByte('+')
		b.WriteString(v.Build)
	}
	return b.String()
}

// Compare compares v with other according to SemVer 2.0.0 §11 precedence rules.
// Build metadata is ignored when determining version precedence.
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

	sa := strings.Split(v.Prerelease, ".")
	sb := strings.Split(other.Prerelease, ".")
	for i := 0; i < len(sa) && i < len(sb); i++ {
		if sa[i] == sb[i] {
			continue
		}
		numA := isASCIIAllDigits(sa[i])
		numB := isASCIIAllDigits(sb[i])
		switch {
		case numA && numB:
			// Validated numeric identifiers have no leading zeros, so digit length
			// followed by lexical order compares arbitrary-precision integers without overflow.
			if c := cmp.Compare(len(sa[i]), len(sb[i])); c != 0 {
				return c
			}
			return cmp.Compare(sa[i], sb[i])
		case numA && !numB:
			return -1
		case !numA && numB:
			return 1
		default:
			return cmp.Compare(sa[i], sb[i])
		}
	}
	return cmp.Compare(len(sa), len(sb))
}

// ParseSemVer parses a strict 3-part SemVer 2.0.0 version string
// ([v]MAJOR.MINOR.PATCH[-PRERELEASE][+BUILD]).
//
// At most one leading lowercase 'v' is accepted; uppercase 'V', double prefixes
// ("vV0.1.2"), partial versions ("0.1", "v0.1", "v1"), 4-part versions, signs,
// leading zeros on numeric segments, and malformed prerelease/build identifiers
// are rejected.
func ParseSemVer(raw string) (SemVer, error) {
	if raw == "" {
		return SemVer{}, fmt.Errorf("无效的语义化版本号 %q：版本不能为空", raw)
	}
	s := raw
	if strings.HasPrefix(s, "v") {
		s = s[1:]
	}
	if s == "" {
		return SemVer{}, fmt.Errorf("无效的语义化版本号 %q：缺少主次修订号", raw)
	}

	beforeBuild, build, hasBuild := strings.Cut(s, "+")
	if hasBuild {
		if err := validateBuildMetadata(build); err != nil {
			return SemVer{}, fmt.Errorf("无效的语义化版本号 %q：%w", raw, err)
		}
	}

	core, pre, hasPre := strings.Cut(beforeBuild, "-")
	if hasPre {
		if err := validatePrerelease(pre); err != nil {
			return SemVer{}, fmt.Errorf("无效的语义化版本号 %q：%w", raw, err)
		}
	}

	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return SemVer{}, fmt.Errorf("无效的语义化版本号 %q：必须包含严格的 MAJOR.MINOR.PATCH 三段数字", raw)
	}

	var nums [3]uint64
	for i, part := range parts {
		n, err := parseStrictCoreUint(part)
		if err != nil {
			return SemVer{}, fmt.Errorf("无效的语义化版本号 %q：%w", raw, err)
		}
		nums[i] = n
	}

	return SemVer{
		Major:      nums[0],
		Minor:      nums[1],
		Patch:      nums[2],
		Prerelease: pre,
		Build:      build,
	}, nil
}

// CompareSemVer parses and compares two strict SemVer 2.0.0 version strings.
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

// IsDevVersion reports whether ver explicitly denotes a local development build
// ("dev" or a non-empty "<prefix>-dev" tag such as "0.1.0-dev").
func IsDevVersion(ver string) bool {
	if ver == "dev" {
		return true
	}
	if !strings.HasSuffix(ver, "-dev") || len(ver) <= len("-dev") {
		return false
	}
	prefix := ver[:len(ver)-len("-dev")]
	for i := 0; i < len(prefix); i++ {
		c := prefix[i]
		if !isIdentChar(c) && c != '.' {
			return false
		}
	}
	return true
}

// EvaluateUpdate performs a fail-closed SemVer 2.0.0 update decision between
// currentVer and remoteVer.
//
//   - remoteVer MUST always be valid SemVer 2.0.0; any invalid remote version
//     returns an error (fail-closed).
//   - Local dev builds ("dev" or "*-dev", e.g. "0.1.0-dev") may upgrade to a
//     valid remote release, subject to allowPrerelease when remoteVer is a
//     pre-release. Any other unparseable currentVer returns an error (fail-closed).
//   - Stable local builds (Prerelease == "") will NOT upgrade to a pre-release
//     remoteVer unless allowPrerelease is true.
func EvaluateUpdate(currentVer, remoteVer string, allowPrerelease bool) (bool, error) {
	rem, err := ParseSemVer(remoteVer)
	if err != nil {
		return false, fmt.Errorf("远端更新清单版本号无效：%w", err)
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
		return false, fmt.Errorf("当前程序版本号无效：%w", err)
	}

	if cur.IsStable() && rem.IsPrerelease() && !allowPrerelease {
		return false, nil
	}
	return rem.Compare(cur) > 0, nil
}

func parseStrictCoreUint(seg string) (uint64, error) {
	if seg == "" {
		return 0, fmt.Errorf("数字段不能为空")
	}
	if !isASCIIAllDigits(seg) {
		return 0, fmt.Errorf("数字段 %q 仅允许无符号 ASCII 数字", seg)
	}
	if len(seg) > 1 && seg[0] == '0' {
		return 0, fmt.Errorf("数字段 %q 不允许前导零", seg)
	}
	n, err := strconv.ParseUint(seg, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("数字段 %q 超出范围：%w", seg, err)
	}
	return n, nil
}

func validatePrerelease(pre string) error {
	if pre == "" {
		return fmt.Errorf("预发布标识不能为空")
	}
	for _, id := range strings.Split(pre, ".") {
		if id == "" {
			return fmt.Errorf("预发布标识段不能为空")
		}
		allDigits := true
		for i := 0; i < len(id); i++ {
			c := id[i]
			if !isIdentChar(c) {
				return fmt.Errorf("预发布标识 %q 包含非法字符", id)
			}
			if c < '0' || c > '9' {
				allDigits = false
			}
		}
		if allDigits && len(id) > 1 && id[0] == '0' {
			return fmt.Errorf("纯数字预发布标识 %q 不允许前导零", id)
		}
	}
	return nil
}

func validateBuildMetadata(build string) error {
	if build == "" {
		return fmt.Errorf("构建元数据不能为空")
	}
	for _, id := range strings.Split(build, ".") {
		if id == "" {
			return fmt.Errorf("构建元数据段不能为空")
		}
		for i := 0; i < len(id); i++ {
			if !isIdentChar(id[i]) {
				return fmt.Errorf("构建元数据 %q 包含非法字符", id)
			}
		}
	}
	return nil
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
	return (c >= '0' && c <= '9') ||
		(c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z') ||
		c == '-'
}
