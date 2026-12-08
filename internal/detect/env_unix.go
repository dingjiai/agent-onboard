//go:build !windows

package detect

import (
	"strings"
	"syscall"
)

// RunEnvAudit runs cross-platform directory writability probes on Unix hosts
// while cleanly skipping Windows-only registry checks.
func RunEnvAudit(appHome, targetHome string) EnvAudit {
	audit := EnvAudit{
		System32InPath: true,
	}
	populateCommonEnvAudit(&audit, appHome, targetHome)
	return audit
}

func checkExistingDirWritableReadOnly(dirPath string) bool {
	const wOKAndXOK = 0x3 // W_OK (0x2) | X_OK (0x1)
	return syscall.Access(dirPath, wOKAndXOK) == nil
}

func resolveLongPath(p string) string {
	return strings.TrimSpace(p)
}
