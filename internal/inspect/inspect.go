package inspect

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/diagbundle"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/profile"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	EnvStateMissing  = catalog.EnvStateMissing
	EnvStateOutdated = catalog.EnvStateOutdated
	EnvStateLatest   = catalog.EnvStateLatest

	EnvCategoryClient     = "client"
	EnvCategoryDependency = "dependency"

	EnvTierRequired    = "required"
	EnvTierRecommended = "recommended"

	defaultWorkspaceFolderName = "AI-Workspace"

	inspectUpdateCheckTimeout = 4 * time.Second
)

// BundlePathHooks groups optional diagnostic-bundle directory overrides for isolated unit tests.
type BundlePathHooks struct {
	DesktopDirFn  func() (string, error)
	UserHomeDirFn func() (string, error)
	CwdFn         func() (string, error)
	TempDirFn     func() string
}

// DoctorOptions controls doctor output formatting and diagnostic bundle export.
type DoctorOptions struct {
	Agent     string
	JSON      bool
	Bundle    bool
	BundleOut string
}

// InspectOptions configures read-only device inspection behavior.
type InspectOptions struct {
	CheckUpdates bool
	Diagnostics  bool
}

// Runner executes strictly read-only environment detection, component probing,
// device summary assembly, remote update checks, and redacted doctor/bundle export.
type Runner struct {
	Version          string
	UI               *ui.Printer
	Registry         *agent.Registry
	AppHome          string
	AgentHomes       map[string]string
	AgentHomeRoot    string
	HTTPClient       *http.Client
	NodeMirrorBase   string
	NpmRegistry      string
	PathStore        install.PathStore
	MachinePathStore install.PathStore
	CmdRunner        install.CommandRunner
	ProbeComponentFn func(ctx context.Context, componentID string) (ComponentProbeResult, bool)
	DetectOpts       *detect.Options
	ProxyOverride    *netutil.ProxyConfig
	EnvAuditFn       func(appHome, targetHome string) detect.EnvAudit
	LookupEnvFn      func(name string) string
	NowFn            func() time.Time
	ExePathFn        func() (string, error)
	BundlePaths      *BundlePathHooks
	ConfigWriterFn   func(home string) config.Writer
	DetectAppxFn     func(ctx context.Context, opts detect.AppxMatchOptions) (detect.AppxPackageInfo, bool)
}

// ComponentStatus is the top-level read-only snapshot of a GlobalCatalog component.
type ComponentStatus struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Role            string `json:"role"`
	Driver          string `json:"driver"`
	Installed       bool   `json:"installed"`
	Managed         bool   `json:"managed"`
	DynamicRemote   bool   `json:"dynamic_remote"`
	Version         string `json:"version,omitempty"`
	LatestVersion   string `json:"latest_version,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	ConfirmedLatest bool   `json:"confirmed_latest"`
	Location        string `json:"location,omitempty"`
	PackageFullName string `json:"package_full_name,omitempty"`
	BundleVersion   string `json:"bundle_version,omitempty"`
}

// ComponentDepStatus summarizes a single required or recommended dependency of a Target.
type ComponentDepStatus struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Installed       bool   `json:"installed"`
	Managed         bool   `json:"managed"`
	Version         string `json:"version,omitempty"`
	LatestVersion   string `json:"latest_version,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	ConfirmedLatest bool   `json:"confirmed_latest"`
	MinVersion      string `json:"min_version,omitempty"`
	MeetsMin        bool   `json:"meets_min"`
	Location        string `json:"location,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

// RegistryConflictItem describes a read-only Windows registry env conflict and its manual delete command.
type RegistryConflictItem struct {
	Scope     string `json:"scope"`
	Name      string `json:"name"`
	DeleteCmd string `json:"delete_cmd"`
}

// TargetStatus summarizes a first-class flat target_id (codex-cli, codex-app, claude-cli)
// along with its strict 3-state Card 1 env_state, required/recommended dependencies,
// and secret-free configuration/auth status.
type TargetStatus struct {
	TargetID          string                 `json:"target_id"`
	GroupID           string                 `json:"group_id"`
	GroupName         string                 `json:"group_name"`
	Kind              string                 `json:"kind"`
	DisplayName       string                 `json:"display_name"`
	ShortDesc         string                 `json:"short_desc"`
	AuthScope         string                 `json:"auth_scope"`
	SharedAuthNote    bool                   `json:"shared_auth_note,omitempty"`
	SupportsDevAuth   bool                   `json:"supports_dev_auth,omitempty"`
	DefaultBaseURL    string                 `json:"default_base_url,omitempty"`
	SupportsAuthMode  bool                   `json:"supports_auth_mode,omitempty"`
	LaunchLabel       string                 `json:"launch_label"`
	Installed         bool                   `json:"installed"`
	Managed           bool                   `json:"managed"`
	Version           string                 `json:"version,omitempty"`
	LatestVersion     string                 `json:"latest_version,omitempty"`
	UpdateAvailable   bool                   `json:"update_available"`
	ConfirmedLatest   bool                   `json:"confirmed_latest"`
	EnvState          string                 `json:"env_state"`
	CanLaunch         bool                   `json:"can_launch"`
	Location          string                 `json:"location,omitempty"`
	RequiredDeps      []ComponentDepStatus   `json:"required_deps"`
	RecommendedDeps   []ComponentDepStatus   `json:"recommended_deps"`
	ConfigDir         string                 `json:"config_dir,omitempty"`
	ConfigPaths       []string               `json:"config_paths,omitempty"`
	ConfigExists      bool                   `json:"config_exists"`
	Configured        bool                   `json:"configured"`
	BaseURL           string                 `json:"base_url,omitempty"`
	Model             string                 `json:"model,omitempty"`
	OpusModel         string                 `json:"opus_model,omitempty"`
	SonnetModel       string                 `json:"sonnet_model,omitempty"`
	HaikuModel        string                 `json:"haiku_model,omitempty"`
	AuthMode          config.AuthMode        `json:"auth_mode,omitempty"`
	KeyConfigured     bool                   `json:"key_configured"`
	CredentialState   config.CredentialState `json:"credential_state,omitempty"`
	OAuthConfigured   bool                   `json:"oauth_configured,omitempty"`
	ConflictReason    string                 `json:"conflict_reason,omitempty"`
	SavedProfile      *profile.Summary       `json:"saved_profile,omitempty"`
	EnvKeyVars        []string               `json:"env_key_vars,omitempty"`
	RegistryConflicts []RegistryConflictItem `json:"registry_conflicts,omitempty"`
	HasBackup         bool                   `json:"has_backup"`
	Presets           []config.PresetItem    `json:"presets,omitempty"`
}

// SummaryItem is one row in the concise read-only device overview.
type SummaryItem struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Status  string `json:"status"`
	Value   string `json:"value"`
	Subtext string `json:"subtext,omitempty"`
}

// InstalledEnvItem represents one currently installed client or runtime/recommended dependency.
type InstalledEnvItem struct {
	ID            string   `json:"id"`
	Category      string   `json:"category"`
	Tier          string   `json:"tier,omitempty"`
	Name          string   `json:"name"`
	Version       string   `json:"version,omitempty"`
	Managed       bool     `json:"managed"`
	Location      string   `json:"location,omitempty"`
	RequiresAdmin bool     `json:"requires_admin,omitempty"`
	UsedBy        []string `json:"used_by,omitempty"`
	CanUninstall  bool     `json:"can_uninstall"`
}

// DeviceSummary is the strictly read-only, secret-free device snapshot shared by CLI and GUI.
type DeviceSummary struct {
	Version           string                     `json:"version"`
	Locale            string                     `json:"locale"`
	Targets           []TargetStatus             `json:"targets"`
	Components        map[string]ComponentStatus `json:"components"`
	InstalledEnv      []InstalledEnvItem         `json:"installed_env,omitempty"`
	CanFullUninstall  bool                       `json:"can_full_uninstall"`
	WorkspaceDir      string                     `json:"workspace_dir,omitempty"`
	CustomWorkspace   bool                       `json:"custom_workspace,omitempty"`
	CoreItems         []SummaryItem              `json:"core_items"`
	AdvancedItems     []detect.CheckItem         `json:"advanced_items"`
	AdvancedWarnCount int                        `json:"advanced_warn_count"`
	AdvancedFailCount int                        `json:"advanced_fail_count"`
	PrimaryFix        string                     `json:"primary_fix,omitempty"`
	OtherFixes        []string                   `json:"other_fixes,omitempty"`
}

// ComponentUpdateInfo holds lightweight remote-only update status for a single installed component.
type ComponentUpdateInfo struct {
	LatestVersion   string `json:"latest_version,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
}

