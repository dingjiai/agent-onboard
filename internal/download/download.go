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
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// DefaultIdleTimeout is the maximum time a download request or body read may
// stall without progress before being aborted and retried.
// Exposed as a package var so tests can lower it for fast stall verification.
var DefaultIdleTimeout = 45 * time.Second

// RetryBaseDelay controls the retry sleep duration (attempt * RetryBaseDelay).
// Exposed as a package var so tests can keep retries fast.
var RetryBaseDelay = time.Second

// ProgressFunc receives downloaded bytes and total bytes (-1 if unknown).
type ProgressFunc func(downloaded, total int64)

// Options configures a verified download.
type Options struct {
	URL            string
	DestPath       string
	ExpectedSHA256 string
	HTTPClient     *http.Client
	MaxRetries     int
	IdleTimeout    time.Duration
	Progress       ProgressFunc
}

// DefaultHTTPClient constructs an HTTP client with sensible dial, TLS, and
// response-header timeouts while avoiding a fixed total transfer timeout so
// legitimate large downloads can complete over slow connections.
func DefaultHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   0,
	}
}

// FetchFile downloads URL to DestPath with resume/retry, idle-stall protection,
// corrupted .part self-healing, and mandatory SHA-256 verification.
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
		client = DefaultHTTPClient()
	}
	retries := opts.MaxRetries
	if retries <= 0 {
		retries = 3
	}
	idleTimeout := opts.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = DefaultIdleTimeout
	}

	partPath := opts.DestPath + ".part"
	healedOnce := false

	for {
		resumed, err := downloadWithRetries(ctx, client, opts.URL, partPath, retries, idleTimeout, opts.Progress)
		if err != nil {
			return &ui.UserError{
				Title: "文件下载失败",
				Cause: fmt.Sprintf("下载 %s 失败：%v", opts.URL, err),
				Fix: []string{
					"检查本机网络连接是否稳定后重试。",
					"如网络受限，可稍后再试或更换网络环境。",
				},
				Err: err,
			}
		}

		if err := VerifySHA256(partPath, expected); err != nil {
			_ = state.RemoveAllWithRetry(partPath)
			if resumed && !healedOnce {
				// Resumed .part was corrupted or stale: delete it and perform
				// ONE clean full-file redownload from scratch before failing.
				healedOnce = true
				continue
			}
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
}

// FetchFileFromMirrors tries each non-empty URL in urls sequentially via FetchFile,
// returning immediately when any mirror succeeds. If all mirrors fail, it returns
// a concise combined error listing each mirror's failure.
func FetchFileFromMirrors(ctx context.Context, client *http.Client, urls []string, destPath, expectedSHA256 string, progress ProgressFunc) error {
	if strings.TrimSpace(destPath) == "" {
		return errors.New("目标路径不能为空")
	}
	expected := strings.ToLower(strings.TrimSpace(expectedSHA256))
	if expected == "" {
		return errors.New("安全红线：下载必须提供 SHA-256 校验值")
	}
	var cleanURLs []string
	for _, u := range urls {
		if trimmed := strings.TrimSpace(u); trimmed != "" {
			cleanURLs = append(cleanURLs, trimmed)
		}
	}
	if len(cleanURLs) == 0 {
		return errors.New("下载地址列表不能为空")
	}

	if err := VerifySHA256(destPath, expected); err == nil {
		return nil
	}

	partPath := destPath + ".part"
	var (
		summaries []string
		rawErrs   []error
	)
	for i, u := range cleanURLs {
		err := FetchFile(ctx, Options{
			URL:            u,
			DestPath:       destPath,
			ExpectedSHA256: expected,
			HTTPClient:     client,
			Progress:       progress,
		})
		if err == nil {
			return nil
		}
		summaries = append(summaries, fmt.Sprintf("[%d] %s: %v", i+1, u, err))
		rawErrs = append(rawErrs, fmt.Errorf("%s: %w", u, err))
		// Clean any partial bytes from the failed mirror before trying the next mirror.
		_ = state.RemoveAllWithRetry(partPath)
		if ctx.Err() != nil {
			break
		}
	}

	joined := errors.Join(rawErrs...)
	return &ui.UserError{
		Title: "所有镜像源均下载失败",
		Cause: fmt.Sprintf("共尝试 %d 个镜像源均未成功。", len(summaries)),
		Fix: []string{
			"检查本机网络连接是否正常，或稍后重试。",
			"如处于企业代理/防火墙环境，请确认已正确配置系统代理。",
		},
		Err: fmt.Errorf("%s (%w)", strings.Join(summaries, "; "), joined),
	}
}

func downloadWithRetries(ctx context.Context, client *http.Client, targetURL, partPath string, retries int, idleTimeout time.Duration, progress ProgressFunc) (bool, error) {
	var lastErr error
	for attempt := 1; attempt <= retries; attempt++ {
		resumed, err := downloadOnce(ctx, client, targetURL, partPath, idleTimeout, progress)
		if err == nil {
			return resumed, nil
		}
		lastErr = err
		if attempt < retries && ctx.Err() == nil {
			delay := time.Duration(attempt) * RetryBaseDelay
			if delay > 0 {
				t := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					t.Stop()
					return false, ctx.Err()
				case <-t.C:
				}
			}
			continue
		}
		return false, lastErr
	}
	return false, lastErr
}

