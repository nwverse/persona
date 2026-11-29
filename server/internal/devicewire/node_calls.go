package devicewire

import (
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Engine selection and terminal cleanup RPCs sent to a node.
const (
	MethodEngineUse       = "engine.use"
	MethodTerminalUnwatch = "terminal.unwatch"
)

var (
	EngineUseMethod       = buswire.Method[EngineUseParams, buswire.None]{Name: MethodEngineUse}
	TerminalUnwatchMethod = buswire.Method[TerminalUnwatchParams, buswire.None]{Name: MethodTerminalUnwatch}
)

// EngineUseParams carries the single engine for older nodes and the host set with its default.
// Send an empty set with a non-nil Hosts slice so it encodes as [].
type EngineUseParams struct {
	Engine  string   `json:"engine"`
	Hosts   []string `json:"hosts"`
	Default string   `json:"default"`
}

// TerminalUnwatchParams identifies the terminal stream to stop.
type TerminalUnwatchParams struct {
	SessionID wireids.SessionID `json:"session_id"`
}
