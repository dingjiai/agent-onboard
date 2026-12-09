//go:build windows

package detect

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// RunEnvAudit executes read-only Windows CMD AutoRun, System32 PATH, ZIP preview,
// and directory writability checks.
func RunEnvAudit(appHome, targetHome string) EnvAudit {
	audit := EnvAudit{
		CmdAutoRun:     readCmdAutoRunEntries(),
		System32InPath: hasSystem32InPath(os.Getenv("PATH"), os.Getenv("SystemRoot")),
	}
	populateCommonEnvAudit(&audit, appHome, targetHome)
	return audit
}

func checkExistingDirWritableReadOnly(dirPath string) bool {
	const desiredAccess = 0x0002 | 0x0004 // FILE_ADD_FILE | FILE_ADD_SUBDIRECTORY
	extPath := toExtendedLongPathInput(dirPath)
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

func toExtendedLongPathInput(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" || strings.HasPrefix(trimmed, `\\?\`) || strings.HasPrefix(trimmed, `\\.\`) {
		return trimmed
	}
	clean := filepath.Clean(trimmed)
	if strings.HasPrefix(clean, `\\`) {
		return `\\?\UNC\` + strings.TrimPrefix(clean, `\\`)
	}
	if len(clean) >= 3 && ((clean[0] >= 'a' && clean[0] <= 'z') || (clean[0] >= 'A' && clean[0] <= 'Z')) && clean[1] == ':' && clean[2] == '\\' {
		return `\\?\` + clean
	}
	return trimmed
}

func readCmdAutoRunEntries() []string {
	var out []string
	if v := readRegistryStringValue(registry.CURRENT_USER, `Software\Microsoft\Command Processor`, "AutoRun"); v != "" {
		out = append(out, "HKCU: "+v)
	}
	if v := readRegistryStringValue(registry.LOCAL_MACHINE, `Software\Microsoft\Command Processor`, "AutoRun"); v != "" {
		out = append(out, "HKLM: "+v)
	}
	return out
}

func readRegistryStringValue(root registry.Key, subkey, name string) string {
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
