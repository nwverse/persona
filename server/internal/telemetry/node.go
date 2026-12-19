package telemetry

import (
	"context"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// phaseInputWritten is the node's phase that ends its span of a send: the Agent has the message.
const phaseInputWritten = "input_written"

// NodeSend is the node's span of one send the hub handed it, message.node: from the node receiving it
// (assistant_received) to the Agent's input being written (input_written), under the hub's message.send, whose
// traceparent the hub's call carried. Each phase on the way (nodePhaseKeys) is an integer attribute, its milliseconds
// since the node received the send; a phase reached twice keeps the later. The node's send_timing lines tell the same
// phases from the same marks (node/sendtiming). A nil *NodeSend records nothing.
type NodeSend struct {
	span  trace.Span
	start time.Time
	ended atomic.Bool
}

// StartNodeSend starts the node's span of a send at start, under parent: the traceparent the hub's call carried
// (rpc.CallerTrace). It is nil while traces are off, when parent is "" or not a traceparent (the node starts no trace
// of its own for a send), and when the sampler does not record it (the hub's span was not sampled).
func StartNodeSend(parent string, start time.Time) *NodeSend {
	r := current.Load()
	if r == nil || r.tracer == nil || parent == "" {
		return nil
	}
	ctx := propagation.TraceContext{}.Extract(context.Background(), propagation.MapCarrier{"traceparent": parent})
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return nil
	}
	_, span := r.tracer.Start(ctx, spanNode, trace.WithTimestamp(start), trace.WithSpanKind(trace.SpanKindServer))
	if !span.IsRecording() {
		return nil
	}
	return &NodeSend{span: span, start: start}
}

// Phase notes that the send reached phase, ok or not, elapsed after the node received it. An input_written that went
// through ends the span; a phase that is not one of the span's is left to the send_timing line.
func (s *NodeSend) Phase(phase string, elapsed time.Duration, ok bool) {
	if s == nil || s.ended.Load() {
		return
	}
	name, listed := nodePhaseKeys[phase]
	if !listed {
		return
	}
	s.span.SetAttributes(attribute.Int64(name, elapsed.Milliseconds()))
	if phase == phaseInputWritten && ok {
		s.end(s.start.Add(elapsed), true)
	}
}

// End ends the span at at unless input_written did: the send ended before the Agent's input was written, ok when it
// went through all the same (nothing to write, or the Agent had it another way), failed otherwise.
func (s *NodeSend) End(at time.Time, ok bool) {
	if s != nil {
		s.end(at, ok)
	}
}

func (s *NodeSend) end(at time.Time, ok bool) {
	if s.ended.Swap(true) {
		return
	}
	outcome(s.span, ok)
	s.span.End(trace.WithTimestamp(at))
}

// traceparent is sc as a W3C traceparent, "" unless it is valid and sampled: a span under an unsampled one would not
// be sent either. No propagator is set for the process (nothing the server sends out carries a trace); this one only
// writes Persona's own RPC field.
func traceparent(sc trace.SpanContext) string {
	if !sc.IsValid() || !sc.IsSampled() {
		return ""
	}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(trace.ContextWithSpanContext(context.Background(), sc), carrier)
	return carrier.Get("traceparent")
}
