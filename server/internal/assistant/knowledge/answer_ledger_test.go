package knowledge

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// Project dispatch and detail reads consume memory.jsonl directly. A card
// must never become a project ledger entry that bypasses answer visibility.
func TestOwnerAnswerStaysOutOfProjectLedger(t *testing.T) {
	_, e, store, _ := newSourceEventHarness(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	const project = "garden"
	if err := e.Store.PutProject(&kb.Project{Slug: project, Name: "Garden", Created: at, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTodo(ctx, db.TodoRow{ID: "todo_delivery", Title: "Plan delivery", Project: project, CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	ix := proto.Interaction{ID: "delivery", TodoID: "todo_delivery", CreatedAt: at, ToolName: "ask_user", Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Which route?"}}}
	answer := proto.Resolution{Answers: map[string]string{"Which route?": "North"}}
	if err := store.InsertResolvedInteraction(db.WithEndedBy(ctx, db.EndedByDevice), ix, &answer); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordInteractionAnswerer(ctx, ix.ID, &at, db.CardAnswerer{Kind: db.AnsweredOnDevice, Owner: true}); err != nil {
		t.Fatal(err)
	}
	rec, err := store.InteractionRecord(ctx, ix.ID)
	if err != nil || rec == nil || rec.AnsweredVia == nil || !rec.AnsweredVia.Owner || rec.Resolution == nil || rec.Resolution.Answers["Which route?"] != "North" {
		t.Fatalf("owner answer missing from interaction history: %v", err)
	}
	if rows := e.ProjectMemory(project, 10); len(rows) != 0 {
		t.Fatalf("answer leaked into project ledger (%d records)", len(rows))
	}
	if dispatch, _ := e.ProjectMemoryForDispatch(project, 0, 10, 0); len(dispatch.Decisions) != 0 {
		t.Fatal("dispatch exposed a card as a project decision")
	}
}
