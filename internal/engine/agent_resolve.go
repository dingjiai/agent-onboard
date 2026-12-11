package engine

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func (e *Engine) registry() *agent.Registry {
	if e.Registry != nil {
		return e.Registry
	}
	return agent.NewRegistry()
}

func (e *Engine) configHomeOverrideFor(targetID string) string {
	norm := strings.ToLower(strings.TrimSpace(targetID))
	if norm == "" {
		return ""
	}
	candidates := []string{norm}
	resolved := catalog.ResolveAlias(norm)
	if resolved != norm {
		candidates = append(candidates, resolved)
	}
	if recipe, ok := catalog.GetTargetRecipe(resolved); ok && strings.TrimSpace(recipe.AuthScope) != "" {
		scope := strings.ToLower(strings.TrimSpace(recipe.AuthScope))
		candidates = append(candidates, scope)
	}
	// Also check short aliases ("codex", "claude") for callers/tests setting AgentHomes["codex"] / ["claude"]
	switch resolved {
	case catalog.ComponentCodexCLI, catalog.ComponentCodexApp:
		candidates = append(candidates, "codex", catalog.ComponentCodexCLI)
	case catalog.ComponentClaudeCLI:
		candidates = append(candidates, "claude", catalog.ComponentClaudeCLI)
	}

	for _, cand := range candidates {
		for k, v := range e.AgentHomes {
			if strings.EqualFold(strings.TrimSpace(k), cand) && strings.TrimSpace(v) != "" {
				return filepath.Clean(strings.TrimSpace(v))
			}
		}
	}
	if root := strings.TrimSpace(e.AgentHomeRoot); root != "" {
		scope := resolved
		if recipe, ok := catalog.GetTargetRecipe(resolved); ok && strings.TrimSpace(recipe.AuthScope) != "" {
			scope = recipe.AuthScope
		}
		return filepath.Join(filepath.Clean(root), scope)
	}
	return ""
}

func (e *Engine) resolvedTargetOS(rep *detect.Report) string {
	if rep != nil && strings.TrimSpace(rep.OS.GOOS) != "" {
		return strings.TrimSpace(rep.OS.GOOS)
	}
	if e.DetectOpts != nil && e.DetectOpts.OSOverride != nil && strings.TrimSpace(e.DetectOpts.OSOverride.GOOS) != "" {
		return strings.TrimSpace(e.DetectOpts.OSOverride.GOOS)
	}
	return runtime.GOOS
}

func (e *Engine) agentRuntimeDeps(
	a agent.Adapter,
	httpClient *http.Client,
	proxyCfg *netutil.ProxyConfig,
	targetOS string,
	dOpts *detect.Options,
) agent.RuntimeDeps {
	if strings.TrimSpace(targetOS) == "" {
		targetOS = e.resolvedTargetOS(nil)
	}
	lookupEnv := e.LookupEnvFn
	if lookupEnv == nil {
		lookupEnv = detect.LookupEffectiveEnv
	}
	deps := agent.RuntimeDeps{
		AppHome:          e.AppHome,
		NpmRegistry:      e.NpmRegistry,
		TargetOS:         targetOS,
		TargetArch:       e.resolvedTargetArch(),
		HTTPClient:       httpClient,
		ProxyConfig:      proxyCfg,
		PathStore:        e.userPathStore(),
		MachinePathStore: e.machinePathStore(),
		Runner:           e.Runner,
		LookupEnv:        lookupEnv,
	}
	if a != nil {
		id := a.Meta().ID
		deps.ConfigHomeOverride = e.configHomeOverrideFor(id)
		def := e.registry().Default()
		isPrimary := (def != nil && id == def.Meta().ID) || id == catalog.ComponentCodexCLI || id == catalog.ComponentCodexApp
		if isPrimary && e.ConfigWriterFn != nil {
			home := deps.ConfigHomeOverride
			if home == "" {
				if resolved, err := a.ConfigHome(agent.RuntimeDeps{ConfigHomeOverride: deps.ConfigHomeOverride}); err == nil {
					home = resolved
				}
			}
			deps.ConfigWriterOverride = e.ConfigWriterFn(home)
		}
	}
	if dOpts != nil {
		deps.LookToolFn = dOpts.LookToolFn
	}
	return deps
}

