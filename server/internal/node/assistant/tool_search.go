package assistant

import (
	"sync"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
)

// ToolSearchEnv is Claude Code's environment switch: "true" (or unset) defers
// tools behind ToolSearch, while "false" loads every tool up front.
const ToolSearchEnv = "ENABLE_TOOL_SEARCH"

// ToolSearchDecision describes what a Claude start sets for ToolSearch: the
// process ENABLE_TOOL_SEARCH value ("" leaves it to Claude Code) and whether
// the start's own settings must also force it to "false".
type ToolSearchDecision struct {
	env      string
	forceOff bool
}

// Env returns the ENABLE_TOOL_SEARCH process value ("" means unset).
func (d ToolSearchDecision) Env() string { return d.env }

// ForceOff reports whether the start's own settings must force
// ENABLE_TOOL_SEARCH="false" over every lower settings layer.
func (d ToolSearchDecision) ForceOff() bool { return d.forceOff }

// ToolSearchFor chooses the ToolSearch setting for a Claude start targeting
// endpoint.
func ToolSearchFor(endpoint string, known, own, refused bool) ToolSearchDecision {
	switch {
	case refused:
		return ToolSearchDecision{env: "false", forceOff: true}
	case own, !known:
		return ToolSearchDecision{}
	case modelswitch.AnthropicEndpoint(endpoint):
		return ToolSearchDecision{env: "true"}
	}
	return ToolSearchDecision{env: "false"}
}

// ToolSearchRefusalBook remembers launcher/model pairs whose endpoint refused
// ToolSearch, keyed by node directory so Node instances in one process share
// the refusal memory without writing state files.
type ToolSearchRefusalBook struct {
	mu  sync.Mutex
	got map[string]string
}

var defaultToolSearchRefusals = NewToolSearchRefusalBook()

// NewToolSearchRefusalBook constructs an empty in-memory refusal book.
func NewToolSearchRefusalBook() *ToolSearchRefusalBook {
	return &ToolSearchRefusalBook{got: map[string]string{}}
}

// DefaultToolSearchRefusals returns the process-wide refusal book shared across
// Node instances in the same process.
func DefaultToolSearchRefusals() *ToolSearchRefusalBook {
	return defaultToolSearchRefusals
}

func toolSearchRefusalKey(dir, launcher, model string) string {
	return dir + "\x00" + launcher + "\x00" + model
}

// Note records that endpoint refused ToolSearch for (dir, launcher, model) and
// reports whether that refusal is new (or for a different endpoint than before).
func (b *ToolSearchRefusalBook) Note(dir, launcher, model, endpoint string) bool {
	k := toolSearchRefusalKey(dir, launcher, model)
	b.mu.Lock()
	defer b.mu.Unlock()
	old, had := b.got[k]
	b.got[k] = endpoint
	return !had || old != endpoint
}

// Refused reports whether endpoint is currently recorded as having refused
// ToolSearch for (dir, launcher, model).
func (b *ToolSearchRefusalBook) Refused(dir, launcher, model, endpoint string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	got, ok := b.got[toolSearchRefusalKey(dir, launcher, model)]
	return ok && got == endpoint
}

// ToolSearchStale reports whether a running process was not started with
// ToolSearch forced off even though its endpoint has since refused it.
func ToolSearchStale(agent string, forceOff, refused bool) bool {
	return agent == "claude" && !forceOff && refused
}
