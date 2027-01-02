// sends.go owns the state and locked logic for "sends of more for an accepted task" (#7539). A task its supervisor
// accepted opens again only for what its own conversation sends its agent (sendReopens, closedTurnReopens):
// agent_send, agent_interrupt with then, the owner's message on its card. Such a send is noted before it goes
// (NoteSend), with the task and that acceptance, and the note is kept in the settings (SendsOutKey) as well as in
// memory: the agent's turn may start after a manager restart, when the node queued the text or the answer was lost
// with the manager. A send whose note cannot be kept does not go (SendNotKept). How the send went decides
// (AnswerSend):
//
//   - taken: the task opens again now, and the note goes.
//   - definitely failed (the node refused it, or it never went out: rpc.ErrNotSent): it asked for nothing, and the
//     note goes.
//   - unknown (no answer within its wait, a dropped link, or the node says the text may have arrived: Host.Unknown):
//     the text may still arrive, whenever the agent reads it: queued behind a long turn, or held in a Claude's inbox
//     until the person at the computer lets it in. The note stays, and the agent's next turn opens the task
//     (closedTurnReopens). It goes once the task is no longer the agent's closed task on that acceptance (pruneSends),
//     once the task is accepted again, closed or not (AcceptedSends), and at the latest after SendKeep.
//
// A turn of the agent that starts while such a send is out is held for the answer, and so is its end (HoldEnd).
// Taken or unknown, the turn is the task's: the task opens and the turn is followed from then, its end too
// (sendsOut.settling keeps both until then). Failed, with no other send of more for the task out or counting, it was
// other work: the task stays closed through it and its end.
// A manager that starts with notes the one before kept takes each as a send whose answer is unknown (loadSends), and
// a turn held for one as the task's (RecoverSends). A write of the notes that fails is tried again (retrySends):
// what it would have removed, a refused send's note say, must not come back with a restart as a send whose answer is
// unknown.

package work

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

// SendKeep is how long a send of more for an accepted task counts at most (SendTicket.until) when no turn of its
// agent has started since and its task stayed as it was: long past any wait for its answer, since an agent may read
// the text much later (a Claude's inbox holds a message for the person at the computer as long as they take). It only
// bounds what is kept for an agent that never works again.
const SendKeep = 7 * 24 * time.Hour

// defaultSendRetryAfter is how soon a write of the sends of more that failed is first tried again (retrySends); the
// assembly may shorten it through Config.RetryAfter. sendsRetries is how many times.
const defaultSendRetryAfter = 5 * time.Second

const sendsRetries = 30

// SendsOutKey is the settings key the sends of more for accepted tasks are kept under (saveSends).
const SendsOutKey = "assistant.sends_out"

// SendTicket is a send noted before it went; its caller says how it went (AnswerSend).
type SendTicket struct {
	key  [2]string // the agent: machine, session
	from string    // the conversation that sends it
	at   time.Time
	// task, doneAt: the accepted task the send asks more of, and that acceptance; "" for a send that reopens nothing.
	task   string
	doneAt time.Time
	// until: when the send stops counting for the task at the latest (SendKeep). answered: its answer is in and is
	// not sure (unknown), or the reopen it asked for could not be written: the agent's next turn opens the task.
	// Under mu.
	until    time.Time
	answered bool
	exit     bool
	taken    *taskapp.TakenSend // out from its note to its answer (State.taken)
}

// sendsOut is what is out for one agent (State.sendsOut): every send of more for its accepted task that still counts,
// one note each, and a turn of the agent held for them. A later send to the agent, for the task or not, never hides
// that turn.
type sendsOut struct {
	notes []*SendTicket
	// held, heldAt: the task, and its acceptance, that a turn of the agent is held for; it started while a send of
	// more for that task was out ("": none). ended: that turn ended meanwhile, and its end was put off (HoldEnd).
	// settling: an answer took the turn as the task's and is opening the task (settleSends, under completionMu): until
	// it has taken the turn and its end up, nothing else lets them go (pruneSends, saveSends, HoldEnd), though the
	// task it opened no longer holds the agent as closed.
	held     string
	heldAt   time.Time
	ended    bool
	settling bool
}

