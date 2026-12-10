package netutil

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/redact"
)

type EndpointProbeResult struct {
	URL           string `json:"url"`
	Reachable     bool   `json:"reachable"`
	StatusCode    int    `json:"status_code,omitempty"`
	LatencyMs     int64  `json:"latency_ms,omitempty"`
	ErrorCategory string `json:"error_category,omitempty"`
	ErrorDetail   string `json:"error_detail,omitempty"`
	ExitLoc       string `json:"exit_loc,omitempty"`
	ExitColo      string `json:"exit_colo,omitempty"`
	GeoBlocked    bool   `json:"geo_blocked,omitempty"`
}

func ProbeEndpoint(ctx context.Context, targetURL string, cfg ProxyConfig, checkGeoBlock bool) EndpointProbeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	rawURL := strings.TrimSpace(targetURL)
	res := EndpointProbeResult{URL: redact.StripURLCredentials(rawURL)}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err == nil {
		client := NewHTTPClient(6*time.Second, cfg)
		defer client.CloseIdleConnections()
		start := time.Now()
		var resp *http.Response
		resp, err = client.Do(req)
		res.LatencyMs = time.Since(start).Milliseconds()
		if err == nil {
			defer resp.Body.Close()
			res.Reachable, res.StatusCode = resp.StatusCode > 0, resp.StatusCode
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
			var loc, colo string
			var hasMeta bool
			for _, line := range strings.Split(string(body), "\n") {
				if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
					switch v = strings.TrimSpace(v); k {
					case "loc":
						loc = strings.ToUpper(v)
					case "colo":
						colo, hasMeta = strings.ToUpper(v), hasMeta || v != ""
					case "ip":
						hasMeta = hasMeta || v != ""
					}
				}
			}
			if loc != "" && hasMeta {
				res.ExitLoc, res.ExitColo, res.GeoBlocked = loc, colo, checkGeoBlock && (loc == "CN" || loc == "HK" || loc == "MO")
			}
			return res
		}
	}
	cat, hint := ClassifyNetworkError(err, cfg)
	res.ErrorCategory, res.ErrorDetail = cat, redact.ScrubText(firstNonEmpty(hint, err.Error()))
	return res
}
