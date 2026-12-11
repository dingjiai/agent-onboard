//go:build windows

package detect

import (
	"os"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func init() { readRegistryEnvConflictsFn = readWindowsRegistryEnvConflicts }

func readWindowsRegistryEnvConflicts() []RegistryEnvConflict {
	var out []RegistryEnvConflict
	for _, sc := range []struct {
		scope, subkey string
		root          registry.Key
	}{
		{"HKCU", `Environment`, registry.CURRENT_USER},
		{"HKLM", `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, registry.LOCAL_MACHINE},
	} {
		k, err := registry.OpenKey(sc.root, sc.subkey, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		for _, name := range conflictRegistryEnvVars {
			if val, _, vErr := k.GetStringValue(name); vErr == nil && strings.TrimSpace(val) != "" {
				out = append(out, RegistryEnvConflict{Scope: sc.scope, Name: name})
			}
		}
		_ = k.Close()
	}
	return out
}

// RunEnvAudit executes read-only Windows CMD AutoRun, System32 PATH, ZIP preview,
// and directory writability checks.
func RunEnvAudit(appHome, targetHome string) EnvAudit {
	return runEnvAuditWithExe(appHome, targetHome, os.Executable)
}

func runEnvAuditWithExe(appHome, targetHome string, exePathFn func() (string, error)) EnvAudit {
	audit := EnvAudit{
		CmdAutoRun:     readCmdAutoRunEntries(),
		System32InPath: hasSystem32InPath(os.Getenv("PATH"), os.Getenv("SystemRoot")),
	}
	populateCommonEnvAudit(&audit, appHome, targetHome, exePathFn)
	return audit
}

func checkExistingDirWritableReadOnly(dirPath string) bool {
	const desiredAccess = 0x0002 | 0x0004 // FILE_ADD_FILE | FILE_ADD_SUBDIRECTORY
	extPath := fsutil.ToExtendedWinPath(dirPath)
	if extPath == "" {
		return false
	}
	ptr, err := windows.UTF16PtrFromString(extPath)
	if err != nil {
		return false
	}
	h, err := windows.CreateFile(
		ptr,
		desiredAccess,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return false
	}
	_ = windows.CloseHandle(h)
	return true
}

func readCmdAutoRunEntries() []string {
	var out []string
	if v := ReadRegistryStringValue(registry.CURRENT_USER, `Software\Microsoft\Command Processor`, "AutoRun"); v != "" {
		out = append(out, "HKCU: "+v)
	}
	if v := ReadRegistryStringValue(registry.LOCAL_MACHINE, `Software\Microsoft\Command Processor`, "AutoRun"); v != "" {
		out = append(out, "HKLM: "+v)
	}
	return out
}

// ReadRegistryStringValue reads a Windows registry string value, expanding REG_EXPAND_SZ when applicable.
func ReadRegistryStringValue(root registry.Key, subkey, name string) string {
	k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	val, valType, err := k.GetStringValue(name)
	if err != nil {
		return ""
	}
	if valType == registry.EXPAND_SZ {
		if expanded, expErr := registry.ExpandString(val); expErr == nil {
			val = expanded
		}
	}
	return strings.TrimSpace(val)
}

// LookupEffectiveEnv resolves an environment variable value strictly read-only.
// If the variable is explicitly defined in the current process environment (even as
// an empty string, e.g. via t.Setenv(name, "") in tests), it returns immediately
// without touching the Windows registry. Otherwise it falls back to HKCU\Environment
// and then HKLM\...\Environment.
func LookupEffectiveEnv(name string) string {
	key := strings.TrimSpace(name)
	if key == "" {
		return ""
	}
	if val, ok := os.LookupEnv(key); ok {
		return strings.TrimSpace(val)
	}
	if val := ReadRegistryStringValue(registry.CURRENT_USER, `Environment`, key); val != "" {
		return val
	}
	return ReadRegistryStringValue(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, key)
}
