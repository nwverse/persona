package hub

import (
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// agent.changed: the extensions' wake-up for a session they may read (docs/extensions/extensions.md "Agent changes").
// It says which session changed and whether a turn of it just ended, and nothing of what changed: the extension reads
// the session again through the routes its scopes open. The hub sends it from what it is told anyway (the manager's
// session list, its cards, a node's Stop hook): it starts no watch on the computer and reads no transcript.
//
// Whether the extensions are shown the session, and whose it is, are settled where the change is noted, in the
// caller's own turn; the goroutine that sends reads only the backlog, never a computer's sessions.

// eventAgentChanged is the topic (extension.EventTopics; it needs agents.read, extension.EventScopes).
const eventAgentChanged = "agent.changed"

// agentChanged is the event's whole payload: no title, no state, no text.
type agentChanged struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
	// Ended: a turn of the session just ended (its status left working, or its Stop hook ran).
	Ended bool `json:"ended,omitempty"`
}

// agentKey is one session, and the manager its computer belonged to when it changed: that manager's extensions are
// the ones told.
type agentKey struct{ owner, machine, session string }

// agentState is what of a session's row the event is about: the fields a client reads to tell whether it works, waits
// for its owner or stopped. Not the transcript's size or revision, which move with every step.
type agentState struct {
	status, state, turnError, phase string
	starting                        bool
	pending, background             int
	subagents                       uint64 // which subagents it has and which of them run (agentSubagents)
}

func agentStateOf(s *proto.Session) agentState {
	st := agentState{status: s.Status, state: s.State, turnError: s.TurnError, starting: s.Starting,
		pending: s.PendingInteractions, background: len(s.Background), subagents: agentSubagents(s.Subagents)}
	if s.Work != nil {
		st.phase = s.Work.Phase
	}
	return st
}

// agentSubagents is a hash (FNV-1a) of the subagents' ids and whether each runs: one starting or finishing changes
// it, a step of one (its last text, its tool calls, its tokens) does not. 0 for none.
func agentSubagents(list []proto.Subagent) uint64 {
	if len(list) == 0 {
		return 0
	}
	const offset, prime = 14695981039346656037, 1099511628211
	h := uint64(offset)
	for i := range list {
		for j := 0; j < len(list[i].ID); j++ {
			h = (h ^ uint64(list[i].ID[j])) * prime
		}
		running := uint64(1)
		if list[i].Running {
			running = 2
		}
		h = (h ^ running) * prime
	}
	return h
}

// agentChanges is what the hub still has to tell the extensions, and what it last saw of each listed session.
//
// The backlog is keyed by session: while the send of one is under way (the bus to a manager is written to in turn, and
// a slow manager holds the writer), every further change of a session waiting is folded into the one already there,
// its ended or-ed. So it holds at most one event a session, however fast the session moves.
type agentChanges struct {
	mu sync.Mutex
	// seen: machine → session → its state in the list the apps got last. A machine with no entry has had no list yet:
	// its first one is where the hub starts from, and tells of nothing.
	seen    map[string]map[string]agentSeen
	pass    uint64 // the list being compared (rows)
	pending map[agentKey]bool
	order   []agentKey // pending's keys, first changed first
	running bool       // a drain is under way
}

type agentSeen struct {
	state agentState
	pass  uint64
}

// rows compares machine's list, as the apps get it, with the one before and returns the sessions whose state changed
// (ended: its status left working), a session new to the list among them. Never a space's conversation
// (spaceSession, as sessionHiddenFromExtensions has it): its state is kept, and nothing is told of it. A session gone
// from the list is forgotten and not told of: the hub can no longer say whether the extensions are shown it.
func (q *agentChanges) rows(machine string, list []proto.Session) (changed []agentChanged) {
	q.mu.Lock()
	defer q.mu.Unlock()
	prev, known := q.seen[machine]
	if !known {
		if q.seen == nil {
			q.seen = map[string]map[string]agentSeen{}
		}
		prev = make(map[string]agentSeen, len(list))
		q.seen[machine] = prev
	}
	q.pass++
	for i := range list {
		s := &list[i]
		now := agentStateOf(s)
		old, had := prev[s.SessionID]
		prev[s.SessionID] = agentSeen{state: now, pass: q.pass}
		if !known || had && old.state == now || spaceSession(s) {
			continue
		}
		changed = append(changed, agentChanged{MachineID: machine, SessionID: s.SessionID,
			Ended: had && old.state.status == proto.StatusWorking && now.status != proto.StatusWorking})
	}
	if len(prev) > len(list) {
		for id, was := range prev {
			if was.pass != q.pass {
				delete(prev, id)
			}
		}
	}
	return changed
}

