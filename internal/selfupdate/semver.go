package selfupdate

import (
	"fmt"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/i18n"
)

// SemVer is an alias for catalog.SemVer.
type SemVer = catalog.SemVer

// ExtractSemVer delegates to catalog.ExtractSemVer.
func ExtractSemVer(raw string) (string, bool) {
	return catalog.ExtractSemVer(raw)
}

// ParseSemVer delegates to catalog.ParseSemVer.
func ParseSemVer(raw string) (SemVer, error) {
	return catalog.ParseSemVer(raw)
}

// CompareSemVer delegates to catalog.CompareSemVer.
func CompareSemVer(a, b string) (int, error) {
	return catalog.CompareSemVer(a, b)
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
