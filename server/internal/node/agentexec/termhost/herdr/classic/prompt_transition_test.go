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
)

func TestWindowsPromptRegistration(t *testing.T) {
	for _, tc := range []struct {
		name, beforeID, afterID, afterType, status, reason, beforeStatus string
		pending, lost, beforeBlocked, beforePending                      bool
	}{
		{name: "cold registration", afterID: "registered-session", afterType: "claude", status: "idle"},
		{name: "stable registered", beforeID: "original-session", afterID: "original-session", afterType: "claude", status: "working"},
		{name: "stable unregistered", afterType: "claude", status: "idle"},
		{name: "idle to done", beforeID: "original-session", afterID: "original-session", afterType: "claude", status: "done"},
		{name: "done to done", beforeID: "original-session", afterID: "original-session", beforeStatus: "done", afterType: "claude", status: "done"},
		{name: "done to working", beforeID: "original-session", afterID: "original-session", beforeStatus: "done", afterType: "claude", status: "working"},
		{name: "done to idle", beforeID: "original-session", afterID: "original-session", beforeStatus: "done", afterType: "claude", status: "idle"},
		{name: "cold done registration", afterID: "registered-session", beforeStatus: "done", afterType: "claude", status: "done"},
		{name: "cold idle to done registration", afterID: "registered-session", afterType: "claude", status: "done"},
		{name: "done session switch", beforeID: "original-session", afterID: "different-session", beforeStatus: "done", afterType: "claude", status: "done", reason: "session_changed"},
		{name: "pending before paste", beforePending: true, reason: "before_unavailable"},
		{name: "unknown before paste", beforeStatus: "unknown", reason: "before_unknown_status"},
		{name: "offline before paste", beforeStatus: "offline", reason: "before_unknown_status"},
		{name: "session switch", beforeID: "original-session", afterID: "different-session", afterType: "claude", status: "idle", reason: "session_changed"},
		{name: "session disappears", beforeID: "original-session", afterType: "claude", status: "idle", reason: "session_changed"},
		{name: "agent switch", afterID: "registered-session", afterType: "codex", status: "idle", reason: "agent_changed"},
		{name: "dialog after paste", afterID: "registered-session", afterType: "claude", status: "blocked", reason: "after_blocked"},
		{name: "unknown status", afterType: "claude", status: "unknown", reason: "after_unknown_status"},
		{name: "missing status", afterType: "claude", reason: "after_unknown_status"},
		{name: "missing agent", status: "idle", reason: "after_no_agent"},
		{name: "launch pending", afterType: "claude", status: "idle", pending: true, reason: "after_unavailable"},
		{name: "connection lost", lost: true, reason: "after_unverified"},
		{name: "dialog before paste", beforeBlocked: true, reason: "before_blocked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			before := claudeAgent(tc.beforeID, "idle", "w1:p1", "w1:t1", "w1", "/tmp/project", "private-screen-sentinel")
			if tc.beforeStatus != "" {
				before["agent_status"] = tc.beforeStatus
			}
			before["launch_pending"] = tc.beforePending
			if tc.beforeBlocked {
				before["agent_status"] = "blocked"
			}
			f.reply("agent.get", map[string]any{"agent": before})
			after := claudeAgent(tc.afterID, tc.status, "w1:p1", "w1:t1", "w1", "/tmp/project", "private-screen-sentinel")
			after["agent"] = tc.afterType
			after["launch_pending"] = tc.pending
			f.handle("pane.send_text", func(map[string]any) any {
				if tc.lost {
					f.reply("agent.get", herdrFail{"pane_not_found", "synthetic unavailable"})
				} else {
					f.reply("agent.get", map[string]any{"agent": after})
				}
				return map[string]any{}
			})
			var logs []string
			c := &herdr.Client{Socket: f.sock, Log: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }}
			h := NewHost(c, nil)
			attachFakePromptClock(h, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			err := h.PromptPlatform(ctx, host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}, "private-prompt-sentinel\nsecond line", true)
			submits := f.trace("pane.send_keys")
			if tc.reason == "" {
				if err != nil || len(submits) != 1 || !strings.Contains(submits[0], "enter") {
					t.Fatalf("expected one submit: err=%v calls=%v", err, submits)
				}
			} else {
				if err == nil || len(submits) != 0 {
					t.Fatalf("expected zero submits: err=%v calls=%v", err, submits)
				}
				found := false
				for _, line := range logs {
					if strings.Contains(line, "classic_prompt_refused reason="+tc.reason+" ") {
						found = true
					}
				}
				if !found {
					t.Fatalf("missing refusal reason %s", tc.reason)
				}
			}
			if tc.beforeBlocked && len(f.trace("pane.send_text")) != 0 {
				t.Fatal("blocked agent received paste")
			}
			if strings.HasPrefix(tc.reason, "before_") {
				if len(f.trace("pane.send_text", "agent.prompt")) != 0 {
					t.Fatal("unready agent received input")
				}
				if !errors.Is(err, host.ErrNotDelivered) || errors.Is(err, host.ErrNoAgent) {
					t.Fatalf("pre-paste refusal must be not delivered without no-agent fallback: %v", err)
				}
			}
			for _, line := range logs {
				for _, secret := range []string{"private-prompt-sentinel", "private-screen-sentinel", "original-session", "registered-session", "different-session"} {
					if strings.Contains(line, secret) {
						t.Fatal("diagnostic disclosed synthetic private content")
					}
				}
			}
		})
	}
}

