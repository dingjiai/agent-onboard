package download

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestNewHTTPClientUsesProxyConfig(t *testing.T) {
	cfg := netutil.ProxyConfig{
		Mode:       netutil.ProxyModeWinINET,
		Source:     "wininet",
		HTTPProxy:  "http://127.0.0.1:7890",
		HTTPSProxy: "http://127.0.0.1:7891",
		Alive:      true,
	}
	client := NewHTTPClient(cfg)
	if client.Timeout != 0 {
		t.Fatalf("expected Timeout=0 for large download support, got %v", client.Timeout)
	}
	tr, ok := client.Transport.(*http.Transport)
	if !ok || tr.Proxy == nil {
		t.Fatalf("expected *http.Transport with Proxy func, got %T", client.Transport)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://nodejs.org/dist/index.json", nil)
	u, err := tr.Proxy(req)
	if err != nil || u == nil || u.String() != "http://127.0.0.1:7891" {
		t.Fatalf("tr.Proxy(https) = %v err=%v, want http://127.0.0.1:7891", u, err)
	}
}

func TestFetchFileVerifiesSHA256AndRejectsMismatch(t *testing.T) {
	payload := []byte("hello-portable-node-archive-bytes")
	sum := sha256.Sum256(payload)
	validHash := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "node.zip")

	// Reject mismatched hash and remove temp file.
	err := FetchFile(context.Background(), Options{
		URL:            srv.URL + "/node.zip",
		DestPath:       dest,
		ExpectedSHA256: strings.Repeat("0", 64),
		HTTPClient:     srv.Client(),
	})
	if err == nil {
		t.Fatalf("expected SHA-256 mismatch error")
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("corrupted download must not exist at destination")
	}

	// Succeed on matching hash.
	var lastDownloaded int64
	err = FetchFile(context.Background(), Options{
		URL:            srv.URL + "/node.zip",
		DestPath:       dest,
		ExpectedSHA256: validHash,
		HTTPClient:     srv.Client(),
		Progress: func(downloaded, _ int64) {
			lastDownloaded = downloaded
		},
	})
	if err != nil {
		t.Fatalf("FetchFile valid: %v", err)
	}
	if lastDownloaded != int64(len(payload)) {
		t.Fatalf("progress downloaded = %d, want %d", lastDownloaded, len(payload))
	}
}

func TestParseSHASUMS256(t *testing.T) {
	hash := strings.Repeat("a", 64)
	content := hash + "  node-v22.14.0-win-x64.zip\n"
	got, err := ParseSHASUMS256(content, "node-v22.14.0-win-x64.zip")
	if err != nil || got != hash {
		t.Fatalf("got %q err=%v", got, err)
	}

	// Leading UTF-8 BOM on line 1 must be stripped cleanly.
	bomContent := "\xef\xbb\xbf" + strings.ToUpper(hash) + "  node-v22.14.0-win-x64.zip\n"
	got, err = ParseSHASUMS256(bomContent, "node-v22.14.0-win-x64.zip")
	if err != nil || got != hash {
		t.Fatalf("BOM parse got %q err=%v, want %q", got, err, hash)
	}

	// 64 non-hex characters must be rejected.
	badHex := strings.Repeat("z", 64) + "  node-v22.14.0-win-x64.zip\n"
	if got, err := ParseSHASUMS256(badHex, "node-v22.14.0-win-x64.zip"); err == nil {
		t.Fatalf("expected non-hex digest rejection, got %q", got)
	}
}

func TestExtractZipStripTopDirAndRejectZipSlip(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "ok.zip")

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, _ := zw.Create("node-v22.14.0-win-x64/node.exe")
	_, _ = f.Write([]byte("fake-node-binary"))
	_ = zw.Close()
	if err := os.WriteFile(zipPath, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(dir, "out")
	if err := ExtractZip(zipPath, outDir, true); err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "node.exe"))
	if err != nil || string(got) != "fake-node-binary" {
		t.Fatalf("extracted node.exe mismatch: %q err=%v", string(got), err)
	}

	// Zip slip test.
	badZip := filepath.Join(dir, "bad.zip")
	var badBuf bytes.Buffer
	bw := zip.NewWriter(&badBuf)
	bf, _ := bw.Create("../../evil.txt")
	_, _ = bf.Write([]byte("nope"))
	_ = bw.Close()
	if err := os.WriteFile(badZip, badBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ExtractZip(badZip, filepath.Join(dir, "out2"), false); err == nil {
		t.Fatalf("expected zip slip rejection")
	}
}

