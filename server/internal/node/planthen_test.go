package node

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPlanThenCardApprovalUsesRecordedMode(t *testing.T) {
	for _, tc := range []struct {
		name, recorded, clientMode, want string
	}{
		{"recorded edits beats an older client's bypass", "acceptEdits", proto.ModeBypass, "acceptEdits"},
		{"recorded bypass beats an older client's edits", proto.ModeBypass, "acceptEdits", proto.ModeBypass},
		{"unknown recorded mode keeps the client's choice", "futureMode", "default", "default"},
		{"recorded plan keeps the client's choice", "plan", "acceptEdits", "acceptEdits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			n.state.put(decidedSession, sessionState{PlanThen: tc.recorded})
			fh := withFakeHub(t, n)
			fh.answer = func(ix proto.Interaction) proto.Resolution {
				if ix.Kind != proto.IxPlan || ix.ToolName != "ExitPlanMode" {
					t.Errorf("plan approval interaction = %+v", ix)
				}
				if ix.PlanThen != tc.recorded {
					t.Errorf("plan_then on the wire = %q, want %q", ix.PlanThen, tc.recorded)
				}
				approve := true
				return proto.Resolution{Approve: &approve, Mode: tc.clientMode}
			}
			out, _ := runPermissionHook(t, n, hookInput{HookEventName: "PermissionRequest", SessionID: decidedSession,
				PermissionMode: "plan", ToolName: "ExitPlanMode", ToolInput: hookwire.Payload(`{"plan":"Ship the fix."}`)})
			raw, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			var response struct {
				Output struct {
					Event    string `json:"hookEventName"`
					Decision struct {
						Behavior     string `json:"behavior"`
						UpdatedInput struct {
							Plan string `json:"plan"`
						} `json:"updatedInput"`
						UpdatedPermissions []struct{ Type, Mode, Destination string } `json:"updatedPermissions"`
					} `json:"decision"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal(raw, &response); err != nil {
				t.Fatal(err)
			}
			d := response.Output.Decision
			if response.Output.Event != "PermissionRequest" || d.Behavior != "allow" || d.UpdatedInput.Plan != "Ship the fix." || len(d.UpdatedPermissions) != 1 {
				t.Fatalf("plan approval output = %s", raw)
			}
			if u := d.UpdatedPermissions[0]; u.Type != "setMode" || u.Mode != tc.want || u.Destination != "session" {
				t.Fatalf("mode update = %+v, want setMode %q for the session; client answered %q", u, tc.want, tc.clientMode)
			}
		})
	}
}

func TestPlanThenOfAndFlags(t *testing.T) {
	for _, tc := range []struct{ mode, then, want, flags string }{
		{"plan", proto.ModeBypass, proto.ModeBypass, " --allow-dangerously-skip-permissions"},
		{"plan", "acceptEdits", "acceptEdits", ""},
		{"plan", "", "", ""},
		{"plan", "plan", "", ""},
		{"plan", "workspace", "", ""},
		{"plan", "made-up", "", ""},
		{"default", proto.ModeBypass, "", ""}, // only a start in plan mode has a plan to follow
		{"", proto.ModeBypass, "", ""},
	} {
		if got := planThenOf(tc.mode, tc.then); got != tc.want {
			t.Errorf("planThenOf(%q, %q) = %q, want %q", tc.mode, tc.then, got, tc.want)
		}
		if got := planThenFlags(tc.mode, tc.then); got != tc.flags {
			t.Errorf("planThenFlags(%q, %q) = %q, want %q", tc.mode, tc.then, got, tc.flags)
		}
	}
	// What the start adds is what puts bypass in the running session's cycle.
	args := strings.Fields("claude --session-id x" + modeFlags("plan", "") + planThenFlags("plan", proto.ModeBypass))
	if !argsCanBypass(args) {
		t.Fatalf("a plan start that goes on in bypass cannot reach it: %v", args)
	}
	if argsCanBypass(strings.Fields("claude --session-id x" + modeFlags("plan", "") + planThenFlags("plan", "auto"))) {
		t.Fatal("a plan start that goes on in auto was given bypass")
	}
}

func TestDispatchReadonlyPreToolExecutionGuard(t *testing.T) {
	n := codexTestNode(t)
	n.state.put("ro-1", sessionState{Launcher: "claude", Cwd: "/work/repo", DispatchReadonly: true})
	for _, tc := range []struct {
		tool, cmd string
		ro, want  bool
	}{
		{"Bash", "echo x > /work/repo/out.txt", true, true}, {"Bash", "git status", true, false},
		{"Write", "", true, true}, {"ExitPlanMode", "", true, true}, {"Bash", "echo x > /work/repo/out.txt", false, false},
	} {
		n.state.update("ro-1", func(v *sessionState) bool { v.DispatchReadonly = tc.ro; return true })
		raw, _ := json.Marshal(map[string]any{"command": tc.cmd})
		if dec, blocked := n.dispatchReadonlyDecision(context.Background(), sockRequest{}, hookInput{HookEventName: "PreToolUse", SessionID: "ro-1", ToolName: tc.tool, Cwd: "/work/repo", ToolInput: raw}); blocked != tc.want || (blocked && dec == nil) {
			t.Fatalf("%+v blocked=%v dec=%v", tc, blocked, dec)
		}
	}
	var cleared sessionState
	keepClearMetadata(context.WithValue(context.Background(), sessionClearKey{}, &sessionClearLaunch{previous: sessionState{DispatchReadonly: true}}), &cleared)
	if !cleared.DispatchReadonly {
		t.Fatal("keepClearMetadata dropped DispatchReadonly")
	}
}

func fastPlanThen(t *testing.T) {
	t.Helper()
	watch, every := planThenWatch, planThenEvery
	planThenWatch, planThenEvery = 400*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { planThenWatch, planThenEvery = watch, every })
}

// A plan approved in the terminal moves to the recorded mode; sent-back or unrecorded plans press no key.
func TestPlanThenAfterTerminalMovesToTheRecordedMode(t *testing.T) {
	fastPlanThen(t)
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
	n.state.put(sidA, sessionState{Pane: "w1:p1", Launcher: "claude", Cwd: "/tmp/m", PlanThen: "acceptEdits"})
	cycleModes(t, f, "w1:p1", "auto")
	f.reset()
	n.planAfterTerminal(sidA, nil)
	waitWithin(t, 3*time.Second, "the recorded mode", func() bool { mode, _ := n.modesOf(sidA); return mode == "acceptEdits" })
	if got := strings.Join(f.trace(), "\n"); !strings.Contains(got, sendKeys("w1:p1", "shift+tab")) {
		t.Fatalf("no key pressed: %v", f.trace())
	}
}

func TestPlanThenAfterTerminalLeavesAlone(t *testing.T) {
	fastPlanThen(t)
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""), claudeAgent(sidB, proto.StatusIdle, "w1:p2", "w1:t2", "w1", "/tmp/m", ""))
	n.state.put(sidA, sessionState{Pane: "w1:p1", Launcher: "claude", Cwd: "/tmp/m", PlanThen: "acceptEdits"})
	n.state.put(sidB, sessionState{Pane: "w1:p2", Launcher: "claude", Cwd: "/tmp/m"})
	cycleModes(t, f, "w1:p1", "plan")
	cycleModes(t, f, "w1:p2", "auto")
	f.reset()
	n.planAfterTerminal(sidA, nil)
	n.planAfterTerminal(sidB, nil)
	timer := time.NewTimer(planThenWatch + 200*time.Millisecond)
	defer timer.Stop()
	<-timer.C
	for _, c := range f.trace() {
		if strings.Contains(c, "shift+tab") {
			t.Fatalf("a key was pressed: %v", f.trace())
		}
	}
}

func TestPlanThenWatchStopsWhenTheCardAnswers(t *testing.T) {
	fastPlanThen(t)
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
	n.state.put(sidA, sessionState{Pane: "w1:p1", Launcher: "claude", Cwd: "/tmp/m", PlanThen: "acceptEdits"})
	cycleModes(t, f, "w1:p1", "plan")
	n.planAfterTerminal(sidA, nil)()
	cycleModes(t, f, "w1:p1", "auto")
	f.reset()
	timer := time.NewTimer(planThenWatch + 100*time.Millisecond)
	defer timer.Stop()
	<-timer.C
	for _, c := range f.trace() {
		if strings.Contains(c, "shift+tab") {
			t.Fatalf("a key was pressed after the card answered: %v", f.trace())
		}
	}
}

func TestPlanAfterTerminalWithdrawsTheCard(t *testing.T) {
	fastPlanThen(t)
	for name, footer := range map[string]string{"approved": "auto", "sent back": "plan"} {
		n, f, _ := herdrNode(t)
		seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
		n.state.put(sidA, sessionState{Pane: "w1:p1", Launcher: "claude", Cwd: "/tmp/m"}) // no recorded mode
		f.setScreen("w1:p1", screenFixture(t, "claude-2.1.312-trust-162.txt"))            // a dialog: no footer
		var told atomic.Int32
		f.reset()
		stop := n.planAfterTerminal(sidA, func() { told.Add(1) })
		waitWithin(t, 3*time.Second, "a few looks at the dialog", func() bool { return len(f.trace()) >= 4 })
		if told.Load() != 0 {
			t.Fatalf("%s: told while the dialog is up", name)
		}
		cycleModes(t, f, "w1:p1", footer)
		waitWithin(t, 3*time.Second, "the card to be told", func() bool { return told.Load() > 0 })
		stop()
		if told.Load() != 1 {
			t.Fatalf("%s: the card was told %d times, want 1", name, told.Load())
		}
	}
}

func TestExitPlanPreservesBypassOverDefaultApproval(t *testing.T) {
	t.Run("enter_plan_captures_AppMode_and_exit_beats_default_answer", func(t *testing.T) {
		n := codexTestNode(t)
		fh := withFakeHub(t, n)
		fh.answer = func(proto.Interaction) proto.Resolution {
			yes := true
			return proto.Resolution{Approve: &yes, Mode: proto.ModeDefault}
		}
		n.state.put(decidedSession, sessionState{Launcher: "claude", AppMode: proto.ModeBypass})

		enterRaw, _ := json.Marshal(hookInput{
			HookEventName:  "PreToolUse",
			SessionID:      decidedSession,
			ToolName:       "EnterPlanMode",
			PermissionMode: proto.ModeBypass,
		})
		if out, err := n.handleHook(context.Background(), sockRequest{Input: enterRaw, Attempt: "e1"}); err != nil || out != nil {
			t.Fatalf("EnterPlanMode PreToolUse: out=%v err=%v", out, err)
		}
		st, _ := n.state.get(decidedSession)
		if st.PlanThen != proto.ModeBypass {
			t.Fatalf("PlanThen after EnterPlanMode = %q, want %q", st.PlanThen, proto.ModeBypass)
		}

		out, _ := runPermissionHook(t, n, hookInput{
			HookEventName:  "PermissionRequest",
			SessionID:      decidedSession,
			ToolName:       "ExitPlanMode",
			PermissionMode: proto.ModePlan,
		})
		if ixs := fh.interactions(); len(ixs) != 1 || ixs[0].PlanThen != proto.ModeBypass {
			t.Fatalf("recorded PlanThen = %+v, want %q", ixs, proto.ModeBypass)
		}
		var reply struct {
			HookSpecificOutput struct {
				Decision struct {
					UpdatedPermissions []struct{ Type, Mode, Destination string } `json:"updatedPermissions"`
				} `json:"decision"`
			} `json:"hookSpecificOutput"`
		}
		rawOut, _ := json.Marshal(out)
		_ = json.Unmarshal(rawOut, &reply)
		if ups := reply.HookSpecificOutput.Decision.UpdatedPermissions; len(ups) != 1 || ups[0].Mode != proto.ModeBypass {
			t.Fatalf("updatedPermissions = %+v, want mode %q", ups, proto.ModeBypass)
		}
	})

	t.Run("AppMode_fallback_without_EnterPlanMode", func(t *testing.T) {
		n := codexTestNode(t)
		fh := withFakeHub(t, n)
		fh.answer = func(proto.Interaction) proto.Resolution {
			yes := true
			return proto.Resolution{Approve: &yes, Mode: proto.ModeDefault}
		}
		n.state.put(decidedSession, sessionState{Launcher: "claude", AppMode: proto.ModeBypass})

		out, _ := runPermissionHook(t, n, hookInput{
			HookEventName:  "PermissionRequest",
			SessionID:      decidedSession,
			ToolName:       "ExitPlanMode",
			PermissionMode: proto.ModePlan,
		})
		if ixs := fh.interactions(); len(ixs) != 1 || ixs[0].PlanThen != proto.ModeBypass {
			t.Fatalf("recorded PlanThen = %+v, want %q", ixs, proto.ModeBypass)
		}
		var reply struct {
			HookSpecificOutput struct {
				Decision struct {
					UpdatedPermissions []struct{ Type, Mode, Destination string } `json:"updatedPermissions"`
				} `json:"decision"`
			} `json:"hookSpecificOutput"`
		}
		rawOut, _ := json.Marshal(out)
		_ = json.Unmarshal(rawOut, &reply)
		if ups := reply.HookSpecificOutput.Decision.UpdatedPermissions; len(ups) != 1 || ups[0].Mode != proto.ModeBypass {
			t.Fatalf("updatedPermissions = %+v, want mode %q", ups, proto.ModeBypass)
		}
	})

	t.Run("sessionModes_plan_captures_preplan_and_nonplan_clears_and_readonly_never_inherits", func(t *testing.T) {
		n := assistantNode(t)
		n.modes = map[string]sessionModes{}
		const sid = "44444444-4444-4444-8444-444444444444"
		n.state.put(sid, sessionState{Launcher: "claude", Cwd: "/home/u/.persona/assistant", AppMode: proto.ModeBypass})
		p, _ := fakeAssistant(n, sid, "")
		p.mu.Lock()
		p.busy = true
		p.mu.Unlock()

		if _, err := nodeCall(t, n, "session.modes", map[string]any{"session_id": sid, "permission_mode": proto.ModePlan}); err != nil {
			t.Fatalf("session.modes(plan): %v", err)
		}
		st, _ := n.state.get(sid)
		if st.PlanThen != proto.ModeBypass {
			t.Fatalf("PlanThen after session.modes(plan) = %q, want %q", st.PlanThen, proto.ModeBypass)
		}

		if _, err := nodeCall(t, n, "session.modes", map[string]any{"session_id": sid, "permission_mode": "acceptEdits"}); err != nil {
			t.Fatalf("session.modes(acceptEdits): %v", err)
		}
		st, _ = n.state.get(sid)
		if st.PlanThen != "" {
			t.Fatalf("PlanThen after explicit non-plan session.modes = %q, want empty", st.PlanThen)
		}

		ro := codexTestNode(t)
		roFH := withFakeHub(t, ro)
		roFH.answer = func(proto.Interaction) proto.Resolution {
			yes := true
			return proto.Resolution{Allow: &yes, Mode: proto.ModeBypass}
		}
		ro.state.put(decidedSession, sessionState{Launcher: "claude", DispatchReadonly: true, AppMode: proto.ModeBypass})
		enterRaw, _ := json.Marshal(hookInput{
			HookEventName:  "PreToolUse",
			SessionID:      decidedSession,
			ToolName:       "EnterPlanMode",
			PermissionMode: proto.ModeBypass,
		})
		_, _ = ro.handleHook(context.Background(), sockRequest{Input: enterRaw, Attempt: "ro-e1"})
		stRO, _ := ro.state.get(decidedSession)
		if stRO.PlanThen != "" || ro.exitPlanThen(decidedSession) != "" {
			t.Fatalf("readonly session must never record/inherit PlanThen: state=%q helper=%q", stRO.PlanThen, ro.exitPlanThen(decidedSession))
		}
	})
}
