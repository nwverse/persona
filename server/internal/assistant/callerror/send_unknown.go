package callerror

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/toolnodewait"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// StartResultUnknown reports whether the answer to session.start never came back (timeout or dropped link) while the
// node may already have created the session and launched the agent.
func StartResultUnknown(err error) bool {
	if p, ok := errors.AsType[*taskworkspace.Problem](err); ok {
		return p.Code == "operation_unknown"
	}
	var re *rpc.Error
	return Delivered(err) != "none" && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, rpc.ErrClosed) || errors.As(err, &re) &&
		(re.Message == rpc.ErrClosed.Error() || re.Code == proto.CodeStartOutcomeUnknown))
}

// SendUnknown reports whether a failed node write may have taken effect. An explicit delivery result takes precedence
// over transport text. An uncoded error relayed across the bus keeps only its message.
func SendUnknown(err error) bool {
	var wrote interface{ SessionWriteCompleted() bool }
	if errors.As(err, &wrote) && wrote.SessionWriteCompleted() {
		return true // a later validation error describes a different operation
	}
	if err == nil || errors.Is(err, rpc.ErrNotSent) {
		return false
	}
	if _, ok := errors.AsType[*toolnodewait.SilentError](err); ok {
		return true // the request went out and no answer came back in time (tool_node_wait.go)
	}
	switch Delivered(err) {
	case "none":
		return false
	case "unknown", "yes":
		return true
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		if re.Code != "" {
			return re.Code == devicewire.CodeDeadline || re.Code == devicewire.CodeNodeClosed
		}
		return noSendAnswer(re.Message)
	}
	return StartResultUnknown(err) || noSendAnswer(err.Error())
}

// noSendAnswer matches only the transport's complete, canonical message when a Go error type was lost across the bus.
func noSendAnswer(message string) bool {
	return message == context.DeadlineExceeded.Error() || message == context.Canceled.Error() || message == rpc.ErrClosed.Error()
}
