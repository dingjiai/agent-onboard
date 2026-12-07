package download

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// ProgressFunc receives downloaded bytes and total bytes (-1 if unknown).
type ProgressFunc func(downloaded, total int64)

// Options configures a verified download.
type Options struct {
	URL            string
	DestPath       string
	ExpectedSHA256 string
	HTTPClient     *http.Client
	MaxRetries     int
	Progress       ProgressFunc
}

// FetchFile downloads URL to DestPath with resume/retry and mandatory SHA-256 verification.
func FetchFile(ctx context.Context, opts Options) error {
	if strings.TrimSpace(opts.URL) == "" || strings.TrimSpace(opts.DestPath) == "" {
		return errors.New("下载地址和目标路径不能为空")
	}
	expected := strings.ToLower(strings.TrimSpace(opts.ExpectedSHA256))
	if expected == "" {
		return errors.New("安全红线：下载必须提供 SHA-256 校验值")
	}

	// If destination already exists and matches SHA-256, reuse it idempotently.
	if err := VerifySHA256(opts.DestPath, expected); err == nil {
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(opts.DestPath), 0o755); err != nil {
		return fmt.Errorf("创建下载目录失败：%w", err)
	}

	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 0}
	}
	retries := opts.MaxRetries
	if retries <= 0 {
		retries = 3
	}

	partPath := opts.DestPath + ".part"
	var lastErr error

	for attempt := 1; attempt <= retries; attempt++ {
		if err := downloadOnce(ctx, client, opts.URL, partPath, opts.Progress); err != nil {
			lastErr = err
			if attempt < retries && ctx.Err() == nil {
				time.Sleep(time.Duration(attempt) * time.Second)
				continue
			}
			return &ui.UserError{
				Title: "文件下载失败",
				Cause: fmt.Sprintf("下载 %s 失败：%v", opts.URL, lastErr),
				Fix: []string{
					"检查本机网络连接是否稳定后重试。",
					"如网络受限，可稍后再试或更换网络环境。",
				},
				Err: lastErr,
			}
		}

		if err := VerifySHA256(partPath, expected); err != nil {
			_ = os.Remove(partPath)
			return &ui.UserError{
				Title: "下载文件 SHA-256 校验未通过，已停止运行",
				Cause: fmt.Sprintf("文件校验不一致：%v", err),
				Fix: []string{
					"为保护电脑安全，已自动删除校验失败的文件。",
					"请检查网络是否被劫持或缓存损坏后重新运行。",
				},
				Err: err,
			}
		}

		if err := state.ReplaceFile(partPath, opts.DestPath); err != nil {
			return fmt.Errorf("保存下载文件失败：%w", err)
		}
		return nil
	}
	return lastErr
}

func downloadOnce(ctx context.Context, client *http.Client, targetURL, partPath string, progress ProgressFunc) error {
	var existingSize int64
	if info, err := os.Stat(partPath); err == nil && !info.IsDir() {
		existingSize = info.Size()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return err
	}
	if existingSize > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", existingSize))
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var (
		fileFlags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		offset    int64
		total     int64 = -1
	)
	switch resp.StatusCode {
	case http.StatusPartialContent:
		fileFlags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
		offset = existingSize
		if resp.ContentLength >= 0 {
			total = existingSize + resp.ContentLength
		}
	case http.StatusOK:
		offset = 0
		if resp.ContentLength >= 0 {
			total = resp.ContentLength
		}
	case http.StatusRequestedRangeNotSatisfiable:
		// Existing part might already be complete; let SHA-256 check decide.
		return nil
	default:
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	f, err := os.OpenFile(partPath, fileFlags, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	buf := make([]byte, 32*1024)
	downloaded := offset
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				return wErr
			}
			downloaded += int64(n)
			if progress != nil {
				progress(downloaded, total)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return readErr
		}
	}
	return f.Sync()
}

// VerifySHA256 verifies a file on disk matches expectedHex (case-insensitive).
func VerifySHA256(path, expectedHex string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	want := strings.ToLower(strings.TrimSpace(expectedHex))
	if got != want {
		return fmt.Errorf("期望 %s，实际 %s", want, got)
	}
	return nil
}

// ParseSHASUMS256 extracts the SHA-256 hex digest for filename from a standard SHASUMS256.txt file.
func ParseSHASUMS256(content, filename string) (string, error) {
	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		digest := strings.ToLower(strings.TrimSpace(fields[0]))
		name := strings.TrimPrefix(strings.TrimSpace(fields[1]), "*")
		if name == filename || filepath.Base(name) == filename {
			if len(digest) != 64 {
				return "", fmt.Errorf("SHASUMS256 条目格式异常：%q", digest)
			}
			return digest, nil
		}
	}
	return "", fmt.Errorf("在 SHASUMS256.txt 中未找到 %s 的校验值", filename)
}

// ExtractZip safely extracts zipPath into destDir with Zip Slip protection.
// When stripTopDir is true, a single shared top-level directory inside the zip is stripped.
func ExtractZip(zipPath, destDir string, stripTopDir bool) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("打开压缩包失败：%w", err)
	}
	defer r.Close()

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	cleanDest := filepath.Clean(destDir) + string(os.PathSeparator)

	for _, f := range r.File {
		relName := filepath.ToSlash(f.Name)
		if stripTopDir {
			if _, after, ok := strings.Cut(relName, "/"); ok {
				relName = after
			}
		}
		relName = strings.TrimPrefix(relName, "/")
		if relName == "" {
			continue
		}

		targetPath := filepath.Join(destDir, filepath.FromSlash(relName))
		cleanTarget := filepath.Clean(targetPath)
		if !strings.HasPrefix(cleanTarget, cleanDest) && cleanTarget != filepath.Clean(destDir) {
			return fmt.Errorf("压缩包包含非法路径：%s", f.Name)
		}

		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(cleanTarget, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(cleanTarget), 0o755); err != nil {
			return err
		}
		if err := extractZipFile(f, cleanTarget); err != nil {
			return err
		}
	}
	return nil
}

func extractZipFile(f *zip.File, targetPath string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	mode := f.Mode()
	if mode == 0 {
		mode = 0o644
	}
	out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, rc)
	return err
}
