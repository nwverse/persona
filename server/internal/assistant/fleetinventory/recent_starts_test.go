package fleetinventory_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRecentStartsMergeReconcileAndExpiry(t *testing.T) {
	var book fleetinventory.RecentStarts
	base := time.Date(2026, 12, 24, 12, 45, 0, 0, time.UTC)

	book.Record("devbox", proto.Session{
		SessionID: "conv-new",
		Assistant: true,
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		UpdatedAt: base,
	}, base)
	// Non-assistant rows are ignored.
	book.Record("devbox", proto.Session{
		SessionID: "agent-only",
		Assistant: false,
		Status:    proto.StatusWorking,
	}, base)

	// Missing from node list -> merged in.
	merged := book.Merge("devbox", []proto.Session{{SessionID: "existing", Assistant: true}}, base.Add(time.Second), nil)
	if len(merged) != 2 || merged[1].SessionID != "conv-new" || merged[1].MachineID != "devbox" {
		t.Fatalf("Merge while absent = %+v, want existing + conv-new", merged)
	}

	// Real node row arrives -> node row wins and fallback is cleared.
	realRow := proto.Session{SessionID: "conv-new", Assistant: true, Status: proto.StatusIdle, Title: "Real title"}
	merged = book.Merge("devbox", []proto.Session{realRow}, base.Add(2*time.Second), nil)
	if len(merged) != 1 || merged[0].Title != "Real title" || merged[0].Status != proto.StatusIdle {
		t.Fatalf("Merge once listed = %+v, want real node row only", merged)
	}
	// Subsequent empty list does not resurrect the already-reconciled entry.
	merged = book.Merge("devbox", nil, base.Add(3*time.Second), nil)
	if len(merged) != 0 {
		t.Fatalf("Merge after reconciliation = %+v, want empty", merged)
	}

	// Forget and expiry remove entries.
	book.Record("devbox", proto.Session{SessionID: "conv-forget", Assistant: true, UpdatedAt: base}, base)
	book.Forget("", "conv-forget")
	if got := book.Merge("devbox", nil, base.Add(time.Second), nil); len(got) != 0 {
		t.Fatalf("Merge after Forget = %+v, want empty", got)
	}

	book.Record("devbox", proto.Session{SessionID: "conv-expire", Assistant: true, UpdatedAt: base}, base)
	if got := book.Merge("devbox", nil, base.Add(fleetinventory.RecentStartTTL), nil); len(got) != 0 {
		t.Fatalf("Merge after TTL = %+v, want empty", got)
	}
}

