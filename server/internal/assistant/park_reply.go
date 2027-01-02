package assistant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// Attempts are only a read budget. Recovery and deduplication depend on the saved park and source receipt,
// never this process-local map or an Inbox collection cursor.
type parkReplyBook struct {
	running sync.Mutex
	asked   map[string]time.Time
}

func parkReplyID(id string) bool { return schedule.LarkReplyID(id) }

// The existing minute source pass owns these reads; no user request/snapshot waits for them and no new
// subscription, feature switch, source write or automatic external message is introduced.
func (s *Service) sweepParkRepliesBounded(now time.Time) {
	b := &s.parkReplies
	if !b.running.TryLock() {
		return
	}
	defer b.running.Unlock()
	s.tasks.judging.RunTimeout(context.Background(), "", 30*time.Second, func(ctx context.Context) {
		if s.ensureTodosLoaded(ctx) != nil {
			return
		}
		tasks := s.book().ParkReplyTasks(ctx)
		if b.asked == nil {
			b.asked = map[string]time.Time{}
		}
		active := make(map[string]bool, len(tasks))
		for _, t := range tasks {
			active[t.ID] = true
		}
		for id := range b.asked {
			if !active[id] {
				delete(b.asked, id)
			}
		}
		slices.SortFunc(tasks, func(a, c todobook.Todo) int {
			return cmp.Or(b.asked[a.ID].Compare(b.asked[c.ID]), strings.Compare(a.ID, c.ID))
		})
		for _, t := range tasks[:min(4, len(tasks))] {
			if ctx.Err() != nil {
				return
			}
			if at := b.asked[t.ID]; !at.IsZero() && now.Sub(at) < time.Minute {
				continue
			}
			b.asked[t.ID] = now
			p := t.Supervision.Parking()
			cctx, stop := context.WithTimeout(ctx, 8*time.Second)
			var receipt connectorwire.LarkReplyObservation
			err := s.appCall(cctx, AppConnectors, assistantwire.ConnectorsLarkReply, *p.Evidence.Reply, &receipt)
			stop()
			if err == nil {
				err = s.applyParkReply(ctx, t, receipt)
			}
			if err != nil {
				s.tasks.judging.LogErr(err, s.logf, "task %s: read bound person reply: %v", t.ID)
			}
		}
	})
}

func (s *Service) applyParkReply(ctx context.Context, t todobook.Todo, o connectorwire.LarkReplyObservation) error {
	held := t.Supervision.Parking()
	if !todobook.ParkReplyMatches(held, o) {
		return nil
	}
	// Completion/deletion and the ledger transition must not pass each other between the recheck and commit.
	// This is the same todo-write -> supervision-write order used by task updates.
	out, changed, err := s.book().ObserveParkReply(ctx, t.ID, held.At, o, s.supervisionDB(), s.todoDB() != nil)
	if err == nil && changed {
		s.ledgerCommitEffects(ctx, t.ID, out)
		s.notifyLedgerProgress(out.Progress())
	}
	if err != nil {
		return err
	}
	if changed {
		v := out.Ledger()
		s.signal(supervisequeue.Signal{Todo: t.ID, Kind: supervisequeue.SigReview, Key: reviewKey(&v), ParkWake: true,
			Detail: fmt.Sprintf("The named person replied in the bound Lark topic: %s (message %s). This is a source reply, not an owner decision or Agent delivery.",
				held.Evidence.Contact.URL, o.Reply.ID)})
	}
	return nil
}

func (s *Service) listParkWakeOns(ctx context.Context, emit func(string, time.Time, *schedule.TaskWakeOn)) {
	if s.ensureTodosLoaded(ctx) != nil {
		return
	}
	for _, t := range s.book().ParkWakeTasks(ctx) {
		p := t.Supervision.Parking()
		emit(t.ID, p.At, p.Evidence.WakeOn)
	}
}

func (s *Service) applyParkWakeOn(ctx context.Context, todoID string, parkedAt time.Time, read *schedule.TaskWakeOn, woke *schedule.TaskWakeReplies, _ time.Time) {
	if woke == nil || len(woke.IDs) == 0 {
		return
	}
	var detail string
	out, changed, wakeDetail, err := s.book().WakeParkReply(ctx, todoID, parkedAt, read, woke, s.supervisionDB(), s.todoDB() != nil)
	if err == nil && changed {
		detail = wakeDetail
		s.ledgerCommitEffects(ctx, todoID, out)
		s.notifyLedgerProgress(out.Progress())
	}
	if err != nil {
		s.logf("task %s: save wake_on reply: %v", todoID, err)
		return
	}
	if changed {
		v := out.Ledger()
		s.signal(supervisequeue.Signal{Todo: todoID, Kind: supervisequeue.SigReview, Key: reviewKey(&v), ParkWake: true, Detail: detail})
	}
}
