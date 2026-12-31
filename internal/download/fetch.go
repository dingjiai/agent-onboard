package download

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// DefaultUserAgent identifies agent-onboard to upstream mirrors (avoiding WAF 403s
// triggered by Go's default "Go-http-client/1.1" header on mirrors such as TUNA).
const DefaultUserAgent = "agent-onboard/1.0"

const (
	defaultParallelChunkBytes = 4 << 20 // 4 MiB per Range chunk
	defaultMinParallelBytes   = 8 << 20 // 8 MiB threshold to trigger parallel Range
	maxParallelConcurrency    = 8
)

var errParallelUnsupported = errors.New("parallel range download unsupported")

// DefaultIdleTimeout bounds how long a download may stall without progress before retry.
var DefaultIdleTimeout = 45 * time.Second

// RetryBaseDelay controls linear retry backoff (attempt * RetryBaseDelay).
var RetryBaseDelay = time.Second

// HTTPStatusError represents a non-2xx HTTP response status.
type HTTPStatusError struct {
	StatusCode int
}

func (e *HTTPStatusError) Error() string { return fmt.Sprintf("HTTP %d", e.StatusCode) }

// IsRetryableHTTPStatus reports whether status is a transient gateway/rate-limit error.
func IsRetryableHTTPStatus(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests,
		http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout,
		520, 521, 522, 523, 524:
		return true
	default:
		return false
	}
}

type idleTimeoutError struct{ msg string }

func (e *idleTimeoutError) Error() string { return e.msg }
func (e *idleTimeoutError) Unwrap() error { return context.DeadlineExceeded }

type partResetError struct{ msg string }

func (e *partResetError) Error() string { return e.msg }