func TestFetchFileResumeRetryAndIdempotentReuse(t *testing.T) {
	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
	sum := sha256.Sum256(payload)
	validHash := hex.EncodeToString(sum[:])

	var (
		hits      int
		sawRange  string
		failFirst = true
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if failFirst {
			failFirst = false
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if rng := r.Header.Get("Range"); rng != "" {
			sawRange = rng
			// Expect bytes=10-
			w.Header().Set("Content-Range", "bytes 10-61/62")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[10:])
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "archive.bin")

	// Security invariant: empty SHA-256 must always be rejected.
	if err := FetchFile(context.Background(), Options{
		URL:        srv.URL + "/archive.bin",
		DestPath:   dest,
		HTTPClient: srv.Client(),
	}); err == nil {
		t.Fatalf("expected error when ExpectedSHA256 is empty")
	}

	// Pre-seed first 10 bytes in .part to verify Range 206 resume + transient 503 retry.
	if err := os.WriteFile(dest+".part", payload[:10], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := FetchFile(context.Background(), Options{
		URL:            srv.URL + "/archive.bin",
		DestPath:       dest,
		ExpectedSHA256: validHash,
		HTTPClient:     srv.Client(),
		MaxRetries:     3,
	}); err != nil {
		t.Fatalf("FetchFile resume+retry failed: %v", err)
	}
	if sawRange != "bytes=10-" {
		t.Fatalf("expected Range header 'bytes=10-', got %q", sawRange)
	}
	if hits != 2 {
		t.Fatalf("expected 2 HTTP attempts (1x503 + 1x206), got %d", hits)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, payload) {
		t.Fatalf("resumed payload mismatch: got %q", string(got))
	}

	// Calling FetchFile again on an already-verified file must reuse it with 0 additional HTTP hits.
	if err := FetchFile(context.Background(), Options{
		URL:            srv.URL + "/archive.bin",
		DestPath:       dest,
		ExpectedSHA256: validHash,
		HTTPClient:     srv.Client(),
	}); err != nil {
		t.Fatalf("idempotent FetchFile failed: %v", err)
	}
	if hits != 2 {
		t.Fatalf("expected 0 new HTTP requests on already-verified dest, got total hits=%d", hits)
	}
}

func TestFetchFileSelfHealsCorruptedPartOnResume(t *testing.T) {
	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
	sum := sha256.Sum256(payload)
	validHash := hex.EncodeToString(sum[:])

	var (
		rangeHits int32
		fullHits  int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rng := r.Header.Get("Range"); rng != "" {
			atomic.AddInt32(&rangeHits, 1)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 10-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[10:])
			return
		}
		atomic.AddInt32(&fullHits, 1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "healed.bin")

	// Pre-seed a CORRUPTED 10-byte .part file so the first resumed download fails SHA-256.
	if err := os.WriteFile(dest+".part", []byte("CORRUPTED!"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := FetchFile(context.Background(), Options{
		URL:            srv.URL + "/healed.bin",
		DestPath:       dest,
		ExpectedSHA256: validHash,
		HTTPClient:     srv.Client(),
		MaxRetries:     1,
	}); err != nil {
		t.Fatalf("expected corrupted .part to self-heal, got error: %v", err)
	}
	if atomic.LoadInt32(&rangeHits) != 1 || atomic.LoadInt32(&fullHits) != 1 {
		t.Fatalf("expected 1 Range attempt + 1 clean full redownload, got range=%d full=%d", rangeHits, fullHits)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("healed file mismatch: got=%q err=%v", string(got), err)
	}
	if _, statErr := os.Stat(dest + ".part"); !os.IsNotExist(statErr) {
		t.Fatalf("expected .part file to be removed after heal")
	}

	// Verify bounded self-heal: if server still serves bad bytes, it does at most 1 clean redownload then fails.
	var badFullHits int32
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", "bytes 10-13/14")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("tail"))
			return
		}
		atomic.AddInt32(&badFullHits, 1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("always-corrupted-body"))
	}))
	defer badSrv.Close()

	badDest := filepath.Join(dir, "still-bad.bin")
	if err := os.WriteFile(badDest+".part", []byte("badprefix!"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = FetchFile(context.Background(), Options{
		URL:            badSrv.URL + "/still-bad.bin",
		DestPath:       badDest,
		ExpectedSHA256: validHash,
		HTTPClient:     badSrv.Client(),
		MaxRetries:     1,
	})
	if err == nil {
		t.Fatalf("expected SHA-256 failure when clean redownload is still corrupted")
	}
	if atomic.LoadInt32(&badFullHits) != 1 {
		t.Fatalf("expected exactly 1 clean redownload attempt, got %d", badFullHits)
	}
}

func TestFetchFileFromMirrorsFailoverAndAllFail(t *testing.T) {
	origDelay := RetryBaseDelay
	RetryBaseDelay = 5 * time.Millisecond
	defer func() { RetryBaseDelay = origDelay }()

	payload := []byte("mirror-verified-node-zip-contents")
	sum := sha256.Sum256(payload)
	validHash := hex.EncodeToString(sum[:])

	var m1Hits, m2Hits, m3Hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/m1":
			atomic.AddInt32(&m1Hits, 1)
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/m2":
			atomic.AddInt32(&m2Hits, 1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("wrong-payload-bad-hash"))
		case "/m3":
			atomic.AddInt32(&m3Hits, 1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "node.zip")

	// Empty entries are skipped; m1 (503) -> m2 (bad hash) -> m3 (valid) succeeds.
	err := FetchFileFromMirrors(
		context.Background(),
		srv.Client(),
		[]string{"", srv.URL + "/m1", srv.URL + "/m2", srv.URL + "/m3"},
		dest,
		validHash,
		nil,
	)
	if err != nil {
		t.Fatalf("FetchFileFromMirrors expected failover success, got: %v", err)
	}
	if atomic.LoadInt32(&m1Hits) == 0 || atomic.LoadInt32(&m2Hits) == 0 || atomic.LoadInt32(&m3Hits) != 1 {
		t.Fatalf("unexpected mirror hit counts: m1=%d m2=%d m3=%d", m1Hits, m2Hits, m3Hits)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, payload) {
		t.Fatalf("mirror payload mismatch: %q", string(got))
	}

	// When all mirrors fail, return combined error referencing each failed mirror.
	failDest := filepath.Join(dir, "fail.zip")
	err = FetchFileFromMirrors(
		context.Background(),
		srv.Client(),
		[]string{srv.URL + "/m1", srv.URL + "/m2"},
		failDest,
		validHash,
		nil,
	)
	if err == nil {
		t.Fatalf("expected combined error when all mirrors fail")
	}
	msg := err.Error()
	if !strings.Contains(msg, "/m1") || !strings.Contains(msg, "/m2") {
		t.Fatalf("expected combined error to include both mirror URLs, got: %s", msg)
	}
}

func TestFetchFileIdleStallTimeoutRetriesAndFailsCleanly(t *testing.T) {
	origIdle := DefaultIdleTimeout
	origDelay := RetryBaseDelay
	DefaultIdleTimeout = 80 * time.Millisecond
	RetryBaseDelay = 10 * time.Millisecond
	defer func() {
		DefaultIdleTimeout = origIdle
		RetryBaseDelay = origDelay
	}()

	payload := []byte("first-chunk-second-chunk-complete")
	sum := sha256.Sum256(payload)
	validHash := hex.EncodeToString(sum[:])

	// Case 1: Attempt 1 sends first chunk then stalls forever; attempt 2 completes cleanly.
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&attempts, 1)
		if n == 1 {
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload[:12])
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			// Stall until client aborts due to idle timeout.
			<-r.Context().Done()
			return
		}
		if r.Header.Get("Range") == "bytes=12-" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 12-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[12:])
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "recovered.bin")
	start := time.Now()
	if err := FetchFile(context.Background(), Options{
		URL:            srv.URL + "/recovered.bin",
		DestPath:       dest,
		ExpectedSHA256: validHash,
		HTTPClient:     srv.Client(),
		MaxRetries:     2,
	}); err != nil {
		t.Fatalf("expected retry recovery after idle stall, got: %v", err)
	}
	if atomic.LoadInt32(&attempts) != 2 {
		t.Fatalf("expected 2 attempts (1 stall + 1 recovery), got %d", attempts)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("idle timeout recovery took too long: %v", time.Since(start))
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, payload) {
		t.Fatalf("recovered payload mismatch: %q", string(got))
	}

	// Case 2: Server stalls on every attempt -> fails cleanly with DeadlineExceeded.
	alwaysStall := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1024")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	}))
	defer alwaysStall.Close()

	failDest := filepath.Join(dir, "stalled.bin")
	err := FetchFile(context.Background(), Options{
		URL:            alwaysStall.URL + "/stalled.bin",
		DestPath:       failDest,
		ExpectedSHA256: validHash,
		HTTPClient:     alwaysStall.Client(),
		MaxRetries:     2,
	})
	if err == nil {
		t.Fatalf("expected failure on perpetually stalled stream")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded in error chain, got: %v", err)
	}
}

