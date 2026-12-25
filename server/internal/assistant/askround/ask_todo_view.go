package askround

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

// SnapshotNeedsRecheck reports whether an open ask in lifecycle state should carry the snapshot's
// needs-recheck marker: only in the 24h-48h window after asking, so an aged ask is demoted to
// Recheck instead of nagging the asker every turn forever.
func SnapshotNeedsRecheck(state string, askedAt, now time.Time) bool {
	return state == db.ItemLifecycleNeedsRecheck && now.Sub(askedAt) < 2*24*time.Hour
}

// SnapshotAskTodoBook reads the book under its lock and returns its snapshot lines and total.
func SnapshotAskTodoBook(ctx context.Context, h Host, b *AskTodoBook, loc *time.Location, now time.Time, max int,
	open func(id string) bool, userSince func(a AskTodo) bool, needsRecheck func(a AskTodo) bool) ([]prompts.SnapshotAsked, int) {
	b.Lock()
	if !LoadAskTodos(ctx, h, b) {
		b.Unlock()
		return nil, 0
	}
	list := slices.Clone(b.List())
	b.Unlock()
	return snapshotLines(list, loc, now, max, open, userSince, needsRecheck)
}

// PlanClose is PlanFromHost with the direct-close guardrails applied: an outward ask's own asker
// may close it directly after 24h with evidence, and under 24h it falls back to the owner card.
func PlanClose(ctx context.Context, h AskerCloseHost, machine, self, id string, now time.Time, reason string) (close, questionCard bool, decide *db.TodoDecisionRow, err error) {
	close, questionCard, decide, record, err := PlanFromHost(ctx, h, machine, self, id)
	if err != nil {
		return false, false, nil, fmt.Errorf("%s: %w", AskerCloseUnreadable, err)
	}
	if !close || decide != nil || questionCard || !IsAskTodo(id) {
		return close, questionCard, decide, nil
	}
	if err := DirectAskerClose(record, now, reason); err != nil {
		if errors.Is(err, ErrOutwardAskerCloseTooSoon) {
			return close, true, decide, nil
		}
		return false, false, nil, err
	}
	return close, questionCard, decide, nil
}

// DoneEdit builds the complete/reopen edit for todo_complete, preserving the owner's evidence reason
// and marking a cardless asker close with done_by=asker_closed.
func DoneEdit(complete bool, reason string, askerClosed bool) db.TodoEdit {
	if askerClosed {
		by := db.DoneByAskerClosed
		if reason != "" {
			return db.TodoEdit{Done: &complete, DoneReason: &reason, DoneBy: &by}
		}
		return db.TodoEdit{Done: &complete, DoneBy: &by}
	}
	if reason != "" {
		return db.TodoEdit{Done: &complete, DoneReason: &reason}
	}
	return db.TodoEdit{Done: &complete}
}

// TodoListLifecycleNote renders the lifecycle suffix of a to-do list line when a question or a
// needs-recheck item makes the state relevant to the asker.
func TodoListLifecycleNote(id, state string) string {
	if state == db.ItemLifecycleNeedsRecheck || (IsAskTodo(id) && state != "") {
		return "  lifecycle_state: " + state + "\n"
	}
	return ""
}

// AskTodoGetText renders the ask metadata lines of todo_get for a question to-do.
func AskTodoGetText(a AskTodo, found bool, lifecycle string, expiresAt time.Time, loc *time.Location, layout string) string {
	var b strings.Builder
	if found {
		fmt.Fprintf(&b, "ask conversation: %s (machine %s), asked %s\n", a.SessionID, a.MachineID, a.AskedAt.In(loc).Format(layout))
		if a.CardSource != "" {
			fmt.Fprintf(&b, "ask source: %s\n", a.CardSource)
		}
		switch {
		case a.Confirmed():
			b.WriteString("ask protection: owner confirmation required\n")
		case a.IsOutward():
			b.WriteString("ask protection: outward; direct close requires a reason and 24h wait\n")
		}
	}
	if lifecycle != "" {
		fmt.Fprintf(&b, "lifecycle_state: %s\n", lifecycle)
	}
	if !expiresAt.IsZero() {
		fmt.Fprintf(&b, "expires_at: %s\n", expiresAt.In(loc).Format(layout))
	}
	return b.String()
}

// AskTodoMatchesConversation reports whether a question to-do belongs to the asking conversation.
func AskTodoMatchesConversation(a AskTodo, convID string) bool {
	return string(a.SessionID) == convID
}
