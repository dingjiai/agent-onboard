package inspect

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"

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

// InstalledTargetGroupsFast returns deduplicated display group names of installed
// AI assistant targets using zero-subprocess filesystem/registry checks (<5ms) while
// preserving 100% parity with ProbeComponentFn, LookToolFn, and DetectAppxFn test mocks.
func (r *Runner) InstalledTargetGroupsFast(ctx context.Context) []string {
	targetOS := r.resolvedTargetOS(nil)
	targetArch := r.resolvedTargetArch()
	seen := map[string]struct{}{}
	var groups []string
	for _, a := range r.registry().List() {
		meta := a.Meta()
		recipe, hasRecipe := catalog.GetTargetRecipe(meta.ID)
		if hasRecipe && !recipe.SupportsTarget(targetOS, targetArch) {
			continue
		}
		if !r.isTargetInstalledFast(ctx, meta.ID, targetOS, targetArch) {
			continue
		}
		label := ""
		if hasRecipe {
			label = strings.TrimSpace(recipe.GroupName)
		}
		if label == "" {
			label = strings.TrimSpace(strings.TrimSuffix(meta.DisplayName, " CLI"))
		}
		if label == "" {
			label = meta.ID
		}
		key := strings.ToLower(label)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		groups = append(groups, label)
	}
	return groups
}

func (r *Runner) isTargetInstalledFast(ctx context.Context, componentID, targetOS, targetArch string) bool {
	id := catalog.ResolveAlias(componentID)
	if r.ProbeComponentFn != nil {
		if res, handled := r.ProbeComponentFn(ctx, id); handled {
			return res.Installed
		}
	}
	spec, ok := catalog.GetComponent(id)
	if !ok || !spec.SupportsTarget(targetOS, targetArch) {
		return false
	}

	switch spec.EffectiveDriver(targetOS) {
	case catalog.DriverNpm:
		managedDir := install.ManagedInstallDir(r.AppHome, spec.ManagedSubdir)
		var extraDirs []string
		if managedDir != "" {
			extraDirs = append(extraDirs, managedDir, filepath.Join(managedDir, "bin"))
		}
		if r.DetectOpts != nil && r.DetectOpts.LookToolFn != nil {
			_, _, ok := r.DetectOpts.LookToolFn(ctx, spec.BinaryName, extraDirs, "--version")
			return ok
		}
		return detect.HasToolFast(spec.BinaryName, extraDirs)

	case catalog.DriverAntigravity:
		managedDir := install.ManagedInstallDir(r.AppHome, spec.ManagedSubdir)
		var extraDirs []string
		if managedDir != "" {
			extraDirs = append(extraDirs, managedDir)
		}
		extraDirs = append(extraDirs, install.AntigravityDefaultDirs(targetOS)...)
		if r.DetectOpts != nil && r.DetectOpts.LookToolFn != nil {
			_, _, ok := r.DetectOpts.LookToolFn(ctx, spec.BinaryName, extraDirs, "--version")
			return ok
		}
		return detect.HasToolFast(spec.BinaryName, extraDirs)

	case catalog.DriverMSStore:
		if !strings.EqualFold(targetOS, "windows") {
			return false
		}
		appxOpts := detect.AppxMatchOptions{ExactName: spec.AppxPackageName}
		if spec.ID == catalog.ComponentCodexApp {
			appxOpts.NameContains = []string{"codex"}
			appxOpts.ExcludeSubstrings = []string{"runtime"}
		}
		if r.DetectAppxFn != nil {
			_, ok := r.DetectAppxFn(ctx, appxOpts)
			return ok
		}
		if _, ok := detect.DetectAppxPackageFast(appxOpts); ok {
			return true
		}
		return hasStoreFallbackFast(spec.ID)

	case catalog.DriverMacApp:
		if !strings.EqualFold(targetOS, "darwin") {
			return false
		}
		return detect.HasMacAppFast(r.resolvedUserHome(), detect.MacAppMatchOptionsFromSpec(spec))
	}
	return false
}

