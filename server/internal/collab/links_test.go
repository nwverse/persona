package collab

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestLinkProposals(t *testing.T) {
	for name, c := range map[string]struct {
		text, summary, card string
		todos               []wireids.TodoID
	}{
		"none":            {"Two weeks.", "Two weeks.", "", nil},
		"both":            {"Two weeks.\n\nLink todo: todo_1\nLink todo: todo_2\nLink card: ix_9\n", "Two weeks.", "ix_9", []wireids.TodoID{"todo_1", "todo_2"}},
		"repeated":        {"Two weeks.\nLink todo: todo_1\nLink todo: todo_1", "Two weeks.", "", []wireids.TodoID{"todo_1"}},
		"in the middle":   {"Link todo: todo_1\nis what Bob asked for.", "Link todo: todo_1\nis what Bob asked for.", "", nil},
		"a sentence":      {"Two weeks.\nLink todo: the release one", "Two weeks.\nLink todo: the release one", "", nil},
		"other label":     {"Two weeks.\nOpen: QA", "Two weeks.\nOpen: QA", "", nil},
		"only proposals":  {"Link todo: todo_1", "Link todo: todo_1", "", nil},
		"as people write": {"Two weeks.\n- **Link todo:** todo_1\n* Link todo\uff1a`todo_2`\nlink card: <ix_9>.", "Two weeks.", "ix_9", []wireids.TodoID{"todo_1", "todo_2"}},
		"second card":     {"Two weeks.\nLink card: ix_1\nLink card: ix_2", "Two weeks.\nLink card: ix_1", "ix_2", nil},
		"no id":           {"Two weeks.\nLink card:", "Two weeks.\nLink card:", "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			summary, todos, card := linkProposals(c.text)
			if summary != c.summary || card != c.card || !slices.Equal(todos, c.todos) {
				t.Fatalf("got %q, %v, %q", summary, todos, card)
			}
		})
	}
	long := "Two weeks." + "\nLink todo: todo_a"
	for i := range 40 {
		long += "\nLink todo: todo_" + strings.Repeat("x", i+1)
	}
	if summary, todos, _ := linkProposals(long); len(todos) != collabwire.MaxProposedTodos || strings.Count(summary, "Link todo:") != 41-collabwire.MaxProposedTodos {
		t.Fatalf("%d proposals kept, summary %q", len(todos), summary)
	}
}

// The chair proposes and the owner links. Nothing links by itself, and links move neither the run nor anyone in it.
func TestOnlyTheOwnerLinksAResolution(t *testing.T) {
	ctx := t.Context()
	eng, tr, x, run := newWaitingTable(t)
	link := func(actor collabwire.ParticipantID, card string, todos ...wireids.TodoID) (collabwire.GroupRun, error) {
		return eng.LinkResolution(ctx, collabwire.LinkResolutionRequest{GroupID: run.GroupID, RunID: run.ID, ActorID: actor, TodoIDs: todos, DecisionCardRef: card})
	}
	if _, err := link("owner", "", "todo_1"); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("linked before there was a result: %v", err)
	}
	tr.answers["host"] = "Two weeks.\nLink todo: todo_1\nLink card: ix_9"
	if err := summaryRun(t, x, run.GroupID, run.ID); err != nil {
		t.Fatal(err)
	}
	closed, err := eng.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := closed.Resolution
	if r == nil || r.Summary != "Two weeks." || !slices.Equal(r.ProposedTodoIds, []wireids.TodoID{"todo_1"}) || r.ProposedCardRef != "ix_9" ||
		len(r.LinkedTodoIds) != 0 || r.DecisionCardRef != "" || closed.Status != collabwire.GroupRunStatusConverged {
		t.Fatalf("the proposal did more than propose: %+v", closed)
	}
	msgs, _ := eng.listAllMessages(ctx, run.GroupID)
	if last := msgs[len(msgs)-1]; last.Text != "Two weeks." {
		t.Fatalf("the posted summary still has the proposals: %q", last.Text)
	}
	for _, actor := range []collabwire.ParticipantID{"host", "ann", "stranger"} {
		if _, err := link(actor, "ix_9", "todo_1"); !errors.Is(err, ErrUnauthorizedSpeaker) {
			t.Fatalf("%s linked: %v", actor, err)
		}
	}
	linked, err := link("owner", "ix_9", "todo_1", "todo_2", "todo_1")
	if err != nil || !slices.Equal(linked.Resolution.LinkedTodoIds, []wireids.TodoID{"todo_1", "todo_2"}) || linked.Resolution.DecisionCardRef != "ix_9" {
		t.Fatalf("linked = %+v, %v", linked.Resolution, err)
	}
	if linked.Status != closed.Status || linked.Epoch != closed.Epoch || linked.RoundtablePhase != closed.RoundtablePhase || linked.Resolution.Kind != collabwire.ResolutionKindRecommendation {
		t.Fatalf("linking moved the run: %+v", linked)
	}
	x.Wait()
	if got := tr.dispatched(); len(got) != 3 {
		t.Fatalf("linking woke someone: %v", got)
	}
	cleared, err := link("owner", "")
	if err != nil || len(cleared.Resolution.LinkedTodoIds) != 0 || cleared.Resolution.DecisionCardRef != "" {
		t.Fatalf("cleared = %+v, %v", cleared.Resolution, err)
	}
	if _, err := link("owner", "", ""); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("an empty id: %v", err)
	}
}
