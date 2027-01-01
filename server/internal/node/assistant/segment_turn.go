package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Turn verification and interrupt confirmation share the same session queues as retirement.

const (
	W122InterruptConfirmationTTL = 2 * time.Minute
	W122InterruptWaitTimeout     = 2 * time.Second
	w122InterruptTick            = 10 * time.Millisecond
)

// W122InterruptTurnState is the portable segment-turn projection.
type W122InterruptTurnState struct {
	status    string
	turnID    string
	expiresAt *time.Time
	reason    W122InterruptRefusal
}

// NewW122InterruptTurnState builds a turn-state projection.
func NewW122InterruptTurnState(status, turnID string, expiresAt *time.Time, reason W122InterruptRefusal) W122InterruptTurnState {
	return W122InterruptTurnState{status: status, turnID: turnID, expiresAt: expiresAt, reason: reason}
}

// Status returns the turn status.
func (s W122InterruptTurnState) Status() string { return s.status }

// TurnID returns the running native turn id.
func (s W122InterruptTurnState) TurnID() string { return s.turnID }

// ExpiresAt returns the confirmation deadline.
func (s W122InterruptTurnState) ExpiresAt() *time.Time { return s.expiresAt }

// Reason returns the refusal code.
func (s W122InterruptTurnState) Reason() W122InterruptRefusal { return s.reason }

// interruptTurnWire is a turn state as assistant.segment.turn answers it.
type interruptTurnWire struct {
	Status    string               `json:"status"`
	TurnID    string               `json:"turn_id,omitempty"`
	ExpiresAt *time.Time           `json:"expires_at,omitempty"`
	Reason    W122InterruptRefusal `json:"reason,omitzero"`
}

func (s W122InterruptTurnState) wire() interruptTurnWire {
	return interruptTurnWire{Status: s.status, TurnID: s.turnID, ExpiresAt: s.expiresAt, Reason: s.reason}
}

// MarshalJSON writes the state as the RPC answers it.
func (s W122InterruptTurnState) MarshalJSON() ([]byte, error) { return json.Marshal(s.wire()) }

// refusal is why the turn is not interrupted, with the state it was refused in.
func (s W122InterruptTurnState) refusal(ctx context.Context, code W122InterruptRefusal) error {
	s.reason = code
	delivered, key := "none", code.code
	switch code {
	case W122InterruptUnknown():
		delivered = "unknown"
	case W122InterruptBusy():
		key = "busy"
	}
	data, _ := json.Marshal(struct {
		interruptTurnWire
		Delivered string `json:"delivered"`
	}{s.wire(), delivered})
	return &rpc.Error{Code: code.code, Message: i18n.T(i18n.From(ctx), "assistant-conversation_segments."+key), Data: data}
}

// W122InterruptThreadRead is the portable thread/read status projection.
type W122InterruptThreadRead struct {
	id            string
	statusType    string
	sessionStatus string
}

// NewW122InterruptThreadRead builds a thread-read projection.
func NewW122InterruptThreadRead(id, statusType, sessionStatus string) W122InterruptThreadRead {
	return W122InterruptThreadRead{id: id, statusType: statusType, sessionStatus: sessionStatus}
}

// ID returns the thread id.
func (r W122InterruptThreadRead) ID() string { return r.id }

// StatusType returns the raw remote status type.
func (r W122InterruptThreadRead) StatusType() string { return r.statusType }

// SessionStatus returns the mapped session status.
func (r W122InterruptThreadRead) SessionStatus() string { return r.sessionStatus }

// W122InterruptSettled is the interrupt wait result, encoded as the root
// map the RPC returned before extraction.
type W122InterruptSettled struct {
	settled bool
	status  string
}

// NewW122InterruptSettled builds a settled result.
func NewW122InterruptSettled(status string) W122InterruptSettled {
	return W122InterruptSettled{settled: true, status: status}
}

// MarshalJSON keeps the historical wire shape.
func (s W122InterruptSettled) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Settled bool   `json:"settled"`
		Status  string `json:"status"`
	}{Settled: s.settled, Status: s.status})
}

// SegmentTurns checks both the persisted epoch and the native thread identity.
type SegmentTurns struct {
	ops       Segments
	rows      SegmentReader
	runtimeID func(string) bool
}

func (d Segments) Turns(rows SegmentReader, runtimeID func(string) bool) SegmentTurns {
	return SegmentTurns{d, rows, runtimeID}
}

// Session reads the process and recovery in the same order as a turn failure.
func (rs *Recoveries) Session(o *Owner, id string) (*Process, bool) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return o.Session(id), rs.byID[id] != nil
}

