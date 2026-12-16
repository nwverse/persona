package infotag

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Which turns a tagging reads (docs/assistant/health.md "How often turns are tagged"). A tagging reads every
// transcript item after the last seq a tagging of the conversation covered, page by page, and records how far it got
// once the model tagged them: however many turns ended before it ran, while it ran, or while one waited for its
// debounce or was held back, none is skipped, and none is taken as covered before it was read. A conversation never
// tagged is read from its start; one tagged before the seq was kept, from its latest turn, as every tagging did then.
// The store keeps the seq, and the conversations whose turns wait (TurnStore), so a restart takes them up again
// (Recover); a store without it leaves the seq to the Book for as long as the process runs.

// TurnStore keeps how far each conversation's tagging got and whether turns of it wait (assistant_info_tag_turns).
type TurnStore interface {
	InfoTagTurnEnded(ctx context.Context, sid, machine string, at time.Time) error
	InfoTagTurnsOf(ctx context.Context, sid string) (db.InfoTagTurns, bool, error)
	InfoTagCovered(ctx context.Context, sid string, through int, ends int64, settled bool) error
	InfoTagPending(ctx context.Context, limit int) ([]db.InfoTagTurns, error)
}

var _ TurnStore = (*db.DB)(nil)

const (
	// readItems is the most items one tagging reads; a longer backlog is tagged over several.
	readItems = 2000
	// recoverMost is the most waiting conversations a restart takes up.
	recoverMost = 1000
	// recoverGrace is the least a restart waits before tagging what waited, so the computers have connected.
	recoverGrace = time.Minute
)

// position is where a tagging of a conversation starts reading.
type position struct {
	through int   // the last seq a tagging covered
	known   bool  // through is known; else the conversation was tagged before the seq was kept: its latest turn
	ends    int64 // the turn ends the store had counted when the tagging began
}

// noteTurnEnded counts a turn end of assistant conversation machine/sid in the store, so the turn still waits to be
// tagged after a restart.
func (c *Component) noteTurnEnded(ctx context.Context, machine, sid string) {
	ts, ok := c.host.Store().(TurnStore)
	if !ok {
		return
	}
	if sess, found := c.host.DecoratedSession(machine, sid); found && !sess.Assistant {
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), StoreTimeout)
	defer cancel()
	if err := ts.InfoTagTurnEnded(wctx, sid, machine, c.host.Waiting().Now()); err != nil {
		c.host.Logf("info categories: turn end %s: %v", sid, err)
	}
}

// keptWaiting reports whether the store keeps turns of conversation sid waiting to be tagged.
func (c *Component) keptWaiting(ctx context.Context, sid string) bool {
	ts, ok := c.host.Store().(TurnStore)
	if !ok {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, StoreTimeout)
	defer cancel()
	row, found, err := ts.InfoTagTurnsOf(rctx, sid)
	return err != nil || found && !row.PendingSince.IsZero()
}

// position is where conversation sid's tagging starts reading; tagged is whether it was ever tagged.
func (c *Component) position(ctx context.Context, sid string, tagged bool) (position, error) {
	var ends int64
	if ts, ok := c.host.Store().(TurnStore); ok {
		rctx, cancel := context.WithTimeout(ctx, StoreTimeout)
		row, found, err := ts.InfoTagTurnsOf(rctx, sid)
		cancel()
		if err != nil {
			return position{}, err
		}
		if found && row.Through > 0 {
			return position{through: row.Through, known: true, ends: row.Ends}, nil
		}
		ends = row.Ends
	} else if seq, known := c.host.Waiting().Through(sid); known {
		return position{through: seq, known: true}, nil
	}
	return position{known: !tagged, ends: ends}, nil
}

// read reads conversation machine/sid's turns from pos on: through is the last seq read, more whether the transcript
// goes on past what was read. A conversation never tagged whose transcript is longer than one read is read from its
// latest turn, as before the seq was kept, rather than tagged from its start.
func (c *Component) read(ctx context.Context, machine, sid string, pos position) (turns [][]proto.Item, through int, more bool, known bool, err error) {
	if pos.known {
		items, more, err := turnread.After(ctx, c.host, machine, sid, pos.through, readItems)
		if err != nil {
			return nil, 0, false, false, err
		}
		if pos.through > 0 || !more {
			return turnread.Turns(items), max(pos.through, lastSeq(items)), more, true, nil
		}
	}
	_, _, items, err := turnread.Last(ctx, c.host, machine, sid)
	if err != nil {
		return nil, 0, false, false, err
	}
	return [][]proto.Item{items}, lastSeq(items), false, false, nil
}

// covered records that a tagging of conversation sid covered its transcript through seq; settled: every turn it was
// started for, so nothing of it is held back or waits in the store any more (unless a turn ended since). It reports
// whether the record was kept.
func (c *Component) covered(ctx context.Context, sid string, through int, pos position, settled bool) bool {
	waiting := c.host.Waiting()
	if ts, ok := c.host.Store().(TurnStore); ok {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), StoreTimeout)
		err := ts.InfoTagCovered(wctx, sid, through, pos.ends, settled)
		cancel()
		if err != nil {
			c.host.Logf("info categories: covered %s: %v", sid, err)
			return false
		}
	} else if through > 0 {
		waiting.Cover(sid, through)
	}
	if settled {
		waiting.Covered(sid)
	}
	return true
}

// Recover takes up the turns a manager before this one left waiting to be tagged (TurnStore): each such conversation
// waits again for every use, a send tags it on the spot, and otherwise it is tagged once its turns have waited the
// background window, and not before recoverGrace from now, so its computer has connected.
func (c *Component) Recover(ctx context.Context) {
	ts, ok := c.host.Store().(TurnStore)
	if !ok {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, StoreTimeout)
	rows, err := ts.InfoTagPending(rctx, recoverMost)
	cancel()
	if err != nil {
		c.host.Logf("info categories: recover: %v", err)
		return
	}
	waiting, window := c.host.Waiting(), c.throttleNow(ctx).background
	now := waiting.Now()
	for _, r := range rows {
		wait := max(r.PendingSince.Add(window).Sub(now), recoverGrace)
		waiting.Restore(ctx, r.SessionID, r.PendingSince, wait, c.latest(r.MachineID, r.SessionID, turnTimeout, false))
	}
}

// lastSeq is the last seq among items (0 when none has one).
func lastSeq(items []proto.Item) int {
	seq := 0
	for _, it := range items {
		seq = max(seq, it.Seq)
	}
	return seq
}
