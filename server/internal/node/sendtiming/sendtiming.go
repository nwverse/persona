// Package sendtiming is a send's phase timings on the node (assistantSend in internal/node/assistant.go), as the hub
// has its own in hub/hubttft: each phase is logged as a send_timing line, and while traces are sent and the hub's call
// carried its trace (rpc.CallerTrace), it is a phase of the node's span of the send too (telemetry.NodeSend). The
// same marks feed both: there is no second clock.
//
//persona:layer application
package sendtiming

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// Timing is one send's timings from the node's receipt on.
type Timing struct {
	logf  func(string, ...any)
	id    string
	start time.Time
	span  *telemetry.NodeSend
}

// Begin starts the timing of a send now: id is the trace its lines carry (proto.SendTraceID of the client's message
// id) and logf where they go; ctx is the request's, whose caller's trace the send's span starts under.
func Begin(ctx context.Context, logf func(string, ...any), id string) Timing {
	start := time.Now()
	return Timing{logf: logf, id: id, start: start, span: telemetry.StartNodeSend(rpc.CallerTrace(ctx), start)}
}

// Mark notes that the send reached phase, ok or not, with the time since the node received it: in the log, and on the
// send's span.
func (t Timing) Mark(phase string, ok bool) {
	elapsed := time.Since(t.start)
	t.logf("send_timing trace=%s phase=%s elapsed_ms=%d ok=%t", t.id, phase, elapsed.Milliseconds(), ok)
	t.span.Phase(phase, elapsed, ok)
}

// Start is when the node received the send.
func (t Timing) Start() time.Time { return t.start }

// End ends the send's span now if the Agent's input was never written: err is how the send ended, nil when it went
// through all the same.
func (t Timing) End(err error) { t.span.End(time.Now(), err == nil) }
