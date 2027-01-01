package ccplugin

import (
	"context"
	"testing"
	"time"
)

func TestPermissionPollKeepsResidentOutcome(t *testing.T) {
	for _, tc := range []struct {
		action               string
		decided, retry, send bool
	}{
		{"retry", false, true, false},
		{"retry", true, true, false},
		{"passthrough", false, false, false},
		{"decide", true, false, true},
		{"decide", false, false, false},
	} {
		reply := Resume(tc.action, tc.decided)
		if reply.Retry() != tc.retry || reply.SendDecision() != tc.send {
			t.Fatalf("%s, has decision %t: retry=%t send=%t", tc.action, tc.decided, reply.Retry(), reply.SendDecision())
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ready := make(chan struct{})
	ticket := Permission{wait: time.Minute}
	if ticket.Wait(ctx, ready) {
		t.Fatal("a lost poll completed the underlying approval")
	}
	close(ready)
	if !ticket.Wait(t.Context(), ready) {
		t.Fatal("a renewed poll lost the completed approval")
	}
}

func TestCompletionReceiptDoesNotMatchOtherCallsByInput(t *testing.T) {
	const payload = `{"session_id":"33333333-3333-4333-8333-333333333333","tool_name":"Bash","tool_input":{"command":"pwd"},`
	for _, tc := range []struct {
		extra                    string
		fallback, terminal, turn bool
	}{
		{`"reason":"post_tool_use"}`, true, true, false},
		{`"req_id":"one","reason":"post_tool_use"}`, false, true, false},
		{`"req_ids":["two"],"reason":"turn_complete"}`, false, false, true},
		{`"req_id":"one","reason":"permission_denied"}`, false, false, false},
	} {
		receipt, ok := (Request{body: []byte(payload + tc.extra)}).Receipt()
		if !ok || (receipt.Key() != "") != tc.fallback || receipt.TerminalApproval() != tc.terminal || receipt.TurnComplete() != tc.turn {
			t.Fatalf("%s: valid=%v key=%q terminal=%v turn=%v", tc.extra, ok, receipt.Key(), receipt.TerminalApproval(), receipt.TurnComplete())
		}
	}
	if _, ok := (Request{body: []byte(`{"session_id":"../invalid"}`)}).Receipt(); ok {
		t.Fatal("accepted an invalid completion session")
	}
}
