package download

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/netutil"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestFetchFileSHA256ResumeSelfHealAndMirrors(t *testing.T) {
	origDelay := RetryBaseDelay
	RetryBaseDelay = 5 * time.Millisecond
	t.Cleanup(func() { RetryBaseDelay = origDelay })

	payload := bytes.Repeat([]byte("agent-onboard-v0.2-download-"), 256)
	sum := sha256Hex(payload)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if r.URL.Path == "/fail404" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Range") != "" {
			var start int
			if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &start); err == nil && start < len(payload) {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(payload)-1, len(payload)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload[start:])
				return
			}
		}
		if n == 1 && r.URL.Path == "/flaky" {
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload[:len(payload)/2])
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, hErr := hj.Hijack(); hErr == nil {
					_ = conn.Close()
					return
				}
			}
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	destBad := filepath.Join(t.TempDir(), "bad.bin")
	if err := FetchFile(context.Background(), Options{URL: srv.URL + "/ok", DestPath: destBad, ExpectedSHA256: "not-a-sha"}); err == nil || hits.Load() != 0 {
		t.Fatalf("expected pre-HTTP SHA validation failure with 0 hits, got err=%v hits=%d", err, hits.Load())
	}

	destResume := filepath.Join(t.TempDir(), "resumed.bin")
	if err := FetchFile(context.Background(), Options{
		URL:            srv.URL + "/flaky",
		DestPath:       destResume,
		ExpectedSHA256: sum,
		HTTPClient:     srv.Client(),
	}); err != nil {
		t.Fatalf("FetchFile resume failed: %v", err)
	}
	beforeReuse := hits.Load()
	if err := FetchFile(context.Background(), Options{
		URL:            srv.URL + "/flaky",
		DestPath:       destResume,
		ExpectedSHA256: sum,
		HTTPClient:     srv.Client(),
	}); err != nil || hits.Load() != beforeReuse {
		t.Fatalf("expected idempotent SHA reuse without extra HTTP request, err=%v", err)
	}

	destHeal := filepath.Join(t.TempDir(), "heal.bin")
	if err := os.WriteFile(destHeal+".part", []byte("CORRUPTED-PREFIX!!"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := FetchFile(context.Background(), Options{
		URL:            srv.URL + "/ok",
		DestPath:       destHeal,
		ExpectedSHA256: sum,
		HTTPClient:     srv.Client(),
	}); err != nil {
		t.Fatalf("expected corrupted .part self-heal to succeed, got %v", err)
	}

	hits.Store(0)
	destMirror := filepath.Join(t.TempDir(), "mirror.bin")
	if err := FetchFileFromMirrors(
		context.Background(),
		srv.Client(),
		[]string{srv.URL + "/fail404", srv.URL + "/ok"},
		destMirror,
		sum,
		nil,
	); err != nil {
		t.Fatalf("FetchFileFromMirrors failed: %v", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 1 hit on 404 mirror + 1 hit on ok mirror = 2 hits, got %d", hits.Load())
	}
}

func TestIdleStallAndRetryClassification(t *testing.T) {
	origDelay := RetryBaseDelay
	RetryBaseDelay = 5 * time.Millisecond
	t.Cleanup(func() { RetryBaseDelay = origDelay })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
	}))
	defer srv.Close()

	err := FetchFile(context.Background(), Options{
		URL:            srv.URL,
		DestPath:       filepath.Join(t.TempDir(), "stall.bin"),
		ExpectedSHA256: strings.Repeat("a", 64),
		HTTPClient:     srv.Client(),
		MaxRetries:     2,
		IdleTimeout:    30 * time.Millisecond,
	})
	if err == nil {
		t.Fatalf("expected idle stall timeout error")
	}

	if IsRetryableError(&HTTPStatusError{StatusCode: http.StatusNotFound}) {
		t.Fatalf("404 must not retry")
	}
	if !IsRetryableError(&HTTPStatusError{StatusCode: http.StatusBadGateway}) {
		t.Fatalf("502 must retry")
	}
	if IsRetryableError(x509.UnknownAuthorityError{}) {
		t.Fatalf("TLS certificate errors must not retry")
	}
	if IsRetryableError(&os.PathError{Op: "open", Path: "/readonly", Err: os.ErrPermission}) {
		t.Fatalf("local filesystem errors must not retry")
	}
	if IsRetryableError(&net.DNSError{Err: "no such host", IsTimeout: false}) {
		t.Fatalf("permanent NXDOMAIN must not retry")
	}
	if !IsRetryableError(errors.New("read tcp: connection reset by peer")) {
		t.Fatalf("transient connection reset must retry")
	}
	if IsRetryableError(&netutil.RedirectPolicyError{Err: errors.New("拒绝公网地址重定向到本机回环地址: connection reset")}) {
		t.Fatalf("typed RedirectPolicyError must short-circuit transient allowlist regardless of message")
	}
	if IsRetryableError(errors.New("some unknown non-transient error")) {
		t.Fatalf("unknown non-transient errors must not retry under allowlist")
	}
}

