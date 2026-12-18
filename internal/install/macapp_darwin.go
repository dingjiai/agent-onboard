//go:build darwin

package install

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"golang.org/x/sys/unix"
)

func extractMacAppArchive(ctx context.Context, zipPath, stageDir string) error {
	cmd, err := cmdutil.PrepareCommand(ctx, "/usr/bin/ditto", []string{"-xk", "--", zipPath, stageDir}, nil)
	if err != nil {
		return err
	}
	out, err := cmdutil.CombinedOutput(cmd)
	if err != nil {
		return fmt.Errorf(i18n.T("解压 macOS 应用包失败：%w (%s)", "ditto extraction failed: %w (%s)"), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// verifyMacAppCodeSignature enforces Apple TN3127 designated requirement verification
// (Apple Developer ID trust anchor + bundle identifier + TeamIdentifier) offline in one call.
func verifyMacAppCodeSignature(ctx context.Context, appPath, wantBundleID, wantTeamID string) error {
	req, err := BuildCodesignRequirement(wantBundleID, wantTeamID)
	if err != nil {
		return err
	}
	verifyCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()

	cmd, err := cmdutil.PrepareCommand(verifyCtx, "/usr/bin/codesign", []string{"--verify", "--deep", "--strict", "-R=" + req, "--", appPath}, nil)
	if err != nil {
		return err
	}
	if out, vErr := cmdutil.CombinedOutput(cmd); vErr != nil {
		return fmt.Errorf(i18n.T("macOS Apple Developer ID 签名与身份校验失败：%w (%s)", "Apple Developer ID codesign verification failed: %w (%s)"), vErr, strings.TrimSpace(string(out)))
	}
	return nil
}

func dirHasWriteExec(dir string) bool {
	if os.Geteuid() == 0 {
		return true
	}
	return unix.Access(dir, unix.W_OK|unix.X_OK) == nil
}
