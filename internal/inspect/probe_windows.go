//go:build windows

package inspect

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
)

func readBinaryProductVersion(exe string) (string, bool) {
	return detect.ReadPEProductVersion(exe)
}

func probeSystemPwsh(managedDir string) ComponentProbeResult {
	res := ComponentProbeResult{ID: catalog.ComponentPwsh}
	if found, err := exec.LookPath("pwsh.exe"); err == nil && strings.TrimSpace(found) != "" {
		res.Installed, res.Location = true, filepath.Clean(found)
		res.Version = resolveSystemPwshVersion(res.Location, detect.DetectAppxPackageFast, cmdutil.RunVersionProbe)
		res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, res.Location)
	}
	return res
}

func resolveSystemPwshVersion(
	loc string,
	detectAppx func(detect.AppxMatchOptions) (detect.AppxPackageInfo, bool),
	runProbe func(context.Context, string, []string, []string) (string, error),
) string {
	if ver, ok := detect.ReadPEProductVersion(loc); ok && ver != "" {
		return ver
	}
	if detectAppx != nil && strings.Contains(strings.ToLower(loc), `\windowsapps\`) {
		if pkg, ok := detectAppx(detect.AppxMatchOptions{ExactName: "Microsoft.PowerShell"}); ok {
			// Prefer ArchVersion over BundleVersion (Store _~_ bundle versions can be year-based like 2026.x).
			rawVer := strings.TrimSpace(pkg.ArchVersion)
			if rawVer == "" {
				rawVer = strings.TrimSpace(pkg.BundleVersion)
			}
			if pv, ok := catalog.ParseVersion(rawVer); ok {
				return pv.Normalized
			}
		}
	}
	if runProbe != nil {
		pCtx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		if raw, err := runProbe(pCtx, loc, []string{"--version"}, nil); err == nil {
			if pv, ok := catalog.ParseVersion(raw); ok {
				return pv.Normalized
			}
		}
	}
	return ""
}

func probeSystemGit(ctx context.Context, appHome string, st *state.State, lookupEnv func(string) string) ComponentProbeResult {
	res := ComponentProbeResult{ID: catalog.ComponentGit}
	if bashPath, ok := install.DetectGitBashWithEnv("", lookupEnv, exec.LookPath); ok {
		res.Installed, res.Location = true, bashPath
		res.Version = probeGitVersionFast(ctx, appHome, bashPath, st)
		return res
	}
	if gitExe, err := exec.LookPath("git.exe"); err == nil && strings.TrimSpace(gitExe) != "" {
		res.Installed, res.Location = true, filepath.Clean(gitExe)
		if ver, ok := detect.ReadPEProductVersionQuad(res.Location); ok && ver != "" {
			res.Version = ver
		} else {
			res.Version = install.ProbeGitBashVersion(ctx, appHome, res.Location)
		}
	}
	return res
}

func probeStoreFallback(componentID string, st *state.State) ComponentProbeResult {
	res := ComponentProbeResult{ID: componentID}
	switch componentID {
	case catalog.ComponentCodexApp:
		for _, cand := range codexAppExeFallbacks() {
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				res.Installed, res.Location = true, cand
				if ver, ok := detect.ReadPEProductVersionQuad(cand); ok {
					res.Version = ver
				}
				res.Managed = isStoreComponentManaged(componentID, st)
				return res
			}
		}
	case catalog.ComponentWT:
		if wtExe := detect.FindWindowsTerminalExe(); wtExe != "" {
			res.Installed, res.Location = true, wtExe
			if ver, ok := detect.ReadPEProductVersionQuad(wtExe); ok {
				res.Version = ver
			}
			res.Managed = isStoreComponentManaged(componentID, st)
		}
	}
	return res
}

func probeGitVersionFast(ctx context.Context, appHome, bashOrGitPath string, st *state.State) string {
	managedDir := install.RuntimeDir(appHome, catalog.ComponentGit)
	if managedDir != "" && fsutil.IsSameOrDescendant(managedDir, bashOrGitPath) {
		if st != nil && st.Runtimes[catalog.ComponentGit] != nil {
			if v := catalog.NormalizeVersion(st.Runtimes[catalog.ComponentGit].Version); v != "" {
				return v
			}
		}
	}
	for _, gitExe := range deriveGitExeCandidates(bashOrGitPath) {
		if ver, ok := detect.ReadPEProductVersionQuad(gitExe); ok && ver != "" {
			return ver
		}
	}
	return install.ProbeGitBashVersion(ctx, appHome, bashOrGitPath)
}

func deriveGitExeCandidates(bashOrGitPath string) []string {
	clean := filepath.Clean(strings.TrimSpace(bashOrGitPath))
	if clean == "" || clean == "." {
		return nil
	}
	if strings.EqualFold(filepath.Base(clean), "git.exe") {
		return []string{clean}
	}
	parent := filepath.Dir(clean)
	grandparent := filepath.Dir(parent)
	if strings.EqualFold(filepath.Base(parent), "bin") && strings.EqualFold(filepath.Base(grandparent), "usr") {
		root := filepath.Dir(grandparent)
		return []string{
			filepath.Join(root, "cmd", "git.exe"),
			filepath.Join(grandparent, "cmd", "git.exe"),
		}
	}
	return []string{filepath.Join(grandparent, "cmd", "git.exe")}
}

func hasStoreFallbackFast(componentID string) bool {
	if componentID != catalog.ComponentCodexApp {
		return false
	}
	for _, cand := range codexAppExeFallbacks() {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func codexAppExeFallbacks() []string {
	var out []string
	if base := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); base != "" && filepath.IsAbs(base) {
		out = append(out, filepath.Join(base, "Programs", "Codex", "Codex.exe"), filepath.Join(base, "OpenAI", "Codex", "Codex.exe"))
	}
	if base := strings.TrimSpace(os.Getenv("ProgramFiles")); base != "" && filepath.IsAbs(base) {
		out = append(out, filepath.Join(base, "Codex", "Codex.exe"))
	}
	return out
}