// IsRetryableError reports whether an error from an HTTP/download attempt is
// worth retrying on the same URL using an explicit transient allowlist.
func IsRetryableError(err error) bool {
	if err == nil {
		return false
	}
	var idleErr *idleTimeoutError
	var resetErr *partResetError
	if errors.As(err, &idleErr) || errors.As(err, &resetErr) {
		return true
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var shaErr *InvalidSHA256Error
	if errors.As(err, &shaErr) {
		return false
	}
	var statusErr *HTTPStatusError
	if errors.As(err, &statusErr) {
		return IsRetryableHTTPStatus(statusErr.StatusCode)
	}
	var pathErr *os.PathError
	var linkErr *os.LinkError
	if errors.As(err, &pathErr) || errors.As(err, &linkErr) ||
		errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrInvalid) || errors.Is(err, os.ErrExist) {
		return false
	}
	var redirectErr *netutil.RedirectPolicyError
	if errors.As(err, &redirectErr) {
		return false
	}
	if cat, _ := netutil.ClassifyNetworkError(err, netutil.ProxyConfig{}); cat == "tls" {
		return false
	}
	lower := strings.ToLower(err.Error())
	for _, pat := range []string{
		"unsupported protocol scheme", "missing protocol scheme", "invalid control character",
		"first path segment in url cannot contain colon",
	} {
		if strings.Contains(lower, pat) {
			return false
		}
	}

	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return dnsErr.IsTimeout || dnsErr.IsTemporary
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	for _, token := range []string{
		"connection reset", "connection refused", "connection aborted", "forcibly closed",
		"broken pipe", "unexpected eof", "i/o timeout", "timed out", "tls handshake timeout",
		"temporary failure", "server misbehaving", "try again", "network is unreachable",
		"no route to host", "host is down", "server sent goaway", "stream error:",
		"transport is closing",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

// ProgressFunc receives downloaded bytes and total bytes (-1 if unknown).
type ProgressFunc func(downloaded, total int64)

// Options configures a file download (with mandatory SHA-256 verification unless SkipSHA256 is set).
type Options struct {
	URL              string
	DestPath         string
	ExpectedSHA256   string
	SkipSHA256       bool
	HTTPClient       *http.Client
	MaxBytes         int64
	MaxRetries       int
	IdleTimeout      time.Duration
	Concurrency      int   // >1 enables parallel HTTP/1.1 Range chunk downloads when supported
	ChunkBytes       int64 // optional chunk size for parallel Range downloads (default 4 MiB)
	MinParallelBytes int64 // minimum Content-Length to trigger parallel Range downloads (default 8 MiB)
	Progress         ProgressFunc
}

// DefaultHTTPClient returns an HTTP client configured with resolved system/env proxy settings.
func DefaultHTTPClient() *http.Client {
	return NewHTTPClient(netutil.ResolveProxy(context.Background()))
}

// NewHTTPClient returns an HTTP client configured with cfg and no fixed total transfer deadline.
func NewHTTPClient(cfg netutil.ProxyConfig) *http.Client {
	return netutil.NewHTTPClient(0, cfg)
}

// FetchFile downloads opts.URL to opts.DestPath with .part resume, stall timeout,
// corrupted-part self-healing, and mandatory SHA-256 verification.
func FetchFile(ctx context.Context, opts Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(opts.URL) == "" || strings.TrimSpace(opts.DestPath) == "" {
		return errors.New(i18n.T("下载地址和目标路径不能为空", "download URL and destination path cannot be empty"))
	}
	var expected string
	if !opts.SkipSHA256 || strings.TrimSpace(opts.ExpectedSHA256) != "" {
		var err error
		expected, err = ValidateSHA256Hex(opts.ExpectedSHA256)
		if err != nil {
			return err
		}
		if VerifySHA256(opts.DestPath, expected) == nil {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(opts.DestPath), 0o755); err != nil {
		return fmt.Errorf(i18n.T("创建下载目录失败：%w", "failed to create download directory: %w"), err)
	}

	client := opts.HTTPClient
	if client == nil {
		client = NewHTTPClient(netutil.ResolveProxy(ctx))
		defer client.CloseIdleConnections()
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
	safeURL := redact.StripURLCredentials(opts.URL)
	healedOnce := false

	for {
		var resumed bool
		var err error
		usedParallel := false
		if opts.Concurrency > 1 {
			if info, sErr := os.Stat(partPath); sErr != nil || info.Size() == 0 {
				usedParallel, err = tryDownloadParallelRanges(ctx, client, opts, partPath, retries, idleTimeout)
			}
		}
		if !usedParallel {
			resumed, err = downloadWithRetries(ctx, client, opts.URL, partPath, opts.MaxBytes, retries, idleTimeout, opts.Progress)
		}
		if err != nil {
			return &ui.UserError{
				Title: i18n.T("文件下载失败", "File download failed"),
				Cause: i18n.Tf("下载 %s 失败：%v", "failed to download %s: %v", safeURL, redact.ScrubText(err.Error())),
				Fix: []string{
					i18n.T("检查本机网络连接是否稳定后重试。", "Check that your network connection is stable and try again."),
					i18n.T("如网络受限，可稍后再试或更换网络环境。", "If your network is restricted, try again later or switch networks."),
				},
				Err: err,
			}
		}
		if expected != "" {
			if err := VerifySHA256(partPath, expected); err != nil {
				_ = fsutil.RemoveAllWithRetry(partPath)
				if resumed && !healedOnce {
					healedOnce = true
					continue
				}
				return &ui.UserError{
					Title: i18n.T("下载文件 SHA-256 校验未通过，已停止运行", "Downloaded file failed SHA-256 verification; operation stopped"),
					Cause: i18n.Tf("文件校验不一致：%v", "checksum mismatch: %v", err),
					Fix: []string{
						i18n.T("为保护电脑安全，已自动删除校验失败的文件。", "To protect your computer, the failed file has been automatically deleted."),
						i18n.T("请检查网络是否被劫持或缓存损坏后重新运行。", "Check for network tampering or corrupted cache and run again."),
					},
					Err: err,
				}
			}
		} else if fi, sErr := os.Stat(partPath); sErr != nil || fi.Size() == 0 {
			_ = fsutil.RemoveAllWithRetry(partPath)
			return errors.New(i18n.T("下载文件为空", "downloaded file is empty"))
		}
		if err := fsutil.ReplaceFile(partPath, opts.DestPath); err != nil {
			return fmt.Errorf(i18n.T("保存下载文件失败：%w", "failed to save downloaded file: %w"), err)
		}
		return nil
	}
}

// FetchFileFromMirrors tries each URL sequentially until one succeeds and verifies SHA-256.
func FetchFileFromMirrors(ctx context.Context, client *http.Client, urls []string, destPath, expectedSHA256 string, progress ProgressFunc) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(destPath) == "" {
		return errors.New(i18n.T("目标路径不能为空", "destination path cannot be empty"))
	}
	expected, err := ValidateSHA256Hex(expectedSHA256)
	if err != nil {
		return err
	}
	var cleanURLs []string
	for _, u := range urls {
		if t := strings.TrimSpace(u); t != "" {
			cleanURLs = append(cleanURLs, t)
		}
	}
	if len(cleanURLs) == 0 {
		return errors.New(i18n.T("下载地址列表不能为空", "download URL list cannot be empty"))
	}
	if VerifySHA256(destPath, expected) == nil {
		return nil
	}
	if client == nil {
		client = NewHTTPClient(netutil.ResolveProxy(ctx))
		defer client.CloseIdleConnections()
	}

	partPath := destPath + ".part"
	var errs []error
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
		errs = append(errs, fmt.Errorf("[%d] %s: %w", i+1, redact.StripURLCredentials(u), err))
		_ = fsutil.RemoveAllWithRetry(partPath)
		if ctx.Err() != nil {
			break
		}
	}
	return &ui.UserError{
		Title: i18n.T("所有镜像源均下载失败", "Download failed from all mirrors"),
		Cause: i18n.Tf("共尝试 %d 个镜像源均未成功。", "Tried %d mirror(s) without success.", len(errs)),
		Fix: []string{
			i18n.T("检查本机网络连接是否正常，或稍后重试。", "Check your network connection or try again later."),
			i18n.T("如处于企业代理/防火墙环境，请确认已正确配置系统代理。", "If you are behind a corporate proxy/firewall, make sure the system proxy is configured properly."),
		},
		Err: errors.Join(errs...),
	}
}

// FetchBytesOptions configures FetchBytesFromMirrors.
type FetchBytesOptions struct {
	Client          *http.Client
	MaxBytes        int64
	Timeout         time.Duration
	MaxAttempts     int
	RetryBaseDelay  time.Duration
	ShouldStopRetry func(error) bool
	Validate        func([]byte) error
}

// FetchBytesFromMirrors fetches bounded response bytes from urls in order,
// retrying transient errors per URL with linear backoff.
func FetchBytesFromMirrors(ctx context.Context, urls []string, opts FetchBytesOptions) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(urls) == 0 {
		return nil, errors.New(i18n.T("下载地址列表不能为空", "download URL list cannot be empty"))
	}
	client := opts.Client
	if client == nil {
		client = NewHTTPClient(netutil.ResolveProxy(ctx))
		defer client.CloseIdleConnections()
	}
	maxAttempts := opts.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	var rawErrs []error
	for i, targetURL := range urls {
		var lastErr error
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			body, err := fetchBytesOnce(ctx, client, targetURL, timeout, opts.MaxBytes, opts.Validate)
			if err == nil {
				return body, nil
			}
			lastErr = err
			if (opts.ShouldStopRetry != nil && opts.ShouldStopRetry(err)) || !IsRetryableError(err) {
				break
			}
			if attempt < maxAttempts && ctx.Err() == nil {
				if delay := time.Duration(attempt) * opts.RetryBaseDelay; delay > 0 {
					t := time.NewTimer(delay)
					select {
					case <-ctx.Done():
						t.Stop()
						return nil, ctx.Err()
					case <-t.C:
					}
				}
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if len(urls) == 1 {
			return nil, lastErr
		}
		rawErrs = append(rawErrs, fmt.Errorf("[%d] %s: %w", i+1, redact.StripURLCredentials(targetURL), lastErr))
	}
	return nil, errors.Join(rawErrs...)
}

func fetchBytesOnce(ctx context.Context, client *http.Client, targetURL string, timeout time.Duration, maxBytes int64, validate func([]byte) error) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &HTTPStatusError{StatusCode: resp.StatusCode}
	}
	var reader io.Reader = resp.Body
	if maxBytes > 0 {
		reader = io.LimitReader(resp.Body, maxBytes+1)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if maxBytes > 0 && int64(len(body)) > maxBytes {
		return nil, fmt.Errorf(i18n.T("远端响应超出体积上限（%d 字节）", "remote response exceeds size limit (%d bytes)"), maxBytes)
	}
	if validate != nil {
		if err := validate(body); err != nil {
			return nil, err
		}
	}
	return body, nil
}

func downloadWithRetries(ctx context.Context, client *http.Client, targetURL, partPath string, maxBytes int64, retries int, idleTimeout time.Duration, progress ProgressFunc) (bool, error) {
	var lastErr error
	for attempt := 1; attempt <= retries; attempt++ {
		resumed, err := downloadOnce(ctx, client, targetURL, partPath, maxBytes, idleTimeout, progress)
		if err == nil {
			return resumed, nil
		}
		lastErr = err
		if !IsRetryableError(err) {
			return false, lastErr
		}
		if attempt < retries && ctx.Err() == nil {
			if delay := time.Duration(attempt) * RetryBaseDelay; delay > 0 {
				t := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					t.Stop()
					return false, ctx.Err()
				case <-t.C:
				}
			}
		}
	}
	return false, lastErr
}

