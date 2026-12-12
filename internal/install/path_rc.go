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

// unixUserPathStore persists managed PATH directories inside a fenced block in user shell rc files.
// Get() strictly returns only directories managed inside the fence and never reads os.Getenv("PATH").
type unixUserPathStore struct {
	HomeDir  string
	ShellEnv string
	GOOS     string
}

func (s unixUserPathStore) resolvedHome() (string, error) {
	if h := strings.TrimSpace(s.HomeDir); h != "" {
		return h, nil
	}
	return os.UserHomeDir()
}

func (s unixUserPathStore) targetFiles(includeOptionalMissing bool) ([]string, error) {
	home, err := s.resolvedHome()
	if err != nil || strings.TrimSpace(home) == "" {
		return nil, err
	}
	goos := strings.TrimSpace(s.GOOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	shellBase := strings.ToLower(filepath.Base(strings.TrimSpace(s.ShellEnv)))

	var primary []string
	var optional []string
	if strings.EqualFold(goos, "darwin") {
		primary = []string{".zshrc"}
		optional = []string{".bash_profile", ".bashrc", ".profile"}
	} else {
		if shellBase == "zsh" {
			primary = []string{".zshrc", ".profile"}
			optional = []string{".bashrc", ".bash_profile"}
		} else {
			primary = []string{".bashrc", ".profile"}
			optional = []string{".zshrc", ".bash_profile"}
		}
	}

	seen := map[string]struct{}{}
	var out []string
	add := func(name string, mustExist bool) {
		p := filepath.Join(home, name)
		if _, dup := seen[p]; dup {
			return
		}
		if mustExist {
			if _, statErr := os.Stat(p); statErr != nil {
				return
			}
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	for _, n := range primary {
		add(n, includeOptionalMissing)
	}
	for _, n := range optional {
		add(n, true)
	}
	return out, nil
}

func (s unixUserPathStore) Get() (string, error) {
	files, err := s.targetFiles(true)
	if err != nil {
		return "", err
	}
	for _, p := range files {
		raw, rErr := os.ReadFile(p)
		if rErr != nil {
			if errors.Is(rErr, os.ErrNotExist) {
				continue
			}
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
			dirs = append(dirs, t)
		}
	}
	if len(dirs) == 0 {
		files, err := s.targetFiles(true)
		if err != nil {
			return err
		}
		for _, p := range files {
			raw, rErr := os.ReadFile(p)
			if errors.Is(rErr, os.ErrNotExist) {
				continue
			}
			if rErr != nil {
				return rErr
			}
			next, changed := stripUnixPathFence(string(raw))
			if !changed {
				continue
			}
			if strings.TrimSpace(next) == "" {
				if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				continue
			}
			if err := fsutil.AtomicWriteFile(p, []byte(next), 0o644); err != nil {
				return err
			}
		}
		return nil
	}

	files, err := s.targetFiles(false)
	if err != nil {
		return err
	}
	block := formatUnixPathFence(dirs)
	for _, p := range files {
		raw, rErr := os.ReadFile(p)
		if rErr != nil && !errors.Is(rErr, os.ErrNotExist) {
			return rErr
		}
		orig := string(raw)
		next := upsertUnixPathFence(orig, block)
		if next == orig && rErr == nil {
			continue
		}
		if err := fsutil.AtomicWriteFile(p, []byte(next), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func escapeShellDoubleQuoted(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\', '"', '$', '`':
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func unescapeShellDoubleQuoted(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case '\\', '"', '$', '`':
				i++
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func formatUnixPathFence(dirs []string) string {
	escaped := make([]string, 0, len(dirs))
	for _, d := range dirs {
		escaped = append(escaped, escapeShellDoubleQuoted(d))
	}
	return unixPathFenceBegin + "\nexport PATH=\"" + strings.Join(escaped, ":") + ":$PATH\"\n" + unixPathFenceEnd + "\n"
}

func parseUnixPathFence(content string) []string {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	inBlock := false
	for _, ln := range lines {
		trimmed := strings.TrimSpace(ln)
		if trimmed == unixPathFenceBegin {
			inBlock = true
			continue
		}
		if trimmed == unixPathFenceEnd {
			break
		}
		if !inBlock || !strings.HasPrefix(trimmed, `export PATH="`) || !strings.HasSuffix(trimmed, `"`) {
			continue
		}
		inner := trimmed[len(`export PATH="`) : len(trimmed)-1]
		inner = strings.TrimSuffix(inner, ":$PATH")
		inner = strings.TrimSuffix(inner, ":${PATH}")
		if inner == "" || inner == "$PATH" || inner == "${PATH}" {
			return nil
		}
		var out []string
		for _, seg := range strings.Split(inner, ":") {
			if u := strings.TrimSpace(unescapeShellDoubleQuoted(seg)); u != "" && u != "$PATH" && u != "${PATH}" {
				out = append(out, u)
			}
		}
		return out
	}
	return nil
}

func upsertUnixPathFence(orig, block string) string {
	stripped, had := stripUnixPathFence(orig)
	if !had {
		stripped = strings.ReplaceAll(orig, "\r\n", "\n")
	}
	if strings.TrimSpace(stripped) == "" {
		return block
	}
	if !strings.HasSuffix(stripped, "\n") {
		stripped += "\n"
	}
	if !strings.HasSuffix(stripped, "\n\n") {
		stripped += "\n"
	}
	return stripped + block
}

func stripUnixPathFence(content string) (string, bool) {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	startIdx, endIdx := -1, -1
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		if startIdx < 0 && t == unixPathFenceBegin {
			startIdx = i
		} else if startIdx >= 0 && t == unixPathFenceEnd {
			endIdx = i
			break
		}
	}
	if startIdx < 0 || endIdx < startIdx {
		return content, false
	}
	// Trim one redundant blank line immediately preceding the fence block.
	if startIdx > 0 && strings.TrimSpace(lines[startIdx-1]) == "" {
		startIdx--
	}
	kept := make([]string, 0, len(lines)-(endIdx-startIdx+1))
	kept = append(kept, lines[:startIdx]...)
	kept = append(kept, lines[endIdx+1:]...)
	res := strings.Join(kept, "\n")
	if strings.TrimSpace(res) == "" {
		return "", true
	}
	if !strings.HasSuffix(res, "\n") {
		res += "\n"
	}
	return res, true
}
