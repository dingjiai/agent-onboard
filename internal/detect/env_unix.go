//go:build !windows

package detect

// RunEnvAudit runs cross-platform directory writability probes on Unix hosts
// while cleanly skipping Windows-only registry checks.
func RunEnvAudit(appHome, codexHome string) EnvAudit {
	return EnvAudit{
		System32InPath:    true,
		AppHomeWritable:   probeDirWritable(appHome),
		CodexHomeWritable: probeDirWritable(codexHome),
	}
}
