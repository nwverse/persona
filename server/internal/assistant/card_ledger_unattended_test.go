//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Tasks a conversation handed out that nothing works on are listed for the main chat to assign once a day via the card ledger; the owner's own to-dos and carried tasks are excluded.
func TestUnattendedHandedOutTasksGoToTheMainConversation(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	done := now.Add(-time.Hour)
	later := now.Add(24 * time.Hour)
	put := func(t todobook.Todo) {
		if todoRowsForTest(s) == nil {
			replaceTodoRowsForTest(s, map[string]*todobook.Todo{})
		}
		putTodo(s, t)
	}
	put(todobook.Todo{ID: "lone", Title: "Fix the flaky test", Origin: "lead1", CreatedAt: now.Add(-2 * time.Hour)})
	put(todobook.Todo{ID: "own", Title: "Buy milk", CreatedAt: now})                                                                 // the owner's own
	put(todobook.Todo{ID: "run", Title: "Ship it", Origin: "lead1", Agents: []todobook.TodoAgent{{MachineID: "m", SessionID: "s"}}}) // an Agent is on it
	put(todobook.Todo{ID: "parent", Title: "The release", Origin: "lead1"})                                                          // a piece carries it
	put(todobook.Todo{ID: "piece", Title: "Notes", Origin: "lead1", PartOf: "parent", Agents: []todobook.TodoAgent{{MachineID: "m", SessionID: "s2"}}})
	put(todobook.Todo{ID: "closed", Title: "Old", Origin: "lead1", DoneAt: &done})
	put(todobook.Todo{ID: "failed", Title: "Did not start", Origin: "lead1", StartError: "no machine"})
	put(todobook.Todo{ID: "later", Title: "Someday", Origin: "lead1", SomedayUntil: &later})
	put(todobook.Todo{ID: "quiet", Title: "Quiet", Origin: "main", Quiet: true})
	put(todobook.Todo{ID: "older", Title: "Rename the module", Origin: "conv2", CreatedAt: now.Add(-3 * time.Hour)})
	list := s.unattendedHandedOut()
	if len(list) != 2 || list[0].ID != "older" || list[1].ID != "lone" {
		t.Fatalf("unattended = %+v, want older then lone", list)
	}
	report := unattendedReport(unattendedOwnerless(list, s.settings(ctx)))
	for _, want := range []string{"Handed-out tasks nothing works on: 2.", `older "Rename the module" (from conv2)`, `lone "Fix the flaky test" (from lead1)`} {
		if !strings.Contains(report, want) {
			t.Errorf("the report lacks %q:\n%s", want, report)
		}
	}
	if unattendedReport(nil, nil) != "" {
		t.Error("no unattended tasks: a report")
	}
	pushes := len(f.pushed()) // With the ledger: told to the main conversation the next day, even with nothing pushed, never pushed to the owner.
	loc := s.location(ctx)
	today := time.Now().In(loc)
	s.reportCardLedger(ctx, time.Date(today.Year(), today.Month(), today.Day(), 23, 30, 0, 0, loc))
	kept := laterFor(s, "conv1")
	if len(kept) != 1 || !strings.Contains(kept[0].Text, "Handed-out tasks nothing works on: 2.") || strings.Contains(kept[0].Text, "Card ledger for") {
		t.Fatalf("kept for the main conversation: %+v", kept)
	}
	if len(f.pushed()) != pushes {
		t.Error("the list was pushed to the owner")
	}
}

func TestUnattendedReportSplitsOwnerlessFromQueued(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
	bookForSeed(s)
	replaceTodoRowsForTest(s, map[string]*todobook.Todo{})
	for i, todo := range []todobook.Todo{{ID: "stray", Title: "Rename the module", Origin: "conv2"}, {ID: "opened", Title: "Fix the flaky test", Origin: "lead1"},
		{ID: "filed", Title: "Write the notes", Origin: "conv2", DirectionID: "lead1"}, {ID: "followed", Title: "Ship it", Origin: "conv2", Supervision: &todobook.Supervision{Supervisor: "conv3"}}} {
		todo.CreatedAt = now.Add(time.Duration(i-10) * time.Hour)
		putTodo(s, todo)
	}
	ownerless, queued := unattendedOwnerless(s.unattendedHandedOut(), s.settings(ctx))
	if len(ownerless) != 1 || ownerless[0].ID != "stray" || len(queued) != 3 {
		t.Fatalf("ownerless = %+v, queued = %+v", ownerless, queued)
	}
	report := unattendedReport(ownerless, queued)
	for _, want := range []string{
		"Handed-out tasks nothing works on: 4.", "\nOwnerless, nothing will pick these up (1):\n- stray \"Rename the module\" (from conv2)", "\nQueued in a direction or with a supervisor (3):\n- opened \"Fix the flaky test\" (from lead1)\n- filed "} {
		if !strings.Contains(report, want) {
			t.Errorf("the report lacks %q:\n%s", want, report)
		}
	}
	if summary := s.selfCheck().AtOpts(ctx, now, time.UTC, i18n.En, 24, false).Hotspots.StalledTasks; summary.Unattended != 4 || summary.Unassigned != 1 {
		t.Errorf("self-check counts unattended %d, unassigned %d, want 4 and 1", summary.Unattended, summary.Unassigned)
	}
	var many []todobook.Todo
	for i := range unattendedListed {
		many = append(many, todobook.Todo{ID: fmt.Sprintf("o%d", i), Title: "task", Origin: "conv2"})
	}
	if r := unattendedReport(many, queued); !strings.Contains(r, "\n- o9 ") || !strings.HasSuffix(r, "(3):\n- and 3 more") {
		t.Errorf("report past the listed bound:\n%s", r)
	}
}
