package download

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// DefaultIdleTimeout is the maximum time a download request or body read may
// stall without progress before being aborted and retried.
// Exposed as a package var so tests can lower it for fast stall verification.
var DefaultIdleTimeout = 45 * time.Second

// RetryBaseDelay controls the retry sleep duration (attempt * RetryBaseDelay).
// Exposed as a package var so tests can keep retries fast.
var RetryBaseDelay = time.Second

// HTTPStatusError represents a non-2xx HTTP status returned by an upstream server.
type HTTPStatusError struct {
	StatusCode int
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("HTTP %d", e.StatusCode)
}

// IsRetryableHTTPStatus reports whether an HTTP status code represents a
// transient upstream/gateway error worth retrying (408, 429, 500, 502, 503, 504, or 520-524).
func IsRetryableHTTPStatus(status int) bool {
	switch status {
	case http.StatusRequestTimeout,
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout,
		520, 521, 522, 523, 524:
		return true
	default:
		return false
	}
}

type idleTimeoutError struct {
	msg string
}

func (e *idleTimeoutError) Error() string { return e.msg }
func (e *idleTimeoutError) Unwrap() error { return context.DeadlineExceeded }

// partResetRetryError indicates a malformed or inconsistent HTTP 206 partial response
// where the stale .part file has been deleted and a clean non-Range retry should run.
type partResetRetryError struct {
	msg string
}

func (e *partResetRetryError) Error() string { return e.msg }

// IsRetryableError reports whether an error from an HTTP/download attempt is
// worth retrying on the same URL using an explicit transient allowlist (`NS-P1-2`).
//
// Deterministic failures — including x509/TLS certificate errors, context
// cancellation/deadline, local disk/permission PathErrors, malformed SHA-256,
// redirect-policy refusals, and HTTP 400/401/403/404/410/416 — NEVER retry.
func IsRetryableError(err error) bool {
	if err == nil {
		return false
	}

	// 1. Internal per-attempt stall watchdog and .part reset errors are explicitly retryable.
	var idleErr *idleTimeoutError
	if errors.As(err, &idleErr) {
		return true
	}
	var resetErr *partResetRetryError
	if errors.As(err, &resetErr) {
		return true
	}

	// 2. Hard non-retryable guards (caller context abort, malformed SHA, HTTP status, TLS, local FS).
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var shaErr *InvalidSHA256Error
	if errors.As(err, &shaErr) {
		return false
	}
	var se *HTTPStatusError
	if errors.As(err, &se) {
		return IsRetryableHTTPStatus(se.StatusCode)
	}
	if isDeterministicTLSError(err) {
		return false
	}
	if isLocalFilesystemError(err) {
		return false
	}
	if isDeterministicURLOrRedirectError(err) {
		return false
	}

	// 3. Explicit transient transport allowlist.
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

	lower := strings.ToLower(err.Error())
	for _, token := range []string{
		"connection reset",
		"connection refused",
		"connection aborted",
		"forcibly closed",
		"broken pipe",
		"unexpected eof",
		"i/o timeout",
		"timed out",
		"tls handshake timeout",
		"temporary failure",
		"server misbehaving",
		"try again",
		"network is unreachable",
		"no route to host",
		"host is down",
		"server sent goaway",
		"stream error:",
		"transport is closing",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}

	return false
}

func isDeterministicTLSError(err error) bool {
	var (
		unknownAuth   x509.UnknownAuthorityError
		certInvalid   x509.CertificateInvalidError
		hostErr       x509.HostnameError
		sysRootsErr   x509.SystemRootsError
		constraintErr x509.ConstraintViolationError
		insecureAlg   x509.InsecureAlgorithmError
		recordHdrErr  tls.RecordHeaderError
		certVerifyErr *tls.CertificateVerificationError
	)
	if errors.As(err, &unknownAuth) ||
		errors.As(err, &certInvalid) ||
		errors.As(err, &hostErr) ||
		errors.As(err, &sysRootsErr) ||
		errors.As(err, &constraintErr) ||
		errors.As(err, &insecureAlg) ||
		errors.As(err, &recordHdrErr) ||
		errors.As(err, &certVerifyErr) {
		return true
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "tls handshake timeout") {
		return false
	}
	return strings.Contains(lower, "x509:") ||
		strings.Contains(lower, "tls:") ||
		strings.Contains(lower, "certificate has expired") ||
		strings.Contains(lower, "certificate is not yet valid") ||
		strings.Contains(lower, "unknown authority")
}