// InstallComponentInfo describes a user-selectable installable component (Target or runtime/recommended tool).
type InstallComponentInfo struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	TargetID     string `json:"target_id,omitempty"`
	DisplayName  string `json:"display_name"`
	Description  string `json:"description"`
	Installed    bool   `json:"installed"`
	Managed      bool   `json:"managed,omitempty"`
	Version      string `json:"version,omitempty"`
	Location     string `json:"location,omitempty"`
	RequiresNode bool   `json:"requires_node"`
}

// ListInstallableComponents returns the ordered list of selectable components along with read-only status.
func (r *Runner) ListInstallableComponents(ctx context.Context) []InstallComponentInfo {
	targetOS := r.resolvedTargetOS(nil)
	st := r.loadStateReadOnlyBestEffort()
	var list []InstallComponentInfo
	for _, a := range r.registry().List() {
		meta := a.Meta()
		if recipe, ok := catalog.GetTargetRecipe(meta.ID); ok && !recipe.SupportsPlatform(targetOS) {
			continue
		}
		var pr ComponentProbeResult
		if spec, ok := catalog.GetComponent(meta.ID); ok && spec.SupportsPlatform(targetOS) {
			pr = r.probeComponentWithState(ctx, spec, targetOS, st, nil, nil)
		} else {
			pr = r.ProbeComponent(ctx, meta.ID)
		}
		list = append(list, InstallComponentInfo{
			ID: meta.ID, Kind: string(meta.Kind), TargetID: meta.ID, DisplayName: meta.DisplayName,
			Description: meta.ShortDesc, Installed: pr.Installed, Managed: pr.Managed,
			Version: pr.Version, Location: pr.Location, RequiresNode: agent.RequiredNodeMinVersion(meta.ID) != "",
		})
	}
	for _, id := range []string{catalog.ComponentGit, catalog.ComponentPwsh, catalog.ComponentWT} {
		spec, ok := catalog.GetComponent(id)
		if !ok || !spec.SupportsPlatform(targetOS) {
			continue
		}
		pr := r.probeComponentWithState(ctx, spec, targetOS, st, nil, nil)
		list = append(list, InstallComponentInfo{
			ID: spec.ID, Kind: string(spec.Role), DisplayName: spec.DisplayName,
			Installed: pr.Installed, Managed: pr.Managed, Version: pr.Version, Location: pr.Location,
		})
	}
	return list
}

// InspectDevice performs a fast, strictly read-only inspection without remote update queries.
func (r *Runner) InspectDevice(ctx context.Context) (*DeviceSummary, error) {
	return r.InspectDeviceWithOptions(ctx, InspectOptions{})
}

func (r *Runner) readConfigSnapshot(home string, writer config.Writer) *agent.ConfigSnapshot {
	snap := &agent.ConfigSnapshot{ConfigDir: home}
	if writer == nil {
		return snap
	}
	snap.ConfigPaths = writer.TargetPaths()
	for _, path := range snap.ConfigPaths {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			snap.ConfigExists = true
			break
		}
	}
	if dir := strings.TrimSpace(writer.BackupDir()); dir != "" {
		info, err := os.Stat(filepath.Join(dir, config.ManifestFile))
		snap.HasBackup = err == nil && !info.IsDir()
	}
	auth, authErr := writer.InspectAuth()
	if authErr == nil {
		snap.CredentialState, snap.OAuthConfigured, snap.ConflictReason = auth.State, auth.OAuthPresent, auth.ConflictReason
		snap.BaseURL, snap.Model, snap.AuthMode, snap.KeyConfigured = auth.BaseURL, auth.Model, auth.AuthMode, auth.KeyConfigured
		snap.OpusModel, snap.SonnetModel, snap.HaikuModel = auth.OpusModel, auth.SonnetModel, auth.HaikuModel
		snap.Configured = auth.State == config.CredOfficialOAuth || auth.State == config.CredAPIKey
		snap.ConfigExists = snap.ConfigExists || auth.OAuthPresent || auth.KeyConfigured
	}
	if live, err := writer.ReadLiveProfile(); err == nil && live != nil && strings.TrimSpace(live.APIKey) != "" && r.UI != nil {
		r.UI.RegisterSecret(live.APIKey)
	}
	if current, err := writer.ReadCurrent(); err == nil && current != nil {
		if strings.TrimSpace(current.APIKey) != "" && r.UI != nil {
			r.UI.RegisterSecret(current.APIKey)
		}
		if authErr != nil {
			snap.Configured = true
			snap.BaseURL = strings.TrimSpace(current.BaseURL)
			snap.Model = strings.TrimSpace(current.Model)
			snap.OpusModel = strings.TrimSpace(current.OpusModel)
			snap.SonnetModel = strings.TrimSpace(current.SonnetModel)
			snap.HaikuModel = strings.TrimSpace(current.HaikuModel)
			snap.AuthMode = current.AuthMode
			snap.KeyConfigured = strings.TrimSpace(current.APIKey) != ""
		}
	}
	return snap
}

func (r *Runner) localRegistryConflicts() []detect.RegistryEnvConflict {
	audit := r.EnvAuditFn
	if r.DetectOpts != nil && r.DetectOpts.EnvAuditFn != nil {
		audit = r.DetectOpts.EnvAuditFn
	}
	if audit != nil {
		return audit(r.AppHome, r.resolvePrimaryDoctorTargetHome(nil)).RegistryEnvConflicts
	}
	return detect.RegistryEnvConflicts()
}

