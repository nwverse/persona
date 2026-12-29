package db

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCardMemoryAuthoritativeRows(t *testing.T) {
	d, ctx := open(t), t.Context()
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	task := TodoRow{ID: "todo_plant", Title: "Plant trees", CreatedAt: at, UpdatedAt: at, Project: "garden"}
	if err := d.CreateTodo(ctx, task); err != nil {
		t.Fatal(err)
	}
	key := decisionAskPrefix + at.Format(time.RFC3339Nano)
	review := TodoDecisionRow{ID: "review", TodoID: task.ID, AskID: key, SourceMessage: key, Source: DecisionCard, Question: "Tree?", Choice: "Apple", CreatedAt: at}
	if ok, err := d.InsertTodoDecision(ctx, review); err != nil || !ok {
		t.Fatal(ok, err)
	}
	ix := proto.Interaction{ID: "water", Kind: proto.IxQuestion, ToolName: "ask_user", CreatedAt: at, TodoID: "todo_plant", Questions: []proto.Question{{Question: "How?"}}}
	if err := d.InsertResolvedInteraction(WithEndedBy(ctx, EndedByDevice), ix, &proto.Resolution{Answers: map[string]string{"How?": "Drip"}}); err != nil {
		t.Fatal(err)
	}
	count := func(want int) {
		t.Helper()
		n := 0
		err := d.VisitCardAnswers(ctx, at, func(task TodoRow, r TodoDecisionRow, i InteractionRecord, _ []string) {
			n++
			if task.Project != "garden" || r.ID != "review" && !i.OwnerAnsweredAskUser() {
				t.Errorf("unexpected row %v", r)
			}
		})
		if err != nil || n != want {
			t.Fatalf("got %d want %d: %v", n, want, err)
		}
	}
	count(1)
	if err := d.RecordInteractionAnswerer(ctx, ix.ID, &at, CardAnswerer{Kind: AnsweredOnDevice, Owner: true}); err != nil {
		t.Fatal(err)
	}
	count(2)
	if ok, err := d.InsertTodoDecision(ctx, TodoDecisionRow{ID: "replacement", TodoID: task.ID, Question: "Tree?", Choice: "Pear", Source: DecisionManual, CreatedAt: at.Add(time.Second), SupersedesID: review.ID}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	count(1)
}
