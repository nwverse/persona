package assistant

import (
	"context"
	"net/http"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
)

const (
	// ModelRecoveryProbeEvery is the background interval for availability
	// probes of conversations currently running on a fallback model.
	ModelRecoveryProbeEvery = time.Minute
	// ModelProbeHTTPTimeout bounds one gateway availability probe so a hanging
	// upstream cannot stall the probe loop.
	ModelProbeHTTPTimeout = 15 * time.Second
)

var modelProbeHTTPClient = &http.Client{
	Timeout: ModelProbeHTTPTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// ProbeGateway sends a bounded one-token availability probe to a gateway using
// the shared non-redirecting HTTP client and parsed custom headers.
func ProbeGateway(ctx context.Context, base, key, model, headers string) bool {
	return ProbeGatewayWithClient(ctx, base, key, model, headers, modelProbeHTTPClient)
}

// ProbeGatewayWithClient is ProbeGateway with an explicit HTTP client for unit
// testing.
func ProbeGatewayWithClient(ctx context.Context, base, key, model, headers string, client *http.Client) bool {
	return assistantrecovery.ProbeGateway(ctx, base, key, model, headers, light.Headers(headers), client)
}

// LauncherGatewayConfigDir resolves the Claude config directory used to read
// user settings for gateway probing.
func LauncherGatewayConfigDir(env map[string]string, home string) string {
	if dir := env["CLAUDE_CONFIG_DIR"]; dir != "" {
		return dir
	}
	return filepath.Join(home, ".claude")
}
