//go:build windows

package detect

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// RunEnvAudit executes read-only Windows registry/PATH probes and zero-trace
// directory writability checks for appHome and targetHome.
func RunEnvAudit(appHome, targetHome string) EnvAudit {
	audit := EnvAudit{
		SmartAppControl:        readSmartAppControlState(),
		ControlledFolderAccess: readControlledFolderAccessState(),
		CmdAutoRun:             readCmdAutoRunEntries(),
		System32InPath:         hasSystem32InPath(os.Getenv("PATH"), os.Getenv("SystemRoot")),
	}
	populateCommonEnvAudit(&audit, appHome, targetHome)
	return audit
}

func checkExistingDirWritableReadOnly(dirPath string) bool {
	const (
		fileAddFile         = 0x0002 // Win32 FILE_ADD_FILE
		fileAddSubdirectory = 0x0004 // Win32 FILE_ADD_SUBDIRECTORY
	)
	extPath, _ := toExtendedLongPathInput(dirPath)
	if extPath == "" {
		return false
	}
	ptr, err := windows.UTF16PtrFromString(extPath)
	if err != nil {
		return false
	}
	h, err := windows.CreateFile(
		ptr,
		fileAddFile|fileAddSubdirectory,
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

func toExtendedLongPathInput(path string) (ext string, hadExtended bool) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "", false
	}
	if strings.HasPrefix(trimmed, `\\?\`) || strings.HasPrefix(trimmed, `\\.\`) {
		return trimmed, true
	}
	clean := filepath.Clean(trimmed)
	if strings.HasPrefix(clean, `\\`) {
		return `\\?\UNC\` + strings.TrimPrefix(clean, `\\`), false
	}
	if len(clean) >= 3 && ((clean[0] >= 'a' && clean[0] <= 'z') || (clean[0] >= 'A' && clean[0] <= 'Z')) && clean[1] == ':' && clean[2] == '\\' {
		return `\\?\` + clean, false
	}
	return trimmed, false
}

func stripExtendedLongPathOutput(path string) string {
	if strings.HasPrefix(path, `\\?\UNC\`) || strings.HasPrefix(path, `\\?\unc\`) {
		return `\\` + path[8:]
	}
	if strings.HasPrefix(path, `\\?\`) {
		return path[4:]
	}
	return path
}

func resolveLongPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	extIn, hadExtended := toExtendedLongPathInput(trimmed)
	in, err := windows.UTF16PtrFromString(extIn)
	if err != nil {
		return trimmed
	}
	buf := make([]uint16, 260)
	n, err := windows.GetLongPathName(in, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		return trimmed
	}
	if int(n) >= len(buf) {
		buf = make([]uint16, n+1)
		n, err = windows.GetLongPathName(in, &buf[0], uint32(len(buf)))
		if err != nil || n == 0 || int(n) >= len(buf) {
			return trimmed
		}
	}
	out := windows.UTF16ToString(buf[:n])
	if !hadExtended {
		out = stripExtendedLongPathOutput(out)
	}
	return out
}

func readSmartAppControlState() string {
	k, err := registry.OpenKey(
		registry.LOCAL_MACHINE,
		`SYSTEM\CurrentControlSet\Control\CI\Policy`,
		registry.QUERY_VALUE,
	)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return classifySmartAppControlState(0, false)
		}
		return "unknown"
	}
	defer k.Close()

	val, _, err := k.GetIntegerValue("VerifiedAndReputablePolicyState")
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return classifySmartAppControlState(0, false)
		}
		return "unknown"
	}
	return classifySmartAppControlState(uint32(val), true)
}

const (
	cfaPolicySubkey   = `SOFTWARE\Policies\Microsoft\Windows Defender\Windows Defender Exploit Guard\Controlled Folder Access`
	cfaDefenderSubkey = `SOFTWARE\Microsoft\Windows Defender\Windows Defender Exploit Guard\Controlled Folder Access`
	cfaValueName      = "EnableControlledFolderAccess"
)

func readControlledFolderAccessState() string {
	return resolveControlledFolderAccessState(readHKLMDWORDValue)
}

func resolveControlledFolderAccessState(readDWORD func(subkey, valueName string) (uint32, bool, error)) string {
	val, exists, err := readDWORD(cfaPolicySubkey, cfaValueName)
	if err != nil {
		return "unknown"
	}
	if exists {
		return classifyControlledFolderAccessState(val, true)
	}
	val, exists, err = readDWORD(cfaDefenderSubkey, cfaValueName)
	if err != nil {
		return "unknown"
	}
	return classifyControlledFolderAccessState(val, exists)
}

func readHKLMDWORDValue(subkey, valueName string) (uint32, bool, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, subkey, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	defer k.Close()

	val, _, err := k.GetIntegerValue(valueName)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return uint32(val), true, nil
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
