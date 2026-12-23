package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type codePlanTestConnector struct {
	platformtest.GuestExt
	svc    *assistant.Service
	writes atomic.Int32
}

func (*codePlanTestConnector) AgentTools(context.Context, bool) ([]proto.Tool, []proto.Tool) {
	return nil, []proto.Tool{{Name: "mail_send"}}
}

func (*codePlanTestConnector) ConnectorTool(name string) bool      { return name == "mail_send" }
func (*codePlanTestConnector) ToolAccess(name string) (bool, bool) { return name == "mail_send", false }

func (e *codePlanTestConnector) CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, _ bool) (proto.ToolResult, bool) {
	if name != "mail_send" {
		return proto.ToolResult{}, false
	}
	ix := proto.Interaction{ID: "ix_code_plan_mail", MachineID: machine, SessionID: session, Kind: proto.IxPermission,
		ToolName: name, ToolInput: args, DecisionClass: proto.DecisionOutward, OutwardWrite: true, ExpiresAt: time.Now().Add(time.Minute)}
	out, err := e.svc.AskPreparedCard(ctx, ix, approvalops.Operation{Apply: func(_ context.Context, answer proto.Resolution) (string, error) {
		if !answer.UserAllowed() {
			return "", approvalops.ErrNotApplied
		}
		if strings.Contains(string(args), `"body":"fail"`) {
			return "", approvalops.ErrNotApplied
		}
		e.writes.Add(1)
		return "sent", nil
	}})
	if err != nil {
		return proto.TextResult(err.Error(), true), true
	}
	return proto.TextResult(out.Text, false), true
}

func TestCodePlanSingleCardStopsAfterFirstFailedItem(t *testing.T) {
	const machine, session = "server", "m1"
	store := newDurableBatchMemStore()
	if err := store.PutSetting(t.Context(), "assistant", assistant.Settings{
		MachineID: machine, Main: session, CodeModeLevel: assistantwire.CodeModeLevelWrite,
		OwnerReplyApproval: new(true), OwnerApprovalPhrases: []string{"Yes"},
	}); err != nil {
		t.Fatal(err)
	}
	hub := newFleetTestHub(false, assistant.Device{ID: machine, Name: "Computer", Online: true, Reachable: true})
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Devices: &fleetTestDevices{hub: hub}})
	ext := &codePlanTestConnector{svc: s}
	s.SetExtensions(ext)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	readCall := func(op string, args json.RawMessage) proto.ToolResult {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"assistant": true, "session_id": session, "name": "owner_action_prepare",
			"args": args, "op_id": op, "code_write_hash": "1234567890abcdef"})
		if err != nil {
			t.Fatal(err)
		}
		result, handled, err := s.NodeRequest(ctx, machine, "mcp.call", raw)
		if err != nil || !handled {
			t.Fatalf("MCP call = %v, handled=%v err=%v", result, handled, err)
		}
		return result.(proto.ToolResult)
	}
	args := json.RawMessage(`{"items":[{"tool":"mail_send","input":{"body":"first"}},
		{"tool":"mail_send","input":{"body":"fail"}},{"tool":"mail_send","input":{"body":"third"}}]}`)
	res := readCall("prepare-1", args)
	if res.PendingApproval == nil || res.PendingApproval.PlanID == "" {
		t.Fatalf("plan preparation = %+v", res)
	}
	var card proto.Interaction
	select {
	case card = <-hub.cards:
	case <-ctx.Done():
		t.Fatal("approval card was not published")
	}
	if card.ID != res.PendingApproval.ApprovalID.String() || !card.OutwardWrite ||
		card.DecisionClass != proto.DecisionOutward || !strings.Contains(card.Summary, `"third"`) || ext.writes.Load() != 0 {
		t.Fatalf("unexpected preview or early execution: %+v, writes=%d", card, ext.writes.Load())
	}
	if reply, err := s.SendParams(ctx, assistant.SendParams{MachineID: machine, SessionID: session, Human: true,
		Params: map[string]any{"text": "Yes", "client_msg_id": "approve-code-plan", "approval_reply_to": card.ID}}); err != nil || reply["owner_approval_handled"] != card.ID {
		t.Fatalf("owner decision = %+v, err=%v", reply, err)
	}
	book, _ := ownercard.NewActionBook(store)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		batch, found, err := book.Batch(ctx, string(res.PendingApproval.PlanID))
		if found && err == nil && batch.Items[0].Outcome == "done" && batch.Items[1].Outcome == "failed" && batch.Items[2].State == ownercard.ActionStopped {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("unexpected plan result: %+v, err=%v", batch.Items, err)
		}
	}
	statusArgs, _ := json.Marshal(map[string]string{"plan_id": string(res.PendingApproval.PlanID)})
	status := readCall("status-1", statusArgs)
	if status.IsError || !strings.Contains(status.Content[0].Text, `"outcome":"stopped"`) {
		t.Fatalf("status = %+v", status)
	}
	// The preparation's op_id may replay a receipt but cannot recreate the plan.
	_ = readCall("prepare-1", args)
	if ext.writes.Load() != 1 {
		t.Fatalf("plan wrote again: writes=%d", ext.writes.Load())
	}
	select {
	case card = <-hub.cards:
		t.Fatalf("plan published an additional approval: %s", card.ID)
	default:
	}
}
