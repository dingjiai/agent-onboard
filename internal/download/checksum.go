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
)

// InvalidSHA256Error indicates that a caller-supplied ExpectedSHA256 digest is
// missing or is not a valid 64-character hexadecimal SHA-256 string (`RT-NEW-4`).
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

// ValidateSHA256Hex validates that raw is a non-empty 64-character ASCII hex
// SHA-256 digest (`^[0-9a-fA-F]{64}$`) and returns its lowercase canonical form.
func ValidateSHA256Hex(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", &InvalidSHA256Error{
			Raw:    raw,
			Reason: "安全红线：下载必须提供 SHA-256 校验值",
		}
	}
	if len(s) != 64 || !isASCIIHex64(s) {
		return "", &InvalidSHA256Error{
			Raw:    raw,
			Reason: fmt.Sprintf("无效的 SHA-256 校验值格式：%q（必须为 64 位十六进制字符）", raw),
		}
	}
	return strings.ToLower(s), nil
}

func isASCIIHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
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
	got := hex.EncodeToString(h.Sum(nil))
	if got != want {
		return fmt.Errorf("期望 %s，实际 %s", want, got)
	}
	return nil
}

// ParseSHASUMS256 extracts the SHA-256 hex digest for filename from a standard
// SHASUMS256.txt file. It handles leading UTF-8 BOMs, lines longer than 64 KiB,
// binary-mode '*' prefixes, filenames containing spaces, and prioritizes exact
// path matches before falling back to unambiguous basename matches.
func ParseSHASUMS256(content, filename string) (string, error) {
	target := normalizeShasumName(filename)
	if target == "" {
		return "", errors.New("目标文件名不能为空")
	}
	targetBase := path.Base(target)

	content = strings.TrimPrefix(content, "\xef\xbb\xbf")
	reader := bufio.NewReader(strings.NewReader(content))

	var basenameDigest string
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return "", fmt.Errorf("读取 SHASUMS256 内容失败：%w", readErr)
		}

		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			digestPart, namePart, ok := cutFirstWhitespace(trimmed)
			if ok {
				rawName := strings.TrimSpace(namePart)
				rawName = strings.TrimPrefix(rawName, "*")
				normName := normalizeShasumName(rawName)

				exactMatch := normName == target
				baseMatch := !exactMatch && normName != "" && path.Base(normName) == targetBase

				if exactMatch || baseMatch {
					if len(digestPart) != 64 || !isASCIIHex64(digestPart) {
						return "", fmt.Errorf("SHASUMS256 条目格式异常：%q", digestPart)
					}
					digest := strings.ToLower(digestPart)
					if exactMatch {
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
	return "", fmt.Errorf("在 SHASUMS256.txt 中未找到 %s 的校验值", filename)
}

func cutFirstWhitespace(s string) (head, tail string, ok bool) {
	idx := strings.IndexAny(s, " \t")
	if idx <= 0 {
		return "", "", false
	}
	return s[:idx], s[idx+1:], true
}

func normalizeShasumName(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, `\`, "/")
	s = strings.TrimPrefix(s, "./")
	return s
}
