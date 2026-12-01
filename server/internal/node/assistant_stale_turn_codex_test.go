package node

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func staleCodexNode(t *testing.T, quiet time.Duration) (*Node, *assistantProc, *codexConn) {
	t.Helper()
	n := assistantNode(t)
	p := &assistantProc{
		id:     "codex-stale-1",
		agent:  "codex",
		exited: make(chan struct{}),
		busy:   true,
		born:   time.Now().Add(-quiet - time.Minute),
	}
	p.lastOut.Store(int64(time.Minute)) // quiet for `quiet`
	c := &codexConn{
		n:        n,
		p:        p,
		threadID: p.id,
		turnID:   "turn-1",
		pending:  map[int64]chan codexReply{},
		asks:     map[string]context.CancelFunc{},
		files:    map[string][]string{},
		writeMessage: func([]byte) error {
			return errors.New("wedged pipe")
		},
	}
	p.cx = c
	n.procs[p.id] = p
	return n, p, c
}

func TestCodexStaleTurnReconcilesWhenThreadReadShowsIdle(t *testing.T) {
	prevTurn, prevRecheck, prevProbe, prevFn := assistantStaleTurn, assistantStaleRecheck, codexStaleProbeTimeout, codexRuntimeTurn
	assistantStaleTurn = 50 * time.Millisecond
	assistantStaleRecheck = 10 * time.Millisecond
	codexStaleProbeTimeout = 500 * time.Millisecond
	var probed atomic.Int32
	codexRuntimeTurn = func(_ context.Context, _ *assistantProc) (bool, error) {
		probed.Add(1)
		return false, nil // no inProgress turn
	}
	t.Cleanup(func() {
		assistantStaleTurn, assistantStaleRecheck, codexStaleProbeTimeout, codexRuntimeTurn = prevTurn, prevRecheck, prevProbe, prevFn
	})

	n, p, c := staleCodexNode(t, 5*time.Minute)
	n.reconcileStaleTurn(p)

	waitFor(t, "codex stale turn cleared", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.busy
	})
	if probed.Load() != 1 {
		t.Fatalf("expected 1 codex probe, got %d", probed.Load())
	}
	if got := c.turn(); got != "" {
		t.Fatalf("expected c.turnID to be cleared, got %q", got)
	}
	if got := rowStatus(t, n, p.id); got != proto.StatusDone {
		t.Fatalf("row status = %q, want done", got)
	}
}

func TestCodexStaleTurnRespectsPendingPhoneApproval(t *testing.T) {
	prevTurn, prevRecheck, prevFn := assistantStaleTurn, assistantStaleRecheck, codexRuntimeTurn
	assistantStaleTurn = 50 * time.Millisecond
	assistantStaleRecheck = 10 * time.Millisecond
	var probed atomic.Int32
	codexRuntimeTurn = func(_ context.Context, _ *assistantProc) (bool, error) {
		probed.Add(1)
		return false, nil
	}
	t.Cleanup(func() {
		assistantStaleTurn, assistantStaleRecheck, codexRuntimeTurn = prevTurn, prevRecheck, prevFn
	})

	n, p, c := staleCodexNode(t, 20*time.Minute)
	c.mu.Lock()
	c.asks["req-1"] = func() {}
	c.mu.Unlock()

	n.reconcileStaleTurn(p)
	p.mu.Lock()
	busy, probing := p.busy, p.staleProbing
	p.mu.Unlock()
	if probing || probed.Load() != 0 {
		t.Fatalf("expected no probe while a phone approval ask is pending, probing=%v probed=%d", probing, probed.Load())
	}
	if !busy {
		t.Fatal("turn with pending phone approval must remain busy")
	}
}

func TestCodexStaleTurnTimesOutAndRecyclesWedgedProcess(t *testing.T) {
	prevTurn, prevRecheck, prevTimeout, prevProbe, prevFn := assistantStaleTurn, assistantStaleRecheck, codexStaleTurnTimeout, codexStaleProbeTimeout, codexRuntimeTurn
	assistantStaleTurn = 50 * time.Millisecond
	assistantStaleRecheck = 10 * time.Millisecond
	codexStaleTurnTimeout = 100 * time.Millisecond
	codexStaleProbeTimeout = 150 * time.Millisecond
	codexRuntimeTurn = func(_ context.Context, _ *assistantProc) (bool, error) {
		return false, context.DeadlineExceeded
	}
	t.Cleanup(func() {
		assistantStaleTurn, assistantStaleRecheck, codexStaleTurnTimeout, codexStaleProbeTimeout, codexRuntimeTurn = prevTurn, prevRecheck, prevTimeout, prevProbe, prevFn
	})

	n, p, _ := staleCodexNode(t, 15*time.Minute)
	n.reconcileStaleTurn(p)

	waitFor(t, "wedged codex process timed out and removed", func() bool {
		p.mu.Lock()
		busy := p.busy
		p.mu.Unlock()
		n.mu.Lock()
		_, stillRegistered := n.procs[p.id]
		n.mu.Unlock()
		return !busy && !stillRegistered
	})
	p.mu.Lock()
	busy, turnErr, kind := p.busy, p.turnError, p.turnErrorKind
	p.mu.Unlock()
	if busy {
		t.Fatal("expected wedged Codex turn to clear p.busy after inactivity timeout")
	}
	if turnErr == "" || kind != proto.TurnErrorTransient {
		t.Fatalf("expected transient turnError on wedged Codex timeout, got err=%q kind=%q", turnErr, kind)
	}
}

func TestCodexReceiveUpdatesLastOut(t *testing.T) {
	_, p, c := staleCodexNode(t, 20*time.Minute)
	if p.quiet() < 10*time.Minute {
		t.Fatalf("precondition: expected quiet >= 10m, got %s", p.quiet())
	}
	c.receive(codexMessage{Method: "item/reasoning/textDelta", Params: []byte(`{"delta":"thinking"}`)})
	if p.quiet() > time.Second {
		t.Fatalf("expected c.receive to refresh p.lastOut, quiet=%s", p.quiet())
	}
}