func isLocalFilesystemError(err error) bool {
	var (
		pathErr *os.PathError
		linkErr *os.LinkError
	)
	if errors.As(err, &pathErr) || errors.As(err, &linkErr) {
		return true
	}
	return errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrInvalid) || errors.Is(err, os.ErrExist)
}

func isDeterministicURLOrRedirectError(err error) bool {
	lower := strings.ToLower(err.Error())
	for _, pat := range []string{
		"refusing redirect",
		"refusing cross-host redirect",
		"stopped after ",
		"unsupported protocol scheme",
		"missing protocol scheme",
		"invalid control character in url",
		"first path segment in url cannot contain colon",
	} {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}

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

// DefaultHTTPClient constructs an HTTP client with resolved proxy settings and
// sensible dial, TLS, and response-header timeouts while avoiding a fixed total
// transfer timeout so legitimate large downloads can complete over slow connections.
func DefaultHTTPClient() *http.Client {
	return NewHTTPClient(netutil.ResolveProxy(context.Background()))
}

// NewHTTPClient constructs an HTTP client configured with cfg and sensible dial,
// TLS, and response-header timeouts while avoiding a fixed total transfer timeout.
func NewHTTPClient(cfg netutil.ProxyConfig) *http.Client {
	return netutil.NewHTTPClient(0, cfg)
}

// FetchFile downloads URL to DestPath with pre-download SHA-256 format validation,
// resume/retry, idle-stall protection, corrupted .part self-healing, and mandatory
// SHA-256 verification.
func FetchFile(ctx context.Context, opts Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(opts.URL) == "" || strings.TrimSpace(opts.DestPath) == "" {
		return errors.New("下载地址和目标路径不能为空")
	}
	expected, err := ValidateSHA256Hex(opts.ExpectedSHA256)
	if err != nil {
		return err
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
		client = NewHTTPClient(netutil.ResolveProxy(ctx))
		if tr, ok := client.Transport.(*http.Transport); ok {
			defer tr.CloseIdleConnections()
		}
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
	safeURL := redact.StripURLCredentials(opts.URL)

	for {
		resumed, err := downloadWithRetries(ctx, client, opts.URL, partPath, retries, idleTimeout, opts.Progress)
		if err != nil {
			return &ui.UserError{
				Title: "文件下载失败",
				Cause: fmt.Sprintf("下载 %s 失败：%v", safeURL, redact.ScrubText(err.Error())),
				Fix: []string{
					"检查本机网络连接是否稳定后重试。",
					"如网络受限，可稍后再试或更换网络环境。",
				},
				Err: err,
			}
		}

		if err := VerifySHA256(partPath, expected); err != nil {
			_ = fsutil.RemoveAllWithRetry(partPath)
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

		if err := fsutil.ReplaceFile(partPath, opts.DestPath); err != nil {
			return fmt.Errorf("保存下载文件失败：%w", err)
		}
		return nil
	}
}

// FetchFileFromMirrors tries each non-empty URL in urls sequentially via FetchFile,
// returning immediately when any mirror succeeds. If all mirrors fail, it returns
// a concise combined error listing each mirror's failure.
func FetchFileFromMirrors(ctx context.Context, client *http.Client, urls []string, destPath, expectedSHA256 string, progress ProgressFunc) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(destPath) == "" {
		return errors.New("目标路径不能为空")
	}
	expected, err := ValidateSHA256Hex(expectedSHA256)
	if err != nil {
		return err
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

	if client == nil {
		client = NewHTTPClient(netutil.ResolveProxy(ctx))
		if tr, ok := client.Transport.(*http.Transport); ok {
			defer tr.CloseIdleConnections()
		}
	}

	partPath := destPath + ".part"
	var rawErrs []error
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
		safeURL := redact.StripURLCredentials(u)
		rawErrs = append(rawErrs, fmt.Errorf("[%d] %s: %w", i+1, safeURL, err))
		// Clean any partial bytes from the failed mirror before trying the next mirror.
		_ = fsutil.RemoveAllWithRetry(partPath)
		if ctx.Err() != nil {
			break
		}
	}

	return &ui.UserError{
		Title: "所有镜像源均下载失败",
		Cause: fmt.Sprintf("共尝试 %d 个镜像源均未成功。", len(rawErrs)),
		Fix: []string{
			"检查本机网络连接是否正常，或稍后重试。",
			"如处于企业代理/防火墙环境，请确认已正确配置系统代理。",
		},
		Err: errors.Join(rawErrs...),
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
		if !IsRetryableError(err) {
			return false, lastErr
		}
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
		if idleTimedOut.Load() && ctx.Err() == nil {
			return false, &idleTimeoutError{
				msg: fmt.Sprintf("下载连接响应超时（超过 %s 无数据）: %v", idleTimeout, context.DeadlineExceeded),
			}
		}
		return false, err
	}
	defer resp.Body.Close()

	if timer != nil {
		timer.Reset(idleTimeout)
	}

	var (
		fileFlags         = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		offset            int64
		total             int64 = -1
		expectedFinalSize int64 = -1
		resumed           bool
	)
	switch resp.StatusCode {
	case http.StatusPartialContent:
		start, end, crTotal, ok := parseContentRange(resp.Header.Get("Content-Range"))
		sliceLen := end - start + 1
		contentLenMatches := resp.ContentLength < 0 || resp.ContentLength == sliceLen
		switch {
		case ok && existingSize > 0 && start == existingSize && (crTotal < 0 || end+1 == crTotal) && contentLenMatches:
			fileFlags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
			offset = existingSize
			resumed = true
			expectedFinalSize = end + 1
			if crTotal >= 0 {
				total = crTotal
			} else {
				total = expectedFinalSize
			}
		case ok && start == 0 && (crTotal < 0 || end+1 == crTotal) && contentLenMatches:
			fileFlags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
			offset = 0
			resumed = false
			expectedFinalSize = end + 1
			if crTotal >= 0 {
				total = crTotal
			} else {
				total = expectedFinalSize
			}
		default:
			_ = fsutil.RemoveAllWithRetry(partPath)
			return false, &partResetRetryError{
				msg: fmt.Sprintf("HTTP 206 Content-Range 校验失败：%q（期望起始偏移 %d）", resp.Header.Get("Content-Range"), existingSize),
			}
		}
	case http.StatusOK:
		offset = 0
		resumed = false
		if resp.ContentLength >= 0 {
			total = resp.ContentLength
			expectedFinalSize = resp.ContentLength
		}
	case http.StatusRequestedRangeNotSatisfiable:
		if existingSize > 0 {
			// Existing part might already be complete (or corrupted/oversized); let SHA-256 check decide.
			return true, nil
		}
		return false, &HTTPStatusError{StatusCode: resp.StatusCode}
	default:
		return false, &HTTPStatusError{StatusCode: resp.StatusCode}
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
			if expectedFinalSize >= 0 && downloaded > expectedFinalSize {
				closed = true
				_ = f.Close()
				_ = fsutil.RemoveAllWithRetry(partPath)
				return false, &partResetRetryError{
					msg: fmt.Sprintf("下载响应字节数超出预期（已接收 %d > 预期 %d 字节）", downloaded, expectedFinalSize),
				}
			}
			if progress != nil {
				progress(downloaded, total)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			if idleTimedOut.Load() && ctx.Err() == nil {
				return resumed, &idleTimeoutError{
					msg: fmt.Sprintf("下载数据流中断超时（超过 %s 无数据）: %v", idleTimeout, context.DeadlineExceeded),
				}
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
	if expectedFinalSize >= 0 && downloaded < expectedFinalSize {
		return resumed, fmt.Errorf("下载数据流提前结束（已接收 %d / %d 字节）: %w", downloaded, expectedFinalSize, io.ErrUnexpectedEOF)
	}
	return resumed, nil
}

// parseContentRange parses an RFC 9110 byte Content-Range header of the form
// "bytes <start>-<end>/<total|*>". When total is "*", total is returned as -1.
func parseContentRange(hdr string) (start, end, total int64, ok bool) {
	unit, rest, found := strings.Cut(strings.TrimSpace(hdr), " ")
	if !found || !strings.EqualFold(unit, "bytes") {
		return 0, 0, 0, false
	}
	rest = strings.TrimSpace(rest)
	rangePart, totalPart, found := strings.Cut(rest, "/")
	if !found || rangePart == "" || totalPart == "" {
		return 0, 0, 0, false
	}
	startStr, endStr, found := strings.Cut(rangePart, "-")
	if !found {
		return 0, 0, 0, false
	}
	start, ok = parseNonNegInt64(startStr)
	if !ok {
		return 0, 0, 0, false
	}
	end, ok = parseNonNegInt64(endStr)
	if !ok || end < start {
		return 0, 0, 0, false
	}
	if totalPart == "*" {
		return start, end, -1, true
	}
	total, ok = parseNonNegInt64(totalPart)
	if !ok || total <= end {
		return 0, 0, 0, false
	}
	return start, end, total, true
}

func parseNonNegInt64(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}
