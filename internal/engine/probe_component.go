package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
)

// ComponentProbeResult is the unified read-only detection snapshot for any GlobalCatalog component.
type ComponentProbeResult struct {
	ID              string
	Installed       bool
	Managed         bool
	Version         string
	Location        string
	PackageFullName string
	BundleVersion   string
}

// ProbeComponent performs managed-first read-only detection for any GlobalCatalog component.
// Managed locations under <AppHome>/runtimes/<id> or <AppHome>/agents/<target_id>/npm are
// always checked BEFORE system PATH; when hit, Managed=true is returned immediately.
func (e *Engine) ProbeComponent(ctx context.Context, componentID string) ComponentProbeResult {
	id := catalog.ResolveAlias(componentID)
	if e.ProbeComponentFn != nil {
		if res, handled := e.ProbeComponentFn(ctx, id); handled {
			res.ID = id
			res.Version = catalog.NormalizeVersion(res.Version)
			return res
		}
	}
	spec, ok := catalog.GetComponent(id)
	if !ok {
		return ComponentProbeResult{ID: id}
	}
	targetOS := e.resolvedTargetOS(nil)
	if !spec.SupportsPlatform(targetOS) {
		return ComponentProbeResult{ID: id}
	}
	return e.probeComponentWithState(ctx, spec, targetOS, e.loadStateReadOnlyBestEffort(), nil)
}

// probeAllComponentsOnce probes every platform-supported GlobalCatalog component in a single pass.
func (e *Engine) probeAllComponentsOnce(
	ctx context.Context,
	targetOS string,
	st *state.State,
	rep *detect.Report,
) map[string]ComponentProbeResult {
	out := make(map[string]ComponentProbeResult, len(catalog.AllComponents()))
	for _, spec := range catalog.AllComponents() {
		if !spec.SupportsPlatform(targetOS) {
			continue
		}
		out[spec.ID] = e.probeComponentWithState(ctx, spec, targetOS, st, rep)
	}
	return out
}

func (e *Engine) loadStateReadOnlyBestEffort() *state.State {
	if strings.TrimSpace(e.AppHome) == "" {
		return nil
	}
	statePath := filepath.Join(e.AppHome, "state.json")
	if _, statErr := os.Stat(statePath); os.IsNotExist(statErr) && state.HasManagedDirs(e.AppHome) {
		return state.FallbackFromDisk(e.AppHome, e.Version, e.registry().IDs())
	}
	loaded, err := state.LoadReadOnly(e.AppHome, e.Version)
	if err != nil {
		if loaded != nil {
			return loaded
		}
		if state.HasManagedDirs(e.AppHome) {
			return state.FallbackFromDisk(e.AppHome, e.Version, e.registry().IDs())
		}
		return nil
	}
	return loaded
}

func (e *Engine) probeComponentWithState(
	ctx context.Context,
	spec catalog.ComponentSpec,
	targetOS string,
	st *state.State,
	rep *detect.Report,
) ComponentProbeResult {
	res := e.probeComponentRaw(ctx, spec, targetOS, st, rep)
	res.Version = catalog.NormalizeVersion(res.Version)
	return res
}

