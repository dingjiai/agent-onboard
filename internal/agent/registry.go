package agent

import (
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// Registry holds the ordered set of supported first-class AI target adapters.
type Registry struct {
	order []string
	byID  map[string]Adapter
}

// NewRegistry creates a Registry from adapters in deterministic registration order.
// Nil adapters or adapters with an empty Meta().ID are ignored.
// Duplicate IDs replace the previous adapter while keeping its original position.
func NewRegistry(adapters ...Adapter) *Registry {
	r := &Registry{
		byID: make(map[string]Adapter, len(adapters)),
	}
	for _, a := range adapters {
		if a == nil {
			continue
		}
		id := normalizeTargetID(a.Meta().ID)
		if id == "" {
			continue
		}
		if _, exists := r.byID[id]; !exists {
			r.order = append(r.order, id)
		}
		r.byID[id] = a
	}
	return r
}

// Get returns the adapter matching id (case-insensitive, resolving aliases such as
// "codex" -> "codex-cli" and "claude" -> "claude-cli") and whether it was found.
func (r *Registry) Get(id string) (Adapter, bool) {
	if r == nil {
		return nil, false
	}
	norm := normalizeTargetID(id)
	if a, ok := r.byID[norm]; ok {
		return a, true
	}
	resolved := catalog.ResolveAlias(norm)
	if resolved != norm {
		a, ok := r.byID[resolved]
		return a, ok
	}
	return nil, false
}

// ByAuthScope returns all registered adapters sharing the specified authScope
// in deterministic registration order.
func (r *Registry) ByAuthScope(scope string) []Adapter {
	if r == nil || len(r.order) == 0 {
		return nil
	}
	want := strings.ToLower(strings.TrimSpace(scope))
	if want == "" {
		return nil
	}
	var out []Adapter
	for _, id := range r.order {
		a := r.byID[id]
		if a == nil {
			continue
		}
		s := strings.ToLower(strings.TrimSpace(a.Meta().AuthScope))
		if s == "" {
			s = id
		}
		if s == want {
			out = append(out, a)
		}
	}
	return out
}

// List returns all registered adapters in registration order.
func (r *Registry) List() []Adapter {
	if r == nil || len(r.order) == 0 {
		return nil
	}
	out := make([]Adapter, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.byID[id])
	}
	return out
}

// IDs returns all registered adapter IDs in registration order.
func (r *Registry) IDs() []string {
	if r == nil || len(r.order) == 0 {
		return nil
	}
	out := make([]string, len(r.order))
	copy(out, r.order)
	return out
}

// Default returns the first registered adapter, or nil if the registry is empty.
func (r *Registry) Default() Adapter {
	if r == nil || len(r.order) == 0 {
		return nil
	}
	return r.byID[r.order[0]]
}

// Len returns the number of registered adapters.
func (r *Registry) Len() int {
	if r == nil {
		return 0
	}
	return len(r.order)
}

// AuthScope returns the normalized auth scope for adapter a.
func AuthScope(a Adapter) string {
	if a == nil {
		return ""
	}
	if s := strings.ToLower(strings.TrimSpace(a.Meta().AuthScope)); s != "" {
		return s
	}
	return strings.ToLower(strings.TrimSpace(a.Meta().ID))
}

// LookupOrUserError resolves id (including aliases) or returns a structured UserError.
func (r *Registry) LookupOrUserError(id string) (Adapter, error) {
	norm := catalog.ResolveAlias(id)
	if a, ok := r.Get(norm); ok && a != nil {
		return a, nil
	}
	ids := r.IDs()
	return nil, &ui.UserError{
		Title: i18n.Tf("不支持的 AI 助手：%s", "Unsupported AI assistant: %s", strings.TrimSpace(id)),
		Cause: i18n.Tf("当前支持的助手为：%s。", "Supported assistants: %s.", strings.Join(ids, i18n.T("、", ", "))),
		Fix: []string{
			i18n.Tf("请使用 --target 指定目标助手（可选：%s）。", "Specify a target assistant via --target (%s).", strings.Join(ids, " / ")),
			i18n.T("运行 agent-onboard --help 查看完整用法。", "Run `agent-onboard --help` for full usage."),
		},
	}
}

// ResolveConfigHomeOverride resolves any per-target or root config-home override.
func ResolveConfigHomeOverride(agentHomes map[string]string, agentHomeRoot, targetID string) string {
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
		candidates = append(candidates, strings.ToLower(strings.TrimSpace(recipe.AuthScope)))
	}
	switch resolved {
	case catalog.ComponentCodexCLI, catalog.ComponentCodexApp:
		candidates = append(candidates, "codex", catalog.ComponentCodexCLI)
	case catalog.ComponentClaudeCLI:
		candidates = append(candidates, "claude", catalog.ComponentClaudeCLI)
	case catalog.ComponentAntigravityCLI:
		candidates = append(candidates, "antigravity", "agy", catalog.ComponentAntigravityCLI)
	}
	for _, cand := range candidates {
		for k, v := range agentHomes {
			if strings.EqualFold(strings.TrimSpace(k), cand) && strings.TrimSpace(v) != "" {
				return filepath.Clean(strings.TrimSpace(v))
			}
		}
	}
	if root := strings.TrimSpace(agentHomeRoot); root != "" {
		scope := resolved
		if recipe, ok := catalog.GetTargetRecipe(resolved); ok && strings.TrimSpace(recipe.AuthScope) != "" {
			scope = recipe.AuthScope
		}
		return filepath.Join(filepath.Clean(root), scope)
	}
	return ""
}

// AttachConfigOverrides populates ConfigHomeOverride and ConfigWriterOverride on deps for adapter a.
func AttachConfigOverrides(deps *RuntimeDeps, reg *Registry, a Adapter, agentHomes map[string]string, agentHomeRoot string, writerFn func(string) config.Writer) {
	if a == nil || deps == nil {
		return
	}
	id := a.Meta().ID
	deps.ConfigHomeOverride = ResolveConfigHomeOverride(agentHomes, agentHomeRoot, id)
	def := reg.Default()
	isPrimary := (def != nil && id == def.Meta().ID) || id == catalog.ComponentCodexCLI || id == catalog.ComponentCodexApp
	if isPrimary && writerFn != nil {
		home := deps.ConfigHomeOverride
		if home == "" {
			if resolved, err := a.ConfigHome(RuntimeDeps{ConfigHomeOverride: deps.ConfigHomeOverride}); err == nil {
				home = resolved
			}
		}
		deps.ConfigWriterOverride = writerFn(home)
	}
}

// RequiredNodeMinVersion returns the required Node.js min version for targetID, or "".
func RequiredNodeMinVersion(targetID string) string {
	recipe, ok := catalog.GetTargetRecipe(targetID)
	if !ok {
		return ""
	}
	for _, dep := range recipe.RequiredDeps {
		if dep.ComponentID == catalog.ComponentNode {
			return strings.TrimSpace(dep.MinVersion)
		}
	}
	return ""
}

func normalizeTargetID(id string) string {
	return strings.ToLower(strings.TrimSpace(id))
}
