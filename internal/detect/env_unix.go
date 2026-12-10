//go:build !windows

package detect

import (
	"os"
	"syscall"
)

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