func TestRecentStartsRecordSessionAndAliasReconcile(t *testing.T) {
	var book fleetinventory.RecentStarts
	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	book.RecordSession("devbox", proto.Session{
		SessionID: "agent-new",
		Agent:     "claude",
		Status:    proto.StatusIdle,
		Starting:  true,
		UpdatedAt: base,
	}, base)

	// Missing from node list -> coding Agent is merged in.
	merged := book.Merge("devbox", []proto.Session{{SessionID: "existing", Agent: "claude"}}, base.Add(time.Second), nil)
	if len(merged) != 2 || merged[1].SessionID != "agent-new" || merged[1].MachineID != "devbox" || !merged[1].Starting {
		t.Fatalf("Merge while absent = %+v, want existing + agent-new", merged)
	}

	// Node lists the session under a canonical ID that carries agent-new as an alias -> clears fallback.
	aliased := proto.Session{SessionID: "agent-canonical", Agent: "claude", Status: proto.StatusWorking}
	aliased.SetAliases([]string{"agent-new"})
	merged = book.Merge("devbox", []proto.Session{aliased}, base.Add(2*time.Second), nil)
	if len(merged) != 1 || merged[0].SessionID != "agent-canonical" {
		t.Fatalf("Merge after aliased real row = %+v, want canonical row only", merged)
	}
	if after := book.Merge("devbox", nil, base.Add(3*time.Second), nil); len(after) != 0 {
		t.Fatalf("Merge after alias reconciliation resurrected entry: %+v", after)
	}

	// Entry carrying its own aliases: Lookup, Merge (node lists alias as primary ID), and Forget by alias + sameMachine.
	sameMachine := func(a, b string) bool {
		return (a == "devbox" || a == "devbox-alias") && (b == "devbox" || b == "devbox-alias")
	}
	withOwnAlias := proto.Session{SessionID: "agent-primary", Agent: "claude", Status: proto.StatusWorking, UpdatedAt: base}
	withOwnAlias.SetAliases([]string{"agent-alt"})
	book.RecordSession("devbox", withOwnAlias, base)

	got, ok := book.Lookup("devbox-alias", "agent-alt", base.Add(time.Second), sameMachine)
	if !ok || got.SessionID != "agent-primary" || got.MachineID != "devbox-alias" {
		t.Fatalf("Lookup by alias+sameMachine = (%+v, ok=%v), want agent-primary", got, ok)
	}
	// Node lists the session using the retained entry's alias as primary ID -> no duplicate row and entry is cleared.
	merged = book.Merge("devbox-alias", []proto.Session{{SessionID: "agent-alt", Agent: "claude", Status: proto.StatusWorking}}, base.Add(2*time.Second), sameMachine)
	if len(merged) != 1 || merged[0].SessionID != "agent-alt" {
		t.Fatalf("Merge when node lists entry alias as primary ID = %+v, want single agent-alt row", merged)
	}
	if after := book.Merge("devbox", nil, base.Add(3*time.Second), sameMachine); len(after) != 0 {
		t.Fatalf("Merge after own-alias reconciliation resurrected entry: %+v", after)
	}

	// Forget by alias and aliased machine ID removes the retained entry.
	book.RecordSession("devbox", withOwnAlias, base)
	book.Forget("devbox-alias", "agent-alt", sameMachine)
	if _, found := book.Lookup("devbox", "agent-primary", base.Add(time.Second), sameMachine); found {
		t.Fatal("Forget by alias + sameMachine did not clear retained entry")
	}
}

func TestParseSessionsListProbe(t *testing.T) {
	aliased := proto.Session{SessionID: "canon-1", Agent: "claude"}
	aliased.SetAliases([]string{"alias-1"})
	withAlias, _ := json.Marshal(map[string]any{"sessions": []proto.Session{aliased}})
	incompleteEmpty := json.RawMessage(`{"sessions":[],"incomplete":true}`)
	incompletePresent := json.RawMessage(`{"sessions":[{"session_id":"worker-1"}],"incomplete":true}`)
	completeAbsent := json.RawMessage(`{"sessions":[{"session_id":"other-1"}]}`)

	cases := []struct {
		name           string
		raw            json.RawMessage
		id             string
		matchPrefix    bool
		wantListed     bool
		wantIncomplete bool
		wantValid      bool
	}{
		{"complete absent", completeAbsent, "worker-1", false, false, false, true},
		{"incomplete absent", incompleteEmpty, "worker-1", false, false, true, true},
		{"incomplete present", incompletePresent, "worker-1", false, true, true, true},
		{"alias match", withAlias, "alias-1", false, true, false, true},
		{"prefix match", completeAbsent, "other-", true, true, false, true},
		{"empty id rejected", completeAbsent, "", true, false, false, false},
		{"whitespace id rejected", completeAbsent, "   \t ", true, false, false, false},
		{"missing sessions field", json.RawMessage(`{"incomplete":false}`), "worker-1", false, false, false, false},
		{"malformed incomplete flag", json.RawMessage(`{"sessions":[],"incomplete":"yes"}`), "worker-1", false, false, false, false},
		{"malformed json", json.RawMessage(`{"sessions":`), "worker-1", false, false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			listed, incomplete, valid := fleetinventory.ParseSessionsListProbe(tc.raw, tc.id, tc.matchPrefix)
			if listed != tc.wantListed || incomplete != tc.wantIncomplete || valid != tc.wantValid {
				t.Fatalf("ParseSessionsListProbe = (listed=%v, incomplete=%v, valid=%v), want (%v, %v, %v)",
					listed, incomplete, valid, tc.wantListed, tc.wantIncomplete, tc.wantValid)
			}
		})
	}
}

