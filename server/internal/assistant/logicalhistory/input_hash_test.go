package logicalhistory

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"testing"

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
		{"lang": "ja"},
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
	raw := json.RawMessage(`{"session_id":"new-side-id","parent":"phys-seg-2","record":"rec","agent":"agy"}`)
	got := PublicBranchOrAsideReply("assistant.aside", raw, "logical-1")
	var decoded map[string]any
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["session_id"] != "new-side-id" || decoded["parent"] != "logical-1" || decoded["record"] != "rec" {
		t.Fatalf("rewritten aside reply = %+v", decoded)
	}
	fork := json.RawMessage(`{"session_id":"branch-id","parent":"phys-seg-2"}`)
	if string(PublicBranchOrAsideReply("session.fork", fork, "logical-1")) != string(fork) {
		t.Fatalf("session.fork reply unexpectedly altered: %s", PublicBranchOrAsideReply("session.fork", fork, "logical-1"))
	}
	noParent := json.RawMessage(`{"session_id":"new-side-id"}`)
	if string(PublicBranchOrAsideReply("assistant.aside", noParent, "logical-1")) != string(noParent) {
		t.Fatalf("reply without parent unexpectedly altered: %s", PublicBranchOrAsideReply("assistant.aside", noParent, "logical-1"))
	}
}
