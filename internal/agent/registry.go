package agent

import "strings"

// Registry holds the ordered set of supported AI coding agent adapters.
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
		id := normalizeAgentID(a.Meta().ID)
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

// Get returns the adapter matching id (case-insensitive) and whether it was found.
func (r *Registry) Get(id string) (Adapter, bool) {
	if r == nil {
		return nil, false
	}
	a, ok := r.byID[normalizeAgentID(id)]
	return a, ok
}

// FindByCompanionID returns the first registered adapter whose Meta().Companion
// declares a matching component ID (case-insensitive).
func (r *Registry) FindByCompanionID(id string) (Adapter, bool) {
	if r == nil {
		return nil, false
	}
	want := normalizeAgentID(id)
	if want == "" {
		return nil, false
	}
	for _, agentID := range r.order {
		a := r.byID[agentID]
		if comp := a.Meta().Companion; comp != nil && normalizeAgentID(comp.ID) == want {
			return a, true
		}
	}
	return nil, false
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

func normalizeAgentID(id string) string {
	return strings.ToLower(strings.TrimSpace(id))
}
