//go:build darwin

package launch

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/i18n"
)

func defaultIsDesktopAppRunning(location string) bool {
	return detect.IsMacAppBundleRunning(location)
}

func defaultLaunchDesktopAppWithEnv(ctx context.Context, location string, env []string) (bool, error) {
	clean := filepath.Clean(strings.TrimSpace(location))
	if clean == "" || !filepath.IsAbs(clean) || !strings.HasSuffix(strings.ToLower(clean), ".app") {
		return false, errors.New(i18n.T("未找到有效的 macOS 桌面应用路径", "valid macOS .app bundle path not found"))
	}
	wasRunning := defaultIsDesktopAppRunning(clean)
	launchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Pass env as baseEnv (not extraEnv) so conflict variables stripped by launch
	// are not resurrected from os.Environ() when invoking /usr/bin/open.
	var baseEnv []string
	if len(env) > 0 {
		baseEnv = env
	}
	cmd, err := cmdutil.PrepareCommandWithBaseEnv(launchCtx, "/usr/bin/open", []string{"-a", clean}, baseEnv, nil)
	if err != nil {
		return false, err
	}
	if out, runErr := cmdutil.CombinedOutput(cmd); runErr != nil {
		detail := strings.TrimSpace(string(out))
		if detail != "" {
			return false, errors.New(detail)
		}
		return false, runErr
	}
	return wasRunning, nil
}
