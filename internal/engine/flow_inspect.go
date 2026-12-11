package engine

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/install/msstore"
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

	inspectUpdateCheckTimeout = 4 * time.Second
)

// InspectOptions configures read-only device inspection behavior.
type InspectOptions struct {
	// CheckUpdates enables a bounded (4s), silent-fallback concurrent check for newer
	// remote versions of installed components.
	CheckUpdates bool
}

// ComponentStatus is the top-level read-only snapshot of a GlobalCatalog component.
type ComponentStatus struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Role            string `json:"role"`
	Driver          string `json:"driver"`
	Installed       bool   `json:"installed"`
	Managed         bool   `json:"managed"`
	Version         string `json:"version,omitempty"`
	LatestVersion   string `json:"latest_version,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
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
	Kind              string                 `json:"kind"` // "cli" or "app"
	DisplayName       string                 `json:"display_name"`
	ShortDesc         string                 `json:"short_desc"`
	AuthScope         string                 `json:"auth_scope"`
	SharedAuthNote    bool                   `json:"shared_auth_note,omitempty"`
	SupportsDevAuth   bool                   `json:"supports_dev_auth,omitempty"`
	LaunchLabel       string                 `json:"launch_label"`
	Installed         bool                   `json:"installed"`
	Managed           bool                   `json:"managed"`
	Version           string                 `json:"version,omitempty"`
	LatestVersion     string                 `json:"latest_version,omitempty"`
	UpdateAvailable   bool                   `json:"update_available"`
	EnvState          string                 `json:"env_state"` // "missing", "outdated", or "latest"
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
	KeyConfigured     bool                   `json:"key_configured"`
	CredentialState   config.CredentialState `json:"credential_state,omitempty"`
	OAuthConfigured   bool                   `json:"oauth_configured,omitempty"`
	ConflictReason    string                 `json:"conflict_reason,omitempty"`
	SavedProfile      *profile.Summary       `json:"saved_profile,omitempty"`
	EnvKeyVars        []string               `json:"env_key_vars,omitempty"`
	RegistryConflicts []RegistryConflictItem `json:"registry_conflicts,omitempty"`
	HasBackup         bool                   `json:"has_backup"`
}

// SummaryItem is one row in the concise read-only device overview.
type SummaryItem struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Status  string `json:"status"` // ok, warn, fail, muted
	Value   string `json:"value"`
	Subtext string `json:"subtext,omitempty"`
}

// InstalledEnvItem represents one currently installed client or runtime/recommended dependency
// on the machine, including ownership and safe per-component uninstall eligibility.
type InstalledEnvItem struct {
	ID           string   `json:"id"`
	Category     string   `json:"category"`       // "client" or "dependency"
	Tier         string   `json:"tier,omitempty"` // "", "required", or "recommended"
	Name         string   `json:"name"`
	Version      string   `json:"version,omitempty"`
	Managed      bool     `json:"managed"`
	UsedBy       []string `json:"used_by,omitempty"`
	CanUninstall bool     `json:"can_uninstall"`
	BlockReason  string   `json:"block_reason,omitempty"`
}

// DeviceSummary is the strictly read-only, secret-free device snapshot shared by
// both the CLI modular menu and the lightweight GUI workbench.
type DeviceSummary struct {
	Version           string                     `json:"version"`
	Locale            string                     `json:"locale"`
	Targets           []TargetStatus             `json:"targets"`
	Components        map[string]ComponentStatus `json:"components"`
	InstalledEnv      []InstalledEnvItem         `json:"installed_env,omitempty"`
	CanFullUninstall  bool                       `json:"can_full_uninstall"`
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

// InspectDevice performs a fast, strictly read-only inspection of the current machine
// without querying remote package registries for updates.
func (e *Engine) InspectDevice(ctx context.Context) (*DeviceSummary, error) {
	return e.InspectDeviceWithOptions(ctx, InspectOptions{})
}

// InspectDeviceWithOptions performs a strictly read-only inspection of the current machine:
// OS, GlobalCatalog components, platform-filtered flat Targets, strict 3-state Card 1 env_state,
// existing configuration files, key presence (never plaintext), optional bounded update checks,
// and collapsible advanced diagnostics.
func (e *Engine) InspectDeviceWithOptions(ctx context.Context, opts InspectOptions) (*DeviceSummary, error) {
	rep, targetDets, _, err := e.collectDoctor(ctx, DoctorOptions{})
	if err != nil {
		return nil, err
	}

	summary := &DeviceSummary{
		Version:    e.Version,
		Locale:     i18n.Current(),
		Components: map[string]ComponentStatus{},
	}
	osName := strings.TrimSpace(rep.OS.Display)
	if osName == "" {
		osName = fmt.Sprintf("%s/%s", rep.OS.GOOS, rep.OS.GOARCH)
	}

	targetOS := rep.OS.GOOS
	stState := e.loadStateReadOnlyBestEffort()

	// 1. Probe all GlobalCatalog components supported on targetOS.
	for _, spec := range catalog.AllComponents() {
		if !spec.SupportsPlatform(targetOS) {
			continue
		}
		var pr ComponentProbeResult
		if det, ok := targetDets[spec.ID]; ok && det != nil && e.ProbeComponentFn == nil {
			pr = ComponentProbeResult{
				ID:        spec.ID,
				Installed: det.Installed,
				Managed:   det.Managed,
				Version:   det.Version,
				Location:  det.Location,
			}
			if spec.Driver == catalog.DriverMSStore {
				pr.Managed = isStoreComponentManaged(spec.ID, stState)
				if inner, ok := extractStorePackageInner(det.Location); ok {
					pr.PackageFullName = inner
				}
			}
		} else {
			pr = e.probeComponentWithState(ctx, spec, targetOS, stState, rep)
		}

		cs := ComponentStatus{
			ID:              spec.ID,
			Name:            spec.DisplayName,
			Role:            string(spec.Role),
			Driver:          string(spec.Driver),
			Installed:       pr.Installed,
			Managed:         pr.Managed,
			Version:         strings.TrimSpace(pr.Version),
			Location:        strings.TrimSpace(pr.Location),
			PackageFullName: strings.TrimSpace(pr.PackageFullName),
			BundleVersion:   strings.TrimSpace(pr.BundleVersion),
		}
		// Immediately populate pinned LatestVersion + UpdateAvailable for pinned components (node baseline, git, pwsh)
		// without any network request so Card 1 renders offline-first.
		if pinned := strings.TrimSpace(spec.PinnedVersion); pinned != "" {
			cs.LatestVersion = pinned
			if cs.Installed && cs.Version != "" {
				cs.UpdateAvailable = catalog.IsUpdateAvailable(cs.Version, pinned)
			}
		}
		summary.Components[spec.ID] = cs
	}

	// 2. Build flat Targets filtered by targetOS, in deterministic registry/recipe order.
	var targetCoreItems []SummaryItem
	coreDupIDs := map[string]struct{}{
		detect.CheckIDOS:   {},
		detect.CheckIDNode: {},
	}
	coreDupNames := map[string]struct{}{
		"操作系统":                 {},
		detect.CheckNameNodeJS: {},
	}

	for _, a := range e.registry().List() {
		meta := a.Meta()
		recipe, hasRecipe := catalog.GetTargetRecipe(meta.ID)
		if hasRecipe && !recipe.SupportsPlatform(targetOS) {
			continue
		}

		det := targetDets[meta.ID]
		compSt, hasComp := summary.Components[meta.ID]

		ts := TargetStatus{
			TargetID:        meta.ID,
			Kind:            string(meta.Kind),
			DisplayName:     meta.DisplayName,
			ShortDesc:       meta.ShortDesc,
			AuthScope:       authScopeForAdapter(a),
			LaunchLabel:     i18n.T("打开 ", "Open ") + meta.DisplayName,
			RequiredDeps:    []ComponentDepStatus{},
			RecommendedDeps: []ComponentDepStatus{},
		}
		if hasRecipe {
			ts.GroupID = recipe.GroupID
			ts.GroupName = recipe.GroupName
			ts.SharedAuthNote = recipe.SharedAuthNote
			ts.SupportsDevAuth = recipe.SupportsDevAuth
			if ts.ShortDesc == "" {
				ts.ShortDesc = recipe.ShortDesc()
			}
		} else {
			ts.GroupID = meta.ID
			ts.GroupName = meta.DisplayName
		}

		if hasComp {
			ts.Installed = compSt.Installed
			ts.Managed = compSt.Managed
			ts.Version = compSt.Version
			ts.LatestVersion = compSt.LatestVersion
			ts.UpdateAvailable = compSt.UpdateAvailable
			ts.Location = compSt.Location
		} else if det != nil {
			ts.Installed = det.Installed
			ts.Managed = det.Managed
			ts.Version = det.Version
			ts.Location = det.Location
		}

		if det != nil {
			ts.Configured = det.Configured
			if snap := det.ConfigSnapshot; snap != nil {
				ts.ConfigDir = snap.ConfigDir
				ts.ConfigPaths = snap.ConfigPaths
				ts.ConfigExists = snap.ConfigExists
				ts.HasBackup = snap.HasBackup
				if snap.Configured {
					ts.Configured = true
				}
				ts.BaseURL = snap.BaseURL
				ts.Model = snap.Model
				ts.KeyConfigured = snap.KeyConfigured
				ts.CredentialState = snap.CredentialState
				ts.OAuthConfigured = snap.OAuthConfigured
				ts.ConflictReason = snap.ConflictReason
			}
		}

		if sum, pErr := profile.LoadSummary(e.AppHome, ts.AuthScope); pErr == nil && sum != nil {
			ts.SavedProfile = sum
		}

		for _, envVar := range meta.SecretEnvVars {
			if trimmed := strings.TrimSpace(envVar); trimmed != "" && strings.TrimSpace(os.Getenv(trimmed)) != "" {
				ts.EnvKeyVars = append(ts.EnvKeyVars, trimmed)
			}
		}
		ts.RegistryConflicts = filterRegistryConflicts(rep.EnvAudit.RegistryEnvConflicts, meta.ConflictEnvVars)

		// Populate RequiredDeps & RecommendedDeps from GlobalCatalog recipe.
		if hasRecipe {
			for _, reqDep := range recipe.RequiredDeps {
				spec, ok := catalog.GetComponent(reqDep.ComponentID)
				if !ok || !spec.SupportsPlatform(targetOS) {
					continue
				}
				c := summary.Components[reqDep.ComponentID]
				meetsMin := c.Installed && catalog.MeetsMinVersion(c.Version, reqDep.MinVersion)
				ts.RequiredDeps = append(ts.RequiredDeps, ComponentDepStatus{
					ID:              reqDep.ComponentID,
					Name:            spec.DisplayName,
					Installed:       c.Installed,
					Managed:         c.Managed,
					Version:         c.Version,
					LatestVersion:   c.LatestVersion,
					UpdateAvailable: c.UpdateAvailable,
					MinVersion:      reqDep.MinVersion,
					MeetsMin:        meetsMin,
					Location:        c.Location,
				})
			}
			for _, recDep := range recipe.RecommendedDeps {
				spec, ok := catalog.GetComponent(recDep.ComponentID)
				if !ok || !spec.SupportsPlatform(targetOS) {
					continue
				}
				c := summary.Components[recDep.ComponentID]
				ts.RecommendedDeps = append(ts.RecommendedDeps, ComponentDepStatus{
					ID:              recDep.ComponentID,
					Name:            spec.DisplayName,
					Installed:       c.Installed,
					Managed:         c.Managed,
					Version:         c.Version,
					LatestVersion:   c.LatestVersion,
					UpdateAvailable: c.UpdateAvailable,
					MeetsMin:        c.Installed,
					Location:        c.Location,
					Reason:          recDep.Reason(),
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

	// 3. Build concise core summary rows: OS, Node.js, each Target, Config & API Key.
	osStatus := string(ui.StatusOK)
	osValue := osName
	if rep.OS.GOARCH != "" && !strings.Contains(strings.ToLower(osValue), strings.ToLower(rep.OS.GOARCH)) {
		osValue = fmt.Sprintf("%s (%s)", osValue, rep.OS.GOARCH)
	}
	if !rep.OS.Supported {
		osStatus = string(ui.StatusFail)
	}
	summary.CoreItems = append(summary.CoreItems, SummaryItem{
		Key:    "os",
		Label:  i18n.T("操作系统", "OS"),
		Status: osStatus,
		Value:  osValue,
	})

	nodeComp := summary.Components[catalog.ComponentNode]
	nodeItem := SummaryItem{Key: "node", Label: "Node.js"}
	if nodeComp.Installed {
		if catalog.MeetsMinVersion(nodeComp.Version, "18.0.0") {
			nodeItem.Status = string(ui.StatusOK)
			nodeItem.Value = nodeComp.Version
		} else {
			nodeItem.Status = string(ui.StatusWarn)
			nodeItem.Value = i18n.Tf("%s（低于推荐 v18）", "%s (below recommended v18)", nodeComp.Version)
		}
		nodeItem.Subtext = nodeComp.Location
	} else {
		nodeItem.Status = string(ui.StatusMuted)
		nodeItem.Value = i18n.T("未安装", "Not installed")
		nodeItem.Subtext = i18n.T("安装 CLI 时会自动补齐便携版", "Portable Node LTS will be installed automatically with the CLI")
	}
	summary.CoreItems = append(summary.CoreItems, nodeItem)
	summary.CoreItems = append(summary.CoreItems, targetCoreItems...)
	summary.CoreItems = append(summary.CoreItems, buildConfigKeySummaryItem(summary.Targets))

	// 4. Collect collapsible advanced details.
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
	summary.PrimaryFix, summary.OtherFixes = selectDoctorFixes(summary.AdvancedItems)

	// 5. Optional bounded concurrent remote update checks (4s silent fallback).
	if opts.CheckUpdates {
		e.populateComponentUpdateStates(ctx, summary, rep)
	}

	// 6. Build InstalledEnv & CanFullUninstall (after update states are applied).
	summary.InstalledEnv = buildInstalledEnv(e.AppHome, stState, summary.Components, summary.Targets)
	summary.CanFullUninstall = computeCanFullUninstall(e.AppHome, stState, summary.Targets, summary.InstalledEnv)

	return summary, nil
}

func evaluateTargetEnvState(ts TargetStatus) (envState string, canLaunch bool) {
	reqEvals := make([]catalog.RequiredDepEval, 0, len(ts.RequiredDeps))
	for _, d := range ts.RequiredDeps {
		reqEvals = append(reqEvals, catalog.RequiredDepEval{
			ComponentEval: catalog.ComponentEval{
				Installed:       d.Installed,
				Version:         d.Version,
				UpdateAvailable: d.UpdateAvailable,
			},
			MinVersion: d.MinVersion,
		})
	}
	return catalog.ComputeTargetEnvState(catalog.TargetEvalInput{
		Main: catalog.ComponentEval{
			Installed:       ts.Installed,
			Version:         ts.Version,
			UpdateAvailable: ts.UpdateAvailable,
		},
		RequiredDeps: reqEvals,
	})
}

// CheckComponentUpdatesOnly concurrently queries remote versions for all installed
// DynamicRemoteVer components (codex-cli, claude-cli, node, codex-app, wt) within a 4s budget.
func (e *Engine) CheckComponentUpdatesOnly(ctx context.Context) map[string]ComponentUpdateInfo {
	out := map[string]ComponentUpdateInfo{}
	if err := e.ensureDefaults(); err != nil {
		return out
	}
	checkCtx, cancel := context.WithTimeout(ctx, inspectUpdateCheckTimeout)
	defer cancel()

	targetOS := e.resolvedTargetOS(nil)
	proxyCfg := e.resolveProxy(checkCtx)
	client := e.httpClientFor(inspectUpdateCheckTimeout, proxyCfg)
	registries := e.resolvedNpmRegistries(checkCtx, client, proxyCfg)
	st := e.loadStateReadOnlyBestEffort()

	type probeTask struct {
		spec  catalog.ComponentSpec
		probe ComponentProbeResult
	}
	var tasks []probeTask
	for _, spec := range catalog.AllComponents() {
		if !spec.SupportsPlatform(targetOS) {
			continue
		}
		pr := e.probeComponentWithState(checkCtx, spec, targetOS, st, nil)
		if !pr.Installed {
			continue
		}
		if !spec.DynamicRemoteVer {
			if spec.PinnedVersion != "" {
				out[spec.ID] = ComponentUpdateInfo{
					LatestVersion:   spec.PinnedVersion,
					UpdateAvailable: catalog.IsUpdateAvailable(pr.Version, spec.PinnedVersion),
				}
			}
			continue
		}
		tasks = append(tasks, probeTask{spec: spec, probe: pr})
	}
	if len(tasks) == 0 {
		return out
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, t := range tasks {
		wg.Add(1)
		go func(tk probeTask) {
			defer wg.Done()
			remoteVer, avail := e.fetchRemoteComponentUpdate(checkCtx, tk.spec, tk.probe, client, registries, targetOS)
			if remoteVer == "" {
				return
			}
			mu.Lock()
			out[tk.spec.ID] = ComponentUpdateInfo{
				LatestVersion:   remoteVer,
				UpdateAvailable: avail,
			}
			mu.Unlock()
		}(t)
	}
	wg.Wait()
	return out
}

// CheckCLIUpdatesOnly is an alias for CheckComponentUpdatesOnly.
func (e *Engine) CheckCLIUpdatesOnly(ctx context.Context) map[string]ComponentUpdateInfo {
	return e.CheckComponentUpdatesOnly(ctx)
}

func (e *Engine) populateComponentUpdateStates(ctx context.Context, summary *DeviceSummary, rep *detect.Report) {
	if summary == nil || len(summary.Components) == 0 {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, inspectUpdateCheckTimeout)
	defer cancel()

	proxyCfg := e.resolveProxy(checkCtx)
	if rep != nil && rep.Proxy.Mode != "" {
		proxyCfg = rep.Proxy
	}
	client := e.httpClientFor(inspectUpdateCheckTimeout, proxyCfg)
	registries := e.resolvedNpmRegistries(checkCtx, client, proxyCfg)
	targetOS := e.resolvedTargetOS(rep)

	type checkItem struct {
		spec catalog.ComponentSpec
		comp ComponentStatus
	}
	var toCheck []checkItem
	for _, spec := range catalog.AllComponents() {
		if !spec.DynamicRemoteVer || !spec.SupportsPlatform(targetOS) {
			continue
		}
		c, ok := summary.Components[spec.ID]
		if !ok || !c.Installed {
			continue
		}
		toCheck = append(toCheck, checkItem{spec: spec, comp: c})
	}
	if len(toCheck) == 0 {
		return
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, item := range toCheck {
		wg.Add(1)
		go func(ci checkItem) {
			defer wg.Done()
			pr := ComponentProbeResult{
				ID:              ci.comp.ID,
				Installed:       ci.comp.Installed,
				Managed:         ci.comp.Managed,
				Version:         ci.comp.Version,
				Location:        ci.comp.Location,
				PackageFullName: ci.comp.PackageFullName,
				BundleVersion:   ci.comp.BundleVersion,
			}
			remoteVer, avail := e.fetchRemoteComponentUpdate(checkCtx, ci.spec, pr, client, registries, targetOS)
			if remoteVer == "" {
				return
			}

			mu.Lock()
			c := summary.Components[ci.spec.ID]
			c.LatestVersion = remoteVer
			c.UpdateAvailable = avail
			summary.Components[ci.spec.ID] = c
			mu.Unlock()
		}(item)
	}
	wg.Wait()

	// Re-sync Targets and their RequiredDeps / RecommendedDeps / EnvState from updated Components.
	for i := range summary.Targets {
		ts := &summary.Targets[i]
		if c, ok := summary.Components[ts.TargetID]; ok {
			ts.LatestVersion = c.LatestVersion
			ts.UpdateAvailable = c.UpdateAvailable
		}
		for di := range ts.RequiredDeps {
			if c, ok := summary.Components[ts.RequiredDeps[di].ID]; ok {
				ts.RequiredDeps[di].LatestVersion = c.LatestVersion
				ts.RequiredDeps[di].UpdateAvailable = c.UpdateAvailable
			}
		}
		for di := range ts.RecommendedDeps {
			if c, ok := summary.Components[ts.RecommendedDeps[di].ID]; ok {
				ts.RecommendedDeps[di].LatestVersion = c.LatestVersion
				ts.RecommendedDeps[di].UpdateAvailable = c.UpdateAvailable
			}
		}
		ts.EnvState, ts.CanLaunch = evaluateTargetEnvState(*ts)
	}
}

func (e *Engine) fetchRemoteComponentUpdate(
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
		remoteVer = strings.TrimSpace(remoteVer)
		return remoteVer, catalog.IsUpdateAvailable(pr.Version, remoteVer)

	case catalog.DriverMSStore:
		if !strings.EqualFold(targetOS, "windows") || strings.TrimSpace(spec.StoreProductID) == "" {
			return "", false
		}
		if e.HTTPClient == nil && e.Runner != nil {
			// Avoid live internet requests in isolated mock-runner unit tests.
			return "", false
		}
		var inst *msstore.StoreAppInstaller
		base := msstore.StoreAppInstaller{
			AppHome:    e.AppHome,
			TargetOS:   targetOS,
			TargetArch: e.resolvedTargetArch(),
			HTTPClient: client,
		}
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
	pinned := strings.TrimSpace(spec.PinnedVersion)
	return pinned, catalog.IsUpdateAvailable(pr.Version, pinned)
}

func isRemoteVersionNewer(curVer, remoteVer string) bool {
	return catalog.IsUpdateAvailable(curVer, remoteVer)
}

func extractStorePackageInner(location string) (string, bool) {
	s := strings.TrimSpace(location)
	if !strings.HasPrefix(s, "Microsoft Store (") || !strings.HasSuffix(s, ")") {
		return "", false
	}
	inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, "Microsoft Store ("), ")"))
	if inner == "" {
		return "", false
	}
	return inner, true
}

func extractStorePackageVersion(location string) string {
	inner, ok := extractStorePackageInner(location)
	if !ok {
		return ""
	}
	parts := strings.Split(inner, "_")
	if len(parts) < 2 {
		return ""
	}
	ver := strings.TrimSpace(parts[1])
	if ver == "" || ver[0] < '0' || ver[0] > '9' || !strings.Contains(ver, ".") {
		return ""
	}
	return ver
}

func formatInstalledVersion(ver string) string {
	trimmed := strings.TrimSpace(ver)
	if trimmed == "" {
		return i18n.T("已安装", "Installed")
	}
	return i18n.T("已安装 ", "Installed ") + trimmed
}

func buildConfigKeySummaryItem(targets []TargetStatus) SummaryItem {
	item := SummaryItem{
		Key:   "config_key",
		Label: i18n.T("配置与密钥", "Config & API Key"),
	}
	var readyParts []string
	var partialParts []string
	var subParts []string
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
		item.Status = string(ui.StatusOK)
		item.Value = strings.Join(readyParts, " · ")
	case len(readyParts) > 0 && len(partialParts) > 0:
		item.Status = string(ui.StatusWarn)
		item.Value = strings.Join(append(readyParts, partialParts...), " · ")
	case len(partialParts) > 0:
		item.Status = string(ui.StatusWarn)
		item.Value = strings.Join(partialParts, " · ")
	default:
		item.Status = string(ui.StatusMuted)
		item.Value = i18n.T("未配置（无本地配置与密钥）", "Not configured (no local config or API key)")
	}

	if len(subParts) > 0 {
		item.Subtext = strings.Join(subParts, " | ")
	}
	return item
}

// RenderDeviceSummary renders the concise read-only device card in the CLI,
// consuming flat Targets[] and EnvState alongside optional advanced diagnostics.
func (e *Engine) RenderDeviceSummary(summary *DeviceSummary, showAdvanced bool) {
	if summary == nil || e.UI == nil {
		return
	}

	var rows []ui.CardRow
	for _, it := range summary.CoreItems {
		if it.Key == "os" {
			rows = append(rows, ui.CardRow{
				Label:   it.Label,
				Value:   it.Value,
				Status:  ui.StatusKind(it.Status),
				Subtext: it.Subtext,
			})
			break
		}
	}

	if len(summary.Targets) > 0 {
		for _, tg := range summary.Targets {
			rows = append(rows, buildTargetSummaryCardRow(tg, e.UI.RichStyle()))
		}
	} else {
		for _, it := range summary.CoreItems {
			if it.Key == "os" || it.Key == "config_key" {
				continue
			}
			rows = append(rows, ui.CardRow{
				Label:   it.Label,
				Value:   it.Value,
				Status:  ui.StatusKind(it.Status),
				Subtext: it.Subtext,
			})
		}
	}

	for _, it := range summary.CoreItems {
		if it.Key == "config_key" {
			rows = append(rows, ui.CardRow{
				Label:   it.Label,
				Value:   it.Value,
				Status:  ui.StatusKind(it.Status),
				Subtext: it.Subtext,
			})
			break
		}
	}

	e.UI.CardStart(i18n.T("设备环境检测（纯只读）", "Device Environment (Read-Only)"))
	seenScope := map[string]struct{}{}
	for _, tg := range summary.Targets {
		scope := tg.AuthScope
		if scope == "" {
			scope = tg.TargetID
		}
		if _, dup := seenScope[scope]; dup {
			continue
		}
		seenScope[scope] = struct{}{}
		rows = append(rows, buildTargetAuthRow(tg))
	}
	e.UI.CardRows(rows)
	e.UI.CardEnd()

	seenConflict := map[string]struct{}{}
	for _, tg := range summary.Targets {
		scope := tg.AuthScope
		if _, dup := seenConflict[scope]; dup {
			continue
		}
		seenConflict[scope] = struct{}{}
		if names, cmds, adminHint := formatRegistryConflicts(tg.RegistryConflicts); len(names) > 0 {
			label := tg.GroupName
			if label == "" {
				label = tg.DisplayName
			}
			e.UI.Warn(i18n.Tf("%s 检测到注册表冲突变量（%s），手动清理%s：%s", "%s registry env conflicts (%s); remove manually%s: %s", label, names, adminHint, cmds))
		}
	}

	if !showAdvanced {
		if summary.AdvancedFailCount > 0 {
			e.UI.Fail(i18n.Tf(
				"高级详情中有 %d 项异常、%d 项提醒（如权限/网络/系统安全），输入 d 可展开查看。",
				"Advanced details: %d failed, %d warnings (permissions/network/security). Press d to expand.",
				summary.AdvancedFailCount, summary.AdvancedWarnCount,
			))
		} else if summary.AdvancedWarnCount > 0 {
			e.UI.Warn(i18n.Tf(
				"高级详情中有 %d 项提醒（如磁盘/代理/系统策略），输入 d 可展开查看。",
				"Advanced details: %d warnings (disk/proxy/policy). Press d to expand.",
				summary.AdvancedWarnCount,
			))
		} else if len(summary.AdvancedItems) > 0 {
			e.UI.Muted(i18n.Tf(
				"高级详情（网络镜像、磁盘、权限、系统安全等 %d 项）全部正常，输入 d 可展开查看。",
				"Advanced details (%d checks: mirror, disk, permissions, security) all passed. Press d to expand.",
				len(summary.AdvancedItems),
			))
		}
		return
	}

	e.UI.CardStart(i18n.T("高级检测详情", "Advanced Diagnostics"))
	advRows := make([]ui.CardRow, 0, len(summary.AdvancedItems))
	for _, it := range summary.AdvancedItems {
		st := ui.StatusOK
		switch it.Status {
		case detect.StatusWarn:
			st = ui.StatusWarn
		case detect.StatusFail:
			st = ui.StatusFail
		}
		advRows = append(advRows, ui.CardRow{
			Label:  it.Name,
			Value:  it.Detail,
			Status: st,
		})
	}
	e.UI.CardRows(advRows)
	e.UI.CardEnd()

	if summary.PrimaryFix != "" {
		e.UI.Warn(i18n.T("主要建议：", "Primary fix: ") + summary.PrimaryFix)
		for _, fix := range summary.OtherFixes {
			e.UI.Muted("  • " + fix)
		}
	}
}

func filterRegistryConflicts(conflicts []detect.RegistryEnvConflict, conflictVars []string) []RegistryConflictItem {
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

func formatRegistryConflicts(items []RegistryConflictItem) (namesStr, cmdsStr, adminHint string) {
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
	if tg.CredentialState == config.CredOfficialOAuth {
		auth, st = i18n.T("官方 OAuth", "Official OAuth"), ui.StatusOK
	} else if tg.CredentialState == config.CredAPIKey {
		auth, st = i18n.T("API Key", "API Key"), ui.StatusOK
	} else if tg.CredentialState == config.CredConflict {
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
	var val string
	st := ui.StatusMuted

	if !tg.Installed {
		val = i18n.T("未安装", "Not installed")
		st = ui.StatusMuted
	} else {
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
			val = baseLabel + i18n.T("（运行依赖可更新）", " (dependency update available)")
			st = ui.StatusWarn
		case tg.EnvState == EnvStateMissing:
			val = baseLabel + i18n.T("（缺少必需运行依赖）", " (missing required dependency)")
			st = ui.StatusWarn
		default:
			val = baseLabel
			st = ui.StatusOK
		}
	}

	return ui.CardRow{
		Label:   tg.DisplayName,
		Value:   val,
		Status:  st,
		Subtext: formatTargetDepsSummary(tg.RequiredDeps, rich),
	}
}

func formatTargetDepsSummary(deps []ComponentDepStatus, rich bool) string {
	if len(deps) == 0 {
		return i18n.T("运行依赖：免额外依赖", "Dependencies: none required")
	}
	parts := make([]string, 0, len(deps))
	for _, d := range deps {
		icon := "○"
		if !rich {
			icon = i18n.T("[未装]", "[Missing]")
		}
		switch {
		case d.MeetsMin && !d.UpdateAvailable:
			if rich {
				icon = "✓"
			} else {
				icon = i18n.T("[就绪]", "[Ready]")
			}
		case d.Installed:
			if rich {
				icon = "⚠"
			} else {
				icon = i18n.T("[可升]", "[Update]")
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

// computeRuntimeProtection dynamically evaluates whether a runtime component is protected
// by any installed managed Target's RequiredDeps. RecommendedDeps (git, pwsh, wt) are NEVER
// protected and may be uninstalled individually whenever managed.
func computeRuntimeProtection(rtID string, managed bool, targets []TargetStatus) (usedBy []string, tier string, canUninstall bool, blockReason string) {
	isRequiredByAnyRecipe := false
	for _, r := range catalog.AllTargetRecipes() {
		for _, req := range r.RequiredDeps {
			if req.ComponentID == rtID {
				isRequiredByAnyRecipe = true
				break
			}
		}
	}
	if isRequiredByAnyRecipe {
		tier = EnvTierRequired
	} else {
		tier = EnvTierRecommended
	}

	if !managed {
		return nil, tier, false, i18n.T("系统已有", "Pre-existing on system")
	}
	if tier == EnvTierRequired {
		for _, tg := range targets {
			if !tg.Installed || !tg.Managed {
				continue
			}
			recipe, ok := catalog.GetTargetRecipe(tg.TargetID)
			if !ok {
				continue
			}
			for _, req := range recipe.RequiredDeps {
				if req.ComponentID == rtID && !slices.Contains(usedBy, tg.DisplayName) {
					usedBy = append(usedBy, tg.DisplayName)
				}
			}
		}
		if len(usedBy) > 0 {
			return usedBy, tier, false, i18n.Tf("供 %s 使用中", "Used by %s", strings.Join(usedBy, " / "))
		}
	}
	return nil, tier, true, ""
}

func buildInstalledEnv(_ string, _ *state.State, components map[string]ComponentStatus, targets []TargetStatus) []InstalledEnvItem {
	var clients []InstalledEnvItem
	var deps []InstalledEnvItem

	for _, tg := range targets {
		if !tg.Installed {
			continue
		}
		item := InstalledEnvItem{
			ID:           tg.TargetID,
			Category:     EnvCategoryClient,
			Name:         tg.DisplayName,
			Version:      strings.TrimSpace(tg.Version),
			Managed:      tg.Managed,
			CanUninstall: tg.Managed,
		}
		if !item.Managed {
			item.BlockReason = i18n.T("系统已有", "Pre-existing on system")
		}
		clients = append(clients, item)
	}

	for _, spec := range catalog.AllComponents() {
		if spec.Role != catalog.RoleRuntime {
			continue
		}
		c, ok := components[spec.ID]
		if !ok || !c.Installed {
			continue
		}
		usedBy, tier, canUninstall, blockReason := computeRuntimeProtection(spec.ID, c.Managed, targets)
		deps = append(deps, InstalledEnvItem{
			ID:           spec.ID,
			Category:     EnvCategoryDependency,
			Tier:         tier,
			Name:         spec.DisplayName,
			Version:      strings.TrimSpace(c.Version),
			Managed:      c.Managed,
			UsedBy:       usedBy,
			CanUninstall: canUninstall,
			BlockReason:  blockReason,
		})
	}

	out := make([]InstalledEnvItem, 0, len(clients)+len(deps))
	out = append(out, clients...)
	out = append(out, deps...)
	return out
}

func computeCanFullUninstall(appHome string, st *state.State, targets []TargetStatus, installed []InstalledEnvItem) bool {
	for _, it := range installed {
		if it.Managed {
			return true
		}
	}
	for _, tg := range targets {
		if tg.HasBackup {
			return true
		}
	}
	if st != nil {
		if len(st.Targets) > 0 || len(st.Runtimes) > 0 ||
			strings.TrimSpace(st.SelfBinDir) != "" || len(st.SelfPathEntries) > 0 {
			return true
		}
	}
	if home := strings.TrimSpace(appHome); home != "" {
		if _, err := os.Stat(filepath.Join(home, "state.json")); err == nil {
			return true
		}
		if info, err := os.Stat(filepath.Join(home, "bin")); err == nil && info.IsDir() {
			return true
		}
		if profile.HasAny(home) {
			return true
		}
	}
	return false
}
