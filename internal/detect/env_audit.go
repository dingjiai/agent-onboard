package detect

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// RegistryEnvConflict records a persistent Windows registry environment variable name
// (never its value) that may override local agent config files.
type RegistryEnvConflict struct {
	Scope string `json:"scope"`
	Name  string `json:"name"`
}

// EnvAudit captures actionable Windows/host hygiene checks that commonly break CLI setups.
type EnvAudit struct {
	CmdAutoRun           []string              `json:"cmd_autorun,omitempty"`
	System32InPath       bool                  `json:"system32_in_path"`
	AppHomeWritable      *bool                 `json:"app_home_writable,omitempty"`
	TargetHomeWritable   *bool                 `json:"target_home_writable,omitempty"`
	ZipPreview           ZipPreviewInfo        `json:"zip_preview"`
	RegistryEnvConflicts []RegistryEnvConflict `json:"registry_env_conflicts,omitempty"`
}

var (
	conflictRegistryEnvVars = []string{
		"OPENAI_API_KEY", "CODEX_API_KEY", "OPENAI_BASE_URL",
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL",
		"GEMINI_API_KEY", "GOOGLE_GEMINI_BASE_URL",
		"AGY_LLM_GATEWAY_URL", "AGY_LLM_GATEWAY_API_KEY", "AGY_LLM_GATEWAY_WIRE_PROTOCOL",
		"AGY_LLM_GATEWAY_MODELS", "AGY_LLM_GATEWAY_HEADERS", "AGY_LLM_GATEWAY_CA_CERT",
	}
	readRegistryEnvConflictsFn func() []RegistryEnvConflict
)

// EffectiveLookupEnv returns fn when non-nil, falling back to LookupEffectiveEnv.
func EffectiveLookupEnv(fn func(string) string) func(string) string {
	if fn != nil {
		return fn
	}
	return LookupEffectiveEnv
}

func RegistryEnvConflicts() []RegistryEnvConflict {
	if readRegistryEnvConflictsFn != nil {
		return readRegistryEnvConflictsFn()
	}
	return nil
}

func populateCommonEnvAudit(audit *EnvAudit, appHome, targetHome string, exePathFn func() (string, error)) {
	audit.AppHomeWritable = InspectDirWritableReadOnly(appHome)
	audit.TargetHomeWritable = InspectDirWritableReadOnly(targetHome)
	audit.RegistryEnvConflicts = RegistryEnvConflicts()
	if exePathFn == nil {
		exePathFn = os.Executable
	}
	if exePath, err := exePathFn(); err == nil && strings.TrimSpace(exePath) != "" {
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

// nearestExistingAncestor walks up from path until an existing path is found or the filesystem root is reached.
func nearestExistingAncestor(path string) (string, os.FileInfo, error) {
	p := filepath.Clean(path)
	for {
		info, err := os.Stat(p)
		if err == nil {
			return p, info, nil
		}
		parent := filepath.Dir(p)
		if !errors.Is(err, os.ErrNotExist) || parent == p {
			return p, nil, err
		}
		p = parent
	}
}

// InspectDirWritableReadOnly checks whether dir (or its nearest existing ancestor)
// is writable by the current process without mutating disk. Returns nil when dir is empty.
func InspectDirWritableReadOnly(dir string) *bool {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return nil
	}
	p, info, err := nearestExistingAncestor(trimmed)
	if err != nil || info == nil || !info.IsDir() {
		res := false
		return &res
	}
	res := checkExistingDirWritableReadOnly(p)
	return &res
}