// W122SegmentTurn computes the interruptibility state for one conversation.
func W122SegmentTurn(d SegmentTurns, id string) (*CodexConn, W122InterruptTurnState) {
	state := NewW122InterruptTurnState(proto.StatusUnknown, "", nil, W122InterruptTurnUnverified())
	var conn *CodexConn
	p, recovering := d.ops.recoveries.Session(d.ops.owner, id)
	switch {
	case p != nil && p.Attributable():
		p.mu.Lock()
		status := proto.StatusIdle
		if p.workingLocked() || recovering {
			status = proto.StatusWorking
		}
		// The refusal starts unverified and the Codex switch replaces it only on a matched case; an unmatched
		// working Codex turn therefore fails closed as unverified.
		reason := W122InterruptTurnUnverified()
		if p.StartedWith().Agent == "codex" {
			if c := p.cx; c != nil {
				c.mu.Lock()
				if p.ID() == id && c.threadID != "" && !c.closed {
					conn = c
					turnID := c.turnID
					switch {
					case len(c.asks) > 0:
						status, reason = proto.StatusBlocked, W122InterruptInteraction()
					case p.compacting || p.manual || recovering || p.writesHeldLocked():
						reason = W122InterruptBusy()
					case turnID != "" && p.busy:
						reason = W122InterruptNoRefusal()
					case status == proto.StatusIdle:
						reason = W122InterruptNoRefusal()
					}
					state = NewW122InterruptTurnState(status, turnID, nil, reason)
				} else {
					state = NewW122InterruptTurnState(status, "", nil, reason)
				}
				c.mu.Unlock()
			} else {
				state = w122InterruptNonCodexState(status, p.compacting, p.manual, p.writesHeldLocked())
			}
		} else {
			state = w122InterruptNonCodexState(status, p.compacting, p.manual, p.writesHeldLocked())
		}
		p.mu.Unlock()
		if state.Status() != proto.StatusBlocked && !state.Reason().Refused() && !d.ops.inputIdle(id) {
			state = NewW122InterruptTurnState(state.Status(), state.TurnID(), state.ExpiresAt(), W122InterruptBusy())
		}
	default:
		rt := d.ops.activity.SegmentRuntime(id)
		if rt.present {
			row := rt.row
			_, compacting := d.ops.activity.SegmentPending(id)
			switch {
			case row.Status == proto.StatusBlocked:
				state = NewW122InterruptTurnState(proto.StatusBlocked, "", nil, W122InterruptInteraction())
			case row.Status == proto.StatusWorking || recovering || rt.turn:
				state = NewW122InterruptTurnState(proto.StatusWorking, "", nil, W122InterruptTurnUnverified())
			case row.Starting || proto.HasQueuedInput(row) || compacting || !d.ops.inputIdle(id):
				state = NewW122InterruptTurnState(cmp.Or(row.Status, proto.StatusUnknown), "", nil, W122InterruptBusy())
			case len(row.Background) > 0 || W122InterruptRowSubagentRunning(row) || rt.works:
				state = NewW122InterruptTurnState(cmp.Or(row.Status, proto.StatusIdle), "", nil, W122InterruptBackground())
			default:
				if status, ok := rt.settled(); ok {
					state = NewW122InterruptTurnState(status, "", nil, W122InterruptNoRefusal())
				}
			}
		} else {
			switch {
			case p != nil:
				// A local process still registered in the process directory but not attributable (e.g. exiting) fails closed.
			case recovering:
				state = NewW122InterruptTurnState(proto.StatusWorking, "", nil, W122InterruptTurnUnverified())
			case !d.ops.inputIdle(id):
				state = NewW122InterruptTurnState(proto.StatusWorking, "", nil, W122InterruptBusy())
			default:
				if !d.runtimeID(id) {
					if d.rows.SegmentState(id).Found() {
						state = NewW122InterruptTurnState(proto.StatusIdle, "", nil, W122InterruptNoRefusal())
					}
				}
			}
		}
	}
	if pending, _ := d.ops.activity.SegmentPending(id); state.Status() == proto.StatusBlocked || pending {
		state = NewW122InterruptTurnState(proto.StatusBlocked, state.TurnID(), state.ExpiresAt(), W122InterruptInteraction())
	}
	if state.Status() == proto.StatusWorking && state.TurnID() != "" && !state.Reason().Refused() {
		expires := time.Now().UTC().Add(W122InterruptConfirmationTTL)
		state = NewW122InterruptTurnState(state.Status(), state.TurnID(), &expires, state.Reason())
	}
	return conn, state
}

// w122InterruptNonCodexState mirrors the non-Codex process branch.
func w122InterruptNonCodexState(status string, compacting, manual, writtenHeld bool) W122InterruptTurnState {
	switch {
	case status == proto.StatusWorking:
		return NewW122InterruptTurnState(status, "", nil, W122InterruptTurnUnverified())
	case compacting || manual || writtenHeld:
		return NewW122InterruptTurnState(status, "", nil, W122InterruptBusy())
	default:
		return NewW122InterruptTurnState(status, "", nil, W122InterruptNoRefusal())
	}
}

type w122InterruptRequest struct {
	SessionID      string    `json:"session_id"`
	ExpectedTurnID string    `json:"expected_turn_id"`
	ExpiresAt      time.Time `json:"expires_at"`
	Epoch          int64     `json:"segment_epoch"`
}

