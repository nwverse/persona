package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

// migrateOwnerWaits moves the owner waits earlier versions put straight in front of the owner (needs_user from the
// done judge, pushed at P0) to the supervisor, as noteOwnerWait does now: the to-do leaves Needs you, the wait stays
// so the work still cannot be accepted, and the supervisor is told the user has not been asked; a decision that is
// the owner's goes back to them with task_review needs_user. Once, when the to-dos load; a migrated wait is no
// longer needs_user, so a second pass moves nothing. It returns the to-dos it moved.
func (s *Service) migrateOwnerWaits(ctx context.Context) []string {
	var moved []string
	var ownerOnlyWaits []todobook.Todo
	if s.ensureTodosLoaded(ctx) == nil {
		ownerOnlyWaits = s.book().OwnerOnlyWaits(ctx)
	}
	for _, t := range ownerOnlyWaits {
		reason := t.Supervision.Waits.Reason
		out, changed, err := s.book().MigrateOwnerWaits(ctx, t.ID, s.supervisionDB(), s.todoDB() != nil)
		if err == nil {
			s.ledgerCommitEffects(ctx, t.ID, out)
			s.notifyLedgerProgress(out.Progress())
		}
		if err != nil {
			s.logf("task %s: owner wait to the supervisor: %v", t.ID, err)
			continue
		}
		if !changed {
			continue
		}
		moved = append(moved, t.ID)
		s.todoPushOver(t.ID) // the hub's needs_user push for it is over
		s.signal(supervisequeue.Signal{Todo: t.ID, Kind: supervisequeue.SigIdle, Key: t.Supervision.Waits.Work.UTC().Format(time.RFC3339Nano),
			Detail: ownerWaitDetail(reason)})
	}
	if len(moved) > 0 {
		s.logf("owner waits moved to the supervisor (decision rights): %d: %s", len(moved), strings.Join(moved, ", "))
	}
	return moved
}
