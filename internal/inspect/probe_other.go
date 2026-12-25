//go:build !windows

package inspect

import (
	"context"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/state"
)

func readBinaryProductVersion(_ string) (string, bool) { return "", false }
func probeSystemPwsh(_ string) ComponentProbeResult {
	return ComponentProbeResult{ID: catalog.ComponentPwsh}
}
func probeSystemGit(_ context.Context, _ string, _ *state.State, _ func(string) string) ComponentProbeResult {
	return ComponentProbeResult{ID: catalog.ComponentGit}
}
func hasStoreFallbackFast(_ string) bool { return false }

func probeStoreFallback(componentID string, _ *state.State) ComponentProbeResult {
	return ComponentProbeResult{ID: componentID}
}
func probeGitVersionFast(_ context.Context, _, _ string, st *state.State) string {
	if st != nil && st.Runtimes[catalog.ComponentGit] != nil {
		return strings.TrimSpace(st.Runtimes[catalog.ComponentGit].Version)
	}
	return ""
}