func TestHTTPStatusErrorAndRetryClassification(t *testing.T) {
	se := &HTTPStatusError{StatusCode: http.StatusNotFound}
	if se.Error() != "HTTP 404" {
		t.Fatalf("HTTPStatusError.Error() = %q, want %q", se.Error(), "HTTP 404")
	}

	for _, status := range []int{400, 401, 403, 404, 410, 416} {
		if IsRetryableHTTPStatus(status) {
			t.Fatalf("expected HTTP %d to be non-retryable", status)
		}
		if IsRetryableError(&HTTPStatusError{StatusCode: status}) {
			t.Fatalf("expected IsRetryableError(HTTP %d) == false", status)
		}
	}
	for _, status := range []int{408, 429, 500, 502, 503, 504} {
		if !IsRetryableHTTPStatus(status) {
			t.Fatalf("expected HTTP %d to be retryable", status)
		}
		if !IsRetryableError(&HTTPStatusError{StatusCode: status}) {
			t.Fatalf("expected IsRetryableError(HTTP %d) == true", status)
		}
	}

	if IsRetryableError(nil) {
		t.Fatalf("expected IsRetryableError(nil) == false")
	}
	if IsRetryableError(context.Canceled) {
		t.Fatalf("expected IsRetryableError(context.Canceled) == false")
	}
	if IsRetryableError(context.DeadlineExceeded) {
		t.Fatalf("expected IsRetryableError(context.DeadlineExceeded) == false")
	}
	if IsRetryableError(fmt.Errorf("wrapped: %w", &HTTPStatusError{StatusCode: 403})) {
		t.Fatalf("expected wrapped 403 to be non-retryable")
	}
	if !IsRetryableError(errors.New("connection reset by peer")) {
		t.Fatalf("expected generic network error to be retryable")
	}
	idleErr := &idleTimeoutError{msg: "stall"}
	if !IsRetryableError(idleErr) {
		t.Fatalf("expected per-attempt idleTimeoutError to be retryable")
	}
	if !errors.Is(idleErr, context.DeadlineExceeded) {
		t.Fatalf("expected idleTimeoutError to unwrap to context.DeadlineExceeded")
	}
}

