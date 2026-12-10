package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/detect"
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
	AgentID       string
	DisplayName   string
	CLILabel      string // CheckItem & error label; defaults to DisplayName when empty
	BinaryName    string
	NpmPackage    string
	ManagedSubdir string
	ConfigHome    func(RuntimeDeps) (string, error)
	AfterRecord   func(deps RuntimeDeps, ag *state.ManagedAgent)
}

func (s NpmAgentSpec) cliLabel() string {
	if strings.TrimSpace(s.CLILabel) != "" {
		return s.CLILabel
	}
	return s.DisplayName
}

// DetectCLI probes for the npm-backed CLI binary in PATH and the managed install prefix,
// returning an initialized DetectResult with the CLI status check item populated.
func (s NpmAgentSpec) DetectCLI(ctx context.Context, deps RuntimeDeps) *DetectResult {
	res := &DetectResult{
		AgentID: s.AgentID,
	}

	var extraDirs []string
	if dir := ManagedInstallDir(deps.AppHome, s.ManagedSubdir); dir != "" {
		extraDirs = append(extraDirs, dir, filepath.Join(dir, "bin"))
	}

	lookFn := deps.LookToolFn
	if lookFn == nil {
		lookFn = detect.LookTool
	}

	label := s.cliLabel()
	checkID := "agent_cli:" + s.AgentID
	if binPath, ver, ok := lookFn(ctx, s.BinaryName, extraDirs, "--version"); ok {
		res.Installed = true
		res.BinaryPath = binPath
		res.Version = ver
		res.NeedsInstall = false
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
		AgentID:        s.AgentID,
		State:          st,
		NpmRegistry:    deps.NpmRegistry,
		NpmRegistries:  deps.NpmRegistries,
		HTTPClient:     deps.HTTPClient,
		ProxyConfig:    deps.ProxyConfig,
		PathStore:      deps.PathStore,
		Runner:         deps.Runner,
		LookPath:       deps.LookPath,
	}

	if det != nil && det.Installed && !det.NeedsInstall {
		_, reconciled, err := installer.ReconcileManagedInstall(deps.TargetOS, det.BinaryPath, deps.UsingManagedNode)
		if err != nil {
			return err
		}
		if reconciled && st != nil {
			s.recordAgentState(deps, st)
			if appHome != "" {
				if err := state.Save(appHome, st); err != nil {
					return err
				}
			}
		}
		return nil
	}

	if appHome == "" {
		return fmt.Errorf(i18n.T("未指定应用数据目录（AppHome），无法安装 %s", "App data directory (AppHome) is not set; cannot install %s"), s.cliLabel())
	}
	if err := installer.Install(ctx); err != nil {
		return err
	}

	if st != nil {
		s.recordAgentState(deps, st)
		if err := state.Save(appHome, st); err != nil {
			return err
		}
	}
	return nil
}

func (s NpmAgentSpec) recordAgentState(deps RuntimeDeps, st *state.State) {
	ag := st.EnsureAgent(s.AgentID)
	if ag.ConfigHome == "" && s.ConfigHome != nil {
		if cfgHome, err := s.ConfigHome(deps); err == nil && cfgHome != "" {
			ag.ConfigHome = cfgHome
		}
	}
	if !slices.Contains(ag.RequiredRuntimes, "node") {
		ag.RequiredRuntimes = append(ag.RequiredRuntimes, "node")
	}
	if s.AfterRecord != nil {
		s.AfterRecord(deps, ag)
	}
	st.MarkAgentStep(s.AgentID, "install")
}
