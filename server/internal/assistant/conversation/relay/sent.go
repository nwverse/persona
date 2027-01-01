package relay

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

// Sent is one try of a picked message, as its sender judged it.
type Sent = sentRecord

type sentRecord struct {
	Row         ListedSession
	Machine, On string  // the node it was picked for, and the computer it was for
	Msg         Message // as it is after the try
	Outcome     Outcome[Message]
	Failure     int   // supervisequeue's kind of Err
	Err         error // what the try met
	Accepted    bool  // it went in now, or had before
	Landed      bool  // it had arrived by an earlier try
	Leaves      bool
	Ended       bool // it waited as long as it may
	Again       bool // what was taken back of it while it was on its way did not arrive: say it again
	Stale       bool
	Refused     bool
	Keep        bool
}

// News is what the settlement of a try has for others.
type News = newsRecord

type newsRecord struct {
	Resumed []string // the senders to tell that their messages go in again
	Failure Failure
	Paced   bool // Away and Log are set
	Away    bool // that the computer is away is said, or need not be
	Log     string
	Replay  []supervisequeue.Signal // what is to be said again
	Stopped bool                    // it settled a stop
}

// SettlePicked takes in what came of the try of the message a round picked for s.Row. It returns false when the state could
// not be read: nothing is settled, and it is tried again.
func (b *Ledger) SettlePicked(s Sent) (Settled, News, bool) {
	to := s.Row.Session.SessionID
	left := &sentMessage{stock: stock{receiver: receiver{b: b, to: to}, tool: s.Msg.Tool}, sent: s}
	if s.Leaves && s.Msg.Tool == SuperviseTool {
		// A rejected try returns its pre-attempt message. The saved head already includes the speculative timestamp and
		// cannot establish prior doubt.
		left.stop = supervisequeue.StopOutcome(s.Accepted, s.Msg.TriedAt, s.Msg.DoubtedAt)
	}
	// The look after a send only sets a timer: the round it leads to asks whether a refusal closed the queue.
	at := line{b: b, to: to, lead: s.Row.Lead, urgent: s.Row.Urgent}
	settled, ok := b.delivery().Settle(s.Outcome, at, left, left, left)
	left.news.Stopped = left.stop != ""
	return settled, left.news, ok
}

// sentMessage is that message on its way out of the queue (Leaving, Shelf), and who else keeps something of the try
// (Hearing).
type sentMessage struct {
	stock
	sent Sent
	stop string // what its stops are settled as
	news News
}

func (r *sentMessage) Same(queued, sent Message) bool { return SameHeadContent(queued, sent) }
func (r *sentMessage) Unchanged(a, b Message) bool    { return SameValue(a, b) }

func (r *sentMessage) SaveSoon() { r.b.saveRows(r.to) }

// Rest: the original send is still live, and the withdrawn head holds only signals it carried.
func (r *sentMessage) Rest(queued, sent Message) bool {
	if sent.Tool != SuperviseTool || sent.Withdrawn || !queued.Withdrawn || r.ID(queued) != r.ID(sent) {
		return false
	}
	remaining, currentStructured := supervisequeue.DecodeSignals[supervisequeue.Signal](queued.Signals)
	delivered, sentStructured := supervisequeue.DecodeSignals[supervisequeue.Signal](sent.Signals)
	return currentStructured && sentStructured && !slices.ContainsFunc(remaining, func(g supervisequeue.Signal) bool {
		return !slices.ContainsFunc(delivered, func(old supervisequeue.Signal) bool { return old.ID() == g.ID() && old.Key == g.Key })
	})
}

func (r *sentMessage) Settle(st *state, rest bool) {
	r.news.Replay = nil
	msg := r.sent.Msg
	signals, structured := supervisequeue.DecodeSignals[supervisequeue.Signal](msg.Signals)
	if r.stop != "" && structured && slices.ContainsFunc(signals, supervisequeue.Signal.IsStop) {
		st.normalize()
		RecordStops(st.LegacyBackground, r.stop, signals, r.to, msg, "")
	}
	if rest && structured {
		supervisequeue.AckPending(st.SupervisePending, signals)
		if len(st.SupervisePending) == 0 {
			st.SupervisePending = nil
		}
	}
	if !r.sent.Again || !msg.Withdrawn || !structured {
		return
	}
	if st.SupervisePending == nil {
		st.SupervisePending = map[string]supervisequeue.Signal{}
	}
	for _, g := range signals {
		if cur, exists := st.SupervisePending[g.ID()]; exists {
			g = cur.Over(g)
		}
		st.SupervisePending[g.ID()] = g
		r.news.Replay = append(r.news.Replay, g.Clone())
	}
}

func (r *sentMessage) Left(st *state, queue []Message) {
	supervisequeue.Left(r.b.held(st), r.to, queue, r.b.sender(r.to), r.sent.Ended)
}

func (r *sentMessage) Took(queue []Message) bool {
	told, changed := supervisequeue.Took(r.b.held(&r.b.st), r.to, MessageID(r.to, r.sent.Msg), queue, r.b.sender(r.to), r.sent.Msg.HoldsSupervisionTurn())
	if changed {
		r.news.Resumed = told
	}
	return changed
}

func (r *sentMessage) Paced(now time.Time, wait time.Duration) time.Duration {
	if !supervisequeue.Paced(r.sent.Failure) {
		return wait
	}
	failed, tell := r.b.failed(r.sent.Machine, r.sent.On, r.to, r.b.sender(r.to)(r.sent.Msg), r.sent.Err, now)
	r.news.Failure = tell
	wait, r.news.Log, r.news.Away = failed.Retry(wait)
	r.news.Paced = true
	return wait
}

func (r *sentMessage) Retired(now time.Time) {
	msg := r.sent.Msg
	if !r.sent.Stale && (r.sent.Err == nil || r.sent.Landed) && msg.Tool == SuperviseTool && msg.Signals != "" {
		r.b.delivered.Record(r.to, signalKeys(msg.Signals), now)
	}
}

func (r *sentMessage) Again(wait time.Duration) { r.b.arm(r.sent.Machine, r.to, wait) }