// ProbeComponent performs managed-first read-only detection for any GlobalCatalog component.
func (r *Runner) ProbeComponent(ctx context.Context, componentID string) ComponentProbeResult {
	id := catalog.ResolveAlias(componentID)
	if r.ProbeComponentFn != nil {
		if res, handled := r.ProbeComponentFn(ctx, id); handled {
			res.ID = id
			res.Version = catalog.NormalizeVersion(res.Version)
			return res
		}
	}
	spec, ok := catalog.GetComponent(id)
	if !ok {
		return ComponentProbeResult{ID: id}
	}
	targetOS := r.resolvedTargetOS(nil)
	targetArch := r.resolvedTargetArch()
	if !spec.SupportsTarget(targetOS, targetArch) {
		return ComponentProbeResult{ID: id}
	}
	return r.probeComponentWithState(ctx, spec, targetOS, targetArch, r.loadStateReadOnlyBestEffort(), nil, nil)
}

func (r *Runner) probeAllComponentsOnce(
	ctx context.Context,
	targetOS string,
	st *state.State,
	rep *detect.Report,
	lookOverride func(context.Context, string, []string, string) (string, string, bool),
) map[string]ComponentProbeResult {
	targetArch := r.resolvedTargetArch()
	if rep != nil && strings.TrimSpace(rep.OS.GOARCH) != "" {
		targetArch = strings.TrimSpace(rep.OS.GOARCH)
	}
	all := catalog.AllComponents()
	specs := make([]catalog.ComponentSpec, 0, len(all))
	for _, spec := range all {
		if spec.SupportsTarget(targetOS, targetArch) {
			specs = append(specs, spec)
		}
	}
	results := make([]ComponentProbeResult, len(specs))
	var wg sync.WaitGroup
	for i, spec := range specs {
		wg.Add(1)
		go func(idx int, sp catalog.ComponentSpec) {
			defer wg.Done()
			results[idx] = r.probeComponentWithState(ctx, sp, targetOS, targetArch, st, rep, lookOverride)
		}(i, spec)
	}
	wg.Wait()
	out := make(map[string]ComponentProbeResult, len(specs))
	for i, spec := range specs {
		out[spec.ID] = results[i]
	}
	return out
}

func (r *Runner) loadStateReadOnlyBestEffort() *state.State {
	if strings.TrimSpace(r.AppHome) == "" {
		return nil
	}
	statePath := filepath.Join(r.AppHome, "state.json")
	if _, statErr := os.Stat(statePath); os.IsNotExist(statErr) && state.HasManagedDirs(r.AppHome) {
		return state.FallbackFromDisk(r.AppHome, r.Version, r.registry().IDs())
	}
	loaded, err := state.LoadReadOnly(r.AppHome, r.Version)
	if err != nil {
		if loaded != nil {
			return loaded
		}
		if state.HasManagedDirs(r.AppHome) {
			return state.FallbackFromDisk(r.AppHome, r.Version, r.registry().IDs())
		}
		return nil
	}
	return loaded
}

func (r *Runner) probeComponentWithState(
	ctx context.Context,
	spec catalog.ComponentSpec,
	targetOS string,
	targetArch string,
	st *state.State,
	rep *detect.Report,
	lookOverride func(context.Context, string, []string, string) (string, string, bool),
) ComponentProbeResult {
	res := r.probeComponentRaw(ctx, spec, targetOS, targetArch, st, rep, lookOverride)
	res.Version = catalog.NormalizeVersion(res.Version)
	return res
}