func TestPromptTransitionRejectsMissingSnapshot(t *testing.T) {
	before := &herdr.Agent{Agent: "claude", AgentStatus: "idle"}
	if got := promptTransitionRefusal(before, nil); got != "after_no_agent" {
		t.Fatalf("unexpected reason: %s", got)
	}
}

func TestPromptStateRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		agent *herdr.Agent
		want  string
	}{
		{"nil", nil, "no_agent"},
		{"no type", &herdr.Agent{AgentStatus: "idle"}, "no_agent"},
		{"unknown", &herdr.Agent{Agent: "claude", AgentStatus: "unknown"}, "unknown_status"},
		{"empty status", &herdr.Agent{Agent: "claude"}, "unknown_status"},
		{"blocked", &herdr.Agent{Agent: "claude", AgentStatus: "blocked"}, "blocked"},
		{"restored failure", &herdr.Agent{Agent: "claude", AgentStatus: "idle", RestoreError: "synthetic failure"}, "unavailable"},
		{"pending", &herdr.Agent{Agent: "claude", AgentStatus: "idle", LaunchPending: true}, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := promptStateRefusal(tc.agent); got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestPromptRefusalMetadata(t *testing.T) {
	before := &herdr.Agent{Agent: "claude", AgentStatus: "idle"}
	after := &herdr.Agent{Agent: "claude", AgentStatus: "blocked", AgentSession: &herdr.AgentSession{Kind: "id", Value: "private-session"}}
	var got string
	logPromptRefusal(func(format string, args ...any) { got = fmt.Sprintf(format, args...) }, "after_blocked", before, after, time.Now())
	want := "classic_prompt_refused reason=after_blocked agent_type_equal=true before_session_present=false after_session_present=true session_equal=false blocked=true elapsed_ms="
	if !strings.HasPrefix(got, want) || strings.Contains(got, "private-session") {
		t.Fatalf("unexpected metadata: %s", got)
	}
	logPromptRefusal(nil, "after_no_agent", before, nil, time.Now())
}

func attachFakePromptClock(h *Host, onSleep func(step int, d time.Duration) error) *[]time.Duration {
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	var sleeps []time.Duration
	h.now = func() time.Time { return now }
	h.sleep = func(ctx context.Context, d time.Duration) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		sleeps = append(sleeps, d)
		if onSleep != nil {
			if err := onSleep(len(sleeps), d); err != nil {
				return err
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		now = now.Add(d)
		return nil
	}
	return &sleeps
}

func TestWindowsPromptPreCheckRetry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replies []any
	}{
		{
			name: "unknown status settles to idle",
			replies: []any{
				map[string]any{"agent": claudeAgent("", "unknown", "w1:p1", "w1:t1", "w1", "/tmp/project", "")},
				map[string]any{"agent": claudeAgent("", "unknown", "w1:p1", "w1:t1", "w1", "/tmp/project", "")},
				map[string]any{"agent": claudeAgent("", "idle", "w1:p1", "w1:t1", "w1", "/tmp/project", "")},
			},
		},
		{
			name: "empty status settles to working",
			replies: []any{
				map[string]any{"agent": claudeAgent("", "", "w1:p1", "w1:t1", "w1", "/tmp/project", "")},
				map[string]any{"agent": claudeAgent("", "working", "w1:p1", "w1:t1", "w1", "/tmp/project", "")},
			},
		},
		{
			name: "transient agent_not_found then unknown settles to idle",
			replies: []any{
				herdrFail{Code: "agent_not_found", Message: "agent target w1:p1 not found"},
				herdrFail{Code: "agent_not_found", Message: "agent target w1:p1 not found"},
				map[string]any{"agent": claudeAgent("", "unknown", "w1:p1", "w1:t1", "w1", "/tmp/project", "")},
				map[string]any{"agent": claudeAgent("registered-session", "idle", "w1:p1", "w1:t1", "w1", "/tmp/project", "")},
			},
		},
		{
			name: "transient rpc error settles to done",
			replies: []any{
				herdrFail{Code: "internal_error", Message: "synthetic transient lookup"},
				map[string]any{"agent": claudeAgent("registered-session", "done", "w1:p1", "w1:t1", "w1", "/tmp/project", "")},
			},
		},
		{
			name: "empty agent before detection settles to idle",
			replies: []any{
				map[string]any{"agent": map[string]any{"pane_id": "w1:p1", "agent": "", "agent_status": "unknown"}},
				map[string]any{"agent": claudeAgent("", "idle", "w1:p1", "w1:t1", "w1", "/tmp/project", "")},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			var attempt atomic.Int32
			f.handle("agent.get", func(map[string]any) any {
				idx := int(attempt.Add(1)) - 1
				if idx >= len(tc.replies) {
					idx = len(tc.replies) - 1
				}
				return tc.replies[idx]
			})
			c := &herdr.Client{Socket: f.sock}
			h := NewHost(c, nil)
			sleeps := attachFakePromptClock(h, nil)
			err := h.PromptPlatform(context.Background(), host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}, "first task\nline two", true)
			if err != nil {
				t.Fatalf("expected recovery after transient startup state, got err=%v (agent.get calls=%d)", err, attempt.Load())
			}
			if got := int(attempt.Load()); got != len(tc.replies)+1 {
				t.Fatalf("expected %d agent.get calls (%d pre-check + 1 post-paste), got %d", len(tc.replies)+1, len(tc.replies), got)
			}
			if len(*sleeps) != len(tc.replies) {
				t.Fatalf("expected %d waits (%d retries + 1 paste gap), got %v", len(tc.replies), len(tc.replies)-1, *sleeps)
			}
			if submits := f.trace("pane.send_keys"); len(submits) != 1 || !strings.Contains(submits[0], "enter") {
				t.Fatalf("expected one submit after recovery: calls=%v", submits)
			}
		})
	}
}

