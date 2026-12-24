package turnresume

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// unreadInput is a turn whose input the transcript does not show: it was accepted
// shortly before the restart and may still be waiting to be delivered again.
func unreadInput(started time.Time) (h *resumeHarness, delivered []proto.Item) {
	h = longTurn(started, 2*time.Minute, time.Minute)
	delivered = h.fh.items
	h.fh.items = []proto.Item{{ID: "u0#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "earlier question", TS: started.Add(-time.Hour)},
		{ID: "a0#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "earlier answer", TS: started.Add(-time.Hour)}}
	return h, delivered
}

// pass moves the ledger's clock for the turn back by d.
func (h *resumeHarness) pass(d time.Duration) {
	row := h.fs.rows[rapidOwnerID]
	row.UpdatedAt = row.UpdatedAt.Add(-d)
}

func TestSweepWaitsForUnreadInputToBeDelivered(t *testing.T) {
	started := time.Now()
	h, delivered := unreadInput(started)
	h.sweepTwice(t, started)
	h.pass(turnResumeInputGrace / 2)
	h.sweepTwice(t, started)
	h.expect(t, db.TurnPending, 0, 0)

	// The delivery reaches the transcript and the model answers it.
	h.fh.items = append(h.fh.items, delivered...)
	h.fh.items = append(h.fh.items, proto.Item{ID: "a2#0", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "final answer", TS: started.Add(time.Minute)})
	h.pass(turnResumeInputGrace)
	h.sweepTwice(t, started)
	h.expect(t, db.TurnDone, 0, 0)
}

func TestSweepNotifiesOnceWhenUnreadInputStaysMissing(t *testing.T) {
	started := time.Now()
	h, _ := unreadInput(started)
	h.sweepTwice(t, started)
	h.expect(t, db.TurnPending, 0, 0)
	h.pass(turnResumeInputGrace + time.Second)
	h.sweepTwice(t, started)
	h.expect(t, db.TurnNeedsManual, 0, 1)
}

// The wait is recorded with the turn: another restart neither starts it over, even once
// the input is older than the activity window, nor repeats the notice.
func TestSweepUnreadInputWaitSurvivesRestarts(t *testing.T) {
	started := time.Now()
	h, _ := unreadInput(started)
	h.sweepTwice(t, started)
	h.expect(t, db.TurnPending, 0, 0)

	second := started.Add(turnResumeMaxIdle)
	h.pass(turnResumeInputGrace + time.Second)
	h.sweepTwice(t, second)
	h.expect(t, db.TurnNeedsManual, 0, 1)
	h.sweepTwice(t, second.Add(time.Minute))
	h.expect(t, db.TurnNeedsManual, 0, 1)
}

func TestSweepUnreadInputYieldsToOwner(t *testing.T) {
	for name, edit := range map[string]func(*resumeHarness){
		"stop":      func(h *resumeHarness) { h.fs.stopGen++ },
		"new input": func(h *resumeHarness) { h.fs.ownerGen++; h.fs.latest = "owner-msg-2" },
	} {
		t.Run(name, func(t *testing.T) {
			started := time.Now()
			h, _ := unreadInput(started)
			h.sweepTwice(t, started)
			edit(h)
			h.pass(turnResumeInputGrace + time.Second)
			h.sweepTwice(t, started)
			h.expect(t, db.TurnCancelled, 0, 0)
		})
	}
}