func resolveExplicitAgent(flagVal string) string {
	if v := strings.TrimSpace(flagVal); v != "" {
		return catalog.ResolveAlias(v)
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_ONBOARD_AGENT")); v != "" {
		return catalog.ResolveAlias(v)
	}
	return ""
}

func (e *Engine) agentDisplayName(id string) string {
	if a, ok := e.registry().Get(id); ok && a != nil {
		return a.Meta().DisplayName
	}
	if spec, ok := catalog.GetComponent(id); ok {
		return spec.DisplayName
	}
	return id
}

func (e *Engine) defaultAgentIDForHint() string {
	if def := e.registry().Default(); def != nil {
		return def.Meta().ID
	}
	if ids := e.registry().IDs(); len(ids) > 0 {
		return ids[0]
	}
	return catalog.ComponentCodexCLI
}

func (e *Engine) defaultFallbackHint(defaultID string) string {
	for _, a := range e.registry().List() {
		if a.Meta().ID != defaultID {
			return i18n.Tf(
				"未指定 --target，默认操作 %s（如需操作 %s 请附加 --target %s）。",
				"No --target specified; defaulting to %s (pass --target %s for %s).",
				defaultID,
				i18n.T(a.Meta().DisplayName, a.Meta().ID),
				i18n.T(a.Meta().ID, a.Meta().DisplayName),
			)
		}
	}
	return i18n.Tf("未指定 --target，默认操作 %s。", "No --target specified; defaulting to %s.", defaultID)
}

func (e *Engine) lookupAgent(id string) (agent.Adapter, error) {
	norm := catalog.ResolveAlias(id)
	a, ok := e.registry().Get(norm)
	if !ok || a == nil {
		ids := e.registry().IDs()
		return nil, &ui.UserError{
			Title: i18n.Tf("不支持的 AI 助手：%s", "Unsupported AI assistant: %s", strings.TrimSpace(id)),
			Cause: i18n.Tf("当前支持的助手为：%s。", "Supported assistants: %s.", strings.Join(ids, i18n.T("、", ", "))),
			Fix: []string{
				i18n.Tf("请使用 --target 指定目标助手（可选：%s）。", "Specify a target assistant via --target (%s).", strings.Join(ids, " / ")),
				i18n.T("运行 agent-onboard --help 查看完整用法。", "Run `agent-onboard --help` for full usage."),
			},
		}
	}
	return a, nil
}

func (e *Engine) resolveTargetAgent(flagVal string, warnFallback bool) (agent.Adapter, error) {
	if explicit := resolveExplicitAgent(flagVal); explicit != "" {
		return e.lookupAgent(explicit)
	}
	reg := e.registry()
	def := reg.Default()
	if def == nil {
		return nil, errors.New(i18n.T("未注册任何 AI 助手适配器", "no AI assistant adapters registered"))
	}
	if warnFallback && reg.Len() >= 2 {
		e.UI.Warn(e.defaultFallbackHint(def.Meta().ID))
	}
	return def, nil
}

func (e *Engine) isAgentConfigured(a agent.Adapter) bool {
	if a == nil {
		return false
	}
	deps := e.agentRuntimeDeps(a, nil, nil, e.resolvedTargetOS(nil), nil)
	w, err := a.Config(deps)
	if err != nil || w == nil {
		return false
	}
	cfg, err := w.ReadCurrent()
	return err == nil && cfg != nil && strings.TrimSpace(cfg.BaseURL) != "" && strings.TrimSpace(cfg.APIKey) != ""
}

func (e *Engine) configuredAgents() []agent.Adapter {
	var out []agent.Adapter
	seenScope := map[string]struct{}{}
	for _, a := range e.registry().List() {
		scope := authScopeForAdapter(a)
		if _, dup := seenScope[scope]; dup {
			continue
		}
		if e.isAgentConfigured(a) {
			seenScope[scope] = struct{}{}
			out = append(out, a)
		}
	}
	return out
}

func authScopeForAdapter(a agent.Adapter) string {
	if a == nil {
		return ""
	}
	if s := strings.ToLower(strings.TrimSpace(a.Meta().AuthScope)); s != "" {
		return s
	}
	return strings.ToLower(strings.TrimSpace(a.Meta().ID))
}