// InspectDeviceWithOptions performs a strictly read-only inspection of the current machine.
func (r *Runner) InspectDeviceWithOptions(ctx context.Context, opts InspectOptions) (*DeviceSummary, error) {
	stState := r.loadStateReadOnlyBestEffort()
	rep := &detect.Report{}
	var targetDets map[string]*agent.DetectResult
	var probes map[string]ComponentProbeResult
	if opts.Diagnostics {
		var err error
		rep, targetDets, probes, _, err = r.CollectDoctorWithProbes(ctx, DoctorOptions{})
		if err != nil {
			return nil, err
		}
	} else {
		if r.DetectOpts != nil && r.DetectOpts.OSOverride != nil {
			rep.OS = *r.DetectOpts.OSOverride
		} else {
			rep.OS = detect.DetectOS()
		}
		rep.EnvAudit.RegistryEnvConflicts = r.localRegistryConflicts()
		probes = r.probeAllComponentsOnce(ctx, rep.OS.GOOS, stState, nil, nil)
	}

	summary := &DeviceSummary{
		Version:    r.Version,
		Locale:     i18n.Current(),
		Components: map[string]ComponentStatus{},
	}
	osName := strings.TrimSpace(rep.OS.Display)
	if osName == "" {
		osName = fmt.Sprintf("%s/%s", rep.OS.GOOS, rep.OS.GOARCH)
	}

	targetOS := rep.OS.GOOS

	for _, spec := range catalog.AllComponents() {
		if !spec.SupportsPlatform(targetOS) {
			continue
		}
		pr := probes[spec.ID]
		cs := ComponentStatus{
			ID: spec.ID, Name: spec.DisplayName, Role: string(spec.Role), Driver: string(spec.Driver),
			Installed: pr.Installed, Managed: pr.Managed, DynamicRemote: spec.DynamicRemoteVer, Version: catalog.NormalizeVersion(pr.Version),
			Location: strings.TrimSpace(pr.Location), PackageFullName: strings.TrimSpace(pr.PackageFullName), BundleVersion: strings.TrimSpace(pr.BundleVersion),
		}
		if !spec.DynamicRemoteVer {
			if pinned := catalog.NormalizeVersion(spec.PinnedVersion); pinned != "" {
				cs.LatestVersion = pinned
				cs.UpdateAvailable = cs.Installed && cs.Version != "" && catalog.IsUpdateAvailable(cs.Version, pinned)
			}
		}
		summary.Components[spec.ID] = cs
	}

	var targetCoreItems []SummaryItem
	coreDupIDs := map[string]struct{}{
		detect.CheckIDOS:   {},
		detect.CheckIDNode: {},
	}
	coreDupNames := map[string]struct{}{
		"操作系统":                 {},
		detect.CheckNameNodeJS: {},
	}

	type configKey struct{ scope, home string }
	snapshots := make(map[configKey]*agent.ConfigSnapshot)
	profiles := make(map[string]*profile.Summary)
	for _, a := range r.registry().List() {
		meta := a.Meta()
		recipe, hasRecipe := catalog.GetTargetRecipe(meta.ID)
		if hasRecipe && !recipe.SupportsPlatform(targetOS) {
			continue
		}

		det := targetDets[meta.ID]
		compSt, hasComp := summary.Components[meta.ID]

		ts := TargetStatus{
			TargetID: meta.ID, Kind: string(meta.Kind), DisplayName: meta.DisplayName, ShortDesc: meta.ShortDesc,
			AuthScope: agent.AuthScope(a), LaunchLabel: i18n.T("打开 ", "Open ") + meta.DisplayName,
			RequiredDeps: []ComponentDepStatus{}, RecommendedDeps: []ComponentDepStatus{},
		}
		if hasRecipe {
			ts.GroupID, ts.GroupName, ts.SharedAuthNote, ts.SupportsDevAuth = recipe.GroupID, recipe.GroupName, recipe.SharedAuthNote, recipe.SupportsDevAuth
			ts.DefaultBaseURL, ts.SupportsAuthMode = recipe.DefaultBaseURL, recipe.SupportsAuthMode
			if ts.ShortDesc == "" {
				ts.ShortDesc = recipe.ShortDesc()
			}
		} else {
			ts.GroupID, ts.GroupName = meta.ID, meta.DisplayName
		}

		if hasComp {
			ts.Installed, ts.Managed, ts.Version, ts.LatestVersion, ts.UpdateAvailable, ts.Location = compSt.Installed, compSt.Managed, compSt.Version, compSt.LatestVersion, compSt.UpdateAvailable, compSt.Location
		} else if det != nil {
			ts.Installed, ts.Managed, ts.Version, ts.Location = det.Installed, det.Managed, det.Version, det.Location
		}

		deps := r.agentRuntimeDeps(a, nil, nil, targetOS, nil)
		writer, writerErr := a.Config(deps)
		if writerErr != nil {
			writer = nil
		}
		var snap *agent.ConfigSnapshot
		if det != nil {
			ts.Configured = det.Configured
			snap = det.ConfigSnapshot
		} else if !opts.Diagnostics {
			home, homeErr := a.ConfigHome(deps)
			if homeErr != nil || home == "" {
				snap = r.readConfigSnapshot("", writer)
			} else {
				key := configKey{ts.AuthScope, home}
				snap = snapshots[key]
				if snap == nil {
					snap = r.readConfigSnapshot(home, writer)
					snapshots[key] = snap
				}
			}
		}
		if snap != nil {
			ts.ConfigDir, ts.ConfigPaths, ts.ConfigExists, ts.HasBackup = snap.ConfigDir, snap.ConfigPaths, snap.ConfigExists, snap.HasBackup
			ts.Configured = ts.Configured || snap.Configured
			ts.BaseURL, ts.Model, ts.AuthMode, ts.KeyConfigured = snap.BaseURL, snap.Model, snap.AuthMode, snap.KeyConfigured
			ts.OpusModel, ts.SonnetModel, ts.HaikuModel = snap.OpusModel, snap.SonnetModel, snap.HaikuModel
			ts.CredentialState, ts.OAuthConfigured, ts.ConflictReason = snap.CredentialState, snap.OAuthConfigured, snap.ConflictReason
		}

		if _, loaded := profiles[ts.AuthScope]; !loaded {
			profiles[ts.AuthScope], _ = profile.LoadSummary(r.AppHome, ts.AuthScope)
		}
		ts.SavedProfile = profiles[ts.AuthScope]
		if writer != nil {
			ts.Presets = writer.PresetItems(targetOS, i18n.Current(), stState.ScopePresetPrefs(ts.AuthScope))
		}

		for _, envVar := range meta.SecretEnvVars {
			if trimmed := strings.TrimSpace(envVar); trimmed != "" && strings.TrimSpace(os.Getenv(trimmed)) != "" {
				ts.EnvKeyVars = append(ts.EnvKeyVars, trimmed)
			}
		}
		ts.RegistryConflicts = FilterRegistryConflicts(rep.EnvAudit.RegistryEnvConflicts, meta.ConflictEnvVars)

		if hasRecipe {
			for _, reqDep := range recipe.RequiredDeps {
				spec, ok := catalog.GetComponent(reqDep.ComponentID)
				if !ok || !spec.SupportsPlatform(targetOS) {
					continue
				}
				c := summary.Components[reqDep.ComponentID]
				ts.RequiredDeps = append(ts.RequiredDeps, ComponentDepStatus{
					ID: reqDep.ComponentID, Name: spec.DisplayName, Installed: c.Installed, Managed: c.Managed,
					Version: c.Version, LatestVersion: c.LatestVersion, UpdateAvailable: c.UpdateAvailable,
					MinVersion: reqDep.MinVersion, MeetsMin: c.Installed && catalog.MeetsMinVersion(c.Version, reqDep.MinVersion), Location: c.Location,
				})
			}
			for _, recDep := range recipe.RecommendedDeps {
				spec, ok := catalog.GetComponent(recDep.ComponentID)
				if !ok || !spec.SupportsPlatform(targetOS) {
					continue
				}
				c := summary.Components[recDep.ComponentID]
				ts.RecommendedDeps = append(ts.RecommendedDeps, ComponentDepStatus{
					ID: recDep.ComponentID, Name: spec.DisplayName, Installed: c.Installed, Managed: c.Managed,
					Version: c.Version, LatestVersion: c.LatestVersion, UpdateAvailable: c.UpdateAvailable,
					MeetsMin: c.Installed, Location: c.Location, Reason: recDep.Reason(),
				})
			}
		}

		ts.EnvState, ts.CanLaunch = evaluateTargetEnvState(ts)
		summary.Targets = append(summary.Targets, ts)

		coreDupIDs["target_cli:"+meta.ID] = struct{}{}
		coreDupIDs["target_app:"+meta.ID] = struct{}{}
		coreDupNames[meta.DisplayName] = struct{}{}
		if !strings.HasSuffix(meta.DisplayName, " CLI") {
			coreDupNames[meta.DisplayName+" CLI"] = struct{}{}
		}
		item := SummaryItem{Key: strings.ReplaceAll(meta.ID, "-", "_"), Label: meta.DisplayName}
		if ts.Installed {
			item.Status = string(ui.StatusOK)
			item.Value = formatInstalledVersion(ts.Version)
			item.Subtext = ts.Location
		} else {
			item.Status = string(ui.StatusMuted)
			item.Value = i18n.T("未安装", "Not installed")
		}
		targetCoreItems = append(targetCoreItems, item)
	}

	osStatus := string(ui.StatusOK)
	osValue := osName
	if rep.OS.GOARCH != "" && !strings.Contains(strings.ToLower(osValue), strings.ToLower(rep.OS.GOARCH)) {
		osValue = fmt.Sprintf("%s (%s)", osValue, rep.OS.GOARCH)
	}
	if !rep.OS.Supported {
		osStatus = string(ui.StatusFail)
	}
	summary.CoreItems = append(summary.CoreItems, SummaryItem{Key: "os", Label: i18n.T("操作系统", "OS"), Status: osStatus, Value: osValue})

	nodeComp := summary.Components[catalog.ComponentNode]
	nodeItem := SummaryItem{Key: "node", Label: "Node.js", Status: string(ui.StatusMuted), Value: i18n.T("未安装", "Not installed"), Subtext: i18n.T("安装 CLI 时会自动补齐便携版", "Portable Node LTS will be installed automatically with the CLI")}
	if nodeComp.Installed {
		nodeItem.Status, nodeItem.Value, nodeItem.Subtext = string(ui.StatusOK), nodeComp.Version, nodeComp.Location
		if !catalog.MeetsMinVersion(nodeComp.Version, "18.0.0") {
			nodeItem.Status = string(ui.StatusWarn)
			nodeItem.Value = i18n.Tf("%s（低于推荐 v18）", "%s (below recommended v18)", nodeComp.Version)
		}
	}
	summary.CoreItems = append(summary.CoreItems, nodeItem)
	summary.CoreItems = append(summary.CoreItems, targetCoreItems...)
	summary.CoreItems = append(summary.CoreItems, buildConfigKeySummaryItem(summary.Targets))

	for _, item := range rep.Items {
		if item.ID != "" {
			if _, dup := coreDupIDs[item.ID]; dup {
				continue
			}
		}
		if _, dup := coreDupNames[strings.TrimSpace(item.Name)]; dup {
			continue
		}
		summary.AdvancedItems = append(summary.AdvancedItems, item)
		switch item.Status {
		case detect.StatusWarn:
			summary.AdvancedWarnCount++
		case detect.StatusFail:
			summary.AdvancedFailCount++
		}
	}
	summary.PrimaryFix, summary.OtherFixes = SelectDoctorFixes(summary.AdvancedItems)

	if opts.CheckUpdates {
		r.populateComponentUpdateStates(ctx, summary, rep)
	}

	summary.InstalledEnv = buildInstalledEnv(summary.Components, summary.Targets)
	summary.CanFullUninstall = computeCanFullUninstall(r.AppHome, stState, summary.Targets, summary.InstalledEnv)
	summary.WorkspaceDir, summary.CustomWorkspace = r.resolveEffectiveWorkspaceDir(stState)
	return summary, nil
}

