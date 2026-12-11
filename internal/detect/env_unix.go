//go:build !windows

package detect

import (
	"os"
	"strings"
	"syscall"
)

// LookupEffectiveEnv resolves an environment variable from the current process environment.
func LookupEffectiveEnv(name string) string {
	key := strings.TrimSpace(name)
	if key == "" {
		return ""
	}
	if val, ok := os.LookupEnv(key); ok {
		return strings.TrimSpace(val)
	}
	return ""
}

// RunEnvAudit runs cross-platform directory writability probes on Unix hosts.
func RunEnvAudit(appHome, targetHome string) EnvAudit {
	return runEnvAuditWithExe(appHome, targetHome, os.Executable)
}

func runEnvAuditWithExe(appHome, targetHome string, exePathFn func() (string, error)) EnvAudit {
	audit := EnvAudit{System32InPath: true}
	populateCommonEnvAudit(&audit, appHome, targetHome, exePathFn)
	return audit
}

func checkExistingDirWritableReadOnly(dirPath string) bool {
	return syscall.Access(dirPath, 0x3) == nil // W_OK | X_OK
}
