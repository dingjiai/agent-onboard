//go:build !windows

package selfupdate

import (
	"fmt"
	"os"
	"strings"
)

// VerifyBinarySignature is a no-op when expectedSubject is empty. On non-Windows
// platforms, a non-empty expectedSubject fails closed because Windows Authenticode
// verification is only available on Windows.
func VerifyBinarySignature(path, expectedSubject string) error {
	if strings.TrimSpace(expectedSubject) == "" {
		return nil
	}
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("数字签名校验失败：文件路径为空")
	}
	return fmt.Errorf("数字签名校验失败：当前平台不支持 Windows Authenticode 签名校验")
}

func matchSignerSubject(subjects []string, expected string) bool {
	needle := strings.ToLower(strings.TrimSpace(expected))
	if needle == "" {
		return true
	}
	for _, subj := range subjects {
		if strings.Contains(strings.ToLower(subj), needle) {
			return true
		}
	}
	return false
}

func isTransientLockErr(_ error) bool {
	return false
}

func replaceFileAtomic(source, target string) error {
	return os.Rename(source, target)
}
