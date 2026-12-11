//go:build windows

package inspect

import (
	"context"
	"net/http"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/install/msstore"
)

func (r *Runner) fetchStoreComponentUpdate(
	ctx context.Context,
	spec catalog.ComponentSpec,
	pr ComponentProbeResult,
	client *http.Client,
	targetOS string,
) (string, bool) {
	if !strings.EqualFold(targetOS, "windows") || strings.TrimSpace(spec.StoreProductID) == "" {
		return "", false
	}
	base := msstore.StoreAppInstaller{
		AppHome:    r.AppHome,
		TargetOS:   targetOS,
		TargetArch: r.resolvedTargetArch(),
		HTTPClient: client,
	}
	var inst *msstore.StoreAppInstaller
	if spec.ID == catalog.ComponentWT {
		inst = msstore.NewWindowsTerminalInstaller(base)
	} else {
		inst = msstore.NewCodexAppInstaller(base)
	}
	info, err := inst.ResolveLatestVersion(ctx)
	if err != nil {
		return "", false
	}
	return msstore.EvaluateStoreUpdate(pr.Version, pr.BundleVersion, info)
}