func (e *Engine) probeComponentRaw(
	ctx context.Context,
	spec catalog.ComponentSpec,
	targetOS string,
	st *state.State,
	rep *detect.Report,
) ComponentProbeResult {
	if e.ProbeComponentFn != nil {
		if res, handled := e.ProbeComponentFn(ctx, spec.ID); handled {
			res.ID = spec.ID
			return res
		}
	}

	res := ComponentProbeResult{ID: spec.ID}
	if !spec.SupportsPlatform(targetOS) {
		return res
	}

	isWin := strings.EqualFold(targetOS, "windows")
	lookFn := detect.LookTool
	if e.DetectOpts != nil && e.DetectOpts.LookToolFn != nil {
		lookFn = e.DetectOpts.LookToolFn
	}

	switch spec.Driver {
	case catalog.DriverNpm:
		managedDir := install.ManagedInstallDir(e.AppHome, spec.ManagedSubdir)
		var extraDirs []string
		if managedDir != "" {
			// detect.LookTool searches extraDirs strictly BEFORE os.Getenv("PATH"),
			// guaranteeing managed binaries always take precedence over system PATH.
			extraDirs = append(extraDirs, managedDir, filepath.Join(managedDir, "bin"))
		}
		if bin, ver, ok := lookFn(ctx, spec.BinaryName, extraDirs, "--version"); ok {
			res.Installed = true
			res.Location = bin
			res.Version = ver
			res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, bin)
		}
		return res

	case catalog.DriverPortableZip:
		switch spec.ID {
		case catalog.ComponentNode:
			managedDir := install.RuntimeDir(e.AppHome, catalog.ComponentNode)
			if managedDir != "" && e.DetectOpts == nil {
				exe := filepath.Join(managedDir, "bin", "node")
				if isWin {
					exe = filepath.Join(managedDir, "node.exe")
				}
				if info, err := os.Stat(exe); err == nil && !info.IsDir() {
					res.Installed, res.Managed, res.Location = true, true, exe
					if isWin {
						if ver, ok := detect.ReadPEProductVersion(exe); ok && ver != "" {
							res.Version = "v" + ver
							return res
						}
					}
					if st != nil && st.Runtimes[catalog.ComponentNode] != nil && strings.TrimSpace(st.Runtimes[catalog.ComponentNode].Version) != "" {
						res.Version = strings.TrimSpace(st.Runtimes[catalog.ComponentNode].Version)
						return res
					}
					if bin, ver, ok := detect.LookTool(ctx, "node", []string{filepath.Dir(exe)}, "-v"); ok && fsutil.IsSameOrDescendant(managedDir, bin) {
						res.Location, res.Version = bin, ver
					}
					return res
				}
			}
			if rep != nil && rep.NodeFound {
				res.Installed = true
				res.Version = strings.TrimSpace(rep.NodeVersion)
				res.Location = strings.TrimSpace(rep.NodePath)
				res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, res.Location)
				return res
			}
			var extraDirs []string
			if managedDir != "" {
				extraDirs = append(extraDirs, managedDir, filepath.Join(managedDir, "bin"))
			}
			if bin, ver, ok := lookFn(ctx, "node", extraDirs, "-v"); ok {
				res.Installed = true
				res.Location = bin
				res.Version = ver
				res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, bin)
			}
			return res

		case catalog.ComponentPwsh:
			if !isWin {
				return res
			}
			managedDir := install.RuntimeDir(e.AppHome, catalog.ComponentPwsh)
			if managedDir != "" {
				exe := filepath.Join(managedDir, "pwsh.exe")
				if info, err := os.Stat(exe); err == nil && !info.IsDir() {
					res.Installed, res.Managed, res.Location = true, true, exe
					if ver, ok := detect.ReadPEProductVersion(exe); ok && ver != "" {
						res.Version = ver
					} else if st != nil && st.Runtimes[catalog.ComponentPwsh] != nil {
						res.Version = strings.TrimSpace(st.Runtimes[catalog.ComponentPwsh].Version)
					}
					return res
				}
			}
			if e.DetectOpts != nil && e.DetectOpts.LookToolFn != nil {
				if bin, ver, ok := e.DetectOpts.LookToolFn(ctx, "pwsh", nil, "--version"); ok {
					res.Installed = true
					res.Location = bin
					res.Version = catalog.NormalizeVersion(ver)
					res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, bin)
				}
				return res
			}
			if found, err := exec.LookPath("pwsh.exe"); err == nil && strings.TrimSpace(found) != "" {
				res.Installed = true
				res.Location = filepath.Clean(found)
				if ver, ok := detect.ReadPEProductVersion(res.Location); ok {
					res.Version = ver
				}
				res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, res.Location)
			}
			return res
		}

	case catalog.DriverPortableGit:
		if !isWin {
			return res
		}
		managedDir := install.RuntimeDir(e.AppHome, catalog.ComponentGit)
		if managedDir != "" {
			for _, cand := range []string{
				filepath.Join(managedDir, "bin", "bash.exe"),
				filepath.Join(managedDir, "usr", "bin", "bash.exe"),
				filepath.Join(managedDir, "cmd", "git.exe"),
			} {
				if info, err := os.Stat(cand); err == nil && !info.IsDir() {
					res.Installed, res.Managed, res.Location = true, true, cand
					res.Version = probeGitVersionFast(ctx, e.AppHome, cand, st)
					return res
				}
			}
		}
		if e.DetectOpts != nil && e.DetectOpts.LookToolFn != nil {
			if bin, ver, ok := e.DetectOpts.LookToolFn(ctx, "git", nil, "--version"); ok {
				res.Installed = true
				res.Location = bin
				res.Version = catalog.NormalizeVersion(ver)
				res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, bin)
			}
			return res
		}
		if bashPath, ok := claude.DetectGitBashIn("", nil); ok {
			res.Installed, res.Location = true, bashPath
			res.Version = probeGitVersionFast(ctx, e.AppHome, bashPath, st)
			return res
		}
		if gitExe, err := exec.LookPath("git.exe"); err == nil && strings.TrimSpace(gitExe) != "" {
			res.Installed, res.Location = true, filepath.Clean(gitExe)
			if ver, ok := detect.ReadPEProductVersion(res.Location); ok {
				res.Version = ver
			}
		}
		return res

	case catalog.DriverMSStore:
		if !isWin {
			return res
		}
		appxOpts := detect.AppxMatchOptions{ExactName: spec.AppxPackageName}
		if spec.ID == catalog.ComponentCodexApp {
			appxOpts.NameContains = []string{"codex"}
			appxOpts.ExcludeSubstrings = []string{"runtime"}
		}
		var (
			pkg detect.AppxPackageInfo
			ok  bool
		)
		if e.DetectAppxFn != nil {
			pkg, ok = e.DetectAppxFn(ctx, appxOpts)
		} else {
			pkg, ok = detect.DetectAppxPackage(ctx, appxOpts)
		}
		if ok {
			res.Installed = true
			res.Location = "Microsoft Store (" + pkg.PackageFullName + ")"
			res.PackageFullName = pkg.PackageFullName
			res.BundleVersion = pkg.BundleVersion
			res.Version = strings.TrimSpace(pkg.ArchVersion)
			if res.Version == "" {
				res.Version = strings.TrimSpace(pkg.BundleVersion)
			}
			res.Managed = isStoreComponentManaged(spec.ID, st)
			return res
		}
		if e.DetectAppxFn != nil {
			return res
		}

		switch spec.ID {
		case catalog.ComponentCodexApp:
			for _, cand := range codexAppExeFallbacks() {
				if info, err := os.Stat(cand); err == nil && !info.IsDir() {
					res.Installed, res.Location = true, cand
					if ver, ok := detect.ReadPEProductVersion(cand); ok {
						res.Version = ver
					}
					res.Managed = isStoreComponentManaged(spec.ID, st)
					return res
				}
			}
		case catalog.ComponentWT:
			// WindowsApps\wt.exe is an APPEXECLINK reparse point whose os.Stat().Size() is always 0.
			if wtExe, ok := findWindowsTerminalExe(exec.LookPath, os.Stat, os.Getenv("LOCALAPPDATA")); ok {
				res.Installed, res.Location = true, wtExe
				res.Managed = isStoreComponentManaged(spec.ID, st)
			}
		}
		return res
	}

	return res
}