func downloadOnce(ctx context.Context, client *http.Client, targetURL, partPath string, idleTimeout time.Duration, progress ProgressFunc) (bool, error) {
	var existingSize int64
	if info, err := os.Stat(partPath); err == nil && !info.IsDir() {
		existingSize = info.Size()
	}

	attemptCtx, attemptCancel := context.WithCancel(ctx)
	defer attemptCancel()

	var (
		idleTimedOut atomic.Bool
		timer        *time.Timer
	)
	if idleTimeout > 0 {
		timer = time.AfterFunc(idleTimeout, func() {
			idleTimedOut.Store(true)
			attemptCancel()
		})
		defer timer.Stop()
	}

	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return false, err
	}
	if existingSize > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", existingSize))
	}

	resp, err := client.Do(req)
	if err != nil {
		if idleTimedOut.Load() {
			return false, fmt.Errorf("下载连接响应超时（超过 %s 无数据）: %w", idleTimeout, context.DeadlineExceeded)
		}
		return false, err
	}
	defer resp.Body.Close()

	if timer != nil {
		timer.Reset(idleTimeout)
	}

	var (
		fileFlags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		offset    int64
		total     int64 = -1
		resumed   bool
	)
	switch resp.StatusCode {
	case http.StatusPartialContent:
		fileFlags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
		offset = existingSize
		resumed = existingSize > 0
		if resp.ContentLength >= 0 {
			total = existingSize + resp.ContentLength
		}
	case http.StatusOK:
		offset = 0
		resumed = false
		if resp.ContentLength >= 0 {
			total = resp.ContentLength
		}
	case http.StatusRequestedRangeNotSatisfiable:
		// Existing part might already be complete (or corrupted/oversized); let SHA-256 check decide.
		return existingSize > 0, nil
	default:
		return false, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	f, err := os.OpenFile(partPath, fileFlags, 0o644)
	if err != nil {
		return false, err
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()

	buf := make([]byte, 32*1024)
	downloaded := offset
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if timer != nil {
				timer.Reset(idleTimeout)
			}
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				return resumed, wErr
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
			if idleTimedOut.Load() {
				return resumed, fmt.Errorf("下载数据流中断超时（超过 %s 无数据）: %w", idleTimeout, context.DeadlineExceeded)
			}
			return resumed, readErr
		}
	}
	if err := f.Sync(); err != nil {
		return resumed, err
	}
	closed = true
	if err := f.Close(); err != nil {
		return resumed, err
	}
	return resumed, nil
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