func (r *Runner) probeComponentRaw(
	ctx context.Context,
	spec catalog.ComponentSpec,
	targetOS string,
	targetArch string,
	st *state.State,
	rep *detect.Report,
	lookOverride func(context.Context, string, []string, string) (string, string, bool),
) ComponentProbeResult {
	if r.ProbeComponentFn != nil {
		if res, handled := r.ProbeComponentFn(ctx, spec.ID); handled {
			res.ID = spec.ID
			return res
		}
	}
	res := ComponentProbeResult{ID: spec.ID}
	if !spec.SupportsTarget(targetOS, targetArch) {
		return res
	}

	lookFn := detect.LookToolForAppHome(r.AppHome)
	if lookOverride != nil {
		lookFn = lookOverride
	} else if r.DetectOpts != nil && r.DetectOpts.LookToolFn != nil {
		lookFn = r.DetectOpts.LookToolFn
	}

	switch spec.EffectiveDriver(targetOS) {
	case catalog.DriverNpm:
		managedDir := install.ManagedInstallDir(r.AppHome, spec.ManagedSubdir)
		var extraDirs []string
		if managedDir != "" {
			extraDirs = append(extraDirs, managedDir, filepath.Join(managedDir, "bin"))
		}
		if bin, ver, ok := lookFn(ctx, spec.BinaryName, extraDirs, "--version"); ok {
			res.Installed = true
			res.Location = bin
			res.Version = ver
			res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, bin)
		}
		return res

	case catalog.DriverAntigravity:
		managedDir := install.ManagedInstallDir(r.AppHome, spec.ManagedSubdir)
		var extraDirs []string
		if managedDir != "" {
			extraDirs = append(extraDirs, managedDir)
		}
		extraDirs = append(extraDirs, install.AntigravityDefaultDirs(targetOS)...)
		if bin, ver, ok := lookFn(ctx, spec.BinaryName, extraDirs, "--version"); ok {
			res.Installed = true
			res.Location = bin
			res.Version = catalog.NormalizeVersion(ver)
			res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, bin)
		}
		return res

	case catalog.DriverPortableZip:
		if spec.ID == catalog.ComponentNode {
			return r.probeNodeComponent(ctx, targetOS, st, rep, lookFn)
		}
		if spec.ID == catalog.ComponentPwsh {
			return r.probePwshComponent(ctx, targetOS, st)
		}
	case catalog.DriverPortableGit:
		return r.probeGitComponent(ctx, targetOS, st)
	case catalog.DriverMSStore:
		return r.probeStoreComponent(ctx, spec, targetOS, st)
	case catalog.DriverMacApp:
		return r.probeMacAppComponent(spec, targetOS, st)
	}
	return res
}

func (r *Runner) probeMacAppComponent(spec catalog.ComponentSpec, targetOS string, st *state.State) ComponentProbeResult {
	res := ComponentProbeResult{ID: spec.ID}
	if !strings.EqualFold(targetOS, "darwin") {
		return res
	}
	info, ok := detect.ProbeMacApp(r.resolvedUserHome(), detect.MacAppMatchOptionsFromSpec(spec))
	if !ok {
		return res
	}
	res.Installed = true
	res.Location = info.Path
	res.Version = catalog.NormalizeVersion(info.Version)
	res.BundleVersion = strings.TrimSpace(info.BuildVersion)
	res.PackageFullName = strings.TrimSpace(info.BundleID)
	res.Managed = isMacAppComponentManaged(spec.ID, info.Path, st)
	return res
}

func isMacAppComponentManaged(componentID, bundlePath string, st *state.State) bool {
	if st == nil || !st.HasManagedTarget(componentID) {
		return false
	}
	tg := st.Targets[componentID]
	if tg == nil || tg.InstallKind != state.InstallKindMacApp || strings.TrimSpace(tg.InstallDir) == "" {
		return false
	}
	return fsutil.SamePath(tg.InstallDir, bundlePath)
}

func (r *Runner) probePwshComponent(ctx context.Context, targetOS string, st *state.State) ComponentProbeResult {
	res := ComponentProbeResult{ID: catalog.ComponentPwsh}
	if !strings.EqualFold(targetOS, "windows") {
		return res
	}
	managedDir := install.RuntimeDir(r.AppHome, catalog.ComponentPwsh)
	if managedDir != "" {
		exe := filepath.Join(managedDir, "pwsh.exe")
		if info, err := os.Stat(exe); err == nil && !info.IsDir() {
			res.Installed, res.Managed, res.Location = true, true, exe
			if ver, ok := readBinaryProductVersion(exe); ok && ver != "" {
				res.Version = ver
			} else if st != nil && st.Runtimes[catalog.ComponentPwsh] != nil {
				res.Version = strings.TrimSpace(st.Runtimes[catalog.ComponentPwsh].Version)
			}
			return res
		}
	}
	if r.DetectOpts != nil && r.DetectOpts.LookToolFn != nil {
		if bin, ver, ok := r.DetectOpts.LookToolFn(ctx, "pwsh", nil, "--version"); ok {
			res.Installed, res.Location, res.Version = true, bin, catalog.NormalizeVersion(ver)
			res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, bin)
		}
		return res
	}
	return probeSystemPwsh(managedDir)
}

