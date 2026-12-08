package detect

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// EnvAudit captures deep Windows/environment hygiene checks that frequently
// break CLI installations on real-world user machines.
type EnvAudit struct {
	SmartAppControl        string         `json:"smart_app_control,omitempty"`
	ControlledFolderAccess string         `json:"controlled_folder_access,omitempty"`
	CmdAutoRun             []string       `json:"cmd_autorun,omitempty"`
	System32InPath         bool           `json:"system32_in_path"`
	AppHomeWritable        *bool          `json:"app_home_writable,omitempty"`
	TargetHomeWritable     *bool          `json:"target_home_writable,omitempty"`
	ZipPreview             ZipPreviewInfo `json:"zip_preview"`
	HomeHasNonASCII        bool           `json:"home_has_non_ascii,omitempty"`
	HomeHasSpaces          bool           `json:"home_has_spaces,omitempty"`
}

func populateCommonEnvAudit(audit *EnvAudit, appHome, targetHome string) {
	audit.AppHomeWritable = inspectDirWritableReadOnly(appHome)
	audit.TargetHomeWritable = inspectDirWritableReadOnly(targetHome)
	audit.HomeHasNonASCII = pathsHaveNonASCII(appHome, targetHome)
	audit.HomeHasSpaces = pathsHaveSpaces(appHome, targetHome)
	if exePath, err := os.Executable(); err == nil && strings.TrimSpace(exePath) != "" {
		audit.ZipPreview = DetectZipPreviewLaunch(exePath, DefaultTempRoots()...)
	}
}

func pathsHaveNonASCII(paths ...string) bool {
	for _, p := range paths {
		for _, r := range strings.TrimSpace(p) {
			if r > unicode.MaxASCII {
				return true
			}
		}
	}
	return false
}

func pathsHaveSpaces(paths ...string) bool {
	for _, p := range paths {
		if strings.ContainsRune(strings.TrimSpace(p), ' ') {
			return true
		}
	}
	return false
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

func classifyControlledFolderAccessState(val uint32, exists bool) string {
	if !exists || val == 0 {
		return "off"
	}
	switch val {
	case 1:
		return "enabled"
	case 2:
		return "audit"
	case 3:
		return "block_disk_mod"
	case 4:
		return "audit_disk_mod"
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
	const wantWinDir = `%windir%\system32`

	for _, entry := range strings.Split(pathEnv, ";") {
		norm := normalizeWindowsPathEntry(entry)
		if norm == "" {
			continue
		}
		if norm == wantConcrete || norm == wantEnvVar || norm == wantWinDir {
			return true
		}
	}
	return false
}

// InspectDirWritableReadOnly checks whether dir (or its nearest existing ancestor
// directory) grants file/subdirectory creation permission to the current process
// strictly read-only, without creating or deleting any probe file on disk.
// Returns nil when dir is empty.
func InspectDirWritableReadOnly(dir string) *bool {
	return inspectDirWritableReadOnly(dir)
}

// ProbeDirWritable checks whether dir (or its nearest existing ancestor directory)
// is writable by the current process without leaving any trace on disk.
// Returns nil when dir is empty.
func ProbeDirWritable(dir string) *bool {
	return inspectDirWritableReadOnly(dir)
}

func inspectDirWritableReadOnly(dir string) *bool {
	return probeDirWritableWith(dir, os.Stat)
}

func probeDirWritable(dir string) *bool {
	return probeDirWritableWith(dir, os.Stat)
}

func probeDirWritableWith(dir string, statFn func(string) (os.FileInfo, error)) *bool {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return nil
	}
	p := filepath.Clean(trimmed)
	for {
		info, err := statFn(p)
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