// letGo forgets the turn held here, and its end.
func (o *sendsOut) letGo() { o.held, o.heldAt, o.ended, o.settling = "", time.Time{}, false, false }

// Reopens reports whether n asks an accepted task for more, and its answer decides what a turn of the agent that
// starts meanwhile is (closedTurnHeld): such a send has a bounded wait of its own (its ctx deadline: liveSendWait for
// a live agent_send or a card message, 5 minutes for agent_interrupt's then, a not-running agent or a card message's
// offline row). The nil ticket reopens nothing.
func (n *SendTicket) Reopens() bool { return n != nil && n.task != "" }

// counts: n asks task id, accepted at doneAt (that acceptance, not a later one), for more, and is not past SendKeep
// at now.
func (n *SendTicket) counts(id string, doneAt, now time.Time) bool {
	return n.task == id && SameInstant(n.doneAt, doneAt) && now.Before(n.until)
}

// SameInstant reports whether a and b are one moment, whether read from the database (to the microsecond) or kept in
// memory.
func SameInstant(a, b time.Time) bool { return a.Sub(b).Abs() < time.Millisecond }

// asking says whether, at now, a send of more for task id accepted at doneAt is out with its answer not in yet
// (pending), or answered unknown and still counting (answered). o may be nil.
func (o *sendsOut) asking(id string, doneAt, now time.Time) (pending, answered bool) {
	if o == nil {
		return false, false
	}
	for _, n := range o.notes {
		if n.counts(id, doneAt, now) {
			if n.answered {
				answered = true
			} else {
				pending = true
			}
		}
	}
	return pending, answered
}

// holds: the turn held here is held for task id accepted at doneAt. o may be nil.
func (o *sendsOut) holds(id string, doneAt time.Time) bool {
	return o != nil && o.held != "" && o.held == id && SameInstant(o.heldAt, doneAt)
}

// storedAgent is one agent's sends of more for its accepted task as kept (SendsOutKey), with the turn held for them.
type storedAgent struct {
	Machine string       `json:"machine"`
	Session string       `json:"session"`
	Sends   []storedSend `json:"sends"`
	Held    string       `json:"held,omitempty"`
	HeldAt  time.Time    `json:"held_at,omitzero"`
	Ended   bool         `json:"ended,omitempty"`
}

// storedSend is one send as kept: the task and the acceptance it asks more of, who sent it and when, and until when
// it counts.
type storedSend struct {
	Task   string    `json:"task"`
	DoneAt time.Time `json:"done_at"`
	From   string    `json:"from"`
	At     time.Time `json:"at"`
	Until  time.Time `json:"until"`
}

// sendOutcome is how a noted send went (AnswerSend).
type sendOutcome int

const (
	sendTaken  sendOutcome = iota // the node took it
	sendUnsure                    // it may have reached the agent: no answer came, or the node could not say (Host.Unknown)
	sendFailed                    // refused, or it never went out: it asked for nothing
)

// SendNotKept: a send of more for accepted task task was not sent, because its note could not be kept (NoteSend). It
// does not wrap cause: the send never went, whatever cause says (a write's own timeout is not a send's answer that
// never came).
type SendNotKept struct {
	task  string
	cause error
}

func (e SendNotKept) Error() string {
	return fmt.Sprintf("nothing was sent: could not save that this send reopens accepted task %s (%v); try again", e.task, e.cause)
}

// TaskID returns the accepted task whose send was not kept.
func (e SendNotKept) TaskID() string { return e.task }

// short keeps only an id's first 8 characters in logs, as the root's short does.
func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// exitText: text is only the agents' own command to quit, which the node runs by closing the agent (node exitCommand).
func exitText(text string) bool {
	t := strings.TrimSpace(text)
	return t == "/exit" || t == "/quit"
}

// closedTask is the hub-closed task the agent still belongs to, after the rows are read once.
func (s *State) closedTask(ctx context.Context, mid, sid string) (todobook.Todo, bool) {
	if err := s.cfg.host.EnsureLoaded(ctx); err != nil {
		return todobook.Todo{}, false
	}
	return s.rows().ClosedSessionTask(mid, sid)
}

