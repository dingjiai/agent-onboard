//go:build windows

package detect

import (
	"errors"
	"os"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// RunEnvAudit executes read-only Windows registry/PATH probes and zero-trace
// directory writability checks for appHome and codexHome.
func RunEnvAudit(appHome, codexHome string) EnvAudit {
	return EnvAudit{
		SmartAppControl:   readSmartAppControlState(),
		CmdAutoRun:        readCmdAutoRunEntries(),
		System32InPath:    hasSystem32InPath(os.Getenv("PATH"), os.Getenv("SystemRoot")),
		AppHomeWritable:   probeDirWritable(appHome),
		CodexHomeWritable: probeDirWritable(codexHome),
	}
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
	val, _, err := k.GetStringValue(name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(val)
}