func TestParseContentRange(t *testing.T) {
	valid := []struct {
		hdr   string
		start int64
		end   int64
		total int64
	}{
		{"bytes 10-61/62", 10, 61, 62},
		{"bytes 0-61/62", 0, 61, 62},
		{"bytes 10-61/*", 10, 61, -1},
		{"BYTES 0-0/1", 0, 0, 1},
	}
	for _, tc := range valid {
		start, end, total, ok := parseContentRange(tc.hdr)
		if !ok || start != tc.start || end != tc.end || total != tc.total {
			t.Fatalf("parseContentRange(%q) = (%d,%d,%d,%v), want (%d,%d,%d,true)",
				tc.hdr, start, end, total, ok, tc.start, tc.end, tc.total)
		}
	}

	invalid := []string{
		"",
		"bytes */62",
		"bytes 61-10/62",
		"bytes 10-62/62",
		"bytes -10/62",
		"bytes +0-10/11",
		"items 0-10/11",
		"bytes 0-10/abc",
		"bytes 0-10",
		"bytes 0-10/11/12",
	}
	for _, hdr := range invalid {
		if _, _, _, ok := parseContentRange(hdr); ok {
			t.Fatalf("parseContentRange(%q) expected ok=false", hdr)
		}
	}
}

func TestFetchFileContentRangeValidation(t *testing.T) {
	origDelay := RetryBaseDelay
	RetryBaseDelay = 1 * time.Millisecond
	defer func() { RetryBaseDelay = origDelay }()

	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
	sum := sha256.Sum256(payload)
	validHash := hex.EncodeToString(sum[:])

	t.Run("matching Content-Range appends cleanly", func(t *testing.T) {
		var hits int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&hits, 1)
			if r.Header.Get("Range") != "bytes=10-" {
				t.Errorf("expected Range bytes=10-, got %q", r.Header.Get("Range"))
			}
			w.Header().Set("Content-Range", "bytes 10-61/62")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[10:])
		}))
		defer srv.Close()

		dest := filepath.Join(t.TempDir(), "match.bin")
		if err := os.WriteFile(dest+".part", payload[:10], 0o644); err != nil {
			t.Fatal(err)
		}
		if err := FetchFile(context.Background(), Options{
			URL:            srv.URL + "/match.bin",
			DestPath:       dest,
			ExpectedSHA256: validHash,
			HTTPClient:     srv.Client(),
			MaxRetries:     2,
		}); err != nil {
			t.Fatalf("FetchFile matching 206: %v", err)
		}
		if atomic.LoadInt32(&hits) != 1 {
			t.Fatalf("expected 1 hit, got %d", hits)
		}
		got, _ := os.ReadFile(dest)
		if !bytes.Equal(got, payload) {
			t.Fatalf("payload mismatch")
		}
	})

	t.Run("misbehaving mirror 206 bytes 0-61/62 truncates cleanly", func(t *testing.T) {
		var hits int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&hits, 1)
			w.Header().Set("Content-Range", "bytes 0-61/62")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload)
		}))
		defer srv.Close()

		dest := filepath.Join(t.TempDir(), "full206.bin")
		if err := os.WriteFile(dest+".part", payload[:10], 0o644); err != nil {
			t.Fatal(err)
		}
		if err := FetchFile(context.Background(), Options{
			URL:            srv.URL + "/full206.bin",
			DestPath:       dest,
			ExpectedSHA256: validHash,
			HTTPClient:     srv.Client(),
			MaxRetries:     2,
		}); err != nil {
			t.Fatalf("FetchFile full-rewrite 206: %v", err)
		}
		if atomic.LoadInt32(&hits) != 1 {
			t.Fatalf("expected 1 hit, got %d", hits)
		}
		got, _ := os.ReadFile(dest)
		if !bytes.Equal(got, payload) {
			t.Fatalf("payload mismatch after full-rewrite 206")
		}
	})

	badRangeCases := []struct {
		name         string
		seedPart     bool
		contentRange string
		body         []byte
	}{
		{
			name:         "mismatched start bytes 5-61/62",
			seedPart:     true,
			contentRange: "bytes 5-61/62",
			body:         payload[5:],
		},
		{
			name:         "missing Content-Range with existing part",
			seedPart:     true,
			contentRange: "",
			body:         payload[10:],
		},
		{
			name:         "missing Content-Range with zero existingSize",
			seedPart:     false,
			contentRange: "",
			body:         payload,
		},
		{
			name:         "partial slice from 0 bytes 0-20/62",
			seedPart:     false,
			contentRange: "bytes 0-20/62",
			body:         payload[:21],
		},
	}

	for _, tc := range badRangeCases {
		t.Run(tc.name+" deletes part and recovers cleanly", func(t *testing.T) {
			var hits int32
			var secondRange string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := atomic.AddInt32(&hits, 1)
				if n == 1 {
					if tc.contentRange != "" {
						w.Header().Set("Content-Range", tc.contentRange)
					}
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write(tc.body)
					return
				}
				secondRange = r.Header.Get("Range")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(payload)
			}))
			defer srv.Close()

			dest := filepath.Join(t.TempDir(), "recover.bin")
			if tc.seedPart {
				if err := os.WriteFile(dest+".part", payload[:10], 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := FetchFile(context.Background(), Options{
				URL:            srv.URL + "/recover.bin",
				DestPath:       dest,
				ExpectedSHA256: validHash,
				HTTPClient:     srv.Client(),
				MaxRetries:     2,
			}); err != nil {
				t.Fatalf("expected clean recovery after bad 206, got: %v", err)
			}
			if atomic.LoadInt32(&hits) != 2 {
				t.Fatalf("expected 2 attempts (1 bad 206 + 1 clean 200), got %d", hits)
			}
			if secondRange != "" {
				t.Fatalf("expected clean retry without Range header after .part deletion, got Range=%q", secondRange)
			}
			got, _ := os.ReadFile(dest)
			if !bytes.Equal(got, payload) {
				t.Fatalf("recovered payload mismatch")
			}
		})
	}

	t.Run("416 with zero existingSize returns HTTPStatusError 416 immediately", func(t *testing.T) {
		var hits int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&hits, 1)
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		}))
		defer srv.Close()

		dest := filepath.Join(t.TempDir(), "r416.bin")
		err := FetchFile(context.Background(), Options{
			URL:            srv.URL + "/r416.bin",
			DestPath:       dest,
			ExpectedSHA256: validHash,
			HTTPClient:     srv.Client(),
			MaxRetries:     3,
		})
		if err == nil {
			t.Fatalf("expected error on 416 with existingSize == 0")
		}
		var se *HTTPStatusError
		if !errors.As(err, &se) || se.StatusCode != http.StatusRequestedRangeNotSatisfiable {
			t.Fatalf("expected *HTTPStatusError{416}, got %v", err)
		}
		if atomic.LoadInt32(&hits) != 1 {
			t.Fatalf("expected 1 hit (no retries on 416), got %d", hits)
		}
	})
}

