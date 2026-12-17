package codexqueue

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/rpc"
)

// MaxPages bounds how many queue pages a Send-now reconcile scans. A personal Codex
// queue is short; the bound only stops a misbehaving cursor loop from making unbounded calls.
// Reaching it is a refusal, never a guess about uniqueness. The wire entry record and the
// cursor pagination live in codexdesktop (QueueEntry) and the node adapter so the desktop
// native queue and app-server Send-now share one decoder.
const MaxPages = 32

// Caller is the narrow app-server RPC surface the queue core needs. The node's wire and
// stdio connections adapt their lowercase call through CallerFunc.
type Caller interface {
	Call(ctx context.Context, method string, params, out any) error
}

// CallerFunc adapts a function to Caller.
type CallerFunc func(ctx context.Context, method string, params, out any) error

// Call implements Caller.
func (f CallerFunc) Call(ctx context.Context, method string, params, out any) error {
	return f(ctx, method, params, out)
}

// RemovalUncertain reports that the text was steered but its persistent entry could
// not be confirmed removed: it may be delivered again at turn end. It mirrors the Claude send-now
// in-doubt outcome and never triggers a retry of the steer.
func RemovalUncertain(id string, cause error) error {
	msg := "the Codex message was sent into the running turn but could not be removed from its queue"
	if cause != nil {
		msg += ": " + cause.Error()
	}
	_ = id
	return &rpc.Error{Code: "send_now_in_doubt", Message: msg, Data: json.RawMessage(`{"delivered":"unknown"}`)}
}