func isStoreComponentManaged(componentID string, st *state.State) bool {
	if st == nil {
		return false
	}
	if componentID == catalog.ComponentCodexApp {
		return st.HasManagedTarget(catalog.ComponentCodexApp)
	}
	return st.Runtimes[componentID] != nil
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
	if ver, ok := detect.ReadPEProductVersion(gitExe); ok && ver != "" {
		return ver
	}
	return claude.ProbeGitBashVersion(ctx, appHome, bashOrGitPath)
}

func codexAppExeFallbacks() []string {
	var out []string
	if base := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); base != "" && filepath.IsAbs(base) {
		out = append(out,
			filepath.Join(base, "Programs", "Codex", "Codex.exe"),
			filepath.Join(base, "OpenAI", "Codex", "Codex.exe"),
		)
	}
	if base := strings.TrimSpace(os.Getenv("ProgramFiles")); base != "" && filepath.IsAbs(base) {
		out = append(out, filepath.Join(base, "Codex", "Codex.exe"))
	}
	return out
}

// findWindowsTerminalExe locates wt.exe without rejecting 0-byte WindowsApps APPEXECLINK reparse points.
func findWindowsTerminalExe(
	lookPath func(string) (string, error),
	statFn func(string) (os.FileInfo, error),
	localAppData string,
) (string, bool) {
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
