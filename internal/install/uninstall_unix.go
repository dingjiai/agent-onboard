//go:build !windows

package install

import (
	"os"

	"github.com/dingjiai/agent-onboard/internal/state"
)

func defaultDeferredSelfDelete(_, binDir, appHome string) error {
	_ = state.RemoveAllWithRetry(binDir)
	_ = os.Remove(appHome)
	return nil
}
