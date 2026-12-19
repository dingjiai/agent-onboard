package download

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

type tarEntry struct {
	name       string
	typeflag   byte
	mode       int64
	body       string
	linkname   string
	paxRecords map[string]string
}

func makeTarGz(t *testing.T, entries []tarEntry) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "test.tar.gz")
	f, err := os.Create(p)
	if err != nil {
		t.Fatalf("create tar.gz: %v", err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		var hdr *tar.Header
		if tf == tar.TypeXGlobalHeader {
			hdr = &tar.Header{
				Typeflag:   tf,
				Format:     tar.FormatPAX,
				PAXRecords: e.paxRecords,
			}
		} else {
			mode := e.mode
			if mode == 0 {
				if tf == tar.TypeDir {
					mode = 0o755
				} else {
					mode = 0o644
				}
			}
			hdr = &tar.Header{
				Name:       e.name,
				Typeflag:   tf,
				Mode:       mode,
				Size:       int64(len(e.body)),
				Linkname:   e.linkname,
				PAXRecords: e.paxRecords,
			}
			if len(e.paxRecords) > 0 {
				hdr.Format = tar.FormatPAX
			}
			if tf != tar.TypeReg && tf != tar.TypeRegA {
				hdr.Size = 0
			}
		}
		if err := tw.WriteHeader(hdr); err != nil {
			_ = f.Close()
			t.Fatalf("write tar header %s: %v", e.name, err)
		}
		if tf == tar.TypeReg || tf == tar.TypeRegA {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				_ = f.Close()
				t.Fatalf("write tar body %s: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close file: %v", err)
	}
	return p
}

func canCreateSymlink(t *testing.T) bool {
	t.Helper()
	d := t.TempDir()
	err := os.Symlink("target", filepath.Join(d, "link"))
	return err == nil
}

func TestExtractTarGzSuccessAndSymlink(t *testing.T) {
	entries := []tarEntry{
		{name: "node-v22.14.0-linux-x64/", typeflag: tar.TypeDir, mode: 0o755},
		{name: "node-v22.14.0-linux-x64/bin/node", typeflag: tar.TypeReg, mode: 0o755, body: "#!/bin/sh\necho v22.14.0\n"},
		{name: "node-v22.14.0-linux-x64/lib/node_modules/npm/bin/npm-cli.js", typeflag: tar.TypeReg, mode: 0o644, body: "console.log('npm')"},
	}
	hasSym := canCreateSymlink(t)
	if hasSym {
		entries = append(entries, tarEntry{
			name:     "node-v22.14.0-linux-x64/bin/npm",
			typeflag: tar.TypeSymlink,
			linkname: "../lib/node_modules/npm/bin/npm-cli.js",
		})
	}

	tgz := makeTarGz(t, entries)
	dest := filepath.Join(t.TempDir(), "out")
	if err := ExtractTarGz(tgz, dest, true); err != nil {
		t.Fatalf("ExtractTarGz failed: %v", err)
	}

	nodePath := filepath.Join(dest, "bin", "node")
	info, err := os.Stat(nodePath)
	if err != nil {
		t.Fatalf("missing extracted bin/node: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable bit on bin/node, got %o", info.Mode().Perm())
	}
	if hasSym {
		gotLink, err := os.Readlink(filepath.Join(dest, "bin", "npm"))
		if err != nil {
			t.Fatalf("readlink bin/npm: %v", err)
		}
		if filepath.ToSlash(gotLink) != "../lib/node_modules/npm/bin/npm-cli.js" {
			t.Fatalf("unexpected symlink target: %q", gotLink)
		}
	}
}

func TestExtractTarGzSecurityRejections(t *testing.T) {
	cases := []struct {
		name    string
		entries []tarEntry
		opts    ExtractOptions
	}{
		{
			name: "parent traversal",
			entries: []tarEntry{
				{name: "top/../evil.txt", body: "x"},
			},
			opts: ExtractOptions{StripTopDir: true},
		},
		{
			name: "absolute symlink",
			entries: []tarEntry{
				{name: "top/bin/bad", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
			},
			opts: ExtractOptions{StripTopDir: true},
		},
		{
			name: "escaping relative symlink",
			entries: []tarEntry{
				{name: "top/bin/bad", typeflag: tar.TypeSymlink, linkname: "../../outside"},
			},
			opts: ExtractOptions{StripTopDir: true},
		},
		{
			name: "inconsistent top dir",
			entries: []tarEntry{
				{name: "top1/a.txt", body: "a"},
				{name: "top2/b.txt", body: "b"},
			},
			opts: ExtractOptions{StripTopDir: true},
		},
		{
			name: "special fifo entry",
			entries: []tarEntry{
				{name: "top/pipe", typeflag: tar.TypeFifo},
			},
			opts: ExtractOptions{StripTopDir: true},
		},
		{
			name: "hardlink rejected",
			entries: []tarEntry{
				{name: "top/a.txt", body: "a"},
				{name: "top/b.txt", typeflag: tar.TypeLink, linkname: "top/a.txt"},
			},
			opts: ExtractOptions{StripTopDir: true},
		},
		{
			name: "quota exceeded",
			entries: []tarEntry{
				{name: "top/big.txt", body: "0123456789abcdef"},
			},
			opts: ExtractOptions{StripTopDir: true, MaxTotalBytes: 8},
		},
		{
			name: "PAX global headers counted toward maxEntries",
			entries: []tarEntry{
				{typeflag: tar.TypeXGlobalHeader, paxRecords: map[string]string{"comment": "g1"}},
				{typeflag: tar.TypeXGlobalHeader, paxRecords: map[string]string{"comment": "g2"}},
				{name: "top/file.txt", body: "ok"},
			},
			opts: ExtractOptions{StripTopDir: true, MaxEntries: 2},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tgz := makeTarGz(t, tc.entries)
			dest := filepath.Join(t.TempDir(), "out")
			if err := ExtractTarGzWithOptions(tgz, dest, tc.opts); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestExtractTarGzMasksModeAndRejectsChainedSymlinks(t *testing.T) {
	if runtime.GOOS != "windows" {
		tgz := makeTarGz(t, []tarEntry{
			{name: "top/worldwrite.sh", typeflag: tar.TypeReg, mode: 0o777, body: "#!/bin/sh\n"},
			{name: "top/groupwrite.txt", typeflag: tar.TypeReg, mode: 0o666, body: "hi"},
			{name: "top/ro.txt", typeflag: tar.TypeReg, mode: 0o444, body: "ro"},
		})
		dest := filepath.Join(t.TempDir(), "mode-out")
		if err := ExtractTarGz(tgz, dest, true); err != nil {
			t.Fatalf("ExtractTarGz mode test failed: %v", err)
		}
		for name, want := range map[string]os.FileMode{
			"worldwrite.sh":  0o755,
			"groupwrite.txt": 0o644,
			"ro.txt":         0o644,
		} {
			info, err := os.Stat(filepath.Join(dest, name))
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != want {
				t.Fatalf("%s perm = %o, want %o", name, got, want)
			}
		}
	}

	if !canCreateSymlink(t) {
		t.Skip("symlinks not supported in this environment")
	}

	chainCases := []struct {
		name    string
		entries []tarEntry
	}{
		{
			name: "forward chained symlink escape",
			entries: []tarEntry{
				{name: "top/a/b/l1", typeflag: tar.TypeSymlink, linkname: "../.."},
				{name: "top/a/b/l2", typeflag: tar.TypeSymlink, linkname: "l1/.."},
			},
		},
		{
			name: "dangling symlink traversal",
			entries: []tarEntry{
				{name: "top/a/b/d1", typeflag: tar.TypeSymlink, linkname: "missing"},
				{name: "top/a/b/d2", typeflag: tar.TypeSymlink, linkname: "d1/x"},
			},
		},
		{
			name: "reverse order chained symlink escape",
			entries: []tarEntry{
				{name: "top/a/b/l2", typeflag: tar.TypeSymlink, linkname: "l1/.."},
				{name: "top/a/b/l1", typeflag: tar.TypeSymlink, linkname: "../.."},
			},
		},
	}
	for _, tc := range chainCases {
		t.Run(tc.name, func(t *testing.T) {
			tgz := makeTarGz(t, tc.entries)
			dest := filepath.Join(t.TempDir(), "chain-out")
			if err := ExtractTarGzWithOptions(tgz, dest, ExtractOptions{StripTopDir: true}); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}
