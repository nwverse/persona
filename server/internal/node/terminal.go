package node

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The terminal watch/control/frame-gate/fit/output orchestration moved to internal/agentexec/termhost (W9-C1).
// Node keeps the connection-scoped stream registry (n.terms) and the output hub field, the wire DTO, and thin
// RPC shims; the Manager owns the state machines and loops behind termhost.Deps. These aliases keep the node's
// registry and white-box tests naming the same moved cores.

const (
	termReplayLimit = termhost.ReplayLimit
	maxPacingGap    = termhost.MaxPacingGap
	gateBudget      = termhost.GateBudget
	termSizeEvery   = termhost.SizeEvery
	termGiveUp      = termhost.GiveUp

	terminalFrameEvent = termhost.FrameEvent
	terminalOutputOpen = termhost.OutputOpenKind
)

// termLease is mutable so tests can shorten the hold. The Manager reads it through Deps at stream construction.
var termLease = termhost.Lease

// errNoTermStream is the node-facing unsupported error; the Manager returns termhost.ErrNoStream.
var errNoTermStream = termhost.ErrNoStream

type (
	termStream      = termhost.Stream
	termSize        = termhost.Size
	frameGate       = termhost.FrameGate
	localTermOutput = termhost.OutputHub
	localTermWatch  = termhost.OutputWatch
	localTermViewer = termhost.OutputViewer
	fitBook         = termhost.FitBook
)

// termControl is the hub wire payload for terminal.watch control. It stays a node DTO.
type termControl struct {
	Cols     int  `json:"cols"`
	Rows     int  `json:"rows"`
	Takeover bool `json:"takeover"`
	Fit      bool `json:"fit"`
}

// terminalWatch starts streaming a session's terminal, or starts it over when it already streams.
func (n *Node) terminalWatch(ctx context.Context, id string, ctl *termControl, hint ...devicewire.TerminalPace) (map[string]any, error) {
	var pace devicewire.TerminalPace
	if len(hint) != 0 {
		pace = hint[0]
	}
	return n.terminalWatchWithOutput(ctx, id, ctl, pace, nil)
}

// terminalWatchWithOutput is the RPC boundary: map the wire DTO to the domain request and the typed outcome back to
// the hub's JSON reply.
func (n *Node) terminalWatchWithOutput(ctx context.Context, id string, ctl *termControl, pace devicewire.TerminalPace, output *localTermWatch) (map[string]any, error) {
	var req *termhost.ControlRequest
	if ctl != nil {
		r := termhost.NewControlRequest(ctl.Cols, ctl.Rows, ctl.Takeover, ctl.Fit)
		req = &r
	}
	out, err := n.termManager().WatchWithOutput(ctx, id, req, pace, output)
	if err != nil {
		return nil, mapTerminalError(err)
	}
	reply := map[string]any{
		"cols":    out.Cols(),
		"rows":    out.Rows(),
		"control": out.Control(),
		"pacing":  true,
	}
	if out.Fitted() {
		reply["fitted"] = true
	}
	if out.LocalOutput() {
		reply["local_output"] = true
	}
	return reply, nil
}

// setTermStream makes s the session's stream, stopping the one before it.
func (n *Node) setTermStream(id string, s *termStream) {
	n.mu.Lock()
	if n.terms == nil {
		n.terms = map[string]*termStream{}
	}
	old := n.terms[id]
	if s == nil {
		delete(n.terms, id)
	} else {
		n.terms[id] = s
	}
	n.mu.Unlock()
	if old != nil && old != s {
		n.stopTermStream(old)
	}
}

func (n *Node) stopTermStream(s *termStream) {
	if s == nil {
		return
	}
	n.termOutput.RevokeWatch(s.Output())
	s.CancelFunc()()
}

func (n *Node) terminalUnwatch(id string) { n.setTermStream(id, nil) }

// endFit lets go of a session driven by a fit.
func (n *Node) endFit(id string) {
	s := n.termStreamOf(id)
	if s != nil && s.IsFit() {
		n.setTermStream(id, nil)
	}
}

func (n *Node) termStreamOf(id string) *termStream {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.terms[id]
}

// canObserve reports whether any host can stream a terminal.
func (n *Node) canObserve() bool { return n.termManager().CanObserve() }

// canFit reports whether some host could fit a terminal it cannot stream.
func (n *Node) canFit() bool { return n.termManager().CanFit() }

// onTerminalEvent forwards a phone-driven terminal event to the Manager.
func (n *Node) onTerminalEvent(event string, params json.RawMessage) {
	n.termManager().OnEvent(event, params)
}

// terminalLoop is the observe-epoch retry loop, kept as a node shim for white-box lifecycle tests.
func (n *Node) terminalLoop(ctx context.Context, id string, s *termStream) {
	n.termManager().Loop(ctx, id, s)
}

// controlLoop is the held-control lease loop, kept as a node shim for race/lifecycle tests.
func (n *Node) controlLoop(ctx context.Context, id string, s *termStream, gate *frameGate) {
	n.termManager().ControlLoop(ctx, id, s, gate)
}

// terminalControl starts one phone-driven control at the given size. It returns the raw host error so callers and
// tests see the same cause; the RPC watch boundary maps attach_busy/unsupported via mapTerminalError.
func (n *Node) terminalControl(ctx context.Context, id string, ctlr host.Controller, pane host.PaneRef, p termControl, gap time.Duration, local ...*localTermWatch) (map[string]any, error) {
	var output *localTermWatch
	if len(local) != 0 {
		output = local[0]
	}
	req := termhost.NewControlRequest(p.Cols, p.Rows, p.Takeover, p.Fit)
	out, err := n.termManager().Control(ctx, id, ctlr, pane, req, gap, output)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"cols":    out.Cols(),
		"rows":    out.Rows(),
		"control": true,
		"pacing":  true,
	}, nil
}

// mapTerminalError translates domain/host errors into the hub's RPC error vocabulary.
func mapTerminalError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, host.ErrAttachBusy) {
		return &rpc.Error{Code: "attach_busy", Message: err.Error()}
	}
	if errors.Is(err, host.ErrUnsupported) || errors.Is(err, termhost.ErrNoStream) {
		return errNoTermStream
	}
	return err
}