func downloadOnce(ctx context.Context, client *http.Client, targetURL, partPath string, maxBytes int64, idleTimeout time.Duration, progress ProgressFunc) (bool, error) {
	var existingSize int64
	if info, err := os.Stat(partPath); err == nil && !info.IsDir() {
		existingSize = info.Size()
		if maxBytes > 0 && existingSize > maxBytes {
			_ = fsutil.RemoveAllWithRetry(partPath)
			existingSize = 0
		}
	}

	attemptCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var idleTimedOut atomic.Bool
	var timer *time.Timer
	if idleTimeout > 0 {
		timer = time.AfterFunc(idleTimeout, func() {
			idleTimedOut.Store(true)
			cancel()
		})
		defer timer.Stop()
	}

	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	if existingSize > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", existingSize))
	}

	resp, err := client.Do(req)
	if err != nil {
		if idleTimedOut.Load() && ctx.Err() == nil {
			return false, &idleTimeoutError{msg: i18n.Tf("下载连接响应超时（超过 %s 无数据）", "download connection timed out (no data for over %s)", idleTimeout)}
		}
		return false, err
	}
	defer resp.Body.Close()
	if timer != nil {
		timer.Reset(idleTimeout)
	}

	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	var offset int64
	var resumed bool
	var partialSpan int64
	var hasPartialRange bool
	var partialTotal int64 = -1
	switch resp.StatusCode {
	case http.StatusPartialContent:
		cr := strings.TrimSpace(resp.Header.Get("Content-Range"))
		start, end, crTotal, ok := parsePartialContentRange(cr)
		if !ok {
			_ = fsutil.RemoveAllWithRetry(partPath)
			return false, &partResetError{msg: i18n.Tf("HTTP 206 Content-Range 格式无效：%q", "invalid HTTP 206 Content-Range: %q", cr)}
		}
		switch {
		case existingSize > 0 && start == existingSize:
			flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
			offset = existingSize
			resumed = true
		case start == 0:
			offset = 0
		default:
			_ = fsutil.RemoveAllWithRetry(partPath)
			return false, &partResetError{msg: i18n.Tf("HTTP 206 Content-Range 起始偏移不匹配：%q", "HTTP 206 Content-Range mismatch: %q", cr)}
		}
		// Enforce MaxBytes before range/Content-Length mismatch resets so safety-limit
		// overflows fail fast instead of triggering retry loops.
		if maxBytes > 0 && ((crTotal > 0 && crTotal > maxBytes) || end >= maxBytes || (resp.ContentLength >= 0 && resp.ContentLength > maxBytes-offset)) {
			_ = fsutil.RemoveAllWithRetry(partPath)
			return false, fmt.Errorf(i18n.T("下载文件体积超出安全上限（%d 字节）", "download size exceeds safety limit (%d bytes)"), maxBytes)
		}
		if crTotal >= 0 && end+1 != crTotal {
			_ = fsutil.RemoveAllWithRetry(partPath)
			return false, &partResetError{msg: i18n.Tf("HTTP 206 Content-Range 返回不完整分段：%q", "HTTP 206 Content-Range returned truncated sub-range: %q", cr)}
		}
		if resp.ContentLength >= 0 && resp.ContentLength-1 != end-start {
			_ = fsutil.RemoveAllWithRetry(partPath)
			return false, &partResetError{msg: i18n.Tf("HTTP 206 Content-Length 与 Content-Range 不一致：%q", "HTTP 206 Content-Length mismatches Content-Range: %q", cr)}
		}
		partialSpan = end - start
		hasPartialRange = true
		partialTotal = crTotal
	case http.StatusOK:
		offset = 0
	case http.StatusRequestedRangeNotSatisfiable:
		if existingSize > 0 {
			if total, ok := parseUnsatisfiableContentRangeTotal(resp.Header.Get("Content-Range")); ok && existingSize == total {
				return true, nil
			}
			_ = fsutil.RemoveAllWithRetry(partPath)
			return false, &partResetError{msg: i18n.Tf("HTTP 416 Range 超出文件长度（本地 .part=%d，Content-Range=%q），已重置重下", "HTTP 416 range not satisfiable (local .part=%d, Content-Range=%q); resetting download", existingSize, strings.TrimSpace(resp.Header.Get("Content-Range")))}
		}
		return false, &HTTPStatusError{StatusCode: resp.StatusCode}
	default:
		return false, &HTTPStatusError{StatusCode: resp.StatusCode}
	}

	total := int64(-1)
	if resp.ContentLength >= 0 {
		total = offset + resp.ContentLength
	} else if partialTotal >= 0 {
		total = partialTotal
	}
	if maxBytes > 0 && resp.ContentLength >= 0 && resp.ContentLength > maxBytes-offset {
		_ = fsutil.RemoveAllWithRetry(partPath)
		return false, fmt.Errorf(i18n.T("下载文件体积超出安全上限（%d 字节）", "download size exceeds safety limit (%d bytes)"), maxBytes)
	}

	f, err := os.OpenFile(partPath, flags, 0o644)
	if err != nil {
		return false, err
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()

	var bodyReader io.Reader = resp.Body
	if maxBytes > 0 {
		bodyReader = io.LimitReader(resp.Body, (maxBytes-offset)+1)
	}
	buf := make([]byte, 32*1024)
	var writtenThisAttempt int64
	for {
		n, readErr := bodyReader.Read(buf)
		if n > 0 {
			if timer != nil {
				timer.Reset(idleTimeout)
			}
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				return resumed, wErr
			}
			writtenThisAttempt += int64(n)
			if maxBytes > 0 && offset+writtenThisAttempt > maxBytes {
				closed = true
				_ = f.Close()
				_ = fsutil.RemoveAllWithRetry(partPath)
				return false, fmt.Errorf(i18n.T("下载字节数超出安全上限（%d 字节）", "downloaded bytes exceeded safety limit (%d bytes)"), maxBytes)
			}
			if resp.ContentLength >= 0 && writtenThisAttempt > resp.ContentLength {
				closed = true
				_ = f.Close()
				_ = fsutil.RemoveAllWithRetry(partPath)
				return false, &partResetError{msg: i18n.T("下载字节数超出 Content-Length", "downloaded bytes exceeded Content-Length")}
			}
			if hasPartialRange && writtenThisAttempt-1 > partialSpan {
				closed = true
				_ = f.Close()
				_ = fsutil.RemoveAllWithRetry(partPath)
				return false, &partResetError{msg: i18n.T("HTTP 206 下载字节数超出 Content-Range 声明范围", "HTTP 206 downloaded bytes exceeded Content-Range span")}
			}
			if progress != nil {
				progress(offset+writtenThisAttempt, total)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			if idleTimedOut.Load() && ctx.Err() == nil {
				return resumed, &idleTimeoutError{msg: i18n.Tf("下载数据流中断超时（超过 %s 无数据）", "download stream timed out (no data for over %s)", idleTimeout)}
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
	if resp.ContentLength >= 0 && writtenThisAttempt < resp.ContentLength {
		return resumed, fmt.Errorf(i18n.T("下载数据流提前结束（%d / %d）: %w", "download stream ended prematurely (%d / %d): %w"), writtenThisAttempt, resp.ContentLength, io.ErrUnexpectedEOF)
	}
	if hasPartialRange && (writtenThisAttempt == 0 || writtenThisAttempt-1 != partialSpan) {
		return resumed, fmt.Errorf(i18n.T("HTTP 206 实际接收字节数与 Content-Range 不符（收到 %d 字节）: %w", "HTTP 206 received byte count mismatches Content-Range (%d bytes): %w"), writtenThisAttempt, io.ErrUnexpectedEOF)
	}
	return resumed, nil
}

func parsePartialContentRange(header string) (start, end, total int64, ok bool) {
	cr := strings.ToLower(strings.TrimSpace(header))
	const prefix = "bytes "
	if !strings.HasPrefix(cr, prefix) {
		return 0, 0, -1, false
	}
	rangePart, totalPart, found := strings.Cut(strings.TrimSpace(cr[len(prefix):]), "/")
	if !found {
		return 0, 0, -1, false
	}
	startStr, endStr, foundDash := strings.Cut(strings.TrimSpace(rangePart), "-")
	if !foundDash {
		return 0, 0, -1, false
	}
	s, err1 := strconv.ParseInt(strings.TrimSpace(startStr), 10, 64)
	e, err2 := strconv.ParseInt(strings.TrimSpace(endStr), 10, 64)
	if err1 != nil || err2 != nil || s < 0 || e < s {
		return 0, 0, -1, false
	}
	totalPart = strings.TrimSpace(totalPart)
	if totalPart == "*" {
		return s, e, -1, true
	}
	t, err3 := strconv.ParseInt(totalPart, 10, 64)
	if err3 != nil || t <= 0 || e >= t {
		return 0, 0, -1, false
	}
	return s, e, t, true
}

func parseUnsatisfiableContentRangeTotal(header string) (int64, bool) {
	cr := strings.ToLower(strings.TrimSpace(header))
	const prefix = "bytes */"
	if !strings.HasPrefix(cr, prefix) {
		return 0, false
	}
	totalStr := strings.TrimSpace(cr[len(prefix):])
	total, err := strconv.ParseInt(totalStr, 10, 64)
	if err != nil || total <= 0 {
		return 0, false
	}
	return total, true
}

type byteRange struct {
	start int64
	end   int64
}

func cloneHTTP11Client(client *http.Client, maxPerHost int) (*http.Client, func()) {
	tr, ok := client.Transport.(*http.Transport)
	if !ok || tr == nil {
		return client, func() {}
	}
	cloned := tr.Clone()
	// Disable HTTP/2 (including ALPN "h2" that tr.Clone may have inherited after
	// an earlier HTTP/2 request) so concurrent Range workers open independent
	// HTTP/1.1 TCP streams instead of multiplexing or receiving HTTP/2 frames.
	cloned.ForceAttemptHTTP2 = false
	cloned.TLSNextProto = make(map[string]func(string, *tls.Conn) http.RoundTripper)
	if cloned.TLSClientConfig != nil {
		cloned.TLSClientConfig = cloned.TLSClientConfig.Clone()
		cloned.TLSClientConfig.NextProtos = []string{"http/1.1"}
	} else {
		cloned.TLSClientConfig = &tls.Config{NextProtos: []string{"http/1.1"}}
	}
	cloned.MaxIdleConnsPerHost = maxPerHost
	if cloned.MaxIdleConns < maxPerHost {
		cloned.MaxIdleConns = maxPerHost
	}
	c := *client
	c.Transport = cloned
	return &c, cloned.CloseIdleConnections
}

func probeParallelRangeSupport(ctx context.Context, client *http.Client, targetURL string, minBytes, maxBytes int64) (int64, bool, error) {
	headCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(headCtx, http.MethodHead, targetURL, nil)
	if err != nil {
		return 0, false, nil
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		var rpe *netutil.RedirectPolicyError
		if errors.As(err, &rpe) {
			return 0, false, err
		}
		return 0, false, nil
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength <= 0 {
		return 0, false, nil
	}
	if maxBytes > 0 && resp.ContentLength > maxBytes {
		return 0, false, fmt.Errorf(i18n.T("下载文件体积超出安全上限（%d 字节）", "download size exceeds safety limit (%d bytes)"), maxBytes)
	}
	if resp.ContentLength < minBytes {
		return 0, false, nil
	}
	if !strings.Contains(strings.ToLower(resp.Header.Get("Accept-Ranges")), "bytes") {
		return 0, false, nil
	}
	return resp.ContentLength, true, nil
}

func tryDownloadParallelRanges(ctx context.Context, client *http.Client, opts Options, partPath string, retries int, idleTimeout time.Duration) (bool, error) {
	workers := opts.Concurrency
	if workers > maxParallelConcurrency {
		workers = maxParallelConcurrency
	}
	chunkBytes := opts.ChunkBytes
	if chunkBytes <= 0 {
		chunkBytes = defaultParallelChunkBytes
	}
	minBytes := opts.MinParallelBytes
	if minBytes <= 0 {
		minBytes = defaultMinParallelBytes
	}

	total, supported, probeErr := probeParallelRangeSupport(ctx, client, opts.URL, minBytes, opts.MaxBytes)
	if probeErr != nil {
		return true, probeErr
	}
	if !supported {
		return false, nil
	}

	var chunks []byteRange
	for off := int64(0); off < total; off += chunkBytes {
		end := off + chunkBytes - 1
		if end >= total {
			end = total - 1
		}
		chunks = append(chunks, byteRange{start: off, end: end})
	}
	if len(chunks) <= 1 {
		return false, nil
	}
	if workers > len(chunks) {
		workers = len(chunks)
	}

	parallelPath := partPath + ".parallel"
	if err := fsutil.RemoveAllWithRetry(parallelPath); err != nil {
		return true, err
	}
	f, err := os.OpenFile(parallelPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return true, err
	}
	if err := f.Truncate(total); err != nil {
		_ = f.Close()
		_ = fsutil.RemoveAllWithRetry(parallelPath)
		return true, err
	}

	rangeClient, closeIdle := cloneHTTP11Client(client, workers)
	defer closeIdle()

	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()

	jobs := make(chan byteRange, len(chunks))
	for _, c := range chunks {
		jobs <- c
	}
	close(jobs)

	var totalDone atomic.Int64
	var progMu sync.Mutex
	reportDelta := func(delta int64) {
		if delta <= 0 {
			return
		}
		cur := totalDone.Add(delta)
		if opts.Progress != nil {
			progMu.Lock()
			opts.Progress(cur, total)
			progMu.Unlock()
		}
	}

	var firstErr error
	var errOnce sync.Once
	setErr := func(e error) {
		errOnce.Do(func() {
			firstErr = e
			runCancel()
		})
	}

	chunkRetries := retries
	if chunkRetries < 5 {
		chunkRetries = 5
	}

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for rg := range jobs {
				if runCtx.Err() != nil {
					return
				}
				if err := downloadChunkWithRetries(runCtx, rangeClient, opts.URL, f, rg, total, chunkRetries, idleTimeout, reportDelta); err != nil {
					setErr(err)
					return
				}
			}
		}()
	}
	wg.Wait()

	if firstErr != nil {
		_ = f.Close()
		_ = fsutil.RemoveAllWithRetry(parallelPath)
		var resetErr *partResetError
		if errors.Is(firstErr, errParallelUnsupported) || errors.As(firstErr, &resetErr) {
			return false, nil
		}
		return true, firstErr
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = fsutil.RemoveAllWithRetry(parallelPath)
		return true, err
	}
	if err := f.Close(); err != nil {
		_ = fsutil.RemoveAllWithRetry(parallelPath)
		return true, err
	}
	if err := fsutil.ReplaceFile(parallelPath, partPath); err != nil {
		_ = fsutil.RemoveAllWithRetry(parallelPath)
		return true, err
	}
	if opts.Progress != nil {
		opts.Progress(total, total)
	}
	return true, nil
}

func downloadChunkWithRetries(ctx context.Context, client *http.Client, targetURL string, f *os.File, rg byteRange, total int64, retries int, idleTimeout time.Duration, reportDelta func(int64)) error {
	var lastErr error
	var maxReported int64
	for attempt := 1; attempt <= retries; attempt++ {
		var attemptBytes int64
		err := downloadChunkOnce(ctx, client, targetURL, f, rg, total, idleTimeout, func(n int64) {
			attemptBytes += n
			if attemptBytes > maxReported {
				reportDelta(attemptBytes - maxReported)
				maxReported = attemptBytes
			}
		})
		if err == nil {
			return nil
		}
		lastErr = err
		if errors.Is(err, errParallelUnsupported) || !IsRetryableError(err) {
			return lastErr
		}
		if attempt < retries && ctx.Err() == nil {
			if delay := time.Duration(attempt) * RetryBaseDelay; delay > 0 {
				t := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					t.Stop()
					return ctx.Err()
				case <-t.C:
				}
			}
		}
	}
	return lastErr
}

func downloadChunkOnce(ctx context.Context, client *http.Client, targetURL string, f *os.File, rg byteRange, total int64, idleTimeout time.Duration, onBytes func(int64)) error {
	attemptCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var idleTimedOut atomic.Bool
	var timer *time.Timer
	if idleTimeout > 0 {
		timer = time.AfterFunc(idleTimeout, func() {
			idleTimedOut.Store(true)
			cancel()
		})
		defer timer.Stop()
	}

	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", rg.start, rg.end))

	resp, err := client.Do(req)
	if err != nil {
		if idleTimedOut.Load() && ctx.Err() == nil {
			return &idleTimeoutError{msg: i18n.Tf("下载分片连接响应超时（超过 %s 无数据）", "download chunk timed out (no data for over %s)", idleTimeout)}
		}
		return err
	}
	defer resp.Body.Close()
	if timer != nil {
		timer.Reset(idleTimeout)
	}

	switch resp.StatusCode {
	case http.StatusOK, http.StatusRequestedRangeNotSatisfiable, http.StatusNotImplemented:
		return errParallelUnsupported
	}
	if resp.StatusCode != http.StatusPartialContent {
		return &HTTPStatusError{StatusCode: resp.StatusCode}
	}

	expectedLen := rg.end - rg.start + 1
	gotStart, gotEnd, crTotal, ok := parsePartialContentRange(resp.Header.Get("Content-Range"))
	if !ok || gotStart != rg.start || gotEnd != rg.end || (crTotal >= 0 && crTotal != total) {
		return &partResetError{msg: i18n.Tf("HTTP 206 分片 Content-Range 不匹配：%q", "HTTP 206 chunk Content-Range mismatch: %q", strings.TrimSpace(resp.Header.Get("Content-Range")))}
	}
	if resp.ContentLength >= 0 && resp.ContentLength != expectedLen {
		return &partResetError{msg: i18n.Tf("HTTP 206 分片 Content-Length 不匹配（期望 %d，实际 %d）", "HTTP 206 chunk Content-Length mismatch (want %d, got %d)", expectedLen, resp.ContentLength)}
	}

	buf := make([]byte, 32*1024)
	var written int64
	reader := io.LimitReader(resp.Body, expectedLen+1)
	for {
		n, readErr := reader.Read(buf)
		if n > 0 {
			if timer != nil {
				timer.Reset(idleTimeout)
			}
			if written+int64(n) > expectedLen {
				return &partResetError{msg: i18n.T("HTTP 206 分片字节数超出声明范围", "HTTP 206 chunk exceeded declared range")}
			}
			if _, wErr := f.WriteAt(buf[:n], rg.start+written); wErr != nil {
				return wErr
			}
			written += int64(n)
			onBytes(int64(n))
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			if idleTimedOut.Load() && ctx.Err() == nil {
				return &idleTimeoutError{msg: i18n.Tf("下载分片数据流中断超时（超过 %s 无数据）", "download chunk stream timed out (no data for over %s)", idleTimeout)}
			}
			return readErr
		}
	}
	if written != expectedLen {
		return fmt.Errorf(i18n.T("下载分片提前结束（%d / %d）: %w", "download chunk ended prematurely (%d / %d): %w"), written, expectedLen, io.ErrUnexpectedEOF)
	}
	return nil
}
