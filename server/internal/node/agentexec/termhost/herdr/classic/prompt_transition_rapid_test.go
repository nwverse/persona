package classic

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"pgregory.net/rapid"
)

type manualContext struct {
	mu   sync.Mutex
	done chan struct{}
	err  error
}

func newManualContext() *manualContext {
	return &manualContext{done: make(chan struct{})}
}

func (c *manualContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *manualContext) Done() <-chan struct{}       { return c.done }
func (c *manualContext) Value(any) any               { return nil }

func (c *manualContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *manualContext) fail(err error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = err
		close(c.done)
	}
	c.mu.Unlock()
}

// TestRapidPromptBeforeRetryableInvariants verifies the algebraic partition of
// promptBeforeRetryable and its fail-closed consistency with promptStateRefusal:
// sendable states and permanent refusals are never retryable, while every
// retryable state would be refused by the pre-paste gate if returned directly.
func TestRapidPromptBeforeRetryableInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var agent *herdr.Agent
		if rapid.IntRange(0, 9).Draw(rt, "hasAgentRoll") > 0 {
			agentName := rapid.SampledFrom([]string{"", "codex", "agent-a", "agent-b"}).Draw(rt, "agent")
			status := rapid.OneOf(
				rapid.SampledFrom([]string{"", "unknown", "idle", "working", "done", "blocked", "offline", "error", "starting"}),
				rapid.StringMatching(`[a-z_]{1,12}`),
			).Draw(rt, "status")
			launchPending := rapid.IntRange(0, 4).Draw(rt, "launchPendingRoll") == 0
			restoreError := ""
			if rapid.IntRange(0, 4).Draw(rt, "restoreErrorRoll") == 0 {
				restoreError = "restore failed"
			}
			var sess *herdr.AgentSession
			if rapid.Bool().Draw(rt, "hasSession") {
				sess = &herdr.AgentSession{Kind: "id", Value: "session-1"}
			}
			agent = &herdr.Agent{
				PaneID:        "w1:p1",
				Agent:         agentName,
				AgentStatus:   status,
				LaunchPending: launchPending,
				RestoreError:  restoreError,
				AgentSession:  sess,
			}
		}

		var err error
		if rapid.IntRange(0, 2).Draw(rt, "hasErrRoll") == 0 {
			errKind := rapid.IntRange(1, 8).Draw(rt, "errKind")
			switch errKind {
			case 1:
				err = errTerminalFinished
			case 2:
				err = fmt.Errorf("wrapped: %w", errTerminalFinished)
			case 3:
				err = context.Canceled
			case 4:
				err = fmt.Errorf("wrapped: %w", context.Canceled)
			case 5:
				err = context.DeadlineExceeded
			case 6:
				err = fmt.Errorf("wrapped: %w", context.DeadlineExceeded)
			case 7:
				err = host.Mark(errors.New("agent_not_found"), host.ErrNoAgent)
			case 8:
				err = errors.New("transient rpc error")
			}
		}

		got := promptBeforeRetryable(agent, err)

		// Invariant 1: Any sendable snapshot is never retried.
		sendable := err == nil && promptStateRefusal(agent) == ""
		if sendable && got {
			rt.Fatalf("sendable snapshot must never be retryable: agent=%+v", agent)
		}

		// Invariant 2: Every retryable result would be refused if passed to the paste gate.
		if got && err == nil && promptStateRefusal(agent) == "" {
			rt.Fatalf("retryable result bypassed promptStateRefusal: agent=%+v", agent)
		}

		// Invariant 3: Exact expected classification against the specification.
		var want bool
		switch {
		case err != nil:
			want = !errors.Is(err, errTerminalFinished) &&
				!errors.Is(err, context.Canceled) &&
				!errors.Is(err, context.DeadlineExceeded)
		case agent == nil || agent.Agent == "":
			want = true
		case agent.LaunchPending || agent.RestoreError != "":
			want = false
		default:
			want = agent.AgentStatus == "" || agent.AgentStatus == "unknown"
		}
		if got != want {
			rt.Fatalf("promptBeforeRetryable(%+v, %v) = %t, want %t", agent, err, got, want)
		}
	})
}

type rapidLookupClass int

const (
	lookupSendable rapidLookupClass = iota
	lookupPermanent
	lookupTransient
)