func TestWindowsPromptPreCheckTimeoutRefusesBeforeUnknownStatus(t *testing.T) {
	f := newFakeHerdr(t)
	var calls atomic.Int32
	f.handle("agent.get", func(map[string]any) any {
		calls.Add(1)
		return map[string]any{"agent": claudeAgent("", "unknown", "w1:p1", "w1:t1", "w1", "/tmp/project", "")}
	})
	var logs []string
	c := &herdr.Client{Socket: f.sock, Log: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }}
	h := NewHost(c, nil)
	sleeps := attachFakePromptClock(h, nil)

	err := h.PromptPlatform(context.Background(), host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}, "first task", true)
	if !errors.Is(err, host.ErrNotDelivered) || errors.Is(err, host.ErrNoAgent) {
		t.Fatalf("timeout refusal must be ErrNotDelivered without ErrNoAgent: %v", err)
	}
	if calls.Load() < 2 {
		t.Fatalf("expected multiple agent.get attempts before refusal, got %d", calls.Load())
	}
	var total time.Duration
	for _, d := range *sleeps {
		total += d
	}
	if total != promptBeforeWait {
		t.Fatalf("expected bounded retry window %s, slept %s (%v)", promptBeforeWait, total, *sleeps)
	}
	if len(f.trace("pane.send_text", "pane.send_keys")) != 0 {
		t.Fatalf("timed-out unknown agent received terminal input: %v", f.trace("pane.send_text", "pane.send_keys"))
	}
	found := false
	for _, line := range logs {
		if strings.Contains(line, "classic_prompt_refused reason=before_unknown_status ") && strings.Contains(line, "elapsed_ms=3000") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected before_unknown_status refusal log with elapsed_ms=3000, got %v", logs)
	}
}