func TestProbeNodeSession(t *testing.T) {
	ctx := context.Background()
	errUnknown := errors.New("unknown method")
	isUnknown := func(err error, _ string) bool { return errors.Is(err, errUnknown) }

	t.Run("sessions.exists confirmed absent does not trip machine", func(t *testing.T) {
		missing, trip, _, _, hasFB := fleetinventory.ProbeNodeSession(ctx, "s1", false, true,
			func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
				if method != devicewire.MethodSessionsExists {
					t.Fatalf("unexpected method %s", method)
				}
				return json.RawMessage(`{"exists":false}`), nil
			}, isUnknown)
		if !missing || trip || hasFB {
			t.Fatalf("got (missing=%v, trip=%v, hasFB=%v), want (true, false, false)", missing, trip, hasFB)
		}
	})

	t.Run("sessions.exists transport error trips machine", func(t *testing.T) {
		missing, trip, _, _, hasFB := fleetinventory.ProbeNodeSession(ctx, "s1", false, true,
			func(_ context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
				return nil, errors.New("deadline exceeded")
			}, isUnknown)
		if missing || !trip || hasFB {
			t.Fatalf("got (missing=%v, trip=%v, hasFB=%v), want (false, true, false)", missing, trip, hasFB)
		}
	})

	t.Run("unknown sessions.exists falls back to sessions.list and returns reusable snapshot", func(t *testing.T) {
		missing, trip, fb, fbComplete, hasFB := fleetinventory.ProbeNodeSession(ctx, "s1", false, true,
			func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
				if method == devicewire.MethodSessionsExists {
					return nil, errUnknown
				}
				if method != assistantwire.DeviceSessionsList {
					t.Fatalf("unexpected fallback method %s", method)
				}
				return json.RawMessage(`{"sessions":[{"session_id":"other"}]}`), nil
			}, isUnknown)
		if !missing || trip || !hasFB || !fbComplete || len(fb) != 1 || fb[0].SessionID != "other" {
			t.Fatalf("got (missing=%v, trip=%v, hasFB=%v, fbComplete=%v, fb=%+v)", missing, trip, hasFB, fbComplete, fb)
		}
	})

	t.Run("incomplete sessions.list fallback fails closed without tripping transport", func(t *testing.T) {
		missing, trip, _, fbComplete, hasFB := fleetinventory.ProbeNodeSession(ctx, "s1", false, false,
			func(_ context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(`{"sessions":[],"incomplete":true}`), nil
			}, isUnknown)
		if missing || trip || !hasFB || fbComplete {
			t.Fatalf("got (missing=%v, trip=%v, hasFB=%v, fbComplete=%v), want (false, false, true, false)", missing, trip, hasFB, fbComplete)
		}
	})
}

func TestMarshalSessionsListReply(t *testing.T) {
	list := []proto.Session{{SessionID: "s2"}, {SessionID: "s1"}}
	muted := map[string]bool{"s1": true, "s2": true}

	rawComplete, err := fleetinventory.MarshalSessionsListReply(list, muted, true)
	if err != nil {
		t.Fatalf("MarshalSessionsListReply(complete): %v", err)
	}
	var gotComplete struct {
		Sessions   []proto.Session `json:"sessions"`
		Muted      []string        `json:"muted"`
		Incomplete *bool           `json:"incomplete"`
	}
	if err := json.Unmarshal(rawComplete, &gotComplete); err != nil {
		t.Fatalf("unmarshal complete reply: %v", err)
	}
	if gotComplete.Incomplete != nil {
		t.Fatalf("complete reply unexpectedly carried incomplete=%v", *gotComplete.Incomplete)
	}
	if len(gotComplete.Muted) != 2 || gotComplete.Muted[0] != "s2" || gotComplete.Muted[1] != "s1" {
		t.Fatalf("muted order = %v, want [s2 s1]", gotComplete.Muted)
	}

	rawIncomplete, err := fleetinventory.MarshalSessionsListReply(nil, nil, false)
	if err != nil {
		t.Fatalf("MarshalSessionsListReply(incomplete): %v", err)
	}
	var gotIncomplete struct {
		Sessions   json.RawMessage `json:"sessions"`
		Incomplete bool            `json:"incomplete"`
	}
	if err := json.Unmarshal(rawIncomplete, &gotIncomplete); err != nil || !gotIncomplete.Incomplete || string(gotIncomplete.Sessions) != "[]" {
		t.Fatalf("incomplete reply = %s (err=%v), want incomplete=true and sessions=[]", rawIncomplete, err)
	}
}