type rapidLookupStep struct {
	class          rapidLookupClass
	agent          *herdr.Agent
	err            error
	latency        time.Duration
	sleepOvershoot time.Duration
}

func drawRapidLookupStep(rt *rapid.T, idx int) rapidLookupStep {
	prefix := fmt.Sprintf("step%d", idx)
	kind := rapid.IntRange(0, 14).Draw(rt, prefix+"_kind")
	var (
		class rapidLookupClass
		agent *herdr.Agent
		err   error
	)
	switch kind {
	case 0: // sendable: idle
		class = lookupSendable
		agent = &herdr.Agent{PaneID: "w1:p1", Agent: "codex", AgentStatus: "idle"}
	case 1: // sendable: working
		class = lookupSendable
		agent = &herdr.Agent{PaneID: "w1:p1", Agent: "codex", AgentStatus: "working"}
	case 2: // sendable: done
		class = lookupSendable
		agent = &herdr.Agent{PaneID: "w1:p1", Agent: "codex", AgentStatus: "done"}
	case 3: // permanent refusal: blocked
		class = lookupPermanent
		agent = &herdr.Agent{PaneID: "w1:p1", Agent: "codex", AgentStatus: "blocked"}
	case 4: // permanent refusal: offline
		class = lookupPermanent
		agent = &herdr.Agent{PaneID: "w1:p1", Agent: "codex", AgentStatus: "offline"}
	case 5: // permanent refusal: launch_pending (even with unknown/empty/idle status)
		class = lookupPermanent
		st := rapid.SampledFrom([]string{"", "unknown", "idle", "blocked"}).Draw(rt, prefix+"_pending_status")
		agent = &herdr.Agent{PaneID: "w1:p1", Agent: "codex", AgentStatus: st, LaunchPending: true}
	case 6: // permanent refusal: restore_error
		class = lookupPermanent
		st := rapid.SampledFrom([]string{"", "unknown", "idle"}).Draw(rt, prefix+"_restore_status")
		agent = &herdr.Agent{PaneID: "w1:p1", Agent: "codex", AgentStatus: st, RestoreError: "pane lost"}
	case 7: // permanent refusal: arbitrary explicit non-startup status
		class = lookupPermanent
		agent = &herdr.Agent{PaneID: "w1:p1", Agent: "codex", AgentStatus: "exited"}
	case 8: // permanent refusal: errTerminalFinished
		class = lookupPermanent
		err = host.Mark(errors.New("pane_not_found"), errTerminalFinished)
	case 9: // permanent refusal: direct context.DeadlineExceeded
		class = lookupPermanent
		err = fmt.Errorf("herdr agent.get: %w", context.DeadlineExceeded)
	case 10: // transient: unknown status
		class = lookupTransient
		agent = &herdr.Agent{PaneID: "w1:p1", Agent: "codex", AgentStatus: "unknown"}
	case 11: // transient: empty status
		class = lookupTransient
		agent = &herdr.Agent{PaneID: "w1:p1", Agent: "codex", AgentStatus: ""}
	case 12: // transient: empty agent / nil agent
		class = lookupTransient
		if rapid.Bool().Draw(rt, prefix+"_nil_agent") {
			agent = nil
		} else {
			agent = &herdr.Agent{PaneID: "w1:p1", Agent: "", AgentStatus: "unknown"}
		}
	case 13: // transient: agent_not_found
		class = lookupTransient
		err = host.Mark(errors.New("agent_not_found"), host.ErrNoAgent)
	case 14: // transient: generic RPC failure
		class = lookupTransient
		err = errors.New("synthetic transient lookup")
	}

	latency := rapid.SampledFrom([]time.Duration{
		0,
		1 * time.Millisecond,
		10 * time.Millisecond,
		50 * time.Millisecond,
		100 * time.Millisecond,
		250 * time.Millisecond,
		500 * time.Millisecond,
		1500 * time.Millisecond,
		3000 * time.Millisecond,
		10000 * time.Millisecond,
	}).Draw(rt, prefix+"_latency")

	overshoot := rapid.SampledFrom([]time.Duration{
		0, 0, 0, 0, // bias toward exact clock so <=3s bound is thoroughly tested
		1 * time.Millisecond,
		25 * time.Millisecond,
		250 * time.Millisecond,
	}).Draw(rt, prefix+"_overshoot")

	return rapidLookupStep{
		class:          class,
		agent:          agent,
		err:            err,
		latency:        latency,
		sleepOvershoot: overshoot,
	}
}

