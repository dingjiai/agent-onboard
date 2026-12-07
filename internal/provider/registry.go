package provider

// Spec describes a provider entry for future embedded registries.
// In v1, no built-in providers are shipped.
type Spec struct {
	ID         string
	Name       string
	Website    string
	BaseURL    string
	Protocol   string
	ModelsPath string
}

// Registry provides access to repository-embedded provider definitions.
// By design, agent-onboard only uses embedded definitions maintained via PRs
// rather than remote mutable provider lists.
type Registry interface {
	List() []Spec
}

// EmbeddedRegistry is the v1 repository-embedded registry implementation.
// It intentionally returns an empty list in v1.
type EmbeddedRegistry struct{}

// List returns no built-in providers in v1.
func (EmbeddedRegistry) List() []Spec {
	return nil
}
