package assistant

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestConversationSourceOwnerAndAssistant(t *testing.T) {
	_, digest, ok := assistantshare.PrepareOwnerTypedReceipt("Choose blue")
	if !ok {
		t.Fatal("receipt")
	}
	r := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{{ClientMsgID: "send", ContentDigest: digest}})
	turn := false
	input := proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "send", Text: "Choose blue"}
	if conversationLine(input, r, true, &turn) != "User: Choose blue" || conversationLine(proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Done"}, r, false, &turn) != "Assistant: Done" {
		t.Fatal("missing owner turn")
	}
}

func TestConversationSourceExcludedItems(t *testing.T) {
	for name, it := range map[string]proto.Item{
		"system":      {Role: "system", Kind: proto.KindText},
		"supervision": {Role: "user", Kind: proto.KindText, Wake: true},
		"output":      {Role: "assistant", Kind: proto.KindToolResult},
		"placeholder": {Role: "assistant", Kind: proto.KindText, RuntimePlaceholder: true},
		"compact":     {Role: "assistant", Kind: proto.KindText, Compact: &proto.Compact{}},
		"subagent":    {Role: "assistant", Kind: proto.KindText, Task: &proto.TaskNote{}},
		"unverified":  {Role: "user", Kind: proto.KindText},
	} {
		t.Run(name, func(t *testing.T) {
			it.Text = "private"
			turn := true
			if conversationLine(it, conversationhistory.OwnerReceipts{}, false, &turn) != "" {
				t.Fatal("unexpected text")
			}
		})
	}
}

func TestConversationSourceOwnerCard(t *testing.T) {
	at := time.Date(2026, 1, 2, 14, 3, 7, 0, time.UTC)
	rec := db.InteractionRecord{
		Status: "resolved", EndedBy: db.EndedByDevice, ResolvedAt: &at,
		AnsweredVia: &db.CardAnswerer{Kind: db.AnsweredOnDevice, Owner: true},
		Interaction: proto.Interaction{Kind: proto.IxQuestion, ToolName: "ask_user", DecisionClass: proto.DecisionDirection, CreatedAt: at.Add(-time.Hour), TaskTitle: "Paint", Questions: []proto.Question{{Question: "Color?"}, {Question: "Finish?"}}},
		Resolution:  &proto.Resolution{Answers: map[string]string{"Color?": "Blue", "Finish?": "Matte"}},
	}
	for _, want := range []string{"Paint", "Color?", "Blue", "Finish?", "Matte", "2026-01-02T14:03:07Z"} {
		if !strings.Contains(ownerCardText(rec), want) {
			t.Fatal(want)
		}
	}
	rec.AnsweredVia.Owner = false
	if ownerCardText(rec) != "" {
		t.Fatal("non-owner")
	}
	rec.AnsweredVia.Owner = true
	rec.Resolution.AnsweredBy = proto.AnsweredByAssistant
	if ownerCardText(rec) != "" {
		t.Fatal("delegated answer")
	}
}

func TestConversationSourceCredentials(t *testing.T) {
	if safeConversationText("password = example") {
		t.Fatal("credential reached memory")
	}
}

func TestConversationSourceWorkerAndMainScope(t *testing.T) {
	if conversationRoleAllowed(false, false, "work") || conversationRoleAllowed(false, false, "") {
		t.Fatal("worker")
	}
	if conversationRoleAllowed(true, false, "work") || !conversationRoleAllowed(true, false, "") || !conversationRoleAllowed(false, true, "work") {
		t.Fatal("main or direction")
	}
}

func TestConversationSourceActionAndAutomatedReply(t *testing.T) {
	var receipts conversationhistory.OwnerReceipts
	turn := true
	action := proto.Item{Kind: proto.KindToolUse, Role: "assistant", ToolName: "read", Text: "arguments"}
	if conversationLine(action, receipts, false, &turn) != "Action: read" {
		t.Fatal("action")
	}
	conversationLine(proto.Item{Kind: proto.KindText, Role: "user", Wake: true}, receipts, false, &turn)
	if conversationLine(proto.Item{Kind: proto.KindText, Role: "assistant", Text: "background reply"}, receipts, false, &turn) != "" {
		t.Fatal("supervision reply")
	}
}
