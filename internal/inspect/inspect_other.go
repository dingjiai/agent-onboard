//go:build !windows

package inspect

import (
	"context"
	"net/http"

	"github.com/dingjiai/agent-onboard/internal/catalog"
)

func (r *Runner) fetchStoreComponentUpdate(
	_ context.Context,
	_ catalog.ComponentSpec,
	_ ComponentProbeResult,
	_ *http.Client,
	_ string,
) (string, bool) {
	return "", false
}
