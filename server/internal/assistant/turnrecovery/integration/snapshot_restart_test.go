package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

type snapshotHub struct {
	*recoveryHub
}

func (h *snapshotHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case "assistant.execution":
		return json.Marshal(proto.AssistantExecution{State: proto.ExecutionStopped, Source: "native"})
	case assistant.DeviceSessionItems:
		return json.Marshal(map[string]any{"items": []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "check logs", ClientMsgID: "owner-1"},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read"},
			{ID: "r1#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
		}, "history": "h1"})
	}
	return h.recoveryHub.DeviceCall(ctx, call)
}

// Across a real service restart, the continuation send carries the recorded
// per-turn snapshot while the conversation segment keeps no picked model.
func TestResumeSnapshotAcrossRestart(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	url, drop, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	database, sql, _ := pooltest.OpenObserved(t, url)
	st := repositorystore.New(database)
	seedConfig(t, st, "", true, nil)

	hub := &snapshotHub{recoveryHub: newRecoveryHub(nil)}
	hub.setSessions("box", proto.Session{MachineID: "box", SessionID: "s1", Assistant: true, Status: proto.StatusIdle, Launcher: "agy", Agent: "agy"})
	if err := database.AdoptConversation(ctx, "box", "s1", "segment-1", "agy", "h1"); err != nil {
		t.Fatal(err)
	}

	model, effort := "agy-model-a", "high"
	cfg := &db.TurnExecutionConfig{
		Launcher: "agy", Model: &model, Effort: &effort, ModelFingerprint: "fp-a",
	}
	// Fingerprint is the versioned hash of the actual adopted segment.
	adopted, err := database.LogicalConversation(ctx, "box", "s1")
	if err != nil || adopted == nil {
		t.Fatalf("adopted conversation: %v %v", adopted, err)
	}
	seg, ok := adopted.Active()
	if !ok {
		t.Fatal("no active segment")
	}
	route := adopted.Route(seg.ID)
	raw := "turn-execution-v1\x00" + seg.Engine + "\x00" + seg.Launcher + "\x00" + seg.Model + "\x00" +
		seg.Effort + "\x00" + seg.PermissionMode + "\x00" + route.Runtime + "\x00" + route.Channel
	fp := sha256.Sum256([]byte(raw))
	if err := database.RecordOwnerTurnInput(ctx, "box", "s1", "owner-1", 1, fp[:], fp[:], cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := sql.Exec(ctx, "UPDATE conversation_turn_executions SET created_at=$1, updated_at=$1", time.Now().Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}

	svc := newService(t, hub, st)
	serve, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); svc.Run(serve) }()
	defer func() { stop(); <-done }()

	deadline := time.Now().Add(20 * time.Second)
	var sends []map[string]any
	for time.Now().Before(deadline) {
		if s := hub.takeSends(); len(s) > 0 {
			sends = s
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(sends) != 1 {
		t.Fatalf("continuation sends = %d, want 1", len(sends))
	}
	if sends[0]["model"] != model || sends[0]["effort"] != effort || sends[0]["launcher"] != "agy" {
		t.Fatalf("continuation params = %+v, want A/%s", sends[0], effort)
	}

	conv, err := database.LogicalConversation(ctx, "box", "s1")
	if err != nil || conv == nil {
		t.Fatalf("conversation: %v %v", conv, err)
	}
	active, ok := conv.Active()
	if !ok || active.Model != "" || active.Effort != "" {
		t.Fatalf("segment pinned after resume: %+v ok=%v", active, ok)
	}
}