func (r *Runner) probeGitComponent(ctx context.Context, targetOS string, st *state.State) ComponentProbeResult {
	res := ComponentProbeResult{ID: catalog.ComponentGit}
	if !strings.EqualFold(targetOS, "windows") {
		return res
	}
	managedDir := install.RuntimeDir(r.AppHome, catalog.ComponentGit)
	if managedDir != "" {
		for _, cand := range []string{
			filepath.Join(managedDir, "bin", "bash.exe"),
			filepath.Join(managedDir, "usr", "bin", "bash.exe"),
			filepath.Join(managedDir, "cmd", "git.exe"),
		} {
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				res.Installed, res.Managed, res.Location = true, true, cand
				res.Version = probeGitVersionFast(ctx, r.AppHome, cand, st)
				return res
			}
		}
	}
	if r.DetectOpts != nil && r.DetectOpts.LookToolFn != nil {
		if bin, ver, ok := r.DetectOpts.LookToolFn(ctx, "git", nil, "--version"); ok {
			res.Installed, res.Location, res.Version = true, bin, catalog.NormalizeVersion(ver)
			res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, bin)
		}
		return res
	}
	lookupEnv := r.LookupEnvFn
	if lookupEnv == nil {
		lookupEnv = detect.LookupEffectiveEnv
	}
	return probeSystemGit(ctx, r.AppHome, st, lookupEnv)
}

func (r *Runner) probeStoreComponent(ctx context.Context, spec catalog.ComponentSpec, targetOS string, st *state.State) ComponentProbeResult {
	res := ComponentProbeResult{ID: spec.ID}
	if !strings.EqualFold(targetOS, "windows") {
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
	if r.DetectAppxFn != nil {
		pkg, ok = r.DetectAppxFn(ctx, appxOpts)
	} else {
		pkg, ok = detect.DetectAppxPackage(ctx, appxOpts)
	}
	if ok {
		res.Installed = true
		res.Location = "Microsoft Store (" + pkg.PackageFullName + ")"
		res.PackageFullName, res.BundleVersion = pkg.PackageFullName, pkg.BundleVersion
		res.Version = strings.TrimSpace(pkg.ArchVersion)
		if res.Version == "" {
			res.Version = strings.TrimSpace(pkg.BundleVersion)
		}
		res.Managed = isStoreComponentManaged(spec.ID, st)
		return res
	}
	if r.DetectAppxFn != nil {
		return res
	}
	return probeStoreFallback(spec.ID, st)
}

func (r *Runner) probeNodeComponent(ctx context.Context, targetOS string, st *state.State, rep *detect.Report, lookFn func(context.Context, string, []string, string) (string, string, bool)) ComponentProbeResult {
	res := ComponentProbeResult{ID: catalog.ComponentNode}
	isWin := strings.EqualFold(targetOS, "windows")
	managedDir := install.RuntimeDir(r.AppHome, catalog.ComponentNode)
	if managedDir != "" && r.DetectOpts == nil {
		exe := filepath.Join(managedDir, "bin", "node")
		if isWin {
			exe = filepath.Join(managedDir, "node.exe")
		}
		if info, err := os.Stat(exe); err == nil && !info.IsDir() {
			res.Installed, res.Managed, res.Location = true, true, exe
			if isWin {
				if ver, ok := readBinaryProductVersion(exe); ok && ver != "" {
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
		res.Installed, res.Version, res.Location = true, strings.TrimSpace(rep.NodeVersion), strings.TrimSpace(rep.NodePath)
		res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, res.Location)
		return res
	}
	var extraDirs []string
	if managedDir != "" {
		extraDirs = append(extraDirs, managedDir, filepath.Join(managedDir, "bin"))
	}
	var (
		bin, ver string
		ok       bool
	)
	if r.DetectOpts != nil && r.DetectOpts.LookToolFn != nil {
		bin, ver, ok = lookFn(ctx, "node", extraDirs, "-v")
	} else {
		bin, ver, ok = detect.LookBestNode(ctx, extraDirs)
	}
	if ok {
		res.Installed, res.Location, res.Version = true, bin, ver
		res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, bin)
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