func (r *Runner) resolveDefaultWorkspaceDir() string {
	if r.BundlePaths != nil && r.BundlePaths.DesktopDirFn != nil {
		if d, err := r.BundlePaths.DesktopDirFn(); err == nil && strings.TrimSpace(d) != "" {
			return filepath.Join(filepath.Clean(strings.TrimSpace(d)), defaultWorkspaceFolderName)
		}
	}
	if r.BundlePaths != nil && r.BundlePaths.UserHomeDirFn != nil {
		if h, err := r.BundlePaths.UserHomeDirFn(); err == nil && strings.TrimSpace(h) != "" {
			return filepath.Join(filepath.Clean(strings.TrimSpace(h)), "Desktop", defaultWorkspaceFolderName)
		}
	}
	if desktop, err := diagbundle.DefaultDesktopDir(); err == nil && strings.TrimSpace(desktop) != "" {
		if info, statErr := os.Stat(desktop); statErr == nil && info.IsDir() {
			return filepath.Join(filepath.Clean(desktop), defaultWorkspaceFolderName)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		desktop := filepath.Join(filepath.Clean(home), "Desktop")
		if info, statErr := os.Stat(desktop); statErr == nil && info.IsDir() {
			return filepath.Join(desktop, defaultWorkspaceFolderName)
		}
		return filepath.Join(filepath.Clean(home), defaultWorkspaceFolderName)
	}
	return ""
}

func (r *Runner) resolveEffectiveWorkspaceDir(st *state.State) (string, bool) {
	if st != nil {
		if custom := strings.TrimSpace(st.WorkspaceDir); custom != "" {
			if info, err := os.Stat(custom); err == nil && info.IsDir() {
				return filepath.Clean(custom), true
			}
		}
	}
	return r.resolveDefaultWorkspaceDir(), false
}

func evaluateTargetEnvState(ts TargetStatus) (string, bool) {
	reqEvals := make([]catalog.RequiredDepEval, 0, len(ts.RequiredDeps))
	for _, d := range ts.RequiredDeps {
		reqEvals = append(reqEvals, catalog.RequiredDepEval{
			ComponentEval: catalog.ComponentEval{Installed: d.Installed, Version: d.Version, UpdateAvailable: d.Managed && d.UpdateAvailable},
			MinVersion:    d.MinVersion,
		})
	}
	return catalog.ComputeTargetEnvState(catalog.TargetEvalInput{
		Main:         catalog.ComponentEval{Installed: ts.Installed, Version: ts.Version, UpdateAvailable: ts.UpdateAvailable},
		RequiredDeps: reqEvals,
	})
}

// CheckComponentUpdatesOnly concurrently queries remote versions for all installed components within 4s.
func (r *Runner) CheckComponentUpdatesOnly(ctx context.Context) map[string]ComponentUpdateInfo {
	checkCtx, cancel := context.WithTimeout(ctx, inspectUpdateCheckTimeout)
	defer cancel()
	targetOS := r.resolvedTargetOS(nil)
	probes := r.probeAllComponentsOnce(checkCtx, targetOS, r.loadStateReadOnlyBestEffort(), nil, nil)
	return r.fetchComponentUpdatesConcurrent(checkCtx, probes, targetOS, nil)
}

func (r *Runner) populateComponentUpdateStates(ctx context.Context, summary *DeviceSummary, rep *detect.Report) {
	if summary == nil || len(summary.Components) == 0 {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, inspectUpdateCheckTimeout)
	defer cancel()

	probes := make(map[string]ComponentProbeResult, len(summary.Components))
	for id, c := range summary.Components {
		probes[id] = ComponentProbeResult{
			ID: c.ID, Installed: c.Installed, Managed: c.Managed,
			Version: c.Version, Location: c.Location,
			PackageFullName: c.PackageFullName, BundleVersion: c.BundleVersion,
		}
	}
	updates := r.fetchComponentUpdatesConcurrent(checkCtx, probes, r.resolvedTargetOS(rep), rep)
	ApplyComponentUpdates(summary, updates)
}

func compareComponentToLatest(c ComponentStatus, latestVer string) (int, bool) {
	rem, okRem := catalog.ParseVersion(latestVer)
	if !okRem {
		return 0, false
	}
	remIsBundle := rem.Parts[0] >= 2000
	cand := c.Version
	if remIsBundle && strings.TrimSpace(c.BundleVersion) != "" {
		cand = c.BundleVersion
	}
	cur, okCur := catalog.ParseVersion(cand)
	if !okCur || (cur.Parts[0] >= 2000) != remIsBundle || (!cur.IsPrerelease() && rem.IsPrerelease()) {
		return 0, false
	}
	return cur.Compare(rem), true
}

// ApplyComponentUpdates merges remote update info into summary using same-scale version
// comparison, unidirectional update-flag clamping, and authoritative confirmed_latest calculation.
func ApplyComponentUpdates(summary *DeviceSummary, updates map[string]ComponentUpdateInfo) {
	if summary == nil || len(summary.Components) == 0 || len(updates) == 0 {
		return
	}
	for id, upd := range updates {
		c, ok := summary.Components[id]
		if !ok {
			continue
		}
		if upd.LatestVersion != "" {
			c.LatestVersion = upd.LatestVersion
		}
		avail := c.Installed && upd.UpdateAvailable
		cmp, cmpOK := compareComponentToLatest(c, c.LatestVersion)
		if avail && cmpOK && cmp >= 0 {
			avail = false
		}
		c.UpdateAvailable = avail
		c.ConfirmedLatest = c.Installed && c.DynamicRemote && !c.UpdateAvailable && c.LatestVersion != "" && cmpOK && cmp >= 0
		summary.Components[id] = c
	}

	for i := range summary.Targets {
		ts := &summary.Targets[i]
		if c, ok := summary.Components[ts.TargetID]; ok {
			ts.LatestVersion, ts.UpdateAvailable, ts.ConfirmedLatest = c.LatestVersion, c.UpdateAvailable, c.ConfirmedLatest
		}
		syncDeps := func(deps []ComponentDepStatus) {
			for di := range deps {
				if c, ok := summary.Components[deps[di].ID]; ok {
					deps[di].LatestVersion, deps[di].UpdateAvailable, deps[di].ConfirmedLatest = c.LatestVersion, c.UpdateAvailable, c.ConfirmedLatest
				}
			}
		}
		syncDeps(ts.RequiredDeps)
		syncDeps(ts.RecommendedDeps)
		ts.EnvState, ts.CanLaunch = evaluateTargetEnvState(*ts)
	}
}

func (r *Runner) fetchComponentUpdatesConcurrent(ctx context.Context, probes map[string]ComponentProbeResult, targetOS string, rep *detect.Report) map[string]ComponentUpdateInfo {
	out := map[string]ComponentUpdateInfo{}
	type checkTask struct {
		spec  catalog.ComponentSpec
		probe ComponentProbeResult
	}
	var tasks []checkTask
	for _, spec := range catalog.AllComponents() {
		pr, ok := probes[spec.ID]
		if !spec.SupportsPlatform(targetOS) || !ok {
			continue
		}
		if !spec.DynamicRemoteVer {
			if spec.PinnedVersion != "" {
				out[spec.ID] = ComponentUpdateInfo{LatestVersion: spec.PinnedVersion, UpdateAvailable: pr.Installed && catalog.IsUpdateAvailable(pr.Version, spec.PinnedVersion)}
			}
			continue
		}
		tasks = append(tasks, checkTask{spec: spec, probe: pr})
	}
	if len(tasks) == 0 {
		return out
	}
	proxyCfg := r.resolveProxy(ctx)
	if rep != nil && rep.Proxy.Mode != "" {
		proxyCfg = rep.Proxy
	}
	client := r.httpClientFor(inspectUpdateCheckTimeout, proxyCfg)
	registries := r.resolvedNpmRegistries(ctx, client, proxyCfg)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, tk := range tasks {
		wg.Add(1)
		go func(t checkTask) {
			defer wg.Done()
			if remoteVer, avail := r.fetchRemoteComponentUpdate(ctx, t.spec, t.probe, client, registries, targetOS); remoteVer != "" {
				mu.Lock()
				out[t.spec.ID] = ComponentUpdateInfo{LatestVersion: remoteVer, UpdateAvailable: avail}
				mu.Unlock()
			}
		}(tk)
	}
	wg.Wait()
	return out
}

func (r *Runner) fetchRemoteComponentUpdate(
	ctx context.Context,
	spec catalog.ComponentSpec,
	pr ComponentProbeResult,
	client *http.Client,
	registries []string,
	targetOS string,
) (string, bool) {
	switch spec.Driver {
	case catalog.DriverNpm:
		if strings.TrimSpace(spec.NpmPackage) == "" {
			return "", false
		}
		remoteVer, _, err := install.FetchLatestNpmVersion(ctx, client, registries, spec.NpmPackage)
		if err != nil {
			return "", false
		}
		remoteVer = catalog.NormalizeVersion(remoteVer)
		return remoteVer, pr.Installed && catalog.IsUpdateAvailable(pr.Version, remoteVer)
	case catalog.DriverAntigravity:
		agyCtx, cancel := context.WithTimeout(ctx, inspectUpdateCheckTimeout)
		defer cancel()
		m, err := install.FetchAntigravityManifest(agyCtx, client, "", targetOS, r.resolvedTargetArch(), install.DetectLinuxMusl())
		if err != nil || m == nil || m.Version == "" {
			return "", false
		}
		return m.Version, pr.Installed && catalog.IsUpdateAvailable(pr.Version, m.Version)
	case catalog.DriverMSStore:
		ver, avail := r.fetchStoreComponentUpdate(ctx, spec, pr, client, targetOS)
		return ver, pr.Installed && avail
	case catalog.DriverPortableZip:
		if spec.ID == catalog.ComponentNode {
			nodeCtx, cancel := context.WithTimeout(ctx, inspectUpdateCheckTimeout)
			defer cancel()
			if ver, err := install.FetchLatestNodeLTSVersion(nodeCtx, client, r.NodeMirrorBase, spec.Mirrors, targetOS, r.resolvedTargetArch()); err == nil && ver != "" {
				return ver, pr.Installed && catalog.IsUpdateAvailable(pr.Version, ver)
			}
			return "", false
		}
	}
	pinned := catalog.NormalizeVersion(spec.PinnedVersion)
	return pinned, pr.Installed && catalog.IsUpdateAvailable(pr.Version, pinned)
}

func formatInstalledVersion(ver string) string {
	trimmed := strings.TrimSpace(ver)
	if trimmed == "" {
		return i18n.T("已安装", "Installed")
	}
	return i18n.T("已安装 ", "Installed ") + trimmed
}

func buildConfigKeySummaryItem(targets []TargetStatus) SummaryItem {
	item := SummaryItem{Key: "config_key", Label: i18n.T("配置与密钥", "Config & API Key")}
	var readyParts, partialParts, subParts []string
	seenScope := map[string]struct{}{}

	for _, tg := range targets {
		scope := tg.AuthScope
		if scope == "" {
			scope = tg.TargetID
		}
		if _, dup := seenScope[scope]; dup {
			continue
		}
		seenScope[scope] = struct{}{}

		short := strings.TrimSpace(tg.GroupName)
		if short == "" {
			short = strings.TrimSpace(strings.TrimSuffix(tg.DisplayName, " CLI"))
		}
		switch {
		case tg.CredentialState == config.CredConflict:
			partialParts = append(partialParts, short+i18n.T(" 凭证冲突", " Auth Conflict"))
		case tg.CredentialState == config.CredOfficialOAuth || (tg.Configured && tg.OAuthConfigured && !tg.KeyConfigured):
			readyParts = append(readyParts, short+i18n.T(" 已就绪（官方登录）", " Ready (Official Login)"))
			subParts = append(subParts, short+i18n.T(" 官方账号 OAuth", " Official OAuth"))
		case tg.Configured && tg.KeyConfigured:
			readyParts = append(readyParts, short+i18n.T(" 已就绪", " Ready"))
			desc := short
			if tg.Model != "" {
				desc += " " + tg.Model
			}
			if tg.BaseURL != "" {
				desc += " @ " + tg.BaseURL
			}
			subParts = append(subParts, desc)
		case tg.BaseURL != "" || tg.KeyConfigured || len(tg.EnvKeyVars) > 0:
			if len(tg.EnvKeyVars) > 0 && !tg.ConfigExists && tg.BaseURL == "" && !tg.KeyConfigured {
				partialParts = append(partialParts, short+i18n.T(" 仅环境变量(", " env only (")+strings.Join(tg.EnvKeyVars, ",")+")")
			} else {
				partialParts = append(partialParts, short+i18n.T(" 配置不完整", " incomplete"))
			}
		}
	}

	switch {
	case len(readyParts) > 0 && len(partialParts) == 0:
		item.Status, item.Value = string(ui.StatusOK), strings.Join(readyParts, " · ")
	case len(readyParts) > 0 && len(partialParts) > 0:
		item.Status, item.Value = string(ui.StatusWarn), strings.Join(append(readyParts, partialParts...), " · ")
	case len(partialParts) > 0:
		item.Status, item.Value = string(ui.StatusWarn), strings.Join(partialParts, " · ")
	default:
		item.Status, item.Value = string(ui.StatusMuted), i18n.T("未配置（无本地配置与密钥）", "Not configured (no local config or API key)")
	}
	if len(subParts) > 0 {
		item.Subtext = strings.Join(subParts, " | ")
	}
	return item
}

// RenderDeviceSummary renders the concise read-only device card in the CLI.
func (r *Runner) RenderDeviceSummary(summary *DeviceSummary, showAdvanced bool) {
	if summary == nil || r.UI == nil {
		return
	}
	var rows []ui.CardRow
	appendCore := func(key string) {
		for _, it := range summary.CoreItems {
			if it.Key == key {
				rows = append(rows, ui.CardRow{Label: it.Label, Value: it.Value, Status: ui.StatusKind(it.Status), Subtext: it.Subtext})
				return
			}
		}
	}
	appendCore("os")
	for _, tg := range summary.Targets {
		rows = append(rows, buildTargetSummaryCardRow(tg, r.UI.RichStyle()))
	}
	appendCore("config_key")

	r.UI.CardStart(i18n.T("设备环境检测（纯只读）", "Device Environment (Read-Only)"))
	seenScope := map[string]struct{}{}
	for _, tg := range summary.Targets {
		scope := tg.AuthScope
		if scope == "" {
			scope = tg.TargetID
		}
		if _, dup := seenScope[scope]; !dup {
			seenScope[scope] = struct{}{}
			rows = append(rows, buildTargetAuthRow(tg))
		}
	}
	r.UI.CardRows(rows)
	r.UI.CardEnd()

	seenConflict := map[string]struct{}{}
	for _, tg := range summary.Targets {
		if _, dup := seenConflict[tg.AuthScope]; dup {
			continue
		}
		seenConflict[tg.AuthScope] = struct{}{}
		if names, cmds, adminHint := FormatRegistryConflicts(tg.RegistryConflicts); len(names) > 0 {
			label := tg.GroupName
			if label == "" {
				label = tg.DisplayName
			}
			r.UI.Warn(i18n.Tf("%s 检测到注册表冲突变量（%s），手动清理%s：%s", "%s registry env conflicts (%s); remove manually%s: %s", label, names, adminHint, cmds))
		}
	}

	if !showAdvanced {
		switch {
		case summary.AdvancedFailCount > 0:
			r.UI.Fail(i18n.Tf("高级详情中有 %d 项异常、%d 项提醒（如权限/网络/系统安全），输入 d 可展开查看。", "Advanced details: %d failed, %d warnings (permissions/network/security). Press d to expand.", summary.AdvancedFailCount, summary.AdvancedWarnCount))
		case summary.AdvancedWarnCount > 0:
			r.UI.Warn(i18n.Tf("高级详情中有 %d 项提醒（如磁盘/代理/系统策略），输入 d 可展开查看。", "Advanced details: %d warnings (disk/proxy/policy). Press d to expand.", summary.AdvancedWarnCount))
		case len(summary.AdvancedItems) > 0:
			r.UI.Muted(i18n.Tf("高级详情（网络镜像、磁盘、权限、系统安全等 %d 项）全部正常，输入 d 可展开查看。", "Advanced details (%d checks: mirror, disk, permissions, security) all passed. Press d to expand.", len(summary.AdvancedItems)))
		}
		return
	}

	r.UI.CardStart(i18n.T("高级检测详情", "Advanced Diagnostics"))
	advRows := make([]ui.CardRow, 0, len(summary.AdvancedItems))
	for _, it := range summary.AdvancedItems {
		st := ui.StatusOK
		if it.Status == detect.StatusWarn {
			st = ui.StatusWarn
		} else if it.Status == detect.StatusFail {
			st = ui.StatusFail
		}
		advRows = append(advRows, ui.CardRow{Label: it.Name, Value: it.Detail, Status: st})
	}
	r.UI.CardRows(advRows)
	r.UI.CardEnd()

	if summary.PrimaryFix != "" {
		r.UI.Warn(i18n.T("主要建议：", "Primary fix: ") + summary.PrimaryFix)
		for _, fix := range summary.OtherFixes {
			r.UI.Muted("  • " + fix)
		}
	}
}

// FilterRegistryConflicts filters Windows registry env conflicts matching conflictVars.
func FilterRegistryConflicts(conflicts []detect.RegistryEnvConflict, conflictVars []string) []RegistryConflictItem {
	var out []RegistryConflictItem
	for _, c := range conflicts {
		if !slices.ContainsFunc(conflictVars, func(v string) bool { return strings.EqualFold(strings.TrimSpace(v), strings.TrimSpace(c.Name)) }) {
			continue
		}
		scope, keyPath := strings.ToUpper(strings.TrimSpace(c.Scope)), `HKCU\Environment`
		if scope == "HKLM" {
			keyPath = `HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\Environment`
		}
		out = append(out, RegistryConflictItem{Scope: scope, Name: c.Name, DeleteCmd: fmt.Sprintf(`reg delete "%s" /v %s /f`, keyPath, c.Name)})
	}
	return out
}

// FormatRegistryConflicts formats registry env conflicts and manual delete commands for user display.
func FormatRegistryConflicts(items []RegistryConflictItem) (namesStr, cmdsStr, adminHint string) {
	if len(items) == 0 {
		return "", "", ""
	}
	names, cmds := make([]string, len(items)), make([]string, len(items))
	hasHKLM := false
	for i, c := range items {
		names[i], cmds[i] = c.Scope+`\`+c.Name, c.DeleteCmd
		if strings.EqualFold(c.Scope, "HKLM") {
			hasHKLM = true
		}
	}
	if hasHKLM {
		adminHint = i18n.T("（含 HKLM 系统变量，需以管理员身份运行终端）", " (includes HKLM system vars; run terminal as Administrator)")
	}
	if len(cmds) == 1 {
		return strings.Join(names, ", "), cmds[0], adminHint
	}
	return strings.Join(names, ", "), "\n  " + strings.Join(cmds, "\n  "), adminHint
}

func buildTargetAuthRow(tg TargetStatus) ui.CardRow {
	auth, st := i18n.T("未配置", "Unconfigured"), ui.StatusMuted
	switch tg.CredentialState {
	case config.CredOfficialOAuth:
		auth, st = i18n.T("官方 OAuth", "Official OAuth"), ui.StatusOK
	case config.CredAPIKey:
		auth, st = i18n.T("API Key", "API Key"), ui.StatusOK
	case config.CredConflict:
		auth, st = i18n.T("双凭证冲突", "Auth Conflict"), ui.StatusWarn
	}
	if len(tg.RegistryConflicts) > 0 && st != ui.StatusFail {
		st = ui.StatusWarn
	}
	label := tg.GroupName
	if label == "" {
		label = tg.DisplayName
	}
	return ui.CardRow{Label: label + i18n.T(" 认证状态", " Auth"), Value: auth, Status: st, Subtext: tg.ConflictReason}
}

func buildTargetSummaryCardRow(tg TargetStatus, rich bool) ui.CardRow {
	val, st := i18n.T("未安装", "Not installed"), ui.StatusMuted
	if tg.Installed {
		ver := strings.TrimSpace(tg.Version)
		baseLabel := i18n.T("已安装", "Installed")
		if ver != "" {
			baseLabel = ver + i18n.T(" [已安装]", " [Installed]")
		}
		switch {
		case tg.EnvState == EnvStateOutdated && tg.UpdateAvailable && tg.LatestVersion != "":
			if ver != "" {
				val = i18n.Tf("%s  ↑ 可更新至 %s", "%s  ↑ Update to %s", ver, tg.LatestVersion)
			} else {
				val = i18n.Tf("已安装  ↑ 可更新至 %s", "Installed  ↑ Update to %s", tg.LatestVersion)
			}
			st = ui.StatusWarn
		case tg.EnvState == EnvStateOutdated:
			val, st = baseLabel+i18n.T("（运行依赖可更新）", " (dependency update available)"), ui.StatusWarn
		case tg.EnvState == EnvStateMissing:
			val, st = baseLabel+i18n.T("（缺少必需运行依赖）", " (missing required dependency)"), ui.StatusWarn
		default:
			val, st = baseLabel, ui.StatusOK
		}
	}
	return ui.CardRow{Label: tg.DisplayName, Value: val, Status: st, Subtext: FormatTargetDepsSummary(tg.RequiredDeps, rich)}
}

// FormatTargetDepsSummary formats a target's required dependency statuses for CLI display.
func FormatTargetDepsSummary(deps []ComponentDepStatus, rich bool) string {
	if len(deps) == 0 {
		return i18n.T("运行依赖：免额外依赖", "Dependencies: none required")
	}
	parts := make([]string, 0, len(deps))
	for _, d := range deps {
		icon := i18n.T("[未装]", "[Missing]")
		if rich {
			icon = "○"
		}
		if d.MeetsMin && !d.UpdateAvailable {
			icon = i18n.T("[就绪]", "[Ready]")
			if rich {
				icon = "✓"
			}
		} else if d.Installed {
			icon = i18n.T("[可升]", "[Update]")
			if rich {
				icon = "⚠"
			}
		}
		detail := strings.TrimSpace(d.Version)
		if detail == "" {
			if d.Installed {
				detail = i18n.T("已就绪", "Ready")
			} else {
				detail = i18n.T("未安装", "Not installed")
			}
		}
		parts = append(parts, fmt.Sprintf("%s %s %s", icon, d.Name, detail))
	}
	return i18n.T("运行依赖：", "Dependencies: ") + strings.Join(parts, " · ")
}

// ComputeRuntimeUsage evaluates a runtime's dependency tier and which installed targets currently use it.
func ComputeRuntimeUsage(rtID string, targets []TargetStatus) (usedBy []string, tier string) {
	tier = EnvTierRecommended
	for _, rec := range catalog.AllTargetRecipes() {
		if slices.ContainsFunc(rec.RequiredDeps, func(req catalog.DepRequirement) bool { return req.ComponentID == rtID }) {
			tier = EnvTierRequired
			break
		}
	}
	if tier == EnvTierRequired {
		for _, tg := range targets {
			if !tg.Installed {
				continue
			}
			if rec, ok := catalog.GetTargetRecipe(tg.TargetID); ok &&
				slices.ContainsFunc(rec.RequiredDeps, func(req catalog.DepRequirement) bool { return req.ComponentID == rtID }) &&
				!slices.Contains(usedBy, tg.DisplayName) {
				usedBy = append(usedBy, tg.DisplayName)
			}
		}
	}
	return usedBy, tier
}

func buildInstalledEnv(components map[string]ComponentStatus, targets []TargetStatus) []InstalledEnvItem {
	var clients, deps []InstalledEnvItem
	for _, tg := range targets {
		if !tg.Installed {
			continue
		}
		loc, driver := strings.TrimSpace(tg.Location), ""
		if spec, ok := catalog.GetComponent(tg.TargetID); ok {
			driver = string(spec.Driver)
		}
		clients = append(clients, InstalledEnvItem{
			ID: tg.TargetID, Category: EnvCategoryClient, Name: tg.DisplayName,
			Version: strings.TrimSpace(tg.Version), Managed: tg.Managed, Location: loc,
			RequiresAdmin: !tg.Managed && install.ExternalUninstallNeedsAdmin(tg.TargetID, driver, loc),
			CanUninstall:  true,
		})
	}
	for _, spec := range catalog.AllComponents() {
		c, ok := components[spec.ID]
		if spec.Role != catalog.RoleRuntime || !ok || !c.Installed {
			continue
		}
		loc := strings.TrimSpace(c.Location)
		usedBy, tier := ComputeRuntimeUsage(spec.ID, targets)
		deps = append(deps, InstalledEnvItem{
			ID: spec.ID, Category: EnvCategoryDependency, Tier: tier, Name: spec.DisplayName,
			Version: strings.TrimSpace(c.Version), Managed: c.Managed, Location: loc,
			RequiresAdmin: !c.Managed && install.ExternalUninstallNeedsAdmin(spec.ID, string(spec.Driver), loc),
			UsedBy:        usedBy, CanUninstall: true,
		})
	}
	return append(clients, deps...)
}

func computeCanFullUninstall(appHome string, st *state.State, targets []TargetStatus, installed []InstalledEnvItem) bool {
	if slices.ContainsFunc(installed, func(it InstalledEnvItem) bool { return it.Managed }) ||
		slices.ContainsFunc(targets, func(tg TargetStatus) bool { return tg.HasBackup }) {
		return true
	}
	if st != nil && (len(st.Targets) > 0 || len(st.Runtimes) > 0 || strings.TrimSpace(st.SelfBinDir) != "" || len(st.SelfPathEntries) > 0) {
		return true
	}
	if home := strings.TrimSpace(appHome); home != "" {
		if _, err := os.Stat(filepath.Join(home, "state.json")); err == nil {
			return true
		}
		if info, err := os.Stat(filepath.Join(home, "bin")); err == nil && info.IsDir() {
			return true
		}
		return profile.HasAny(home)
	}
	return false
}

func (r *Runner) registry() *agent.Registry {
	if r.Registry != nil {
		return r.Registry
	}
	return agent.NewRegistry()
}

func (r *Runner) resolvedTargetOS(rep *detect.Report) string {
	if rep != nil && strings.TrimSpace(rep.OS.GOOS) != "" {
		return strings.TrimSpace(rep.OS.GOOS)
	}
	if r.DetectOpts != nil && r.DetectOpts.OSOverride != nil && strings.TrimSpace(r.DetectOpts.OSOverride.GOOS) != "" {
		return strings.TrimSpace(r.DetectOpts.OSOverride.GOOS)
	}
	return runtime.GOOS
}
func (r *Runner) resolvedTargetArch() string {
	if r.DetectOpts != nil && r.DetectOpts.OSOverride != nil && strings.TrimSpace(r.DetectOpts.OSOverride.GOARCH) != "" {
		return strings.TrimSpace(r.DetectOpts.OSOverride.GOARCH)
	}
	return runtime.GOARCH
}

func (r *Runner) resolveProxy(ctx context.Context) netutil.ProxyConfig {
	return netutil.ResolveOrOverride(ctx, r.ProxyOverride)
}
func (r *Runner) httpClientFor(timeout time.Duration, proxyCfg netutil.ProxyConfig) *http.Client {
	return netutil.ClientOrDefault(r.HTTPClient, timeout, proxyCfg)
}

func (r *Runner) resolvedNpmRegistries(ctx context.Context, client *http.Client, proxyCfg netutil.ProxyConfig) []string {
	if explicit := strings.TrimSpace(r.NpmRegistry); explicit != "" {
		return []string{explicit}
	}
	return netutil.RankMirrors(ctx, client, install.DefaultNpmRegistries, nil, netutil.RankOptions{
		CacheKey: proxyCfg.CacheKey(),
	})
}

func (r *Runner) agentRuntimeDeps(a agent.Adapter, httpClient *http.Client, proxyCfg *netutil.ProxyConfig, targetOS string, dOpts *detect.Options) agent.RuntimeDeps {
	if strings.TrimSpace(targetOS) == "" {
		targetOS = r.resolvedTargetOS(nil)
	}
	lookupEnv := r.LookupEnvFn
	if lookupEnv == nil {
		lookupEnv = detect.LookupEffectiveEnv
	}
	userStore, machineStore := r.PathStore, r.MachinePathStore
	if userStore == nil {
		userStore = install.DefaultUserPathStore()
	}
	if machineStore == nil {
		machineStore = install.DefaultMachinePathStore()
	}
	deps := agent.RuntimeDeps{
		AppHome: r.AppHome, NpmRegistry: r.NpmRegistry, TargetOS: targetOS, TargetArch: r.resolvedTargetArch(),
		HTTPClient: httpClient, ProxyConfig: proxyCfg, PathStore: userStore, MachinePathStore: machineStore,
		Runner: r.CmdRunner, LookupEnv: lookupEnv,
	}
	agent.AttachConfigOverrides(&deps, r.registry(), a, r.AgentHomes, r.AgentHomeRoot, r.ConfigWriterFn)
	if dOpts != nil {
		deps.LookToolFn = dOpts.LookToolFn
	}
	return deps
}
