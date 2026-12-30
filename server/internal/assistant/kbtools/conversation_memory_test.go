package kbtools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/convproject"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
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
	for _, class := range []proto.DecisionClass{proto.DecisionMoney, proto.DecisionInPerson} {
		rec.Interaction.DecisionClass = class
		if ownerCardText(rec) != "" {
			t.Fatal(class)
		}
	}
	rec.Interaction.DecisionClass = proto.DecisionOwnerKnows
	if ownerCardText(rec) == "" {
		t.Fatal("missing owner knowledge")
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
	if ConversationRoleAllowed(false, false, "work") || ConversationRoleAllowed(false, false, "") {
		t.Fatal("worker")
	}
	if ConversationRoleAllowed(true, false, "work") || !ConversationRoleAllowed(true, false, "") || !ConversationRoleAllowed(false, true, "work") {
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

func TestConversationTaskOwnerReceipt(t *testing.T) {
	at := time.Unix(1000, 123456789)
	if !ConversationTask("task", "", "work", "leader", "", "leader", "work") || ConversationTask("task", "personal", "work", "leader", "", "leader", "work") ||
		ConversationTask("task", "", "work", "leader", "", "other", "work") || ConversationTask("task", "", "work", "leader", "", "leader", "other") {
		t.Fatal("routing")
	}
	a := acceptance.Ask{Conclusion: true, Outcome: acceptance.OutcomeDecide, AskedAt: at.Add(-time.Hour), AcceptedAt: at, OptionTaken: true, Chosen: "Blue", WhyOwner: "only_owner_knows"}
	row := db.TodoDecisionRow{Question: "Color?", Choice: "Blue", Source: db.DecisionCard, SourceMessage: projection.DecisionAskID(a.AskedAt)}
	agentdelivery.InitDecisionRow(&row, "task", agentdelivery.ReceiptKey(a.AskedAt, time.RFC3339Nano), at, func() string { return "id" })
	a.Answer = agentdelivery.NewPendingReceipt(row, "", row.Choice, "", "", a.AskedAt, nil)
	row.CreatedAt = row.CreatedAt.Truncate(time.Microsecond)
	line, ok := taskCardLine("task", "Paint", a, row)
	if !ok || !line.At.Equal(at) || !strings.Contains(line.Text, "Paint\nQuestion: Color?\nSelected: Blue") || !strings.Contains(line.Text, at.UTC().Format(time.RFC3339Nano)) {
		t.Fatal(line)
	}
	for _, change := range []func(*acceptance.Ask){
		func(a *acceptance.Ask) { a.ByAssistant = true },
		func(a *acceptance.Ask) { a.BySupervisor = true },
		func(a *acceptance.Ask) { a.ByDefault = true },
		func(a *acceptance.Ask) { a.WhyOwner = "money" },
		func(a *acceptance.Ask) { a.WhyOwner = "in_person" },
		func(a *acceptance.Ask) { a.Answer = nil },
	} {
		copy := a
		change(&copy)
		if _, ok := taskCardLine("task", "Paint", copy, row); ok {
			t.Fatal("unauthorized")
		}
	}
	row.Source = ""
	if _, ok := taskCardLine("task", "Paint", a, row); ok {
		t.Fatal("no device provenance")
	}
}

func TestConversationDirectionChangeBoundsHistory(t *testing.T) {
	d := &direction.Direction{Project: "other", At: time.Unix(1, 0), ProjectSince: time.Unix(50, 0)}
	if _, _, ok := ConversationDirection(d, "", time.Time{}, "local", "work"); ok {
		t.Fatal("old binding")
	}
	if _, since, ok := ConversationDirection(d, "", time.Time{}, "local", "other"); !ok || !since.Equal(d.ProjectSince) {
		t.Fatal("incorrect history start")
	}
	d.EndedAt = &d.ProjectSince
	if _, _, ok := ConversationDirection(d, "", time.Time{}, "local", "other"); ok {
		t.Fatal("ended direction")
	}
}

func TestConversationDirectionUsesConversationBinding(t *testing.T) {
	start, bound := time.Unix(1, 0), time.Unix(80, 0)
	for _, tc := range []struct {
		name, filed, bound, want string
		filedAt, boundAt, since  time.Time
	}{
		{"conversation only", "", "work", "work", time.Time{}, bound, bound},
		{"no recorded change time", "", "work", "work", time.Time{}, time.Time{}, start},
		{"cleared filing", "", "work", "work", time.Unix(90, 0), bound, time.Unix(90, 0)},
		{"both agree", "work", "work", "work", time.Unix(50, 0), bound, bound},
		{"rebound", "", "other", "other", time.Time{}, bound, bound},
		{"conflict", "work", "other", "", time.Unix(50, 0), bound, time.Time{}},
		{"none", "", "", "", time.Time{}, time.Time{}, time.Time{}},
	} {
		d := &direction.Direction{Project: tc.filed, At: start, ProjectSince: tc.filedAt}
		for _, project := range []string{"work", "other"} {
			_, since, ok := ConversationDirection(d, tc.bound, tc.boundAt, "local", project)
			if ok != (project == tc.want) || ok && !since.Equal(tc.since) {
				t.Fatalf("%s, %s: %v %v", tc.name, project, ok, since)
			}
		}
	}
}

type bindingStore struct{ err error }

func (s bindingStore) Setting(context.Context, string, any) (bool, error) { return false, s.err }
func (s bindingStore) PutSetting(context.Context, string, any) error      { return s.err }

// A direction record often has no project of its own while its conversation is bound to one.
func TestConversationBindingUsesConversationProject(t *testing.T) {
	start := time.Unix(100, 0)
	first, second, third := start.Add(10*time.Minute), start.Add(20*time.Minute), start.Add(30*time.Minute)
	d := &direction.Direction{At: start}
	var book convproject.Book
	for _, step := range []struct {
		bind string
		at   time.Time
		want map[string]time.Time
	}{
		{"work", first, map[string]time.Time{"work": first}},
		{"other", second, map[string]time.Time{"other": second}},
		{"work", third, map[string]time.Time{"work": third}}, // the period under the other project stays out
		{"", third, nil},
	} {
		if _, err := book.Set(t.Context(), bindingStore{}, "local", "lead", step.bind, "user", step.at); err != nil {
			t.Fatal(err)
		}
		for _, project := range []string{"work", "other"} {
			machine, since, err := ConversationBinding(t.Context(), &book, bindingStore{}, d, "local", "lead", project)
			want, bound := step.want[project]
			ok := err == nil
			if ok != bound || ok && (machine != "local" || !since.Equal(want)) {
				t.Fatalf("bound to %q, asked %q: %v %v, want %v", step.bind, project, since, ok, want)
			}
		}
	}
	d.Project = "work"
	if _, _, err := ConversationBinding(t.Context(), new(convproject.Book), bindingStore{errors.New("down")}, d, "local", "lead", "work"); err == nil {
		t.Fatal("an unreadable book was taken for no binding")
	}
}