// loadedTask is the open originating task the agent currently belongs to, after the rows are read once.
func (s *State) loadedTask(ctx context.Context, mid, sid string) (todobook.Todo, bool) {
	if err := s.cfg.host.EnsureLoaded(ctx); err != nil {
		return todobook.Todo{}, false
	}
	return s.rows().LoadedTaskOf(mid, sid)
}

// NoteSend records that conversation self is sending agent mid/sid text now (agent_send, agent_interrupt with then,
// or the owner's message on a task's card, routeToTaskAs), before the send goes: its turn may start before the call
// returns. ctx is the send's own (its deadline is the send's wait). When the agent still belongs to an accepted task
// that self may ask for more (Host.AllowSend), decided now as self stands now, the note names that task and that
// acceptance, and it is kept (saveSends) before the send goes. task: the one task the send is for (the card's), so
// that an agent handed to another task meanwhile reopens nothing; "" for whichever task the agent belongs to
// (agent_send, agent_interrupt). text: what the agent gets; a bare /exit or /quit asks the task for nothing (the node
// closes the agent, exitText), and reopens nothing. The note counts until the agent's next turn, not for the send's
// own wait: that only bounds how long a turn is held for the answer.
//
// A note that could not be kept (SendNotKept: the kept ones could not be read, or this one not written) would be lost
// with a manager restart while the node holds the text, so the send must not go: the note is taken back as a send that
// never went out, and the caller returns the error (the ticket is nil then).
func (s *State) NoteSend(ctx context.Context, self, mid, sid, task, text string) (*SendTicket, error) {
	now := s.now()
	n := &SendTicket{key: [2]string{mid, sid}, from: self, at: now, exit: exitText(text),
		taken: s.cfg.taken.Out(mid, sid, now)}
	if n.exit {
		return n, nil
	}
	t, ok := s.closedTask(ctx, mid, sid)
	if !ok || task != "" && t.ID != task || t.DoneBy != db.DoneByReview || t.DoneAt == nil || !s.cfg.host.AllowSend(ctx, self, t) {
		return n, nil
	}
	if err := s.LoadSends(ctx); err != nil { // what a manager before this one kept is written with it
		n.taken.Done(n.at)
		return nil, SendNotKept{task: t.ID, cause: err}
	}
	n.task, n.doneAt, n.until = t.ID, *t.DoneAt, n.at.Add(SendKeep)
	s.mu.Lock()
	o := s.sendsOut[n.key]
	if o == nil {
		o = &sendsOut{}
		s.sendsOut[n.key] = o
	}
	o.notes = append(o.notes, n)
	s.mu.Unlock()
	if err := s.SaveSends(ctx); err != nil {
		// It never goes out: a turn of the agent held for it meanwhile goes as for a send that failed, and the write
		// tried again there puts right one that went through after all.
		s.AnswerSend(ctx, n, rpc.NotSent(err))
		return nil, SendNotKept{task: t.ID, cause: err}
	}
	return n, nil
}

