package devicewire

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestBackfillReadContext(t *testing.T) {
	if IsBackfillRead(nil) {
		t.Fatal("nil context must default to foreground (not backfill)")
	}
	if IsBackfillRead(context.Background()) {
		t.Fatal("unmarked context must default to foreground (not backfill)")
	}
	bg := WithBackfillRead(context.Background())
	if !IsBackfillRead(WithBackfillRead(nil)) || !IsBackfillRead(bg) {
		t.Fatal("WithBackfillRead must mark context as backfill")
	}
	if !IsBackfillCall(bg, "session.items") {
		t.Fatal("IsBackfillCall must be true for marked session.items")
	}
	if IsBackfillCall(context.Background(), "session.items") || IsBackfillCall(bg, "session.image") {
		t.Fatal("IsBackfillCall must be false for unmarked or non-session.items calls")
	}
	if IsBackfillRead(WithBackfillCall(context.Background(), "session.items", false)) {
		t.Fatal("WithBackfillCall(false) must leave context foreground")
	}
	if !IsBackfillRead(WithBackfillCall(context.Background(), "session.items", true)) {
		t.Fatal("WithBackfillCall(true) must mark session.items context as backfill")
	}
	if IsBackfillRead(WithBackfillCall(context.Background(), "session.image", true)) {
		t.Fatal("WithBackfillCall(true) must not mark non-session.items methods")
	}
	tctx, cancel := WithBackfillTimeout(context.Background(), "session.items", true, time.Second)
	defer cancel()
	if !IsBackfillRead(tctx) {
		t.Fatal("WithBackfillTimeout must preserve backfill mark under timeout")
	}
	if _, hasDeadline := tctx.Deadline(); !hasDeadline {
		t.Fatal("WithBackfillTimeout with positive timeout must set deadline")
	}
	nctx, ncancel := WithBackfillTimeout(context.Background(), "session.items", false, 0)
	defer ncancel()
	if IsBackfillRead(nctx) {
		t.Fatal("WithBackfillTimeout(false, 0) must stay foreground")
	}
	if _, hasDeadline := nctx.Deadline(); hasDeadline {
		t.Fatal("WithBackfillTimeout with zero timeout must not set deadline")
	}
}

func TestNodeCallBackfillWireCompatibility(t *testing.T) {
	// Legacy sender omitting "backfill" must default to foreground (false).
	var legacy NodeCall
	if err := json.Unmarshal([]byte(`{"machine_id":"m1","method":"session.items","params":{"session_id":"s1","after_seq":0,"limit":500}}`), &legacy); err != nil {
		t.Fatalf("unmarshal legacy NodeCall: %v", err)
	}
	if legacy.Backfill {
		t.Fatal("legacy NodeCall without backfill field must default to Backfill=false")
	}

	// Foreground NodeCall must omit "backfill" for rolling-upgrade compatibility.
	fgBytes, err := json.Marshal(NodeCall{
		MachineID: "m1",
		Method:    "session.items",
		Params:    json.RawMessage(`{"session_id":"s1","after_seq":0,"limit":500}`),
	})
	if err != nil {
		t.Fatalf("marshal foreground NodeCall: %v", err)
	}
	if strings.Contains(string(fgBytes), `"backfill"`) {
		t.Fatalf("foreground NodeCall should omit backfill field, got %s", fgBytes)
	}

	// Explicit backfill NodeCall must round-trip Backfill=true.
	bgBytes, err := json.Marshal(NodeCall{
		MachineID: "m1",
		Method:    "session.items",
		Params:    json.RawMessage(`{"session_id":"s1","after_seq":0,"limit":500}`),
		Backfill:  true,
	})
	if err != nil {
		t.Fatalf("marshal backfill NodeCall: %v", err)
	}
	var roundTrip NodeCall
	if err := json.Unmarshal(bgBytes, &roundTrip); err != nil {
		t.Fatalf("unmarshal backfill NodeCall: %v", err)
	}
	if !roundTrip.Backfill {
		t.Fatalf("expected round-tripped Backfill=true, got %+v (wire=%s)", roundTrip, bgBytes)
	}
}
