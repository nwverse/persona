package logicalhistory

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCanonicalizeLogicalInputParams(t *testing.T) {
	marshal := func(p map[string]any) string {
		t.Helper()
		body, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	hash := func(p map[string]any) [sha256.Size]byte {
		return sha256.Sum256([]byte(marshal(CanonicalizeLogicalInputParams(p))))
	}
	input := map[string]any{
		"text": "hello", "message_source": map[string]any{"kind": "conversation"}, "once_id": "relay",
		"client_msg_id": "input", "resume_only": true, "attachments": []string{"image"}, "kind": "text",
		"content_taint": map[string]any{"origin": "external"}, "future_content": "retained",
	}
	want := hash(input)
	if want != sha256.Sum256([]byte(marshal(input))) {
		t.Fatal("canonicalization dropped input content")
	}
	for _, policy := range []map[string]any{
		{"orchestrator": map[string]any{"planner": "first", "executor": "second"}},
		{"orchestrator": map[string]any{"planner": "second", "executor": "first"}},
		{"agy_mode": "boost"},
		{"agy_mode": "teamwork"},
		{"agy_mode": "swarm"},
		{"lang": "ja"},
		{models.NamedModelParam: true},
		{models.NamedModelParam: false},
	} {
		attempt := maps.Clone(input)
		maps.Copy(attempt, policy)
		before := marshal(attempt)
		if hash(attempt) != want || marshal(QueuedInputParams(attempt)) != before || marshal(attempt) != before {
			t.Errorf("policy %v changed the receipt or was lost during dispatch", policy)
		}
	}
	attempt := maps.Clone(input)
	maps.Copy(attempt, map[string]any{
		"launcher": "first", "model": "one", "effort": "low", "speed": "fast", "runtime": "first",
		"channel": "a", "model_aliases": []string{"one"}, "model_source": "main", "exec": map[string]any{"runtime": "first"},
		"model_fingerprint": "model", "proc_fingerprint": "process", "is_main": true, "is_leader": false,
		"follows_setting": true, "claude_interactive": true, "tui_submit_confirm": false, "main_compact_window": 100,
		"idle_compaction": true, "cache_keepalive": true, "interject": true, "interject_background": false,
		"supervision_instructions": "old", "supervision_role": "main", "direct_leader": true, "style_instructions": "old",
		"system_prompt": "old router prompt", "session_profile": "router",
		"categories": []string{"work"}, "origin_known": true, "inbox_permission_mode": "plan", "hold_pushes": true,
		"content_taint": map[string]any{"origin": "external", "marked_at": "first"},
	})
	before := marshal(attempt)
	if hash(attempt) != want || marshal(attempt) != before {
		t.Fatal("execution policy changed the digest or the caller's parameters")
	}
	queued := QueuedInputParams(attempt)
	if queued["interject_background"] != false || queued["inbox_permission_mode"] != "plan" || queued["supervision_role"] != nil {
		t.Fatalf("dispatch policy changed: %v", queued)
	}
	retry := maps.Clone(input)
	retry["launcher"], retry["model"], retry["runtime"], retry["channel"] = "second", "two", "second", "b"
	if hash(retry) != want {
		t.Fatal("switch changed input identity")
	}
	for key := range input {
		changed := maps.Clone(retry)
		changed[key] = "changed"
		if hash(changed) == want {
			t.Errorf("changed %s reused a receipt", key)
		}
	}
}

func TestInputReceiptError(t *testing.T) {
	for code, err := range map[string]error{
		"message_identity_reused": InputReceiptError("", fmt.Errorf("enqueue: %w", db.ErrMessageIdentityReused)),
		"input_dismissed":         InputReceiptError(db.ConversationInputDismissed, nil),
	} {
		var refusal *rpc.Error
		if !errors.As(err, &refusal) || refusal.Code != code || string(refusal.Data) != `{"delivered":"none"}` {
			t.Errorf("%s refusal = %#v", code, err)
		}
	}
	transient := errors.New("store unavailable")
	if InputReceiptError("accepted", nil) != nil || InputReceiptError("", transient) != transient {
		t.Fatal("unrelated receipt outcome changed")
	}
}

func TestInputTransportTimeoutOnlyAffectsDispatch(t *testing.T) {
	call := devicewire.NodeCall{Method: "session.send", TimeoutMS: 5000, Submission: &devicewire.Submission{ID: "input"}}
	ctx := WithLogicalTransport(t.Context(), call.Method, call)
	identity := InputTransport(ctx, true)
	queued := InputTransport(ctx, false)
	if identity == nil || queued == nil || identity.TimeoutMS != 0 || queued.TimeoutMS != call.TimeoutMS {
		t.Fatalf("identity = %+v, queued = %+v", identity, queued)
	}
	if identity.Submission != call.Submission || queued.Submission != call.Submission {
		t.Fatal("transport lost submission provenance")
	}
}

func TestCloneLogicalMethodParamsAside(t *testing.T) {
	active := logwire.Segment{ID: "seg-2", Ordinal: 2, MachineID: "box", SessionID: "phys-seg-2", State: "active"}
	same := logwire.Segment{ID: "seg-1", Ordinal: 1, MachineID: "box", SessionID: "logical-1", State: "active"}

	got := CloneLogicalMethodParams("assistant.aside", map[string]any{"session_id": "logical-1", "title": "q"}, "logical-1", active)
	if got["session_id"] != "phys-seg-2" || got["side_of"] != "logical-1" {
		t.Fatalf("switched aside params = %+v, want session_id=phys-seg-2 side_of=logical-1", got)
	}
	if unchanged := CloneLogicalMethodParams("assistant.aside", map[string]any{"session_id": "logical-1"}, "logical-1", same); unchanged["side_of"] != nil {
		t.Fatalf("unswitched aside added unexpected side_of: %+v", unchanged)
	}
	if send := CloneLogicalMethodParams("session.send", map[string]any{"session_id": "logical-1"}, "logical-1", active); send["side_of"] != nil {
		t.Fatalf("non-aside method added unexpected side_of: %+v", send)
	}
	if preset := CloneLogicalMethodParams("assistant.aside", map[string]any{"session_id": "logical-1", "side_of": "custom"}, "logical-1", active); preset["side_of"] != "custom" {
		t.Fatalf("existing side_of overwritten: %+v", preset)
	}
}

func TestPublicBranchOrAsideReply(t *testing.T) {
	sameMachine := func(a, b string) bool { return a == b }
	sameBoxConv := &db.LogicalConversation{
		MachineID: "box", SessionID: "logical-1",
		Segments: []logwire.Segment{
			{ID: "seg-1", Ordinal: 1, MachineID: "box", SessionID: "logical-1", State: "retired"},
			{ID: "seg-2", Ordinal: 2, MachineID: "box", SessionID: "phys-seg-2", State: "active"},
		},
	}
	sameActive := sameBoxConv.Segments[1]

	// Same-machine updated node already returns parent=logical-1 and source=phys-seg-2: keep untouched.
	newNodeRaw := json.RawMessage(`{"session_id":"","parent":"logical-1","source":"phys-seg-2","record":"rec","agent":"agy"}`)
	if got := PublicBranchOrAsideReply("assistant.aside", newNodeRaw, sameBoxConv, sameActive, sameMachine); string(got) != string(newNodeRaw) {
		t.Fatalf("same-machine updated node reply altered: %s", got)
	}

	// Same-machine older node ignores side_of and returns parent=phys-seg-2 without source:
	// keep untouched so assistant.aside_link passes side_of=phys-seg-2 and preserves old-node restriction inheritance.
	oldNodeRaw := json.RawMessage(`{"session_id":"","parent":"phys-seg-2","record":"rec","agent":"agy"}`)
	if got := PublicBranchOrAsideReply("assistant.aside", oldNodeRaw, sameBoxConv, sameActive, sameMachine); string(got) != string(oldNodeRaw) {
		t.Fatalf("same-machine old node reply altered: %s", got)
	}

	// Cross-machine active segment: side chat starts on c.MachineID where remote phys-seg-3 does not exist.
	// Rewrite parent to logical-1 and swap source to newest local segment on c.MachineID (phys-local-2).
	crossConv := &db.LogicalConversation{
		MachineID: "box", SessionID: "logical-1",
		Segments: []logwire.Segment{
			{ID: "seg-1", Ordinal: 1, MachineID: "box", SessionID: "logical-1", State: "retired"},
			{ID: "seg-2", Ordinal: 2, MachineID: "box", SessionID: "phys-local-2", State: "retired"},
			{ID: "seg-3", Ordinal: 3, MachineID: "remote", SessionID: "phys-remote-3", State: "active"},
		},
	}
	crossRaw := json.RawMessage(`{"session_id":"","parent":"phys-remote-3","source":"phys-remote-3","record":"rec","agent":"agy"}`)
	crossGot := PublicBranchOrAsideReply("assistant.aside", crossRaw, crossConv, crossConv.Segments[2], sameMachine)
	var decoded map[string]any
	if err := json.Unmarshal(crossGot, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["parent"] != "logical-1" || decoded["source"] != "phys-local-2" || decoded["record"] != "rec" {
		t.Fatalf("cross-machine rewritten reply = %+v, want parent=logical-1 source=phys-local-2", decoded)
	}

	// Cross-machine with only root segment on c.MachineID: rewrite parent to logical-1 and drop remote source.
	crossRootOnly := &db.LogicalConversation{
		MachineID: "box", SessionID: "logical-1",
		Segments: []logwire.Segment{
			{ID: "seg-1", Ordinal: 1, MachineID: "box", SessionID: "logical-1", State: "retired"},
			{ID: "seg-2", Ordinal: 2, MachineID: "remote", SessionID: "phys-remote-2", State: "active"},
		},
	}
	crossRootGot := PublicBranchOrAsideReply("assistant.aside", crossRaw, crossRootOnly, crossRootOnly.Segments[1], sameMachine)
	decoded = nil
	if err := json.Unmarshal(crossRootGot, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["parent"] != "logical-1" || decoded["source"] != nil {
		t.Fatalf("cross-machine root-only reply = %+v, want parent=logical-1 and omitted source", decoded)
	}

	fork := json.RawMessage(`{"session_id":"branch-id","parent":"phys-remote-3"}`)
	if string(PublicBranchOrAsideReply("session.fork", fork, crossConv, crossConv.Segments[2], sameMachine)) != string(fork) {
		t.Fatalf("session.fork reply unexpectedly altered: %s", PublicBranchOrAsideReply("session.fork", fork, crossConv, crossConv.Segments[2], sameMachine))
	}
	noParent := json.RawMessage(`{"session_id":"new-side-id"}`)
	if string(PublicBranchOrAsideReply("assistant.aside", noParent, crossConv, crossConv.Segments[2], sameMachine)) != string(noParent) {
		t.Fatalf("reply without parent unexpectedly altered: %s", PublicBranchOrAsideReply("assistant.aside", noParent, crossConv, crossConv.Segments[2], sameMachine))
	}
}
