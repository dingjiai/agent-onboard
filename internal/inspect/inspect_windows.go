//go:build windows

package inspect

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/install/msstore"
)

const (
	wtGitHubLatestURL = "https://github.com/microsoft/terminal/releases/latest"
	wtFallbackVersion = "1.25.3131.0"
)

func fetchWTGitHubLatest(ctx context.Context, baseClient *http.Client) string {
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c := &http.Client{
		Timeout:       2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if baseClient != nil && baseClient.Transport != nil {
		c.Transport = baseClient.Transport
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodHead, wtGitHubLatestURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "agent-onboard")
	resp, err := c.Do(req)
	if err != nil {
		return ""
	}
	_ = resp.Body.Close()
	loc := strings.TrimSpace(resp.Header.Get("Location"))
	if idx := strings.LastIndex(loc, "/tag/"); idx >= 0 {
		tag := strings.TrimSpace(loc[idx+len("/tag/"):])
		if q := strings.IndexAny(tag, "?#/"); q >= 0 {
			tag = tag[:q]
		}
		return catalog.NormalizeVersion(tag)
	}
	return ""
}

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
	if spec.ID == catalog.ComponentWT {
		if ghVer := fetchWTGitHubLatest(ctx, client); ghVer != "" {
			return ghVer, pr.Installed && catalog.IsUpdateAvailable(pr.Version, ghVer)
		}
		if pr.Installed {
			avail := false
			if strings.TrimSpace(pr.BundleVersion) != "" {
				inst := msstore.NewWindowsTerminalInstaller(msstore.StoreAppInstaller{
					AppHome: r.AppHome, TargetOS: targetOS, TargetArch: r.resolvedTargetArch(), HTTPClient: client,
				})
				if info, err := inst.ResolveLatestVersion(ctx); err == nil {
					_, avail = msstore.EvaluateStoreUpdate(pr.Version, pr.BundleVersion, info)
				}
			}
			if cur := catalog.NormalizeVersion(pr.Version); cur != "" {
				return cur, avail
			}
		}
		return wtFallbackVersion, false
	}
	inst := msstore.NewCodexAppInstaller(msstore.StoreAppInstaller{
		AppHome:    r.AppHome,
		TargetOS:   targetOS,
		TargetArch: r.resolvedTargetArch(),
		HTTPClient: client,
	})
	info, err := inst.ResolveLatestVersion(ctx)
	if err != nil {
		return "", false
	}
	return msstore.EvaluateStoreUpdate(pr.Version, pr.BundleVersion, info)
}