// W122SegmentInterrupt performs the assistant.segment.turn/interrupt RPC. live refuses a running
// process whose directory is not verified as its conversation's.
func W122SegmentInterrupt(d SegmentTurns, ctx context.Context, method string, raw json.RawMessage, live func(Ref) error) (any, error) {
	var req w122InterruptRequest
	if json.Unmarshal(raw, &req) != nil || req.SessionID == "" {
		return nil, errors.New("a segment session ID is required")
	}
	id := req.SessionID
	if method == "assistant.segment.turn" {
		_, state := W122SegmentTurn(d, id)
		return state, nil
	}
	if req.ExpectedTurnID == "" {
		return nil, errors.New("a confirmed turn ID is required")
	}
	busy := func() (any, error) {
		_, state := W122SegmentTurn(d, id)
		return nil, state.refusal(ctx, W122InterruptBusy())
	}
	unlock, ok := d.ops.sessions.Execution().Writes().TryTake(id)
	if !ok {
		return busy()
	}
	defer unlock()
	life, ok := d.ops.sessions.Life().TryTake(id)
	if !ok {
		return busy()
	}
	defer life()
	if err := W122SegmentEpochRefusal(ctx, d.rows, id, req.Epoch, false); err != nil {
		return nil, err
	}
	if st := d.rows.SegmentState(id); st.Found() && st.Retired() {
		return nil, segmentStaleError(ctx, true)
	}
	validate := func(state W122InterruptTurnState, conn *CodexConn) error {
		now := time.Now()
		switch {
		case !now.Before(req.ExpiresAt) || req.ExpiresAt.After(now.Add(W122InterruptConfirmationTTL)):
			return state.refusal(ctx, W122InterruptConfirmExpired())
		case state.Reason().Refused():
			return state.refusal(ctx, state.Reason())
		case !d.ops.inputIdle(id):
			return state.refusal(ctx, W122InterruptBusy())
		case conn == nil:
			return state.refusal(ctx, W122InterruptTurnUnverified())
		case state.Status() != proto.StatusWorking || state.TurnID() != req.ExpectedTurnID:
			return state.refusal(ctx, W122InterruptTurnChanged())
		}
		return ctx.Err()
	}
	conn, state := W122SegmentTurn(d, id)
	if err := validate(state, conn); err != nil {
		return nil, err
	}
	if err := live(RefTo(conn.p)); err != nil {
		return nil, err
	}
	if tasks, err := conn.ReadBackgroundTasks(ctx); err != nil || len(tasks) > 0 {
		_, current := W122SegmentTurn(d, id)
		return nil, current.refusal(ctx, W122InterruptBackground())
	}
	// Read status without fetching turns or history. The local tracker also covers calls routed via the hub.
	rawThreadID, _ := conn.Thread()
	read, err := conn.readThread(ctx, rawThreadID)
	if err != nil || read.ID() != rawThreadID || read.StatusType() == "" {
		_, current := W122SegmentTurn(d, id)
		return nil, current.refusal(ctx, W122InterruptTurnUnverified())
	}
	latest, current := W122SegmentTurn(d, id)
	if read.SessionStatus() == proto.StatusBlocked {
		current = NewW122InterruptTurnState(proto.StatusBlocked, current.TurnID(), current.ExpiresAt(), W122InterruptInteraction())
	}
	if err := validate(current, latest); err != nil {
		return nil, err
	}
	if latest != conn || read.SessionStatus() != proto.StatusWorking {
		return nil, current.refusal(ctx, W122InterruptTurnChanged())
	}
	if err := live(RefTo(conn.p)); err != nil {
		return nil, err
	}
	if err := conn.interruptTurn(ctx, rawThreadID, req.ExpectedTurnID); err != nil {
		_, current := W122SegmentTurn(d, id)
		return nil, current.refusal(ctx, W122InterruptUnknown())
	}
	return W122WaitSegmentInterrupt(d, ctx, id, conn, req.ExpectedTurnID)
}

// W122WaitSegmentInterrupt polls until the native turn settles.
func W122WaitSegmentInterrupt(d SegmentTurns, ctx context.Context, id string, conn *CodexConn, turnID string) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, W122InterruptWaitTimeout)
	defer cancel()
	tick := time.NewTicker(w122InterruptTick)
	defer tick.Stop()
	for {
		latest, current := W122SegmentTurn(d, id)
		if latest == conn && current.TurnID() == "" && current.Status() == proto.StatusIdle {
			return NewW122InterruptSettled(current.Status()), nil
		}
		if latest != conn || current.TurnID() != "" && current.TurnID() != turnID {
			return nil, current.refusal(ctx, W122InterruptUnknown())
		}
		select {
		case <-ctx.Done():
			return nil, current.refusal(ctx, W122InterruptUnknown())
		case <-tick.C:
		}
	}
}

// CompanionRest accepts a stale unknown status only if no external terminal holds the session.
func CompanionRest(status string, held func() bool) (string, bool) {
	if status != proto.StatusUnknown && !sessionexec.AtRest(status) {
		return "", false
	}
	if held() {
		return "", false
	}
	if status == proto.StatusUnknown {
		status = proto.StatusIdle
	}
	return status, true
}
