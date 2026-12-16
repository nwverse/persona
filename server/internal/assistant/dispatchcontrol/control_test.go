package dispatchcontrol

import (
	"context"
	"encoding/json"
	"testing"
)

func TestDispatchLiveGuards(t *testing.T) {
	ctx := context.Background()
	g := Gate{Mode: "live", Route: true, Wait: true, Handoff: true, Escalation: true, Authorized: true, Budget: true, SafePoint: true, Lease: "epoch", RequirementsAck: "q"}
	q := Snapshot{Todo: "t", Attempt: "a", Policy: "v1", Requirements: "q", Revision: "r", Phase: "execution", Kind: "complex_plan", Current: "one", Routes: []string{"one", "two"}, Trigger: "event", Failure: "failure", Signal: "quality"}
	n := func(v int) *int { return &v }
	for _, tc := range []struct {
		name, signal, action, route string
		count                       *int
		confirmed, allow            bool
	}{
		{"unknown", "quality", "handoff", "two", nil, false, false},
		{"negative", "quality", "handoff", "two", n(-1), false, false},
		{"first", "quality", "retry", "", n(1), false, true},
		{"early", "quality", "handoff", "two", n(1), false, false},
		{"second", "quality", "handoff", "two", n(2), false, true},
		{"third", "quality", "handoff", "two", n(3), false, false},
		{"extra", "quality", "keep", "", n(3), false, false},
		{"unconfirmed", "stalled", "handoff", "two", nil, false, false},
		{"confirmed", "stalled", "handoff", "two", nil, true, true},
		{"wait", "external", "wait", "", nil, false, true},
		{"ask", "decision", "ask", "", nil, false, true},
		{"injection", "quality", "handoff", "shell", n(2), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := q
			s.Signal, s.Failures, s.Confirmed = tc.signal, tc.count, tc.confirmed
			s = Seal(s)
			raw, _ := json.Marshal(Proposal{1, s.Key, s.Revision, s.Policy, tc.action, tc.route, "reason"})
			for _, mode := range []string{"off", "shadow", "live"} {
				gate := g
				gate.Mode = mode
				called := false
				_, err := Apply(ctx, s, raw, gate, func(_ context.Context, _ Snapshot, _ Proposal, _ Gate, key string) error {
					called = true
					if tc.action == "handoff" && key != Digest(s.Todo, s.Failure) {
						t.Fatal("failure key")
					}
					return nil
				})
				if called != (mode == "live" && tc.allow) || called && err != nil {
					t.Fatalf("%s called=%t err=%v", mode, called, err)
				}
			}
		})
	}
}

func TestDispatchReceiptAndLease(t *testing.T) {
	r := Receipt{"id", "m", "high"}
	for in, want := range map[Receipt]string{r: "matched", {"id", "m", ""}: "unknown", {"other", "m", "high"}: "unknown", {"id", "n", "high"}: "mismatch", {"id", "m", "low"}: "mismatch"} {
		if Match(r, in) != want {
			t.Fatal(in)
		}
	}
	n := 2
	s := Seal(Snapshot{Todo: "t", Revision: "r", Attempt: "a", Requirements: "q", Policy: "v1", Phase: "execution", Kind: "review", Routes: []string{"a", "b"}, Current: "a", Trigger: "x", Failure: "f", Signal: "quality", Failures: &n})
	b, _ := json.Marshal(Proposal{1, s.Key, "r", "v1", "handoff", "b", "next"})
	g := Gate{Mode: "live", Handoff: true, Escalation: true, Authorized: true, Budget: true, SafePoint: true, Lease: "epoch", RequirementsAck: "q"}
	for _, change := range []func(*Gate){func(v *Gate) { v.RequirementsAck = "old" }, func(v *Gate) { v.SafePoint = false }, func(v *Gate) { v.Lease = "" }, func(v *Gate) { v.Handoff = false }, func(v *Gate) { v.Escalation = false }, func(v *Gate) { v.Authorized = false }, func(v *Gate) { v.Budget = false }} {
		bad := g
		change(&bad)
		if _, err := Apply(context.Background(), s, b, bad, func(context.Context, Snapshot, Proposal, Gate, string) error { t.Fatal("committed"); return nil }); err == nil {
			t.Fatal("unsafe handoff")
		}
	}
	s.Revision = "new"
	if _, err := Validate(s, b); err == nil {
		t.Fatal("stale proposal")
	}
}

func TestDispatchExclusiveExecution(t *testing.T) {
	n := 2
	s := Seal(Snapshot{Todo: "t", Revision: "r", Attempt: "a", Requirements: "q", Policy: "v1", Phase: "execution", Kind: "complex_plan", Routes: []string{"first", "second"}, Current: "first", Trigger: "x", Failure: "f", Signal: "quality", Failures: &n})
	raw := func(s Snapshot) []byte {
		b, _ := json.Marshal(Proposal{1, s.Key, "r", "v1", "handoff", "second", "next"})
		return b
	}
	g := Gate{Mode: "live", Handoff: true, Escalation: true, Authorized: true, Budget: true, SafePoint: true, Lease: "old", RequirementsAck: "q"}
	ctx := context.Background()
	for _, changed := range []bool{false, true} {
		l := NewLease("old", "r", "q")
		calls := 0
		apply := func(s Snapshot) error {
			_, err := l.Execute(ctx, s, raw(s), g, func(_ context.Context, p Proposal, key string) (string, error) {
				calls++
				if l.Current("old", "r", "q") {
					t.Fatal("old session still owns writes")
				}
				if changed {
					l.Advance("r2", "q2")
				}
				return "new", nil
			})
			return err
		}
		if (apply(s) != nil) != changed {
			t.Fatal("transfer result")
		}
		if l.Current("new", "r", "q") == changed {
			t.Fatal("new lease not fenced correctly")
		}
		s.Trigger = "same-failure"
		if apply(Seal(s)) == nil || calls != 1 {
			t.Fatal("duplicate transfer")
		}
		s.Trigger = "x"
	}
}
