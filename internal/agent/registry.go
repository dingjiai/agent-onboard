package agent

import (
	"strings"

	"github.com/dingjiai/agent-onboard/internal/catalog"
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

func normalizeTargetID(id string) string {
	return strings.ToLower(strings.TrimSpace(id))
}
