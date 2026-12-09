//go:build !windows

package detect

import "syscall"

// RunEnvAudit runs cross-platform directory writability probes on Unix hosts.
func RunEnvAudit(appHome, targetHome string) EnvAudit {
	audit := EnvAudit{System32InPath: true}
	populateCommonEnvAudit(&audit, appHome, targetHome)
	return audit
}

func checkExistingDirWritableReadOnly(dirPath string) bool {
	return syscall.Access(dirPath, 0x3) == nil // W_OK | X_OK
}