func (e *Engine) agentBackupDir(a agent.Adapter, st *state.State) string {
	if a == nil {
		return ""
	}
	deps := e.agentRuntimeDeps(a, nil, nil, e.resolvedTargetOS(nil), nil)
	if w, err := a.Config(deps); err == nil && w != nil {
		if dir := strings.TrimSpace(w.BackupDir()); dir != "" {
			return dir
		}
	}
	if st != nil {
		if tg := st.Targets[a.Meta().ID]; tg != nil && strings.TrimSpace(tg.BackupDir) != "" {
			return strings.TrimSpace(tg.BackupDir)
		}
		// Fallback to any sibling target sharing the same AuthScope.
		scope := authScopeForAdapter(a)
		for _, tg := range st.Targets {
			if tg != nil && strings.EqualFold(tg.AuthScope, scope) && strings.TrimSpace(tg.BackupDir) != "" {
				return strings.TrimSpace(tg.BackupDir)
			}
		}
	}
	return ""
}

func (e *Engine) managedInstallDirForAdapter(a agent.Adapter) string {
	if a == nil || strings.TrimSpace(e.AppHome) == "" {
		return ""
	}
	meta := a.Meta()
	if meta.Kind == catalog.TargetKindApp {
		return ""
	}
	sub := strings.TrimSpace(meta.ManagedSubdir)
	if sub == "" {
		id := strings.ToLower(strings.TrimSpace(meta.ID))
		if id == "" {
			id = "default"
		}
		sub = "agents/" + id + "/npm"
	}
	return install.ManagedInstallDir(e.AppHome, sub)
}

type managedAgentDiskInfo struct {
	hasBackup  bool
	backupDir  string
	hasInstall bool
	installDir string
}

func (e *Engine) inspectManagedAgentOnDisk(a agent.Adapter, st *state.State) managedAgentDiskInfo {
	var info managedAgentDiskInfo
	if bdir := e.agentBackupDir(a, st); bdir != "" {
		if _, err := os.Stat(filepath.Join(bdir, config.ManifestFile)); err == nil {
			info.hasBackup = true
			info.backupDir = bdir
		}
	}
	if mdir := e.managedInstallDirForAdapter(a); mdir != "" {
		if stat, err := os.Stat(mdir); err == nil && stat.IsDir() {
			info.hasInstall = true
			info.installDir = mdir
		}
	}
	return info
}

func (e *Engine) discoverManagedAgents(st *state.State) []agent.Adapter {
	var out []agent.Adapter
	for _, a := range e.registry().List() {
		id := a.Meta().ID
		if st != nil && st.Targets[id] != nil {
			out = append(out, a)
			continue
		}
		disk := e.inspectManagedAgentOnDisk(a, st)
		if disk.hasInstall {
			out = append(out, a)
			continue
		}
		if disk.hasBackup {
			scope := authScopeForAdapter(a)
			ownedBySibling := false
			if st != nil {
				for otherID, otherTG := range st.Targets {
					if otherTG != nil && otherID != id && strings.EqualFold(otherTG.AuthScope, scope) {
						ownedBySibling = true
						break
					}
				}
			}
			if !ownedBySibling {
				out = append(out, a)
			}
		}
	}
	return out
}

func (e *Engine) syncDiscoveredAgentsIntoState(st *state.State) {
	if st == nil {
		return
	}
	for _, a := range e.registry().List() {
		meta := a.Meta()
		id := meta.ID
		disk := e.inspectManagedAgentOnDisk(a, st)
		if !disk.hasBackup && !disk.hasInstall {
			continue
		}
		if !disk.hasInstall && st.Targets[id] == nil {
			// Do not create a phantom target entry solely from a shared backup when a sibling target owns it.
			hasSibling := false
			scope := authScopeForAdapter(a)
			for otherID, otherTG := range st.Targets {
				if otherTG != nil && otherID != id && strings.EqualFold(otherTG.AuthScope, scope) {
					hasSibling = true
					break
				}
			}
			if hasSibling {
				continue
			}
		}
		tg := st.EnsureTarget(id)
		if tg.AuthScope == "" {
			tg.AuthScope = authScopeForAdapter(a)
		}
		if disk.hasBackup && strings.TrimSpace(tg.BackupDir) == "" {
			tg.BackupDir = disk.backupDir
		}
		if disk.hasInstall && !tg.ManagedInstall && strings.TrimSpace(tg.InstallDir) == "" {
			tg.InstallKind = state.InstallKindNpm
			tg.ManagedInstall = true
			tg.InstallDir = disk.installDir
		}
	}
}
