package detect

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// EnvAudit captures actionable Windows/host hygiene checks that commonly break CLI setups.
type EnvAudit struct {
	CmdAutoRun         []string       `json:"cmd_autorun,omitempty"`
	System32InPath     bool           `json:"system32_in_path"`
	AppHomeWritable    *bool          `json:"app_home_writable,omitempty"`
	TargetHomeWritable *bool          `json:"target_home_writable,omitempty"`
	ZipPreview         ZipPreviewInfo `json:"zip_preview"`
}

func populateCommonEnvAudit(audit *EnvAudit, appHome, targetHome string) {
	audit.AppHomeWritable = InspectDirWritableReadOnly(appHome)
	audit.TargetHomeWritable = InspectDirWritableReadOnly(targetHome)
	if exePath, err := os.Executable(); err == nil && strings.TrimSpace(exePath) != "" {
		audit.ZipPreview = DetectZipPreviewLaunch(exePath, DefaultTempRoots()...)
	}
}

func normalizeWindowsPathEntry(raw string) string {
	s := strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), `"'`))
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "/", `\`)
	for strings.Contains(s, `\\`) && !strings.HasPrefix(s, `\\`) {
		s = strings.ReplaceAll(s, `\\`, `\`)
	}
	return strings.ToLower(strings.TrimRight(s, `\`))
}

func hasSystem32InPath(pathEnv, systemRoot string) bool {
	root := normalizeWindowsPathEntry(systemRoot)
	if root == "" {
		root = `c:\windows`
	}
	wantConcrete := root + `\system32`
	for _, entry := range strings.Split(pathEnv, ";") {
		switch normalizeWindowsPathEntry(entry) {
		case wantConcrete, `%systemroot%\system32`, `%windir%\system32`:
			return true
		}
	}
	return false
}

// InspectDirWritableReadOnly checks whether dir (or its nearest existing ancestor)
// is writable by the current process without mutating disk. Returns nil when dir is empty.
func InspectDirWritableReadOnly(dir string) *bool {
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
		if !errors.Is(err, os.ErrNotExist) {
			res := false
			return &res
		}
		parent := filepath.Dir(p)
		if parent == p {
			res := false
			return &res
		}
		p = parent
	}
	res := checkExistingDirWritableReadOnly(p)
	return &res
}