// mark puts a change of k in the backlog, folded into the one waiting if there is one; start: nothing drains it yet,
// the caller starts a drain.
func (q *agentChanges) mark(k agentKey, ended bool) (start bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if was, waiting := q.pending[k]; waiting {
		q.pending[k] = was || ended
		return false
	}
	if q.pending == nil {
		q.pending = map[agentKey]bool{}
	}
	q.pending[k] = ended
	q.order = append(q.order, k)
	if q.running {
		return false
	}
	q.running = true
	return true
}

// drain sends the backlog, the session that changed first first, until it is empty. A change marked while one is
// being sent is sent after it. It reads nothing of the hub but the backlog: whether the extensions are shown the
// session, and whose it is, were settled when the change was marked.
func (q *agentChanges) drain(send func(k agentKey, ended bool)) {
	for {
		q.mu.Lock()
		if len(q.order) == 0 {
			q.order, q.running = nil, false
			q.mu.Unlock()
			return
		}
		k := q.order[0]
		q.order = q.order[1:]
		ended := q.pending[k]
		delete(q.pending, k)
		q.mu.Unlock()
		send(k, ended)
	}
}

// agentChanged tells manager owner's extensions that session sid of computer machine changed, soon: the caller is
// not held (it may hold the session list's lock, or be a node's event in its turn). The caller has checked that the
// extensions are shown the session.
func (h *Hub) agentChanged(owner, machine, sid string, ended bool) {
	if machine == "" || sid == "" {
		return
	}
	if h.agentChanges.mark(agentKey{owner, machine, sid}, ended) {
		go h.agentChanges.drain(h.sendAgentChanged)
	}
}

// agentRowsChanged tells the extensions of the sessions of m, owner's computer, whose state changed in list, the one
// the apps are being sent (broadcastSessions).
func (h *Hub) agentRowsChanged(owner string, m *Machine, list []proto.Session) {
	for _, c := range h.agentChanges.rows(m.cfg.ID, list) {
		h.agentChanged(owner, c.MachineID, c.SessionID, c.Ended)
	}
}

// agentTurnEnded tells the extensions that a turn of session sid of computer machine ended (its Stop hook ran).
// Never of a session they are not shown (sessionHiddenFromExtensions: one of a space, or one the hub does not list).
func (h *Hub) agentTurnEnded(machine, sid string) {
	if sid == "" || h.sessionHiddenFromExtensions(machine, sid) {
		return
	}
	h.agentChanged(h.machineOwner(machine), machine, sid, true)
}

// agentCardChanged tells the extensions that a card of a session was raised or is over. Never of a card they are not
// shown (hiddenFromExtensions: a private one, one of a space), of a session they are not shown
// (sessionHiddenFromExtensions), nor of a display copy, whose own card says it of the session it belongs to.
func (h *Hub) agentCardChanged(ix proto.Interaction) {
	if ix.MirrorOf != "" || ix.MachineID == "" || ix.SessionID == "" || h.hiddenFromExtensions(ix) ||
		h.sessionHiddenFromExtensions(ix.MachineID, ix.SessionID) {
		return
	}
	h.agentChanged(h.machineOwner(ix.MachineID), ix.MachineID, ix.SessionID, false)
}

// sendAgentChanged sends one event to the extensions of the manager the session's computer belonged to when it
// changed, and only that manager's (emitToExtensions).
func (h *Hub) sendAgentChanged(k agentKey, ended bool) {
	h.emitToExtensions(k.owner, eventAgentChanged, agentChanged{MachineID: k.machine, SessionID: k.session, Ended: ended})
}
