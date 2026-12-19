package telemetry

import (
	"encoding/hex"
	"fmt"
	"regexp"
	"testing"
	"time"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// The hub's send gives its call to the node a traceparent (SendTrace) once it went ahead, and the node's span of the
// send starts under it: one trace, message.node a child of message.send, with the node's phases on the way as integer
// attributes, ended by input_written. One that ends before input_written (End) leaves failed. No parent, a malformed
// one or an unsampled one starts nothing, and a nil NodeSend records nothing.
func TestNodeSendContinuesTheHubsSend(t *testing.T) {
	quietEnv(t)
	rc, url := newReceiver(t)
	r := Start("persona-node", "v1", map[string]string{envEndpoint: url, envSampler: "parentbased_always_on"}, nil, t.Logf)
	if r == nil {
		t.Fatal("did not start")
	}
	key := new(int)
	if got := SendTrace(key); got != "" {
		t.Errorf("a send not followed has trace %q", got)
	}
	SendPhase(key, phaseReceived, 0, true)
	if got := SendTrace(key); got != "" {
		t.Errorf("a send that did not go ahead has trace %q", got)
	}
	SendPhase(key, phaseDispatched, 5*time.Millisecond, true)
	parent := SendTrace(key)
	if !regexp.MustCompile(`^00-[0-9a-f]{32}-[0-9a-f]{16}-01$`).MatchString(parent) {
		t.Fatalf("SendTrace = %q, want a sampled traceparent", parent)
	}
	ms := time.Millisecond
	t0 := time.Now()
	delivered := StartNodeSend(parent, t0)
	delivered.Phase("assistant_received", 0, true) // the start, not an attribute
	delivered.Phase("typing_locked", 3*ms, true)
	delivered.Phase("start_attempt_failed", 4*ms, false)
	delivered.Phase(phaseInputWritten, 6*ms, false) // a write that failed: the attempt goes on
	delivered.Phase(phaseInputWritten, 9*ms, true)
	delivered.Phase("process_ready", 12*ms, true) // after the end
	delivered.End(t0.Add(20*ms), false)           // ended already
	refused := StartNodeSend(parent, t0)
	refused.Phase("typing_locked", ms, true)
	refused.Phase("start_failed", 2*ms, false) // not one of the span's phases
	refused.End(t0.Add(2*ms), false)
	for _, p := range []string{"", "00-" + parent[3:52] + "-00", "garbage", "00-" + parent[3:35] + "-0000000000000000-01"} {
		if s := StartNodeSend(p, t0); s != nil {
			t.Errorf("StartNodeSend(%q) started a span", p)
		}
	}
	var none *NodeSend
	none.Phase(phaseInputWritten, ms, true)
	none.End(t0, true)
	SendPhase(key, phaseDelivered, 30*ms, true)
	r.Stop()

	rc.mu.Lock()
	defer rc.mu.Unlock()
	spans := map[string][]*tracepb.Span{}
	for _, body := range rc.bodies["/v1/traces"] {
		var req coltrace.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rs := range req.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					spans[s.Name] = append(spans[s.Name], s)
				}
			}
		}
	}
	if len(spans[spanSend]) != 1 || len(spans[spanNode]) != 2 {
		t.Fatalf("%d message.send, %d message.node spans; want 1, 2", len(spans[spanSend]), len(spans[spanNode]))
	}
	send := spans[spanSend][0]
	if got := hex.EncodeToString(send.TraceId) + "-" + hex.EncodeToString(send.SpanId); got != parent[3:52] {
		t.Errorf("message.send is %s, the node was given %s", got, parent[3:52])
	}
	got := map[string]string{}
	for _, s := range spans[spanNode] {
		if string(s.TraceId) != string(send.TraceId) || string(s.ParentSpanId) != string(send.SpanId) {
			t.Errorf("message.node is not under message.send")
		}
		line := fmt.Sprintf("%d ms, status %v:", (s.EndTimeUnixNano-s.StartTimeUnixNano)/uint64(ms), s.Status.GetCode())
		for _, a := range s.Attributes {
			value := any(a.Value.GetIntValue())
			if v := a.Value.GetStringValue(); v != "" {
				value = v
			}
			line += fmt.Sprintf(" %s=%v", a.Key, value)
		}
		got[map[bool]string{true: "delivered", false: "refused"}[len(s.Attributes) > 2]] = line
	}
	want := map[string]string{
		"delivered": "9 ms, status STATUS_CODE_UNSET: persona.node.t.typing_locked=3 persona.node.t.start_attempt_failed=4 " +
			"persona.node.t.input_written=9 persona.send.outcome=ok",
		"refused": "2 ms, status STATUS_CODE_ERROR: persona.node.t.typing_locked=1 persona.send.outcome=failed",
	}
	for k := range want {
		if got[k] != want[k] {
			t.Errorf("%s: %s\nwant %s", k, got[k], want[k])
		}
	}
}
