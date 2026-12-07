package download

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