func TestExtractZipReadOnlyEntryWritableAndRemovable(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "readonly.zip")

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fh := &zip.FileHeader{
		Name:   "pkg/readonly.txt",
		Method: zip.Deflate,
	}
	fh.SetMode(0o444)
	w, err := zw.CreateHeader(fh)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("readonly-content")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zipPath, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(dir, "out")
	if err := ExtractZip(zipPath, outDir, true); err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}
	extracted := filepath.Join(outDir, "readonly.txt")
	got, err := os.ReadFile(extracted)
	if err != nil || string(got) != "readonly-content" {
		t.Fatalf("extracted content mismatch: %q err=%v", string(got), err)
	}
	info, err := os.Stat(extracted)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o200 == 0 {
		t.Fatalf("expected owner write bit 0o200 on extracted file, got mode %o", info.Mode().Perm())
	}
	if err := os.RemoveAll(outDir); err != nil {
		t.Fatalf("os.RemoveAll failed on extracted read-only zip entry: %v", err)
	}
}

func TestFetchFileFromMirrors4xxImmediateFailoverVsRetryable(t *testing.T) {
	origDelay := RetryBaseDelay
	RetryBaseDelay = 1 * time.Millisecond
	defer func() { RetryBaseDelay = origDelay }()

	payload := []byte("mirror-fallback-ok-payload")
	sum := sha256.Sum256(payload)
	validHash := hex.EncodeToString(sum[:])

	cases := []struct {
		name     string
		status   int
		wantHits int32
	}{
		{"404 fails over immediately", http.StatusNotFound, 1},
		{"403 fails over immediately", http.StatusForbidden, 1},
		{"408 retries before failover", http.StatusRequestTimeout, 3},
		{"429 retries before failover", http.StatusTooManyRequests, 3},
		{"503 retries before failover", http.StatusServiceUnavailable, 3},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var m1Hits, m2Hits int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/m1":
					atomic.AddInt32(&m1Hits, 1)
					w.WriteHeader(tc.status)
				case "/m2":
					atomic.AddInt32(&m2Hits, 1)
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(payload)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			dest := filepath.Join(t.TempDir(), "file.bin")
			err := FetchFileFromMirrors(
				context.Background(),
				srv.Client(),
				[]string{srv.URL + "/m1", srv.URL + "/m2"},
				dest,
				validHash,
				nil,
			)
			if err != nil {
				t.Fatalf("FetchFileFromMirrors failed: %v", err)
			}
			if got := atomic.LoadInt32(&m1Hits); got != tc.wantHits {
				t.Fatalf("mirror 1 HTTP %d hits = %d, want %d", tc.status, got, tc.wantHits)
			}
			if got := atomic.LoadInt32(&m2Hits); got != 1 {
				t.Fatalf("mirror 2 hits = %d, want 1", got)
			}
			gotBytes, _ := os.ReadFile(dest)
			if !bytes.Equal(gotBytes, payload) {
				t.Fatalf("payload mismatch")
			}
		})
	}
}

