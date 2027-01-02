package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCanWaitDecisionVisibleWithoutPushWithOrWithoutBriefing(t *testing.T) {
	for _, briefing := range []bool{false, true} {
		s, f, todo, posts, _ := conclusionService(t, false)
		briefingOn(s, briefing)
		waitsForReview(t, s, f, todo.ID, "Choose a rollout window.")
		receipt := reviewTask(t, s, todo.ID, waitingDecision())
		if !strings.Contains(receipt, "It is in their Needs you now") {
			t.Fatalf("receipt=%s", receipt)
		}
		ask, ok := s.todoAsks(context.Background())[todo.ID]
		if !ok || !ask.ForBriefing {
			t.Fatal("original held decision missing")
		}
		listed := todoNow(s, todo.ID)
		// This fixture starts quiet research; validate the public owner-visible list.
		listed.Quiet = false
		list := []readmodel.ListedTodo{{Todo: listed, Ask: &ask}}
		for _, v2 := range []bool{false, true} {
			cfg := s.settings(t.Context())
			cfg.TodosV2 = new(v2)
			p := s.todoReads().Project(t.Context(), list, time.Now(), s.todoReadRequest(t.Context(), cfg), nil, false, true)
			if p.Err != nil {
				t.Fatal(p.Err)
			}
			if len(p.Views) != 1 || p.Views[0].Section != assistantwire.TodoListSectionNeedsYou || p.Counts().NeedsYou != 0 || p.Counts().Sections.Of(assistantwire.TodoListSectionNeedsYou) != 1 {
				t.Fatalf("briefing=%v v2=%v: receipt promises visibility but view=%+v counts=%+v", briefing, v2, p.Views, p.Counts())
			}
		}
		if deadlinePushes(f, todo.ID) != 0 || len(cardsWith(posts(), rolloutReason)) != 0 {
			t.Fatal("making a held decision visible sent a notification")
		}
	}
}

func TestCanWaitDecisionBoardAgreesWithVisibleProjection(t *testing.T) {
	row := readmodel.ListedTodo{StateSection: "can_wait", View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou, CanWait: true}}
	section, _ := row.BoardSection()
	if section != assistantwire.TodoBoardSectionKeyNeedsYou {
		t.Fatalf("canonical decision is buried in %s", section)
	}
	row.View.Section = assistantwire.TodoListSectionCanWait
	section, _ = row.BoardSection()
	if section != assistantwire.TodoBoardSectionKeyCanWait {
		t.Fatalf("non-decision deferred row moved into %s", section)
	}
}
