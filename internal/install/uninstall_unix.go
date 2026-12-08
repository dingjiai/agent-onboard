//go:build !windows

package install

import (
	"os"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
)

func defaultDeferredSelfDelete(_, binDir, appHome string) error {
	_ = fsutil.RemoveStrictDescendant(appHome, binDir)
	_ = os.Remove(appHome)
	return nil
}