func TestWindowsPromptPreCheckRespectsContextCancel(t *testing.T) {
	f := newFakeHerdr(t)
	var calls atomic.Int32
	f.handle("agent.get", func(map[string]any) any {
		calls.Add(1)
		return map[string]any{"agent": claudeAgent("", "unknown", "w1:p1", "w1:t1", "w1", "/tmp/project", "")}
	})
	var logs []string
	c := &herdr.Client{Socket: f.sock, Log: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }}
	h := NewHost(c, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	attachFakePromptClock(h, func(step int, _ time.Duration) error {
		if step == 2 {
			cancel()
			return ctx.Err()
		}
		return nil
	})

	err := h.PromptPlatform(ctx, host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}, "first task", true)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, host.ErrNotDelivered) || errors.Is(err, host.ErrNoAgent) {
		t.Fatalf("expected canceled ErrNotDelivered without ErrNoAgent, got %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected retry loop to stop on cancel after 2 calls, got %d", calls.Load())
	}
	if len(f.trace("pane.send_text", "pane.send_keys")) != 0 {
		t.Fatalf("canceled pre-check sent terminal input: %v", f.trace("pane.send_text", "pane.send_keys"))
	}
	found := false
	for _, line := range logs {
		if strings.Contains(line, "classic_prompt_refused reason=before_canceled ") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected before_canceled refusal log, got %v", logs)
	}
}

func TestWindowsPromptPreCheckDoesNotRetryPermanentRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply any
	}{
		{name: "pane gone", reply: herdrFail{Code: "pane_not_found", Message: "pane closed"}},
		{name: "blocked dialog", reply: map[string]any{"agent": claudeAgent("", "blocked", "w1:p1", "w1:t1", "w1", "/tmp/project", "")}},
		{name: "offline status", reply: map[string]any{"agent": claudeAgent("", "offline", "w1:p1", "w1:t1", "w1", "/tmp/project", "")}},
		{name: "launch pending", reply: map[string]any{"agent": map[string]any{"pane_id": "w1:p1", "agent": "claude", "agent_status": "unknown", "launch_pending": true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			var calls atomic.Int32
			f.handle("agent.get", func(map[string]any) any {
				calls.Add(1)
				return tc.reply
			})
			c := &herdr.Client{Socket: f.sock}
			h := NewHost(c, nil)
			sleeps := attachFakePromptClock(h, nil)

			err := h.PromptPlatform(context.Background(), host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}, "first task", true)
			if err == nil {
				t.Fatal("expected refusal")
			}
			if calls.Load() != 1 || len(*sleeps) != 0 {
				t.Fatalf("permanent refusal retried: calls=%d sleeps=%v", calls.Load(), *sleeps)
			}
		})
	}
}

func TestWindowsPromptPreCheckRechecksClockBeforeRetry(t *testing.T) {
	f := newFakeHerdr(t)
	var mu sync.Mutex
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	f.handle("agent.get", func(map[string]any) any {
		calls.Add(1)
		// First lookup consumes 2960ms of the 3000ms budget, leaving 40ms.
		// Backoff sleeps min(50ms, 40ms) = 40ms, reaching the exact 3000ms deadline.
		// Rechecking the clock before starting a second lookup must stop without calling agent.get again.
		mu.Lock()
		now = now.Add(promptBeforeWait - 40*time.Millisecond)
		mu.Unlock()
		return map[string]any{"agent": claudeAgent("", "unknown", "w1:p1", "w1:t1", "w1", "/tmp/project", "")}
	})
	var logs []string
	c := &herdr.Client{Socket: f.sock, Log: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }}
	h := NewHost(c, nil)
	h.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	var sleeps []time.Duration
	h.sleep = func(ctx context.Context, d time.Duration) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		sleeps = append(sleeps, d)
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
		return nil
	}

	err := h.PromptPlatform(context.Background(), host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}, "first task", true)
	if !errors.Is(err, host.ErrNotDelivered) || errors.Is(err, host.ErrNoAgent) {
		t.Fatalf("expected ErrNotDelivered without ErrNoAgent, got %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected clock recheck to prevent a lookup at deadline: calls=%d sleeps=%v", calls.Load(), sleeps)
	}
	if len(f.trace("pane.send_text", "pane.send_keys")) != 0 {
		t.Fatalf("expired pre-check sent terminal input: %v", f.trace("pane.send_text", "pane.send_keys"))
	}
	found := false
	for _, line := range logs {
		if strings.Contains(line, "classic_prompt_refused reason=before_unknown_status ") && strings.Contains(line, "elapsed_ms=3000") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected before_unknown_status refusal log with elapsed_ms=3000, got %v", logs)
	}
}