func TestParseSHASUMS256AndExtractZipHardening(t *testing.T) {
	want := strings.Repeat("b", 64)
	other := strings.Repeat("c", 64)
	shasums := "\xef\xbb\xbf" + other + "  sub/node-v22.zip\n" + want + " *node-v22.zip\n"
	got, err := ParseSHASUMS256(shasums, "node-v22.zip")
	if err != nil || got != want {
		t.Fatalf("ParseSHASUMS256 exact priority failed: got=%q err=%v", got, err)
	}

	goodZip := filepath.Join(t.TempDir(), "good.zip")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, _ := zw.Create("node-v22.14.0-win-x64/node.exe")
	_, _ = fw.Write([]byte("binary-content"))
	_ = zw.Close()
	if err := os.WriteFile(goodZip, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "extracted")
	if err := ExtractZip(goodZip, dest, true); err != nil {
		t.Fatalf("ExtractZip valid failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "node.exe")); err != nil {
		t.Fatalf("expected stripped node.exe at root: %v", err)
	}

	badZip := filepath.Join(t.TempDir(), "slip.zip")
	buf.Reset()
	zw = zip.NewWriter(&buf)
	_, _ = zw.Create("../evil.txt")
	_ = zw.Close()
	_ = os.WriteFile(badZip, buf.Bytes(), 0o644)
	if err := ExtractZip(badZip, filepath.Join(t.TempDir(), "out"), false); err == nil {
		t.Fatalf("expected Zip-Slip archive to be rejected")
	}

	if err := ExtractZipWithOptions(goodZip, filepath.Join(t.TempDir(), "quota"), ExtractOptions{
		StripTopDir:   true,
		MaxTotalBytes: 4,
	}); err == nil {
		t.Fatalf("expected quota overflow to be rejected")
	}
}

func TestFetchFileHTTP416ContentRangeHandling(t *testing.T) {
	origDelay := RetryBaseDelay
	RetryBaseDelay = 5 * time.Millisecond
	t.Cleanup(func() { RetryBaseDelay = origDelay })

	payload := []byte("valid-downloaded-payload-for-416-test")
	var fullHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rng := r.Header.Get("Range"); rng != "" {
			if r.URL.Path != "/no-content-range" {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(payload)))
			}
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		fullHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	t.Run("Oversized corrupted part resets and redownloads under SkipSHA256", func(t *testing.T) {
		fullHits.Store(0)
		dest := filepath.Join(t.TempDir(), "oversized.bin")
		oversized := append(bytes.Repeat([]byte("X"), len(payload)), []byte("EXTRA-GARBAGE")...)
		if err := os.WriteFile(dest+".part", oversized, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := FetchFile(context.Background(), Options{
			URL:        srv.URL + "/ok",
			DestPath:   dest,
			SkipSHA256: true,
			HTTPClient: srv.Client(),
		}); err != nil {
			t.Fatalf("FetchFile oversized 416 reset failed: %v", err)
		}
		got, err := os.ReadFile(dest)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("got %q, want %q", got, payload)
		}
		if fullHits.Load() != 1 {
			t.Fatalf("expected 1 fresh full download after 416 reset, got %d", fullHits.Load())
		}
	})

	t.Run("Missing Content-Range on 416 resets and redownloads", func(t *testing.T) {
		fullHits.Store(0)
		dest := filepath.Join(t.TempDir(), "no-cr.bin")
		if err := os.WriteFile(dest+".part", payload, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := FetchFile(context.Background(), Options{
			URL:        srv.URL + "/no-content-range",
			DestPath:   dest,
			SkipSHA256: true,
			HTTPClient: srv.Client(),
		}); err != nil {
			t.Fatalf("FetchFile missing Content-Range 416 reset failed: %v", err)
		}
		if fullHits.Load() != 1 {
			t.Fatalf("expected 1 fresh full download when 416 lacks Content-Range, got %d", fullHits.Load())
		}
	})

	t.Run("Exact-length part completes immediately when Content-Range total matches", func(t *testing.T) {
		fullHits.Store(0)
		dest := filepath.Join(t.TempDir(), "complete.bin")
		if err := os.WriteFile(dest+".part", payload, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := FetchFile(context.Background(), Options{
			URL:            srv.URL + "/ok",
			DestPath:       dest,
			ExpectedSHA256: sha256Hex(payload),
			HTTPClient:     srv.Client(),
		}); err != nil {
			t.Fatalf("FetchFile exact-length 416 completion failed: %v", err)
		}
		got, err := os.ReadFile(dest)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("got %q, want %q", got, payload)
		}
		if fullHits.Load() != 0 {
			t.Fatalf("expected 0 full downloads when existingSize == Content-Range total, got %d", fullHits.Load())
		}
	})
}

func TestFetchFileMaxBytesEnforcedAndCleansPart(t *testing.T) {
	origDelay := RetryBaseDelay
	RetryBaseDelay = 5 * time.Millisecond
	t.Cleanup(func() { RetryBaseDelay = origDelay })

	payload := bytes.Repeat([]byte("A"), 2048)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/chunked" {
			if fl, ok := w.(http.Flusher); ok {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(payload[:1024])
				fl.Flush()
				_, _ = w.Write(payload[1024:])
				return
			}
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	for _, path := range []string{"/chunked", "/known-len"} {
		t.Run(path, func(t *testing.T) {
			hits.Store(0)
			dest := filepath.Join(t.TempDir(), "big.bin")
			err := FetchFile(context.Background(), Options{
				URL:        srv.URL + path,
				DestPath:   dest,
				SkipSHA256: true,
				MaxBytes:   512,
				HTTPClient: srv.Client(),
			})
			if err == nil {
				t.Fatalf("expected MaxBytes error for %s", path)
			}
			if hits.Load() != 1 {
				t.Fatalf("expected no retries on MaxBytes overflow (hits=1), got %d", hits.Load())
			}
			if _, sErr := os.Stat(dest + ".part"); !os.IsNotExist(sErr) {
				t.Fatalf("expected partial file removed after overflow, stat err=%v", sErr)
			}
			if _, sErr := os.Stat(dest); !os.IsNotExist(sErr) {
				t.Fatalf("expected dest file absent after overflow, stat err=%v", sErr)
			}
		})
	}

	t.Run("resume_content_length_maxint64_wrap", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "wrap.bin")
		if err := os.WriteFile(dest+".part", bytes.Repeat([]byte("P"), 10), 0o644); err != nil {
			t.Fatal(err)
		}
		client := &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    http.StatusPartialContent,
					ContentLength: math.MaxInt64,
					Header:        http.Header{"Content-Range": []string{"bytes 10-999/1000"}},
					Body:          io.NopCloser(bytes.NewReader(nil)),
				}, nil
			}),
		}
		err := FetchFile(context.Background(), Options{
			URL:        "https://example.com/wrap.bin",
			DestPath:   dest,
			SkipSHA256: true,
			MaxBytes:   512,
			HTTPClient: client,
		})
		if err == nil {
			t.Fatal("expected MaxBytes error on math.MaxInt64 Content-Length wrap")
		}
		if _, sErr := os.Stat(dest + ".part"); !os.IsNotExist(sErr) {
			t.Fatalf("expected partial file removed after overflow, stat err=%v", sErr)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFetchFile206ContentRangeTotalLengthChecks(t *testing.T) {
	origDelay := RetryBaseDelay
	RetryBaseDelay = 5 * time.Millisecond
	t.Cleanup(func() { RetryBaseDelay = origDelay })

	t.Run("rejects_truncated_subrange_206_even_with_skip_sha256", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "trunc.bin")
		if err := os.WriteFile(dest+".part", []byte("hello"), 0o644); err != nil {
			t.Fatal(err)
		}
		client := &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				// Claims total=20, but only serves bytes 5-9 (truncated sub-range).
				return &http.Response{
					StatusCode:    http.StatusPartialContent,
					ContentLength: 5,
					Header:        http.Header{"Content-Range": []string{"bytes 5-9/20"}},
					Body:          io.NopCloser(bytes.NewReader([]byte("world"))),
				}, nil
			}),
		}
		err := FetchFile(context.Background(), Options{
			URL:        "https://example.com/trunc.bin",
			DestPath:   dest,
			SkipSHA256: true,
			HTTPClient: client,
		})
		if err == nil {
			t.Fatal("expected error when HTTP 206 Content-Range returns truncated sub-range (end+1 < total)")
		}
		if _, sErr := os.Stat(dest); !os.IsNotExist(sErr) {
			t.Fatalf("truncated 206 response must never be committed to dest, stat err=%v", sErr)
		}
	})

	t.Run("rejects_206_when_content_range_total_exceeds_max_bytes", func(t *testing.T) {
		var hits atomic.Int32
		dest := filepath.Join(t.TempDir(), "overmax.bin")
		client := &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				hits.Add(1)
				return &http.Response{
					StatusCode:    http.StatusPartialContent,
					ContentLength: -1,
					Header:        http.Header{"Content-Range": []string{"bytes 0-999/1000"}},
					Body:          io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("X"), 1000))),
				}, nil
			}),
		}
		err := FetchFile(context.Background(), Options{
			URL:        "https://example.com/overmax.bin",
			DestPath:   dest,
			SkipSHA256: true,
			MaxBytes:   512,
			HTTPClient: client,
		})
		if err == nil {
			t.Fatal("expected MaxBytes error when 206 Content-Range total exceeds MaxBytes")
		}
		if hits.Load() != 1 {
			t.Fatalf("expected fail-fast without retries on Content-Range total overflow, got hits=%d", hits.Load())
		}
	})

	t.Run("rejects_chunked_206_premature_eof", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "short206.bin")
		client := &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    http.StatusPartialContent,
					ContentLength: -1,
					Header:        http.Header{"Content-Range": []string{"bytes 0-9/10"}},
					Body:          io.NopCloser(bytes.NewReader([]byte("12345"))),
				}, nil
			}),
		}
		err := FetchFile(context.Background(), Options{
			URL:        "https://example.com/short206.bin",
			DestPath:   dest,
			SkipSHA256: true,
			HTTPClient: client,
		})
		if err == nil {
			t.Fatal("expected error on chunked 206 premature EOF")
		}
		if _, sErr := os.Stat(dest); !os.IsNotExist(sErr) {
			t.Fatalf("short 206 must not be committed to dest, stat err=%v", sErr)
		}
	})

	t.Run("rejects_and_resets_chunked_206_oversend", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "over206.bin")
		client := &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    http.StatusPartialContent,
					ContentLength: -1,
					Header:        http.Header{"Content-Range": []string{"bytes 0-4/5"}},
					Body:          io.NopCloser(bytes.NewReader([]byte("1234567890"))),
				}, nil
			}),
		}
		err := FetchFile(context.Background(), Options{
			URL:        "https://example.com/over206.bin",
			DestPath:   dest,
			SkipSHA256: true,
			HTTPClient: client,
		})
		if err == nil {
			t.Fatal("expected error when chunked 206 sends more bytes than Content-Range span")
		}
		if _, sErr := os.Stat(dest + ".part"); !os.IsNotExist(sErr) {
			t.Fatalf("expected oversized .part removed after chunked 206 oversend, stat err=%v", sErr)
		}
	})
}

