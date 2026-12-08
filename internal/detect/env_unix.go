//go:build !windows

package detect

import "strings"

// RunEnvAudit runs cross-platform directory writability probes on Unix hosts
// while cleanly skipping Windows-only registry checks.
func RunEnvAudit(appHome, codexHome string) EnvAudit {
	audit := EnvAudit{
		System32InPath: true,
	}
	populateCommonEnvAudit(&audit, appHome, codexHome)
	return audit
}

func resolveLongPath(p string) string {
	return strings.TrimSpace(p)
}