// TestRapidPrePasteRetryStateMachine drives Host.PromptPlatform with a
// deterministic fake clock, bounded per-attempt timeouts, and randomized
// sequences of agent states, lookup errors, RPC stalls, sleep overshoots, and
// parent context cancellations/deadlines. It proves:
//  1. Sendable states and permanent refusals stop on first observation (zero retries).
//  2. Transient states respect the 3s budget, exponential backoff, per-attempt
//     timeout clipping, and pre-retry clock recheck.
//  3. Any cancellation, parent deadline, or exhausted retry budget never pastes.
//  4. A stalled attempt clipped by the remaining budget preserves the prior
//     startup refusal instead of leaking the RPC deadline error.
func TestRapidPrePasteRetryStateMachine(t *testing.T) {
	f := newFakeHerdr(t)
	var pasteCalls atomic.Int32
	var submitCalls atomic.Int32
	f.handle("agent.get", func(map[string]any) any {
		return map[string]any{"agent": map[string]any{
			"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1",
			"agent": "codex", "agent_status": "idle", "cwd": "/tmp/project",
		}}
	})
	f.handle("pane.get", func(map[string]any) any {
		return map[string]any{"pane": map[string]any{"pane_id": "w1:p1"}}
	})
	f.handle("pane.send_text", func(map[string]any) any {
		pasteCalls.Add(1)
		return map[string]any{}
	})
	f.handle("pane.send_keys", func(map[string]any) any {
		submitCalls.Add(1)
		return map[string]any{}
	})

	rapid.Check(t, func(rt *rapid.T) {
		pasteCalls.Store(0)
		submitCalls.Store(0)

		const maxSteps = 20
		steps := make([]rapidLookupStep, maxSteps)
		for i := range steps {
			steps[i] = drawRapidLookupStep(rt, i)
		}

		// Cancel mode: 0=none, 1=before start, 2=during lookup, 3=during backoff sleep.
		cancelMode := rapid.IntRange(0, 3).Draw(rt, "cancelMode")
		cancelStep := rapid.IntRange(0, maxSteps-1).Draw(rt, "cancelStep")
		cancelErr := context.Canceled
		if rapid.Bool().Draw(rt, "cancelIsDeadline") {
			cancelErr = context.DeadlineExceeded
		}
		cancelReturnsStep := rapid.Bool().Draw(rt, "cancelReturnsStep")

		// Run independent reference model to compute exact expected behavior.
		startTime := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
		deadline := startTime.Add(promptBeforeWait)

		type modelResult struct {
			lookups        int
			budgets        []time.Duration
			sleeps         []time.Duration
			wantPaste      bool
			wantCanceled   bool
			wantBefore     *herdr.Agent
			wantErr        error
			hadOvershoot   bool
			finalPrePasteT time.Time
		}
		var model modelResult
		{
			mNow := startTime
			mDelay := promptBeforePollInitial
			var (
				mLastBefore *herdr.Agent
				mLastErr    error
				mHasLast    bool
			)
			for idx := 0; ; idx++ {
				if cancelMode == 1 {
					model.wantCanceled = true
					model.finalPrePasteT = mNow
					break
				}
				rem := deadline.Sub(mNow)
				if rem <= 0 {
					model.wantBefore = mLastBefore
					model.wantErr = mLastErr
					model.finalPrePasteT = mNow
					break
				}
				budget := min(rem, promptBeforeWait)
				model.budgets = append(model.budgets, budget)
				model.lookups++

				step := steps[min(idx, len(steps)-1)]
				if cancelMode == 2 && idx == cancelStep {
					model.wantCanceled = true
					model.finalPrePasteT = mNow
					break
				}
				if step.latency >= budget {
					mNow = mNow.Add(budget)
					if mHasLast {
						model.wantBefore = mLastBefore
						model.wantErr = mLastErr
					} else {
						model.wantErr = context.DeadlineExceeded
					}
					model.finalPrePasteT = mNow
					break
				}
				mNow = mNow.Add(step.latency)
				if step.class != lookupTransient {
					model.wantBefore = step.agent
					model.wantErr = step.err
					model.wantPaste = step.class == lookupSendable
					model.finalPrePasteT = mNow
					break
				}
				mLastBefore, mLastErr, mHasLast = step.agent, step.err, true
				rem = deadline.Sub(mNow)
				if rem <= 0 {
					model.wantBefore = mLastBefore
					model.wantErr = mLastErr
					model.finalPrePasteT = mNow
					break
				}
				sleepDur := min(mDelay, rem)
				model.sleeps = append(model.sleeps, sleepDur)
				if cancelMode == 3 && idx == cancelStep {
					model.wantCanceled = true
					model.finalPrePasteT = mNow
					break
				}
				if step.sleepOvershoot > 0 {
					model.hadOvershoot = true
				}
				mNow = mNow.Add(sleepDur + step.sleepOvershoot)
				mDelay = min(mDelay*2, promptBeforePollMax)
			}
		}

		// Execute real Host.PromptPlatform under identical deterministic clock/inputs.
		ctx := newManualContext()
		if cancelMode == 1 {
			ctx.fail(cancelErr)
		}

		var (
			logs           []string
			now            = startTime
			actualBudgets  []time.Duration
			actualSleeps   []time.Duration
			actualLookups  int
			prePasteDoneAt time.Time
			currentCause   context.CancelCauseFunc
			currentBudget  time.Duration
		)
		c := &herdr.Client{
			Socket: f.sock,
			Log:    func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
		}
		h := NewHost(c, nil)
		h.now = func() time.Time { return now }
		h.withTimeout = func(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
			if d <= 0 || d > promptBeforeWait {
				rt.Fatalf("attempt timeout out of bounds: %v (max %v)", d, promptBeforeWait)
			}
			if !now.Before(deadline) {
				rt.Fatalf("lookup started at or after deadline: now=%v deadline=%v", now, deadline)
			}
			if parent.Err() != nil {
				rt.Fatalf("lookup started with already-done parent ctx: %v", parent.Err())
			}
			actualBudgets = append(actualBudgets, d)
			currentBudget = d
			child, cancel := context.WithCancelCause(parent)
			currentCause = cancel
			return child, func() { cancel(context.Canceled) }
		}
		h.lookupAgent = func(attemptCtx context.Context, _ Route) (*herdr.Agent, error) {
			idx := actualLookups
			actualLookups++
			step := steps[min(idx, len(steps)-1)]
			if cancelMode == 2 && idx == cancelStep {
				ctx.fail(cancelErr)
				if cancelReturnsStep {
					return step.agent, step.err
				}
				return nil, fmt.Errorf("herdr agent.get: %w", cancelErr)
			}
			if step.latency >= currentBudget {
				now = now.Add(currentBudget)
				currentCause(context.DeadlineExceeded)
				return nil, fmt.Errorf("herdr agent.get: %w", context.DeadlineExceeded)
			}
			now = now.Add(step.latency)
			return step.agent, step.err
		}
		h.sleep = func(sleepCtx context.Context, d time.Duration) error {
			// Post-paste gap happens after pane.send_text; do not treat it as a pre-paste retry sleep.
			if pasteCalls.Load() > 0 {
				return nil
			}
			if sleepCtx.Err() != nil {
				return sleepCtx.Err()
			}
			sleepIdx := len(actualSleeps)
			actualSleeps = append(actualSleeps, d)
			if cancelMode == 3 && sleepIdx == cancelStep {
				ctx.fail(cancelErr)
				return ctx.Err()
			}
			step := steps[min(sleepIdx, len(steps)-1)]
			now = now.Add(d + step.sleepOvershoot)
			return nil
		}

		err := h.PromptPlatform(ctx, host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}, "synthetic prompt", true)
		prePasteDoneAt = now

		// 1. Lookup count, per-attempt budgets, and backoff sleeps must match reference model exactly.
		if actualLookups != model.lookups {
			rt.Fatalf("lookups = %d, want %d (cancelMode=%d cancelStep=%d)", actualLookups, model.lookups, cancelMode, cancelStep)
		}
		if len(actualBudgets) != len(model.budgets) {
			rt.Fatalf("budgets len = %d, want %d (%v vs %v)", len(actualBudgets), len(model.budgets), actualBudgets, model.budgets)
		}
		for i := range model.budgets {
			if actualBudgets[i] != model.budgets[i] {
				rt.Fatalf("budget[%d] = %v, want %v", i, actualBudgets[i], model.budgets[i])
			}
		}
		if len(actualSleeps) != len(model.sleeps) {
			rt.Fatalf("sleeps len = %d, want %d (%v vs %v)", len(actualSleeps), len(model.sleeps), actualSleeps, model.sleeps)
		}
		for i := range model.sleeps {
			if actualSleeps[i] != model.sleeps[i] {
				rt.Fatalf("sleep[%d] = %v, want %v", i, actualSleeps[i], model.sleeps[i])
			}
		}

		// 2. Without injected timer overshoot, total pre-paste elapsed time never exceeds 3s.
		if !model.hadOvershoot && prePasteDoneAt.Sub(startTime) > promptBeforeWait {
			rt.Fatalf("pre-paste elapsed %v exceeded budget %v", prePasteDoneAt.Sub(startTime), promptBeforeWait)
		}

		// 3. Paste safety invariant: cancel, deadline expiry, and permanent refusal NEVER paste.
		gotPastes := pasteCalls.Load()
		gotSubmits := submitCalls.Load()
		if model.wantPaste {
			if err != nil || gotPastes != 1 || gotSubmits != 1 {
				rt.Fatalf("expected clean paste+submit: err=%v pastes=%d submits=%d", err, gotPastes, gotSubmits)
			}
			return
		}
		if gotPastes != 0 || gotSubmits != 0 {
			rt.Fatalf("non-sendable path pasted/submitted: pastes=%d submits=%d cancel=%t err=%v", gotPastes, gotSubmits, model.wantCanceled, err)
		}
		if err == nil {
			rt.Fatalf("non-sendable path returned nil error (cancel=%t wantBefore=%+v wantErr=%v)", model.wantCanceled, model.wantBefore, model.wantErr)
		}

		// 4. Refusal classification invariants.
		hasLog := func(reason string) bool {
			needle := "classic_prompt_refused reason=" + reason + " "
			for _, line := range logs {
				if strings.Contains(line, needle) {
					return true
				}
			}
			return false
		}
		if model.wantCanceled {
			if !errors.Is(err, cancelErr) || !errors.Is(err, host.ErrNotDelivered) || errors.Is(err, host.ErrNoAgent) {
				rt.Fatalf("canceled path returned wrong error: got=%v want=%v", err, cancelErr)
			}
			if !hasLog("before_canceled") {
				rt.Fatalf("canceled path missing before_canceled log: %v", logs)
			}
			return
		}
		if model.wantErr != nil {
			if !hasLog("before_unverified") {
				rt.Fatalf("error refusal missing before_unverified log: %v", logs)
			}
			if errors.Is(model.wantErr, host.ErrNoAgent) && (!errors.Is(err, host.ErrNoAgent) || errors.Is(err, context.DeadlineExceeded)) {
				rt.Fatalf("no-agent error refusal lost ErrNoAgent or leaked deadline: %v", err)
			}
			if errors.Is(model.wantErr, errTerminalFinished) && (!errors.Is(err, errTerminalFinished) || !errors.Is(err, host.ErrNotDelivered)) {
				rt.Fatalf("finished-pane error refusal lost marker: %v", err)
			}
			return
		}
		if model.wantBefore == nil || model.wantBefore.Agent == "" {
			if !errors.Is(err, host.ErrNoAgent) || !hasLog("before_no_agent") {
				rt.Fatalf("missing-agent refusal got err=%v logs=%v", err, logs)
			}
			return
		}
		if model.wantBefore.AgentStatus == "blocked" {
			if !errors.Is(err, host.ErrAgentBlocked) || !errors.Is(err, host.ErrNotDelivered) || !errors.Is(err, host.ErrDialogOpen) || !hasLog("before_blocked") {
				rt.Fatalf("blocked refusal got err=%v logs=%v", err, logs)
			}
			return
		}
		reason := promptStateRefusal(model.wantBefore)
		if !errors.Is(err, host.ErrNotDelivered) || errors.Is(err, host.ErrNoAgent) || errors.Is(err, context.DeadlineExceeded) {
			rt.Fatalf("state refusal (%s) leaked wrong error: %v", reason, err)
		}
		if !hasLog("before_" + reason) {
			rt.Fatalf("state refusal missing before_%s log: %v", reason, logs)
		}
	})
}
