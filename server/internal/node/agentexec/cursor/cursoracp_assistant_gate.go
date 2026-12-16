package cursor

import (
	"errors"
	"os"
	"strings"
)

const (
	// cursorAssistantPoCEnv gates experimental node-side binding of a Cursor ACP worker
	// root PID to an explicit Persona assistant session ID. Off by default.
	cursorAssistantPoCEnv = "PERSONA_CURSOR_ASSISTANT_POC"

	// cursorAssistantPoCSessionEnv optionally supplies the explicit target assistant
	// session ID when cursorAssistantPoCEnv is enabled for local PoC reproduction.
	cursorAssistantPoCSessionEnv = "PERSONA_CURSOR_ASSISTANT_POC_SESSION_ID"
)

var errCursorAssistantPoCDisabled = errors.New("cursor assistant PoC is disabled")

func cursorAssistantPoCEnvEnabled() bool {
	return strings.TrimSpace(os.Getenv(cursorAssistantPoCEnv)) == "1"
}

// The node shares these with the bridge: the same error value and the same environment gate.
const (
	AssistantPoCEnv        = cursorAssistantPoCEnv
	AssistantPoCSessionEnv = cursorAssistantPoCSessionEnv
)

var ErrAssistantPoCDisabled = errCursorAssistantPoCDisabled

func AssistantPoCEnvEnabled() bool { return cursorAssistantPoCEnvEnabled() }
