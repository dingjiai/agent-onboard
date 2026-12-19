package install

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
)

const (
	unixPathFenceBegin = "# >>> agent-onboard >>>"
	unixPathFenceEnd   = "# <<< agent-onboard <<<"
)

var (
	shellDQEscape   = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`")
	shellDQUnescape = strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\$`, `$`, "\\`", "`")
)

type unixUserPathStore struct{ HomeDir, ShellEnv, GOOS string }

func (s unixUserPathStore) targetFiles(forWrite bool) ([]string, error) {
	home := strings.TrimSpace(s.HomeDir)
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil || strings.TrimSpace(home) == "" {
			return nil, err
		}
	}
	goos := strings.ToLower(strings.TrimSpace(s.GOOS))
	if goos == "" {
		goos = runtime.GOOS
	}
	primary, optional := []string{".bashrc", ".profile"}, []string{".zshrc", ".bash_profile"}
	if goos == "darwin" {
		primary, optional = []string{".zshrc"}, []string{".bash_profile", ".bashrc", ".profile"}
	} else if strings.EqualFold(filepath.Base(strings.TrimSpace(s.ShellEnv)), "zsh") {
		primary, optional = []string{".zshrc", ".profile"}, []string{".bashrc", ".bash_profile"}
	}
	var out []string
	for i, n := range append(primary, optional...) {
		p := filepath.Join(home, n)
		if _, err := os.Stat(p); err == nil || (forWrite && i < len(primary)) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s unixUserPathStore) Get() (string, error) {
	files, err := s.targetFiles(false)
	if err != nil {
		return "", err
	}
	for _, p := range files {
		raw, rErr := os.ReadFile(p)
		if rErr != nil && !errors.Is(rErr, os.ErrNotExist) {
			return "", rErr
		}
		if dirs := parseUnixPathFence(string(raw)); len(dirs) > 0 {
			return strings.Join(dirs, ":"), nil
		}
	}
	return "", nil
}

func (s unixUserPathStore) Set(value string) error {
	if strings.ContainsAny(value, "\r\n\x00") {
		return errors.New("PATH value must not contain CR, LF, or NUL bytes")
	}
	var dirs []string
	for _, part := range strings.Split(value, ":") {
		if t := strings.TrimSpace(part); t != "" {
			dirs = append(dirs, shellDQEscape.Replace(t))
		}
	}
	body := ""
	if len(dirs) > 0 {
		body = `export PATH="` + strings.Join(dirs, ":") + `:$PATH"`
	}
	return SyncUnixRCFence(s.HomeDir, s.GOOS, s.ShellEnv, unixPathFenceBegin, unixPathFenceEnd, body)
}

// SyncUnixRCFence idempotently writes or removes a fenced block across Unix shell RC files.
// When body is empty, existing fences are removed (deleting files left completely empty).
func SyncUnixRCFence(homeDir, goos, shellEnv, fenceBegin, fenceEnd, body string) error {
	store := unixUserPathStore{HomeDir: homeDir, GOOS: goos, ShellEnv: shellEnv}
	files, err := store.targetFiles(strings.TrimSpace(body) != "")
	if err != nil {
		return err
	}
	block := ""
	if b := strings.TrimSpace(body); b != "" {
		block = fenceBegin + "\n" + b + "\n" + fenceEnd + "\n"
	}
	for _, p := range files {
		raw, rErr := os.ReadFile(p)
		if rErr != nil && !errors.Is(rErr, os.ErrNotExist) {
			return rErr
		}
		stripped, had := stripUnixFence(string(raw), fenceBegin, fenceEnd)
		if block == "" && !had {
			continue
		}
		if block == "" && strings.TrimSpace(stripped) == "" {
			if err := fsutil.RemoveFilePreservingSymlink(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		next := stripped
		if block != "" {
			if next = block; strings.TrimSpace(stripped) != "" {
				next = strings.TrimRight(stripped, "\n") + "\n\n" + block
			}
		}
		if next != string(raw) || rErr != nil {
			mode := os.FileMode(0o644)
			if info, sErr := os.Stat(p); sErr == nil && info.Mode().Perm() != 0 {
				mode = info.Mode().Perm()
			}
			if err := fsutil.AtomicWriteFile(p, []byte(next), mode); err != nil {
				return err
			}
		}
	}
	return nil
}

func parseUnixPathFence(content string) []string {
	_, _, block := scanUnixFence(content, unixPathFenceBegin, unixPathFenceEnd)
	for _, ln := range block {
		if t := strings.TrimSpace(ln); strings.HasPrefix(t, `export PATH="`) && strings.HasSuffix(t, `"`) {
			inner := strings.TrimSuffix(strings.TrimSuffix(t[13:len(t)-1], ":$PATH"), ":${PATH}")
			var out []string
			for _, seg := range strings.Split(inner, ":") {
				if u := strings.TrimSpace(shellDQUnescape.Replace(seg)); u != "" && u != "$PATH" && u != "${PATH}" {
					out = append(out, u)
				}
			}
			return out
		}
	}
	return nil
}

// stripUnixFence removes all well-formed fenced blocks and any orphaned or
// out-of-order fence markers without discarding surrounding user lines.
func stripUnixFence(content, fenceBegin, fenceEnd string) (string, bool) {
	stripped, had, _ := scanUnixFence(content, fenceBegin, fenceEnd)
	return stripped, had
}

func scanUnixFence(content, fenceBegin, fenceEnd string) (stripped string, had bool, firstBlock []string) {
	norm := strings.ReplaceAll(strings.ReplaceAll(content, "\r\n", "\n"), "\r", "\n")
	if norm == "" {
		return norm, false, nil
	}
	lines := strings.Split(strings.TrimSuffix(norm, "\n"), "\n")

	var kept, pending []string
	inFence, justClosed := false, false
	for _, line := range lines {
		switch line {
		case fenceBegin:
			had, justClosed = true, false
			if inFence {
				kept = append(kept, pending...)
			}
			inFence, pending = true, pending[:0]
		case fenceEnd:
			had = true
			if inFence {
				if len(firstBlock) == 0 && len(pending) > 0 {
					firstBlock = append([]string(nil), pending...)
				}
				inFence, pending, justClosed = false, nil, true
			}
		default:
			if inFence {
				pending = append(pending, line)
				continue
			}
			if justClosed && line == "" && len(kept) > 0 && kept[len(kept)-1] == "" {
				justClosed = false
				continue
			}
			justClosed = false
			kept = append(kept, line)
		}
	}
	if inFence {
		kept = append(kept, pending...)
	}
	if !had {
		return norm, false, nil
	}
	for len(kept) > 0 && kept[0] == "" {
		kept = kept[1:]
	}
	for len(kept) > 0 && kept[len(kept)-1] == "" {
		kept = kept[:len(kept)-1]
	}
	res := strings.Join(kept, "\n")
	if strings.TrimSpace(res) == "" {
		return "", true, firstBlock
	}
	return res + "\n", true, firstBlock
}
