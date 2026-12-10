package download

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

// InvalidSHA256Error indicates that ExpectedSHA256 is missing or not a 64-char hex digest.
type InvalidSHA256Error struct {
	Raw    string
	Reason string
}

func (e *InvalidSHA256Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

// ValidateSHA256Hex validates a 64-character hexadecimal SHA-256 string and returns lowercase hex.
func ValidateSHA256Hex(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", &InvalidSHA256Error{Raw: raw, Reason: i18n.T("安全红线：下载必须提供 SHA-256 校验值", "security policy: a SHA-256 checksum is required for downloads")}
	}
	decoded, err := hex.DecodeString(s)
	if len(s) != 64 || err != nil || len(decoded) != sha256.Size {
		return "", &InvalidSHA256Error{
			Raw:    raw,
			Reason: i18n.Tf("无效的 SHA-256 校验值格式：%q（必须为 64 位十六进制字符）", "invalid SHA-256 checksum format: %q (must be 64 hexadecimal characters)", raw),
		}
	}
	return strings.ToLower(s), nil
}

// VerifySHA256 verifies a file on disk matches expectedHex (case-insensitive).
func VerifySHA256(filePath, expectedHex string) error {
	want, err := ValidateSHA256Hex(expectedHex)
	if err != nil {
		return err
	}
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf(i18n.T("期望 %s，实际 %s", "expected %s, got %s"), want, got)
	}
	return nil
}

// ParseSHASUMS256 extracts the SHA-256 hex digest for filename from SHASUMS256.txt content.
func ParseSHASUMS256(content, filename string) (string, error) {
	target := normalizeShasumPath(filename)
	if target == "" {
		return "", errors.New(i18n.T("目标文件名不能为空", "target filename cannot be empty"))
	}
	targetBase := path.Base(target)
	reader := bufio.NewReader(strings.NewReader(strings.TrimPrefix(content, "\xef\xbb\xbf")))

	var basenameDigest string
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return "", fmt.Errorf(i18n.T("读取 SHASUMS256 内容失败：%w", "failed to read SHASUMS256 content: %w"), readErr)
		}
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			if idx := strings.IndexAny(trimmed, " \t"); idx > 0 {
				digestPart := trimmed[:idx]
				rawName := strings.TrimPrefix(strings.TrimSpace(trimmed[idx+1:]), "*")
				normName := normalizeShasumPath(rawName)
				exact := normName == target
				base := !exact && normName != "" && path.Base(normName) == targetBase
				if exact || base {
					digest, err := ValidateSHA256Hex(digestPart)
					if err != nil {
						return "", fmt.Errorf(i18n.T("SHASUMS256 条目格式异常：%q", "malformed SHASUMS256 entry: %q"), digestPart)
					}
					if exact {
						return digest, nil
					}
					if basenameDigest == "" {
						basenameDigest = digest
					}
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	if basenameDigest != "" {
		return basenameDigest, nil
	}
	return "", fmt.Errorf(i18n.T("在 SHASUMS256.txt 中未找到 %s 的校验值", "checksum for %s not found in SHASUMS256.txt"), filename)
}

func normalizeShasumPath(name string) string {
	s := strings.ReplaceAll(strings.TrimSpace(name), `\`, "/")
	return strings.TrimPrefix(s, "./")
}
