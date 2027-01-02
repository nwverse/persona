package agentexec

import "fmt"

// UnsupportedAgentTypeError keeps the historical start refusal for a kind no
// start path handles. For a kind outside the closed family set it also wraps
// the typed agentexec miss so callers can errors.Is(err, agentexec.ErrUnknownLauncher)
// instead of matching the message; a known family that merely has no work-agent
// path keeps the exact original error.
func UnsupportedAgentTypeError(kind string) error {
	if _, err := ParseFamily(kind); err != nil {
		return fmt.Errorf("unsupported agent type %q: %w", kind, err)
	}
	return fmt.Errorf("unsupported agent type %q", kind)
}