func TestWindowsPromptPreCheckBoundsStalledLookupByRemainingBudget(t *testing.T) {
	f := newFakeHerdr(t)
	var mu sync.Mutex
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	unblock := make(chan struct{})
	t.Cleanup(func() { close(unblock) })

	var calls atomic.Int32
	f.handle("agent.get", func(map[string]any) any {
		if calls.Add(1) == 1 {
			// Consume 2920ms on attempt 1; the 50ms backoff leaves 30ms for attempt 2.
			mu.Lock()
			now = now.Add(promptBeforeWait - 80*time.Millisecond)
			mu.Unlock()
			return map[string]any{"agent": claudeAgent("", "unknown", "w1:p1", "w1:t1", "w1", "/tmp/project", "")}
		}
		// Simulate a stalled herdr RPC that would otherwise hang for herdr's 10s rpcTimeout.
		<-unblock
		return map[string]any{"agent": claudeAgent("", "idle", "w1:p1", "w1:t1", "w1", "/tmp/project", "")}
	})

	var logs []string
	c := &herdr.Client{Socket: f.sock, Log: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }}
	h := NewHost(c, nil)
	h.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	h.sleep = func(ctx context.Context, d time.Duration) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
		return nil
	}

	wallStart := time.Now()
	err := h.PromptPlatform(context.Background(), host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}, "first task", true)
	wallElapsed := time.Since(wallStart)

	if wallElapsed >= 2*time.Second {
		t.Fatalf("stalled lookup was not bounded by remaining retry budget: took %s", wallElapsed)
	}
	if !errors.Is(err, host.ErrNotDelivered) || errors.Is(err, host.ErrNoAgent) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected startup refusal ErrNotDelivered without RPC deadline leak, got %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected exactly 2 agent.get attempts, got %d", calls.Load())
	}
	if len(f.trace("pane.send_text", "pane.send_keys")) != 0 {
		t.Fatalf("stalled pre-check sent terminal input: %v", f.trace("pane.send_text", "pane.send_keys"))
	}
	found := false
	for _, line := range logs {
		if strings.Contains(line, "classic_prompt_refused reason=before_unknown_status ") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected before_unknown_status refusal log (not before_unverified), got %v", logs)
	}
}

