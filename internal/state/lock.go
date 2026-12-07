package state

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
)

// ErrAlreadyRunning indicates another agent-onboard instance already holds the
// single-instance lock for the same appHome directory.
var ErrAlreadyRunning = errors.New("另一个 agent-onboard 实例正在运行")

func instanceLockHash(appHome string) string {
	clean := strings.ToLower(filepath.Clean(strings.TrimSpace(appHome)))
	sum := sha256.Sum256([]byte(clean))
	return hex.EncodeToString(sum[:8])
}

func windowsMutexName(appHome string) string {
	return `Local\agent-onboard-` + instanceLockHash(appHome)
}