func TestFetchFileFromMirrorsNoDuplicateErrorDetail(t *testing.T) {
	origDelay := RetryBaseDelay
	RetryBaseDelay = 0
	t.Cleanup(func() { RetryBaseDelay = origDelay })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/m1":
			w.WriteHeader(http.StatusNotFound)
		case "/m2":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	u1 := srv.URL + "/m1"
	u2 := srv.URL + "/m2"
	dest := filepath.Join(t.TempDir(), "fail.bin")
	err := FetchFileFromMirrors(
		context.Background(),
		srv.Client(),
		[]string{u1, u2},
		dest,
		strings.Repeat("a", 64),
		nil,
	)
	if err == nil {
		t.Fatalf("expected error when all mirrors fail")
	}

	var httpErr *HTTPStatusError
	if !errors.As(err, &httpErr) {
		t.Fatalf("expected errors.As(*HTTPStatusError) to succeed, got: %v", err)
	}

	var buf bytes.Buffer
	ui.RenderError(&buf, err)
	rendered := buf.String()
	for _, u := range []string{u1, u2} {
		// Each mirror URL appears in [i] <url>: ... and inside FetchFile's Cause ("下载 <url> 失败"),
		// never duplicated via an outer parenthetical "(<url>: ...)" wrapper.
		if strings.Contains(rendered, " ("+u) {
			t.Fatalf("unexpected duplicate parenthetical wrap for %s:\n%s", u, rendered)
		}
	}
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *ui.UserError, got %T", err)
	}
	if strings.Contains(ue.Err.Error(), " (") {
		t.Fatalf("expected no parenthetical duplicate wrap in UserError.Err, got:\n%s", ue.Err.Error())
	}
	for _, prefix := range []string{"[1] " + u1 + ":", "[2] " + u2 + ":"} {
		if count := strings.Count(ue.Err.Error(), prefix); count != 1 {
			t.Fatalf("expected %q once in UserError.Err, got %d:\n%s", prefix, count, ue.Err.Error())
		}
	}
}

func TestPreDownloadSHA256FormatValidationRejectsBeforeHTTP(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("should-never-be-fetched"))
	}))
	defer srv.Close()

	malformed := []string{
		"",
		"   ",
		"abc123",
		strings.Repeat("a", 63),
		strings.Repeat("a", 65),
		strings.Repeat("g", 64),
		strings.Repeat("a", 63) + "!",
	}

	dest := filepath.Join(t.TempDir(), "no-fetch.bin")
	for _, bad := range malformed {
		if err := FetchFile(context.Background(), Options{
			URL:            srv.URL + "/payload.bin",
			DestPath:       dest,
			ExpectedSHA256: bad,
			HTTPClient:     srv.Client(),
		}); err == nil {
			t.Fatalf("FetchFile accepted invalid ExpectedSHA256 %q", bad)
		}
		if err := FetchFileFromMirrors(
			context.Background(),
			srv.Client(),
			[]string{srv.URL + "/m1", srv.URL + "/m2"},
			dest,
			bad,
			nil,
		); err == nil {
			t.Fatalf("FetchFileFromMirrors accepted invalid ExpectedSHA256 %q", bad)
		}
	}

	if got := hits.Load(); got != 0 {
		t.Fatalf("expected 0 HTTP requests on malformed ExpectedSHA256, got %d", got)
	}
}

func TestResume206RightBoundaryAndTruncatedBodyShortReadRecovery(t *testing.T) {
	origDelay := RetryBaseDelay
	RetryBaseDelay = time.Millisecond
	t.Cleanup(func() { RetryBaseDelay = origDelay })

	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
	sum := sha256.Sum256(payload)
	validHash := hex.EncodeToString(sum[:])

	t.Run("resumed 206 partial slice bytes 10-19/62 resets part and recovers cleanly", func(t *testing.T) {
		var hits atomic.Int32
		var secondRange string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := hits.Add(1)
			if n == 1 {
				w.Header().Set("Content-Range", "bytes 10-19/62")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload[10:20])
				return
			}
			secondRange = r.Header.Get("Range")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		}))
		defer srv.Close()

		dest := filepath.Join(t.TempDir(), "slice206.bin")
		if err := os.WriteFile(dest+".part", payload[:10], 0o644); err != nil {
			t.Fatal(err)
		}
		if err := FetchFile(context.Background(), Options{
			URL:            srv.URL + "/slice206.bin",
			DestPath:       dest,
			ExpectedSHA256: validHash,
			HTTPClient:     srv.Client(),
			MaxRetries:     2,
		}); err != nil {
			t.Fatalf("FetchFile recovery after partial-slice 206 failed: %v", err)
		}
		if hits.Load() != 2 || secondRange != "" {
			t.Fatalf("expected 2 hits and clean non-Range retry, got hits=%d secondRange=%q", hits.Load(), secondRange)
		}
		got, err := os.ReadFile(dest)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("recovered payload mismatch: err=%v got=%q", err, string(got))
		}
	})

	t.Run("truncated HTTP 200 short-read preserves .part and resumes remaining bytes", func(t *testing.T) {
		var hits atomic.Int32
		var secondRange string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := hits.Add(1)
			if n == 1 {
				hj, ok := w.(http.Hijacker)
				if !ok {
					t.Errorf("ResponseWriter does not support Hijacker")
					return
				}
				conn, rw, err := hj.Hijack()
				if err != nil {
					t.Errorf("Hijack: %v", err)
					return
				}
				_, _ = fmt.Fprintf(rw, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", len(payload))
				_, _ = rw.Write(payload[:25])
				_ = rw.Flush()
				_ = conn.Close()
				return
			}
			secondRange = r.Header.Get("Range")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 25-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[25:])
		}))
		defer srv.Close()

		dest := filepath.Join(t.TempDir(), "shortread.bin")
		if err := FetchFile(context.Background(), Options{
			URL:            srv.URL + "/shortread.bin",
			DestPath:       dest,
			ExpectedSHA256: validHash,
			HTTPClient:     srv.Client(),
			MaxRetries:     2,
		}); err != nil {
			t.Fatalf("FetchFile short-read resume failed: %v", err)
		}
		if hits.Load() != 2 || secondRange != "bytes=25-" {
			t.Fatalf("expected 2 hits with Range='bytes=25-', got hits=%d secondRange=%q", hits.Load(), secondRange)
		}
		got, err := os.ReadFile(dest)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("resumed payload mismatch: err=%v got=%q", err, string(got))
		}
	})
}

