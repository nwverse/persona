package cursor

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
)

const (
	// cursorAssistantEnv overrides the node.configure {"cursor_assistant": bool} gate
	// for standalone testing or emergency kill-switching ("1"/"true"/"on" or "0"/"false"/"off").
	cursorAssistantEnv = "PERSONA_CURSOR_ASSISTANT"

	// cursorAssistantPoCEnv is kept as a backwards-compatible test/escape alias.
	cursorAssistantPoCEnv = "PERSONA_CURSOR_ASSISTANT_POC"

	// cursorAssistantPendingPrefix marks the provisional assistant session id of a Main Chat start
	// until the bridge promotes the worker root to the real session id.
	cursorAssistantPendingPrefix = "cursor-asst-"
)

var errCursorAssistantDisabled = errors.New("cursor assistant mode is disabled on this node")

func cursorAssistantEnvOverride() (on bool, set bool) {
	for _, key := range []string{cursorAssistantEnv, cursorAssistantPoCEnv} {
		v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
		if v == "" {
			continue
		}
		switch v {
		case "1", "true", "yes", "on":
			return true, true
		case "0", "false", "no", "off":
			return false, true
		}
	}
	return false, false
}

// The node shares these with the bridge: the same error value and the same environment gate.
const (
	AssistantEnv           = cursorAssistantEnv
	AssistantPoCEnv        = cursorAssistantPoCEnv
	AssistantPendingPrefix = cursorAssistantPendingPrefix
)

var ErrAssistantDisabled = errCursorAssistantDisabled

func AssistantEnvOverride() (on bool, set bool) { return cursorAssistantEnvOverride() }

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
