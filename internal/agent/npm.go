package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
)

// ManagedInstallDir returns the isolated managed install directory (<appHome>/<managedSubdir>)
// or "" when appHome is blank.
func ManagedInstallDir(appHome, managedSubdir string) string {
	trimmed := strings.TrimSpace(appHome)
	if trimmed == "" {
		return ""
	}
	return install.ManagedInstallDir(filepath.Clean(trimmed), managedSubdir)
}

// ResolveConfigHome returns deps.ConfigHomeOverride (cleaned) when set,
// otherwise delegates to defaultFn.
func ResolveConfigHome(deps RuntimeDeps, defaultFn func() (string, error)) (string, error) {
	if override := strings.TrimSpace(deps.ConfigHomeOverride); override != "" {
		return filepath.Clean(override), nil
	}
	return defaultFn()
}

// NpmAgentSpec configures shared npm-backed CLI detection, installation, and state recording.
type NpmAgentSpec struct {
	TargetID      string
	AuthScope     string
	DisplayName   string
	CLILabel      string // CheckItem & error label; defaults to DisplayName when empty
	BinaryName    string
	NpmPackage    string
	ManagedSubdir string
	ConfigHome    func(RuntimeDeps) (string, error)
}

func (s NpmAgentSpec) cliLabel() string {
	if strings.TrimSpace(s.CLILabel) != "" {
		return s.CLILabel
	}
	return s.DisplayName
}

// DetectCLI probes for the npm-backed CLI binary with managed-first precedence
// (<AppHome>/<ManagedSubdir> before system PATH), returning an initialized DetectResult.
func (s NpmAgentSpec) DetectCLI(ctx context.Context, deps RuntimeDeps) *DetectResult {
	res := &DetectResult{
		TargetID: s.TargetID,
	}

	managedDir := ManagedInstallDir(deps.AppHome, s.ManagedSubdir)
	var extraDirs []string
	if managedDir != "" {
		extraDirs = append(extraDirs, managedDir, filepath.Join(managedDir, "bin"))
	}

	lookFn := deps.LookToolFn
	if lookFn == nil {
		lookFn = detect.LookToolForAppHome(deps.AppHome)
	}

	label := s.cliLabel()
	checkID := "target_cli:" + s.TargetID
	if binPath, ver, ok := lookFn(ctx, s.BinaryName, extraDirs, "--version"); ok {
		res.Installed = true
		res.Location = binPath
		res.Version = ver
		res.NeedsInstall = false
		res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, binPath)
		res.CheckItems = append(res.CheckItems, detect.CheckItem{
			ID:     checkID,
			Name:   label,
			Status: detect.StatusPass,
			Detail: i18n.Tf("已安装 %s（%s）", "Installed %s (%s)", ver, binPath),
		})
	} else {
		res.Installed = false
		res.NeedsInstall = true
		res.CheckItems = append(res.CheckItems, detect.CheckItem{
			ID:     checkID,
			Name:   label,
			Status: detect.StatusWarn,
			Detail: i18n.Tf("未检测到 %s，将自动优选高速软件源安装 %s。", "%s not detected; %s will be installed automatically.", label, s.NpmPackage),
		})
	}

	return res
}

// InstallCLI installs the npm package into the isolated managed prefix using NpmPackageInstaller,
// or idempotently repairs shims/PATH when already installed inside the managed prefix.
func (s NpmAgentSpec) InstallCLI(ctx context.Context, deps RuntimeDeps, det *DetectResult, st *state.State) error {
	appHome := strings.TrimSpace(deps.AppHome)
	installDir := ManagedInstallDir(appHome, s.ManagedSubdir)

	installer := &install.NpmPackageInstaller{
		AppHome:        appHome,
		InstallDir:     installDir,
		PackageName:    s.NpmPackage,
		BinaryName:     s.BinaryName,
		DisplayNameStr: s.DisplayName,
		AgentID:        s.TargetID,
		State:          st,
		NpmRegistry:    deps.NpmRegistry,
		NpmRegistries:  deps.NpmRegistries,
		HTTPClient:     deps.HTTPClient,
		ProxyConfig:    deps.ProxyConfig,
		PathStore:      deps.PathStore,
		Runner:         deps.Runner,
		LookPath:       deps.LookPath,
		LogInfo:        deps.LogInfo,
	}

	targetVer := strings.TrimSpace(deps.TargetVersion)
	if targetVer == "" && det != nil && det.Installed && !det.NeedsInstall {
		_, reconciled, err := installer.ReconcileManagedInstall(deps.TargetOS, det.Location, deps.UsingManagedNode)
		if err != nil {
			return err
		}
		if reconciled && st != nil {
			s.recordTargetState(deps, st)
		}
		return nil
	}

	if appHome == "" {
		return fmt.Errorf(i18n.T("未指定应用数据目录（AppHome），无法安装 %s", "App data directory (AppHome) is not set; cannot install %s"), s.cliLabel())
	}
	var err error
	if targetVer != "" {
		err = installer.InstallVersion(ctx, targetVer)
	} else {
		err = installer.Install(ctx)
	}
	if err != nil {
		return err
	}

	if st != nil {
		s.recordTargetState(deps, st)
	}
	return nil
}

func (s NpmAgentSpec) recordTargetState(deps RuntimeDeps, st *state.State) {
	tg := st.EnsureTarget(s.TargetID)
	if tg.AuthScope == "" && strings.TrimSpace(s.AuthScope) != "" {
		tg.AuthScope = strings.TrimSpace(s.AuthScope)
	}
	if tg.ConfigHome == "" && s.ConfigHome != nil {
		if cfgHome, err := s.ConfigHome(deps); err == nil && cfgHome != "" {
			tg.ConfigHome = cfgHome
		}
	}
	st.MarkTargetStep(s.TargetID, "install")
}
