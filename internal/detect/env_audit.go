package detect

import (
	"os"
	"path/filepath"
	"strings"
)

// EnvAudit captures deep Windows/environment hygiene checks that frequently
// break CLI installations on real-world user machines.
type EnvAudit struct {
	SmartAppControl   string   `json:"smart_app_control,omitempty"`
	CmdAutoRun        []string `json:"cmd_autorun,omitempty"`
	System32InPath    bool     `json:"system32_in_path"`
	AppHomeWritable   *bool    `json:"app_home_writable,omitempty"`
	CodexHomeWritable *bool    `json:"codex_home_writable,omitempty"`
}

func classifySmartAppControlState(val uint32, exists bool) string {
	if !exists || val == 0 {
		return "off"
	}
	switch val {
	case 1:
		return "enabled"
	case 2:
		return "evaluation"
	default:
		return "unknown"
	}
}

func normalizeWindowsPathEntry(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, `"'`)
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "/", `\`)
	for strings.Contains(s, `\\`) && !strings.HasPrefix(s, `\\`) {
		s = strings.ReplaceAll(s, `\\`, `\`)
	}
	s = strings.TrimRight(s, `\`)
	return strings.ToLower(s)
}

// hasSystem32InPath checks whether %SystemRoot%\System32 is present in a
// semicolon-separated Windows PATH string (case-insensitive, trailing-slash tolerant).
func hasSystem32InPath(pathEnv, systemRoot string) bool {
	root := normalizeWindowsPathEntry(systemRoot)
	if root == "" {
		root = `c:\windows`
	}
	wantConcrete := root + `\system32`
	const wantEnvVar = `%systemroot%\system32`

	for _, entry := range strings.Split(pathEnv, ";") {
		norm := normalizeWindowsPathEntry(entry)
		if norm == "" {
			continue
		}
		if norm == wantConcrete || norm == wantEnvVar {
			return true
		}
	}
	return false
}

// probeDirWritable tests whether dir (or its nearest existing parent directory)
// can be written to by creating and immediately deleting a unique temporary file.
// Returns nil when dir is empty.
func probeDirWritable(dir string) *bool {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return nil
	}
	p := filepath.Clean(trimmed)
	for {
		info, err := os.Stat(p)
		if err == nil {
			if !info.IsDir() {
				res := false
				return &res
			}
			break
		}
		parent := filepath.Dir(p)
		if parent == p {
			res := false
			return &res
		}
		p = parent
	}

	f, err := os.CreateTemp(p, ".ao-write-probe-*")
	if err != nil {
		res := false
		return &res
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	res := true
	return &res
}