// AnswerSend records how a noted send went (sendErr: the send call's; the top of this file says what each outcome
// does). A taken send opens the task now. A turn of the agent held for the task is the task's when the send was taken
// or its answer is unknown, or when it failed while an earlier send of more for the task, answered unknown, still
// counts: the task opens, and the turn is followed from here, its end too when it came meanwhile. A failed send leaves
// that turn held while another send for the task is still out, and as other work when none is: the task stays closed,
// and the turn's end is dropped. An unknown answer with no turn held keeps the note, for the agent's next turn. A
// failed send's note is gone from what is kept too: should that write fail, it is tried again (retrySends), since the
// note read back after a restart would be a send whose answer is unknown. The answer to a send that no longer counts
// (forgotten meanwhile: pruneSends, AcceptedSends) makes nothing of the task.
func (s *State) AnswerSend(ctx context.Context, ticket *SendTicket, sendErr error) {
	if ticket == nil {
		return
	}
	took := ticket.taken.Done(time.Now()) // the directive's cutoff is when the node took the send, not when its bookkeeping is done (#48903)
	if ticket.task == "" {
		if sendErr == nil {
			s.cfg.host.Followup(ctx, ticket.from, ticket.key[0], ticket.key[1])
			if !ticket.exit {
				s.cfg.host.Directive(ctx, ticket.from, ticket.key[0], ticket.key[1], took)
			}
		}
		return
	}
	how := sendTaken
	if sendErr != nil {
		how = sendFailed
		if callerror.SendUnknown(sendErr) {
			how = sendUnsure
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	// The whole answer decision runs under C; the closure releases it even if a branch panics.
	func() {
		s.completionMu.Lock()
		defer s.completionMu.Unlock()
		s.mu.Lock()
		o := s.sendsOut[ticket.key]
		ticket.answered = true
		if o == nil || !slices.Contains(o.notes, ticket) {
			// It no longer counts: its task opened again or moved, or was accepted again since (AcceptedSends). It asks
			// nothing of the task now, and whatever forgot it wrote that.
			s.mu.Unlock()
		} else {
			if how == sendFailed {
				o.notes = slices.DeleteFunc(o.notes, func(m *SendTicket) bool { return m == ticket })
				if len(o.notes) == 0 && o.held == "" {
					delete(s.sendsOut, ticket.key)
				}
			}
			held := o.holds(ticket.task, ticket.doneAt)
			pending, answered := o.asking(ticket.task, ticket.doneAt, s.now())
			take := held && (how != sendFailed || !pending && answered)
			drop := held && how == sendFailed && !pending && !answered
			if take {
				o.settling = true // the turn is the task's: kept until settleSends took it up
			}
			s.mu.Unlock()
			switch {
			case how == sendTaken || take:
				s.settleSends(ctx, ticket.key, ticket.task, ticket.doneAt, ticket.from, take, false)
			case drop:
				s.mu.Lock()
				if o := s.sendsOut[ticket.key]; o.holds(ticket.task, ticket.doneAt) {
					o.letGo()
					if len(o.notes) == 0 {
						delete(s.sendsOut, ticket.key)
					}
				}
				s.mu.Unlock()
				s.SaveSends(ctx)
				s.logf("task %s: the turn its agent %s/%s started while more for it was being sent is other work: the send failed; left closed",
					ticket.task, ticket.key[0], short(ticket.key[1]))
			case how == sendFailed:
				s.SaveSends(ctx) // its note is gone (retried when the write fails)
			}
		}
	}()
	if sendErr == nil {
		s.cfg.host.Followup(ctx, ticket.from, ticket.key[0], ticket.key[1])
		if !ticket.exit {
			s.cfg.host.Directive(ctx, ticket.from, ticket.key[0], ticket.key[1], took)
		}
	}
}

// settleSends opens task id again for the sends of more to agent key that asked for it (from: the conversation that
// sent the one answered), under completionMu, when it is still closed on that acceptance (doneAt): a turn start or
// another answer may have opened it, or it moved (opened and closed again, the agent works for another task). Those
// sends are done with then; one whose reopen could not be written keeps counting, for the agent's next turn. take: the
// turn held for the task is the task's, and the caller marked it settling under the same lock it read it with: it is
// followed from here, and its end, when it came meanwhile (look: in any case), is taken up again. The task opened, the
// agent is no longer its closed task's, and settling keeps the turn and its end from a write of the kept sends or the
// turn's end meanwhile (pruneSends, HoldEnd) until they are taken up here.
func (s *State) settleSends(ctx context.Context, key [2]string, id string, doneAt time.Time, from string, take, look bool) {
	mid, sid := key[0], key[1]
	written := true
	if cur, ok := s.closedTask(ctx, mid, sid); ok && cur.ID == id && cur.DoneAt != nil && SameInstant(*cur.DoneAt, doneAt) {
		if err := s.cfg.host.Reopen(ctx, id); err != nil {
			s.logf("task %s: reopen for what %s sent its agent: %v", id, short(from), err)
			written = false
		} else {
			s.logf("task %s: reopened: %s sent its agent %s/%s more", id, short(from), mid, short(sid))
		}
	}
	followed := false
	if take {
		if t, ok := s.loadedTask(ctx, mid, sid); ok && t.ID == id {
			s.logf("task %s: the turn its agent %s/%s started while more for it was being sent is the task's: followed", id, mid, short(sid))
			s.cfg.host.BeginWork(codereview.WithTurnStartSource(ctx, mid, sid), t, false, false, time.Time{})
			followed = true
		} else {
			s.logf("task %s: the turn its agent %s/%s started while more for it was being sent is other work: left closed", id, mid, short(sid))
		}
	}
	ended := false
	s.mu.Lock()
	if o := s.sendsOut[key]; o != nil {
		if take && o.holds(id, doneAt) {
			ended = o.ended
			o.letGo()
		}
		if written {
			o.notes = slices.DeleteFunc(o.notes, func(m *SendTicket) bool { return m.task == id && SameInstant(m.doneAt, doneAt) })
		}
		if len(o.notes) == 0 && o.held == "" {
			delete(s.sendsOut, key)
		}
	}
	s.mu.Unlock()
	s.SaveSends(ctx)
	if followed && (ended || look) {
		s.cfg.judging.Go(context.WithoutCancel(ctx), "", func(ctx context.Context) {
			s.cfg.host.Settle(ctx, mid, sid, "", nil)
		})
	}
}

// consumeOpened: closed task t, accepted, was opened again by a turn of its agent mid/sid that started while a send of
// more for it still counted (closedTurnReopens, taskWorking), under completionMu. Those sends are done with, and so is
// a turn held for them before (that turn is over, or this is it, followed from here).
func (s *State) ConsumeOpened(ctx context.Context, t todobook.Todo, mid, sid string) {
	key := [2]string{mid, sid}
	s.mu.Lock()
	o := s.sendsOut[key]
	if o == nil {
		s.mu.Unlock()
		return
	}
	if o.holds(t.ID, *t.DoneAt) {
		o.letGo()
	}
	o.notes = slices.DeleteFunc(o.notes, func(m *SendTicket) bool { return m.task == t.ID && SameInstant(m.doneAt, *t.DoneAt) })
	if len(o.notes) == 0 && o.held == "" {
		delete(s.sendsOut, key)
	}
	s.mu.Unlock()
	s.SaveSends(ctx)
}

// AcceptedSends: task id was accepted (task_review, a task leader's review) at at. That acceptance answers every send
// of more for the task noted before it, also when the task was closed already and stays closed on the same done_at (an
// acceptance again, which pruneSends cannot tell): those sends stop counting, an answer to one still out opens nothing
// (AnswerSend), and a turn held for them is let go, its end a closed task's. A send noted after at counts as ever.
// Before the sends a manager before this one kept are read (loadSends), none is in memory (a send of more is noted only
// once they are): the acceptance is applied to them as they are read (sendsAcceptedUnread).
func (s *State) AcceptedSends(ctx context.Context, id string, at time.Time) {
	s.sendsSaving.Lock()
	if !s.sendsLoaded {
		s.mu.Lock()
		if s.sendsAcceptedUnread == nil {
			s.sendsAcceptedUnread = map[string]time.Time{}
		}
		if at.After(s.sendsAcceptedUnread[id]) {
			s.sendsAcceptedUnread[id] = at
		}
		s.mu.Unlock()
		s.sendsSaving.Unlock()
		return
	}
	s.sendsSaving.Unlock()
	s.completionMu.Lock()
	defer s.completionMu.Unlock()
	now, gone := s.now(), false
	s.mu.Lock()
	for key, o := range s.sendsOut {
		kept := len(o.notes)
		o.notes = slices.DeleteFunc(o.notes, func(n *SendTicket) bool { return n.task == id && n.at.Before(at) })
		gone = gone || len(o.notes) < kept
		if o.held == id {
			if pending, answered := o.asking(id, o.heldAt, now); !pending && !answered {
				o.letGo()
				gone = true
			}
		}
		if len(o.notes) == 0 && o.held == "" {
			delete(s.sendsOut, key)
		}
	}
	s.mu.Unlock()
	if gone {
		s.logf("task %s: accepted: the sends of more for it before are answered", id)
		s.SaveSends(ctx)
	}
}

// HoldEnd: agent mid/sid ended a turn held for the answers of sends of more for its task (closedTurnReopens). The end
// is put off and noted, and the answer that decides the turn takes it up again once the task is open (settleSends);
// when the sends failed, the turn was other work, and its end is dropped with it. A turn held for sends that no longer
// count (past SendKeep) is let go: its end is a closed task's, and dropped. So is one held for a task the agent no
// longer belongs to on that acceptance (pruneSends): the agent went to another task, whose turn ends are its own, or
// the task opened again, and the end is the open task's. One an answer is taking up as the task's (settling) is put
// off whatever the sends now say: that answer takes its end up. A turn the manager before this one held is looked at
// again as the manager starts (RecoverSends), its end included, so this reads only what is in memory: every turn's end
// comes here.
func (s *State) HoldEnd(ctx context.Context, mid, sid string) bool {
	key := [2]string{mid, sid}
	s.mu.Lock()
	o := s.sendsOut[key]
	holding := o != nil && o.held != ""
	s.mu.Unlock()
	if !holding {
		return false
	}
	s.pruneSends(ctx)
	s.mu.Lock()
	o = s.sendsOut[key]
	if o == nil || o.held == "" {
		s.mu.Unlock()
		s.SaveSends(ctx)
		return false
	}
	pending, answered := o.asking(o.held, o.heldAt, s.now())
	held := pending || answered || o.settling // settling: the answer takes the end up with the turn
	if held {
		o.ended = true
	} else {
		o.letGo()
	}
	s.mu.Unlock()
	s.SaveSends(ctx)
	return held
}

// sendSettingStore is the assistant Store surface the kept sends are read and written through.
type sendSettingStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// loadSends reads, once, the sends of more the manager before this one kept (SendsOutKey) into memory, before anything
// here reads or writes them. Their answers are lost with that manager, so each counts as answered unknown: the next
// turn of its agent opens its task (closedTurnReopens), unless the task moved meanwhile. A turn held for them is taken
// up when the manager starts (RecoverSends). A read that fails is tried again next time; until one succeeds nothing is
// written (saveSends), so what was kept is not lost.
func (s *State) LoadSends(ctx context.Context) error {
	s.sendsSaving.Lock()
	defer s.sendsSaving.Unlock()
	if s.sendsLoaded {
		return nil
	}
	var st sendSettingStore
	if s.cfg.store != nil {
		st, _ = s.cfg.store().(sendSettingStore)
	}
	if st == nil {
		s.sendsLoaded = true
		return nil
	}
	var list []storedAgent
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second) // not a short send's own wait
	defer cancel()
	if _, err := st.Setting(rctx, SendsOutKey, &list); err != nil {
		s.logf("sends of more for accepted tasks: read: %v", err)
		return fmt.Errorf("read the sends kept: %w", err)
	}
	now, taken := s.now(), 0
	s.mu.Lock()
	for _, r := range list {
		key := [2]string{r.Machine, r.Session}
		var notes []*SendTicket
		for _, e := range r.Sends {
			if e.Task != "" && !e.DoneAt.IsZero() && now.Before(e.Until) && !e.At.Before(s.sendsAcceptedUnread[e.Task]) {
				notes = append(notes, &SendTicket{key: key, from: e.From, at: e.At, task: e.Task, doneAt: e.DoneAt,
					until: e.Until, answered: true})
			}
		}
		if r.Machine == "" || r.Session == "" || len(notes) == 0 {
			continue
		}
		o := s.sendsOut[key]
		if o == nil {
			o = &sendsOut{}
			s.sendsOut[key] = o
		}
		o.notes = append(o.notes, notes...)
		if r.Held != "" && o.held == "" {
			o.held, o.heldAt, o.ended = r.Held, r.HeldAt, r.Ended
		}
		taken += len(notes)
	}
	s.sendsAcceptedUnread = nil
	s.mu.Unlock()
	s.sendsLoaded = true
	if taken > 0 {
		s.logf("sends of more for accepted tasks: %d still out when the manager before this one stopped: answers unknown", taken)
	}
	return nil
}

// saveSends writes the sends of more that still count as they are now, and forgets the others (pruneSends, and those
// past SendKeep). Writes are ordered (sendsSaving), so the latest state is the one kept. Without a store they live in
// memory only. The error says what is in memory was not kept (only NoteSend acts on it); a write that fails is tried
// again in the background (retrySends) until one goes through. They are written whole, through the gate of task
// supervision's writes on the caller's ctx: none once stopped for good, nor tried again. mu must not be held.
func (s *State) SaveSends(ctx context.Context) error {
	s.pruneSends(ctx)
	s.sendsSaving.Lock()
	defer s.sendsSaving.Unlock()
	var st sendSettingStore
	if s.cfg.store != nil {
		st, _ = s.cfg.store().(sendSettingStore)
	}
	if st == nil {
		s.sendsDirty = false
		return nil
	}
	if !s.sendsLoaded {
		return errors.New("the sends kept before are not read yet") // this write would drop them
	}
	now, list := s.now(), []storedAgent{}
	s.mu.Lock()
	for key, o := range s.sendsOut {
		o.notes = slices.DeleteFunc(o.notes, func(n *SendTicket) bool { return !now.Before(n.until) })
		if len(o.notes) == 0 {
			if !o.settling {
				delete(s.sendsOut, key) // a turn held for them is let go (HoldEnd)
			}
			continue
		}
		r := storedAgent{Machine: key[0], Session: key[1], Held: o.held, HeldAt: o.heldAt.UTC(), Ended: o.ended}
		for _, n := range o.notes {
			r.Sends = append(r.Sends, storedSend{Task: n.task, DoneAt: n.doneAt.UTC(), From: n.from, At: n.at.UTC(), Until: n.until.UTC()})
		}
		list = append(list, r)
	}
	s.mu.Unlock()
	slices.SortFunc(list, func(a, b storedAgent) int {
		return strings.Compare(a.Machine+"/"+a.Session, b.Machine+"/"+b.Session)
	})
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := s.cfg.judging.Write(wctx, func(ctx context.Context) error { return st.PutSetting(ctx, SendsOutKey, list) }); err != nil {
		s.logf("sends of more for accepted tasks: write: %v", err)
		s.sendsDirty = true
		if !s.sendsRetrying {
			s.sendsRetrying = s.cfg.judging.Go(s.cfg.host.RunCtx(), "", s.retrySends)
		}
		return fmt.Errorf("write the sends: %w", err)
	}
	s.sendsDirty = false
	return nil
}

// retrySends writes the sends of more again after a write of them failed, until one goes through (any write does: each
// writes them all as they are in memory), the service stops, or sendsRetries tries failed, waiting longer each time,
// up to a minute. What the failed write would have changed is kept as before meanwhile: a refused send's note, say,
// which a manager that restarts would read as a send whose answer is unknown, and reopen its task on the agent's next
// turn. One of them runs at a time (sendsRetrying), counted by the gate of task supervision's writes, on a context that
// the stop ends.
func (s *State) retrySends(ctx context.Context) {
	wait := s.cfg.retryAfter
	for try := 1; ; try++ {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
		s.sendsSaving.Lock()
		if !s.sendsDirty || ctx.Err() != nil || try > sendsRetries {
			if s.sendsDirty {
				s.logf("sends of more for accepted tasks: write given up after %d tries; the next change writes them again", try-1)
			}
			s.sendsRetrying = false
			s.sendsSaving.Unlock()
			return
		}
		s.sendsSaving.Unlock()
		s.SaveSends(ctx)
		wait = min(2*wait, time.Minute)
	}
}

// pruneSends forgets the sends of more for a task that is no longer its agent's closed task on the acceptance they ask
// more of (ClosedSessionTask), and the turns held for them: the task opened again (its agent's turns are followed as an
// open task's), was accepted again (that acceptance asked for nothing yet), or the agent went to another task. Only
// what was noted before the to-dos are read is looked at, and nothing is forgotten when they cannot be read. A turn an
// answer is taking up (settling) stays: its task opened under it. mu must not be held.
func (s *State) pruneSends(ctx context.Context) {
	type seen struct {
		notes  []*SendTicket
		held   string
		heldAt time.Time
	}
	s.mu.Lock()
	snap := make(map[[2]string]seen, len(s.sendsOut))
	for key, o := range s.sendsOut {
		snap[key] = seen{notes: slices.Clone(o.notes), held: o.held, heldAt: o.heldAt}
	}
	s.mu.Unlock()
	if len(snap) == 0 || s.cfg.host.EnsureLoaded(ctx) != nil {
		return
	}
	stale, letGo := map[*SendTicket]bool{}, map[[2]string]seen{}
	for key, v := range snap {
		t, ok := s.rows().ClosedSessionTask(key[0], key[1])
		on := func(id string, doneAt time.Time) bool {
			return ok && t.ID == id && t.DoneAt != nil && SameInstant(*t.DoneAt, doneAt)
		}
		for _, n := range v.notes {
			if !on(n.task, n.doneAt) {
				stale[n] = true
			}
		}
		if v.held != "" && !on(v.held, v.heldAt) {
			letGo[key] = v
		}
	}
	if len(stale) == 0 && len(letGo) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, o := range s.sendsOut {
		o.notes = slices.DeleteFunc(o.notes, func(n *SendTicket) bool { return stale[n] })
		if v, ok := letGo[key]; ok && o.holds(v.held, v.heldAt) && !o.settling {
			o.letGo()
		}
		if len(o.notes) == 0 && o.held == "" {
			delete(s.sendsOut, key)
		}
	}
}

// RecoverSends takes up, as the manager starts (Run), a turn the manager before held for a send whose answer it never
// got (loadSends). That answer is unknown, and a turn held for an unknown answer is the task's (AnswerSend): the task
// opens again unless it moved meanwhile, the turn is followed, and its end is looked at, since it may have come while
// no manager listened. A turn held for sends that stopped counting meanwhile (past SendKeep) is let go; one whose task
// moved meanwhile opens nothing (settleSends), and is followed when its task is open again. Each is read again under
// completionMu before it is taken up: a turn start may have taken it since.
func (s *State) RecoverSends(ctx context.Context) {
	_ = s.LoadSends(ctx) // a read that failed is tried again by the next send of more
	type heldTurn struct {
		key      [2]string
		id, from string
		doneAt   time.Time
	}
	var turns []heldTurn
	now := s.now()
	s.mu.Lock()
	for key, o := range s.sendsOut {
		if o.held == "" {
			continue
		}
		pending, answered := o.asking(o.held, o.heldAt, now)
		if pending || !answered {
			continue // a send of this manager's decides it, or nothing counts any more (saveSends lets it go)
		}
		h := heldTurn{key: key, id: o.held, doneAt: o.heldAt}
		for _, n := range o.notes {
			if n.counts(o.held, o.heldAt, now) {
				h.from = n.from
			}
		}
		turns = append(turns, h)
	}
	s.mu.Unlock()
	settled := false
	for _, h := range turns {
		s.completionMu.Lock()
		s.mu.Lock()
		o := s.sendsOut[h.key]
		pending, answered := o.asking(h.id, h.doneAt, s.now())
		take := o.holds(h.id, h.doneAt) && !pending && answered // still as read above: a turn start may have taken it since
		if take {
			o.settling = true
		}
		s.mu.Unlock()
		if take {
			s.logf("task %s: its agent %s/%s started a turn while more for it was being sent, and the manager before this one stopped before the answer: the task's",
				h.id, h.key[0], short(h.key[1]))
			s.settleSends(ctx, h.key, h.id, h.doneAt, h.from, true, true)
			settled = true
		}
		s.completionMu.Unlock()
	}
	if !settled {
		s.SaveSends(ctx) // what stopped counting meanwhile is forgotten
	}
}