func TestWindowsPromptPreCheckCapsAttemptTimeoutAndPreservesStartupRefusal(t *testing.T) {
	t.Run("stalled retry after unknown preserves before_unknown_status", func(t *testing.T) {
		f := newFakeHerdr(t)
		now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
		var (
			logs         []string
			budgets      []time.Duration
			sleeps       []time.Duration
			currentCause context.CancelCauseFunc
			currentCap   time.Duration
		)
		c := &herdr.Client{Socket: f.sock, Log: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }}
		h := NewHost(c, nil)
		h.now = func() time.Time { return now }
		h.sleep = func(ctx context.Context, d time.Duration) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			sleeps = append(sleeps, d)
			now = now.Add(d)
			return nil
		}
		h.withTimeout = func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
			budgets = append(budgets, d)
			currentCap = d
			child, cancel := context.WithCancelCause(ctx)
			currentCause = cancel
			return child, func() { cancel(context.Canceled) }
		}
		attempt := 0
		h.lookupAgent = func(ctx context.Context, _ Route) (*herdr.Agent, error) {
			attempt++
			switch attempt {
			case 1:
				return &herdr.Agent{PaneID: "w1:p1", Agent: "codex", AgentStatus: "unknown"}, nil
			case 2:
				now = now.Add(2800 * time.Millisecond)
				return &herdr.Agent{PaneID: "w1:p1", Agent: "codex", AgentStatus: "unknown"}, nil
			case 3:
				// Stall past remaining 50ms budget: attempt context expires at currentCap.
				now = now.Add(currentCap)
				currentCause(context.DeadlineExceeded)
				return nil, fmt.Errorf("herdr agent.get: %w", context.DeadlineExceeded)
			default:
				t.Fatalf("unexpected lookup attempt %d after budget exhaustion", attempt)
				return nil, nil
			}
		}

		err := h.PromptPlatform(context.Background(), host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}, "first task", true)
		if !errors.Is(err, host.ErrNotDelivered) || errors.Is(err, host.ErrNoAgent) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected startup refusal ErrNotDelivered without RPC deadline leak, got %v", err)
		}
		wantBudgets := []time.Duration{3000 * time.Millisecond, 2950 * time.Millisecond, 50 * time.Millisecond}
		if len(budgets) != len(wantBudgets) {
			t.Fatalf("attempt budgets = %v, want %v", budgets, wantBudgets)
		}
		for i := range wantBudgets {
			if budgets[i] != wantBudgets[i] {
				t.Fatalf("attempt %d budget = %v, want %v (all=%v)", i+1, budgets[i], wantBudgets[i], budgets)
			}
		}
		wantSleeps := []time.Duration{50 * time.Millisecond, 100 * time.Millisecond}
		if len(sleeps) != len(wantSleeps) || sleeps[0] != wantSleeps[0] || sleeps[1] != wantSleeps[1] {
			t.Fatalf("sleeps = %v, want %v", sleeps, wantSleeps)
		}
		if len(f.trace("pane.send_text", "pane.send_keys")) != 0 {
			t.Fatalf("stalled retry sent terminal input: %v", f.trace("pane.send_text", "pane.send_keys"))
		}
		found := false
		for _, line := range logs {
			if strings.Contains(line, "classic_prompt_refused reason=before_unknown_status ") && strings.Contains(line, "elapsed_ms=3000") {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected before_unknown_status refusal log with elapsed_ms=3000, got %v", logs)
		}
	})

	t.Run("first attempt stalling for full budget fails unverified without retrying", func(t *testing.T) {
		f := newFakeHerdr(t)
		now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
		var (
			logs         []string
			budgets      []time.Duration
			sleeps       []time.Duration
			currentCause context.CancelCauseFunc
			currentCap   time.Duration
		)
		c := &herdr.Client{Socket: f.sock, Log: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }}
		h := NewHost(c, nil)
		h.now = func() time.Time { return now }
		h.sleep = func(ctx context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			now = now.Add(d)
			return nil
		}
		h.withTimeout = func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
			budgets = append(budgets, d)
			currentCap = d
			child, cancel := context.WithCancelCause(ctx)
			currentCause = cancel
			return child, func() { cancel(context.Canceled) }
		}
		attempts := 0
		h.lookupAgent = func(context.Context, Route) (*herdr.Agent, error) {
			attempts++
			now = now.Add(currentCap)
			currentCause(context.DeadlineExceeded)
			return nil, fmt.Errorf("herdr agent.get: %w", context.DeadlineExceeded)
		}

		err := h.PromptPlatform(context.Background(), host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}, "first task", true)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded when first attempt exhausts full budget, got %v", err)
		}
		if attempts != 1 || len(sleeps) != 0 || len(budgets) != 1 || budgets[0] != promptBeforeWait {
			t.Fatalf("attempts=%d sleeps=%v budgets=%v", attempts, sleeps, budgets)
		}
		if len(f.trace("pane.send_text", "pane.send_keys")) != 0 {
			t.Fatalf("timed-out first attempt sent terminal input: %v", f.trace("pane.send_text", "pane.send_keys"))
		}
		found := false
		for _, line := range logs {
			if strings.Contains(line, "classic_prompt_refused reason=before_unverified ") && strings.Contains(line, "elapsed_ms=3000") {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected before_unverified refusal log with elapsed_ms=3000, got %v", logs)
		}
	})

	t.Run("sleep overshoot stops before starting another lookup", func(t *testing.T) {
		f := newFakeHerdr(t)
		now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
		var logs []string
		c := &herdr.Client{Socket: f.sock, Log: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }}
		h := NewHost(c, nil)
		h.now = func() time.Time { return now }
		h.sleep = func(ctx context.Context, d time.Duration) error {
			// Timer wakes up 200ms late, pushing clock past the 3s deadline.
			now = now.Add(d + 200*time.Millisecond)
			return nil
		}
		attempts := 0
		h.lookupAgent = func(context.Context, Route) (*herdr.Agent, error) {
			attempts++
			now = now.Add(2850 * time.Millisecond)
			return &herdr.Agent{PaneID: "w1:p1", Agent: "codex", AgentStatus: "unknown"}, nil
		}

		err := h.PromptPlatform(context.Background(), host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}, "first task", true)
		if !errors.Is(err, host.ErrNotDelivered) || errors.Is(err, host.ErrNoAgent) {
			t.Fatalf("expected ErrNotDelivered without ErrNoAgent, got %v", err)
		}
		if attempts != 1 {
			t.Fatalf("expected clock recheck after sleep overshoot to stop at 1 attempt, got %d", attempts)
		}
		if len(f.trace("pane.send_text", "pane.send_keys")) != 0 {
			t.Fatalf("overshoot refusal sent terminal input: %v", f.trace("pane.send_text", "pane.send_keys"))
		}
		found := false
		for _, line := range logs {
			if strings.Contains(line, "classic_prompt_refused reason=before_unknown_status ") {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected before_unknown_status refusal log, got %v", logs)
		}
	})
}
