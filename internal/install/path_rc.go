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
	_, body, ok := strings.Cut(strings.ReplaceAll(content, "\r\n", "\n"), unixPathFenceBegin+"\n")
	if !ok {
		return nil
	}
	if body, _, ok = strings.Cut(body, unixPathFenceEnd); !ok {
		return nil
	}
	for _, ln := range strings.Split(body, "\n") {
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

func stripUnixFence(content, fenceBegin, fenceEnd string) (string, bool) {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	before, rest, ok := strings.Cut(norm, fenceBegin)
	if !ok {
		return norm, false
	}
	_, after, ok := strings.Cut(rest, fenceEnd)
	if !ok {
		return norm, false
	}
	res := strings.Trim(strings.TrimRight(before, "\n")+"\n"+strings.TrimLeft(after, "\n"), "\n")
	if strings.TrimSpace(res) == "" {
		return "", true
	}
	return res + "\n", true
}