func TestIsRetryableErrorExplicitTransientAllowlist(t *testing.T) {
	nonRetryable := []struct {
		name string
		err  error
	}{
		{"x509_unknown_authority", x509.UnknownAuthorityError{}},
		{"x509_expired", x509.CertificateInvalidError{Reason: x509.Expired}},
		{"x509_hostname", x509.HostnameError{Host: "evil.example"}},
		{"tls_record_header", tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}},
		{"tls_cert_verify", &tls.CertificateVerificationError{Err: errors.New("bad cert")}},
		{"wrapped_x509_string", errors.New("Get https://example.com: x509: certificate signed by unknown authority")},
		{"os_path_error_disk_full", &os.PathError{Op: "write", Path: "a.part", Err: errors.New("no space left on device")}},
		{"os_permission", fmt.Errorf("open dest: %w", os.ErrPermission)},
		{"invalid_sha256", &InvalidSHA256Error{Raw: "bad", Reason: "invalid"}},
		{"redirect_downgrade_refused", errors.New("Get http://example.com: refusing redirect downgrade from https to http")},
		{"cross_host_auth_redirect", errors.New("refusing cross-host redirect with credentials")},
		{"permanent_dns_nxdomain", &net.DNSError{Err: "no such host", Name: "missing.invalid", IsNotFound: true}},
		{"http_501_not_implemented", &HTTPStatusError{StatusCode: http.StatusNotImplemented}},
		{"unknown_bug_error", errors.New("unexpected json syntax error at offset 12")},
	}
	for _, tc := range nonRetryable {
		if IsRetryableError(tc.err) {
			t.Errorf("IsRetryableError(%s: %v) = true, want false", tc.name, tc.err)
		}
	}

	retryable := []struct {
		name string
		err  error
	}{
		{"unexpected_eof", io.ErrUnexpectedEOF},
		{"eof", io.EOF},
		{"temp_dns", &net.DNSError{Err: "server misbehaving", Name: "example.com", IsTemporary: true}},
		{"timeout_dns", &net.DNSError{Err: "i/o timeout", Name: "example.com", IsTimeout: true}},
		{"net_op_dial_refused", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}},
		{"tls_handshake_timeout", errors.New("net/http: TLS handshake timeout")},
		{"part_reset_206", &partResetRetryError{msg: "bad 206"}},
		{"http2_goaway", errors.New("http2: server sent GOAWAY and closed the connection")},
	}
	for _, tc := range retryable {
		if !IsRetryableError(tc.err) {
			t.Errorf("IsRetryableError(%s: %v) = false, want true", tc.name, tc.err)
		}
	}

	// Verify FetchFile makes strictly 1 attempt (zero retries) when transport returns an x509 error.
	var tlsHits atomic.Int32
	tlsFailClient := &http.Client{
		Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			tlsHits.Add(1)
			return nil, x509.UnknownAuthorityError{}
		}),
	}
	err := FetchFile(context.Background(), Options{
		URL:            "https://bad-cert.example.invalid/node.zip",
		DestPath:       filepath.Join(t.TempDir(), "node.zip"),
		ExpectedSHA256: strings.Repeat("a", 64),
		HTTPClient:     tlsFailClient,
		MaxRetries:     3,
	})
	if err == nil {
		t.Fatalf("expected TLS failure")
	}
	if tlsHits.Load() != 1 {
		t.Fatalf("expected 1 attempt without retry on x509 error, got %d", tlsHits.Load())
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestExtractZipQuotasSymlinkAndContainmentHardening(t *testing.T) {
	dir := t.TempDir()

	// 1. Reject symlink entry in archive.
	t.Run("rejects_symlink_entry", func(t *testing.T) {
		zipPath := filepath.Join(dir, "symlink.zip")
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		fh := &zip.FileHeader{Name: "pkg/evil-link", Method: zip.Store}
		fh.SetMode(os.ModeSymlink | 0o777)
		w, err := zw.CreateHeader(fh)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte("/etc/passwd"))
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(zipPath, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}

		if err := ExtractZip(zipPath, filepath.Join(dir, "out-sym"), true); err == nil {
			t.Fatalf("expected symlink zip entry to be rejected")
		}
	})

	// 2. Reject "../dir/evil.txt" BEFORE StripTopDir can strip "../".
	t.Run("rejects_dotdot_even_with_stripTopDir", func(t *testing.T) {
		zipPath := filepath.Join(dir, "dotdot-strip.zip")
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, _ := zw.Create("../dir/evil.txt")
		_, _ = w.Write([]byte("escape"))
		_ = zw.Close()
		if err := os.WriteFile(zipPath, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}

		if err := ExtractZip(zipPath, filepath.Join(dir, "out-dotdot"), true); err == nil {
			t.Fatalf("expected ../dir/evil.txt to be rejected even when stripTopDir=true")
		}
	})

	// 3. Enforce MaxEntries, MaxFileBytes, and MaxTotalBytes quotas.
	t.Run("enforces_entry_file_and_total_quotas", func(t *testing.T) {
		zipPath := filepath.Join(dir, "quota.zip")
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for i, content := range []string{
			strings.Repeat("A", 120),
			strings.Repeat("B", 120),
			strings.Repeat("C", 120),
		} {
			w, err := zw.Create(fmt.Sprintf("pkg/f%d.txt", i))
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write([]byte(content))
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(zipPath, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}

		// MaxEntries = 2 -> rejected (archive has 3 entries).
		if err := ExtractZipWithOptions(zipPath, filepath.Join(dir, "q-entries"), ExtractOptions{
			StripTopDir: true,
			MaxEntries:  2,
		}); err == nil {
			t.Fatalf("expected MaxEntries violation error")
		}

		// MaxFileBytes = 100 -> rejected (each entry is 120 bytes).
		if err := ExtractZipWithOptions(zipPath, filepath.Join(dir, "q-file"), ExtractOptions{
			StripTopDir:  true,
			MaxFileBytes: 100,
		}); err == nil {
			t.Fatalf("expected MaxFileBytes violation error")
		}

		// MaxTotalBytes = 250 -> rejected on 3rd file (total 360 > 250).
		if err := ExtractZipWithOptions(zipPath, filepath.Join(dir, "q-total"), ExtractOptions{
			StripTopDir:   true,
			MaxFileBytes:  200,
			MaxTotalBytes: 250,
		}); err == nil {
			t.Fatalf("expected MaxTotalBytes violation error")
		}

		// Within quotas (MaxEntries=5, MaxFileBytes=200, MaxTotalBytes=400) -> succeeds.
		okOut := filepath.Join(dir, "q-ok")
		if err := ExtractZipWithOptions(zipPath, okOut, ExtractOptions{
			StripTopDir:   true,
			MaxEntries:    5,
			MaxFileBytes:  200,
			MaxTotalBytes: 400,
		}); err != nil {
			t.Fatalf("expected extraction within quotas to succeed, got: %v", err)
		}
	})

	// 4. filepath.Rel containment helper handles drive roots (`C:\` / `/`) cleanly while blocking escapes.
	t.Run("isWithinDestDir_drive_root_and_escapes", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			if !isWithinDestDir(`C:\`, `C:\node\node.exe`) {
				t.Fatalf("expected C:\\node\\node.exe to be within C:\\")
			}
			if isWithinDestDir(`C:\ao`, `C:\ao-evil\node.exe`) {
				t.Fatalf("expected sibling prefix C:\\ao-evil to be rejected")
			}
			if isWithinDestDir(`C:\ao`, `D:\ao\node.exe`) {
				t.Fatalf("expected cross-drive D:\\ao to be rejected")
			}
		} else {
			if !isWithinDestDir(`/`, `/node/node`) {
				t.Fatalf("expected /node/node to be within /")
			}
			if isWithinDestDir(`/tmp/ao`, `/tmp/ao-evil/node`) {
				t.Fatalf("expected sibling prefix /tmp/ao-evil to be rejected")
			}
		}
	})
}

func TestParseSHASUMS256SpacesLongLinesAndExactPriority(t *testing.T) {
	h1 := strings.Repeat("1", 64)
	h2 := strings.Repeat("2", 64)
	h3 := strings.Repeat("3", 64)
	longComment := "# " + strings.Repeat("x", 80*1024)

	content := strings.Join([]string{
		longComment,
		h1 + " *subA/node archive.zip",
		h2 + "  subB/node archive.zip",
		h3 + " *win-x64/agent onboard setup.exe",
	}, "\n")

	// Filename with spaces + binary '*' prefix + >64KiB line before it.
	got3, err := ParseSHASUMS256(content, "agent onboard setup.exe")
	if err != nil || got3 != h3 {
		t.Fatalf("ParseSHASUMS256 space filename = %q err=%v, want %q", got3, err, h3)
	}

	// Exact path match wins over earlier basename collision!
	got2, err := ParseSHASUMS256(content, "subB/node archive.zip")
	if err != nil || got2 != h2 {
		t.Fatalf("ParseSHASUMS256 exact path = %q err=%v, want %q", got2, err, h2)
	}
}
