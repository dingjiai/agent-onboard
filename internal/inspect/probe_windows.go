//go:build windows

package inspect

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/catalog"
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
		if ver, ok := detect.ReadPEProductVersion(res.Location); ok {
			res.Version = ver
		}
		res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, res.Location)
	}
	return res
}

func probeSystemGit(ctx context.Context, appHome string, st *state.State) ComponentProbeResult {
	res := ComponentProbeResult{ID: catalog.ComponentGit}
	if bashPath, ok := install.DetectGitBashIn("", nil); ok {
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
		if wtExe, ok := findWindowsTerminalExe(exec.LookPath, os.Stat, os.Getenv("LOCALAPPDATA")); ok {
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
	gitExe := filepath.Join(filepath.Dir(filepath.Dir(bashOrGitPath)), "cmd", "git.exe")
	if strings.EqualFold(filepath.Base(bashOrGitPath), "git.exe") {
		gitExe = bashOrGitPath
	}
	if ver, ok := detect.ReadPEProductVersionQuad(gitExe); ok && ver != "" {
		return ver
	}
	return install.ProbeGitBashVersion(ctx, appHome, bashOrGitPath)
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

func findWindowsTerminalExe(lookPath func(string) (string, error), statFn func(string) (os.FileInfo, error), localAppData string) (string, bool) {
	if statFn == nil {
		statFn = os.Stat
	}
	if lookPath != nil {
		if found, err := lookPath("wt.exe"); err == nil && strings.TrimSpace(found) != "" {
			clean := filepath.Clean(strings.TrimSpace(found))
			if info, sErr := statFn(clean); sErr == nil && !info.IsDir() {
				return clean, true
			}
		}
	}
	if base := strings.TrimSpace(localAppData); base != "" {
		cand := filepath.Join(base, "Microsoft", "WindowsApps", "wt.exe")
		if info, sErr := statFn(cand); sErr == nil && !info.IsDir() {
			return cand, true
		}
	}
	return "", false
}