func TestFetchFileParallelRanges(t *testing.T) {
	origDelay := RetryBaseDelay
	RetryBaseDelay = 2 * time.Millisecond
	t.Cleanup(func() { RetryBaseDelay = origDelay })

	payload := make([]byte, 64*1024)
	for i := range payload {
		payload[i] = byte((i*31 + 7) % 251)
	}
	wantSHA := sha256Hex(payload)

	t.Run("multi_chunk_success_and_serialized_progress", func(t *testing.T) {
		var rangeGets atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.Header.Get("Range") != "" {
				rangeGets.Add(1)
			}
			http.ServeContent(w, r, "payload.bin", time.Unix(0, 0), bytes.NewReader(payload))
		}))
		defer srv.Close()

		dest := filepath.Join(t.TempDir(), "parallel.bin")
		if err := os.WriteFile(dest+".part.parallel", []byte("stale parallel temp"), 0o644); err != nil {
			t.Fatal(err)
		}
		var prevDone int64
		var calls int
		err := FetchFile(context.Background(), Options{
			URL:              srv.URL + "/payload.bin",
			DestPath:         dest,
			ExpectedSHA256:   wantSHA,
			HTTPClient:       srv.Client(),
			Concurrency:      4,
			ChunkBytes:       8 * 1024,
			MinParallelBytes: 16 * 1024,
			Progress: func(done, total int64) {
				// Unsynchronized mutation intentionally asserts Progress is serialized under -race.
				if done < prevDone {
					t.Errorf("progress went backwards: %d < %d", done, prevDone)
				}
				prevDone = done
				calls++
			},
		})
		if err != nil {
			t.Fatalf("parallel FetchFile failed: %v", err)
		}
		if rangeGets.Load() < 8 {
			t.Fatalf("expected >=8 ranged chunk GETs, got %d", rangeGets.Load())
		}
		if prevDone != int64(len(payload)) || calls == 0 {
			t.Fatalf("expected final progress %d (calls>0), got prevDone=%d calls=%d", len(payload), prevDone, calls)
		}
		got, err := os.ReadFile(dest)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("downloaded payload mismatch: err=%v len=%d", err, len(got))
		}
		if _, err := os.Stat(dest + ".part.parallel"); !os.IsNotExist(err) {
			t.Fatalf("expected parallel temporary file cleaned, stat err=%v", err)
		}
	})

	t.Run("transient_chunk_retry_recovers", func(t *testing.T) {
		var failedOnce atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.Header.Get("Range") == "bytes=8192-16383" && failedOnce.CompareAndSwap(false, true) {
				http.Error(w, "transient 503", http.StatusServiceUnavailable)
				return
			}
			http.ServeContent(w, r, "payload.bin", time.Unix(0, 0), bytes.NewReader(payload))
		}))
		defer srv.Close()

		dest := filepath.Join(t.TempDir(), "retry-parallel.bin")
		err := FetchFile(context.Background(), Options{
			URL:              srv.URL + "/payload.bin",
			DestPath:         dest,
			ExpectedSHA256:   wantSHA,
			HTTPClient:       srv.Client(),
			Concurrency:      4,
			ChunkBytes:       8 * 1024,
			MinParallelBytes: 16 * 1024,
		})
		if err != nil {
			t.Fatalf("expected chunk retry recovery, got: %v", err)
		}
		if !failedOnce.Load() {
			t.Fatal("expected injected chunk 503 to trigger")
		}
		got, err := os.ReadFile(dest)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("recovered payload mismatch: err=%v", err)
		}
	})

	t.Run("falls_back_to_single_stream_when_range_unsupported", func(t *testing.T) {
		var getCount atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
				w.WriteHeader(http.StatusOK)
				return
			}
			getCount.Add(1)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
			_, _ = w.Write(payload)
		}))
		defer srv.Close()

		dest := filepath.Join(t.TempDir(), "fallback.bin")
		err := FetchFile(context.Background(), Options{
			URL:              srv.URL + "/payload.bin",
			DestPath:         dest,
			ExpectedSHA256:   wantSHA,
			HTTPClient:       srv.Client(),
			Concurrency:      4,
			ChunkBytes:       8 * 1024,
			MinParallelBytes: 16 * 1024,
		})
		if err != nil {
			t.Fatalf("expected fallback single-stream success, got: %v", err)
		}
		if getCount.Load() != 1 {
			t.Fatalf("expected 1 single-stream GET fallback, got %d", getCount.Load())
		}
	})

	t.Run("max_bytes_fails_fast_on_head", func(t *testing.T) {
		var getCount atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				getCount.Add(1)
			}
			http.ServeContent(w, r, "payload.bin", time.Unix(0, 0), bytes.NewReader(payload))
		}))
		defer srv.Close()

		dest := filepath.Join(t.TempDir(), "toobig.bin")
		err := FetchFile(context.Background(), Options{
			URL:              srv.URL + "/payload.bin",
			DestPath:         dest,
			SkipSHA256:       true,
			HTTPClient:       srv.Client(),
			MaxBytes:         1024,
			Concurrency:      4,
			ChunkBytes:       8 * 1024,
			MinParallelBytes: 16 * 1024,
		})
		if err == nil {
			t.Fatal("expected MaxBytes error")
		}
		if getCount.Load() != 0 {
			t.Fatalf("expected 0 GET requests after HEAD MaxBytes rejection, got %d", getCount.Load())
		}
	})

	t.Run("http2_tls_server_clones_clean_http11_alpn", func(t *testing.T) {
		var h1RangeGets atomic.Int32
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.Header.Get("Range") != "" && r.ProtoMajor == 1 {
				h1RangeGets.Add(1)
			}
			http.ServeContent(w, r, "payload.bin", time.Unix(0, 0), bytes.NewReader(payload))
		}))
		srv.EnableHTTP2 = true
		srv.StartTLS()
		defer srv.Close()

		// Prime the shared client's Transport with an HTTP/2 TLS request so
		// TLSClientConfig.NextProtos contains "h2" before FetchFile clones it.
		baseClient := srv.Client()
		if tr, ok := baseClient.Transport.(*http.Transport); ok {
			tr.ForceAttemptHTTP2 = true
		}
		if resp, err := baseClient.Head(srv.URL + "/payload.bin"); err != nil {
			t.Fatalf("priming HEAD failed: %v", err)
		} else {
			resp.Body.Close()
		}

		dest := filepath.Join(t.TempDir(), "h2-parallel.bin")
		err := FetchFile(context.Background(), Options{
			URL:              srv.URL + "/payload.bin",
			DestPath:         dest,
			ExpectedSHA256:   wantSHA,
			HTTPClient:       baseClient,
			Concurrency:      4,
			ChunkBytes:       8 * 1024,
			MinParallelBytes: 16 * 1024,
		})
		if err != nil {
			t.Fatalf("parallel FetchFile against HTTP/2 TLS server failed: %v", err)
		}
		if h1RangeGets.Load() < 8 {
			t.Fatalf("expected >=8 HTTP/1.1 Range GETs, got %d", h1RangeGets.Load())
		}
		got, err := os.ReadFile(dest)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("payload mismatch: err=%v len=%d", err, len(got))
		}
	})

	t.Run("redirect_policy_error_fails_fast_on_head", func(t *testing.T) {
		var getCount atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				http.Redirect(w, r, "https://evil.example.com/pkg.bin", http.StatusFound)
				return
			}
			getCount.Add(1)
			http.ServeContent(w, r, "payload.bin", time.Unix(0, 0), bytes.NewReader(payload))
		}))
		defer srv.Close()

		guarded := netutil.WrapRedirectGuard(srv.Client(), srv.URL+"/payload.bin", nil)
		dest := filepath.Join(t.TempDir(), "redir.bin")
		err := FetchFile(context.Background(), Options{
			URL:              srv.URL + "/payload.bin",
			DestPath:         dest,
			SkipSHA256:       true,
			HTTPClient:       guarded,
			Concurrency:      4,
			ChunkBytes:       8 * 1024,
			MinParallelBytes: 16 * 1024,
		})
		var rpe *netutil.RedirectPolicyError
		if !errors.As(err, &rpe) {
			t.Fatalf("expected RedirectPolicyError from HEAD probe, got %v", err)
		}
		if getCount.Load() != 0 {
			t.Fatalf("expected 0 GET requests after HEAD RedirectPolicyError, got %d", getCount.Load())
		}
	})
}
