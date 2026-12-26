package testkit

import (
	"strings"
	"testing"
)

// FoldedEffortHarness adapts a node Claude conversation fixture for folded-effort live switch checks.
type FoldedEffortHarness struct {
	Send        func(text, mode, effort, model, specEffort, fp string) error
	Effort      func() string
	ProcEffort  func() string
	LiveSwitch  func(model, effort, fp string) bool
	SameProcess func() bool
	Starts      func() int
	Stdin       func() string
}

// CheckFoldedSuffixEffortUpdatesDisplayedEffortWithoutWireControl verifies that switching from a standard-effort model
// to folded-suffix variants updates displayed effort without sending redundant apply_flag_settings or restarting.
func CheckFoldedSuffixEffortUpdatesDisplayedEffortWithoutWireControl(t *testing.T, h FoldedEffortHarness) {
	t.Helper()
	if err := h.Send("turn 1", "default", "medium", "claude-sonnet-5-5", "", "fp-1"); err != nil {
		t.Fatal(err)
	}
	if eff := h.Effort(); eff != "medium" {
		t.Fatalf("initial effort = %q, want medium", eff)
	}
	beforeFlagCount := strings.Count(h.Stdin(), `"subtype":"apply_flag_settings"`)
	if err := h.Send("turn 2", "", "", "gemini-4-neon-high", "high", "fp-2"); err != nil {
		t.Fatal(err)
	}
	if !h.SameProcess() || h.Starts() != 1 {
		t.Fatalf("folded switch restarted process (%d starts)", h.Starts())
	}
	if eff := h.Effort(); eff != "high" {
		t.Fatalf("effort after folded high = %q, want high (stale effort must not linger)", eff)
	}
	if got := strings.Count(h.Stdin(), `"subtype":"apply_flag_settings"`); got != beforeFlagCount {
		t.Fatalf("folded model sent extra apply_flag_settings (%d -> %d)", beforeFlagCount, got)
	}
	if err := h.Send("turn 3", "", "", "gemini-4-neon-xhigh", "xhigh", "fp-3"); err != nil {
		t.Fatal(err)
	}
	if !h.SameProcess() || h.Starts() != 1 {
		t.Fatalf("folded high -> xhigh restarted process (%d starts)", h.Starts())
	}
	if eff := h.Effort(); eff != "xhigh" {
		t.Fatalf("effort after folded xhigh = %q, want xhigh", eff)
	}
	if got := strings.Count(h.Stdin(), `"subtype":"apply_flag_settings"`); got != beforeFlagCount {
		t.Fatalf("folded xhigh sent extra apply_flag_settings (%d -> %d)", beforeFlagCount, got)
	}
}

// CheckLiveSwitchClearsEffortBackToAuto verifies clearing effort back to auto on liveSwitch and from folded models.
func CheckLiveSwitchClearsEffortBackToAuto(t *testing.T, newHarness func(*testing.T, []string) FoldedEffortHarness) {
	t.Helper()
	t.Run("explicit effort to default sends effortLevel null and stays idle on repeat", func(t *testing.T) {
		h := newHarness(t, []string{"m1", "m2"})
		if err := h.Send("turn 1", "default", "high", "m1", "", "fp-high"); err != nil {
			t.Fatal(err)
		}
		if err := h.Send("turn 2", "", "", "m2", "", "fp-default"); err != nil {
			t.Fatal(err)
		}
		if !h.SameProcess() || h.Starts() != 1 {
			t.Fatalf("clearing effort restarted process (%d starts)", h.Starts())
		}
		if stdin := h.Stdin(); !strings.Contains(stdin, `"effortLevel":null`) {
			t.Fatalf("expected apply_flag_settings effortLevel:null, got:\n%s", stdin)
		}
		if got := h.ProcEffort(); got != "auto" {
			t.Fatalf("p.effort = %q, want %q", got, "auto")
		}
		if eff := h.Effort(); eff != "auto" {
			t.Fatalf("modesOf effort = %q, want %q", eff, "auto")
		}
		if h.LiveSwitch("m2", "", "fp-default") {
			t.Fatal("repeated default-effort execution redundantly triggered liveSwitch")
		}
		beforeFlags := strings.Count(h.Stdin(), `"subtype":"apply_flag_settings"`)
		if err := h.Send("turn 3", "", "", "m2", "", "fp-default"); err != nil {
			t.Fatal(err)
		}
		if !h.SameProcess() || h.Starts() != 1 {
			t.Fatalf("repeated default-effort turn restarted process (%d starts)", h.Starts())
		}
		if got := strings.Count(h.Stdin(), `"subtype":"apply_flag_settings"`); got != beforeFlags {
			t.Fatalf("repeated default-effort turn sent extra apply_flag_settings (%d -> %d)", beforeFlags, got)
		}
	})
	t.Run("folded suffix back to non-folded default clears prior wire effort", func(t *testing.T) {
		h := newHarness(t, []string{"claude-sonnet-5-5", "gemini-4-neon-high"})
		if err := h.Send("turn 1", "default", "medium", "claude-sonnet-5-5", "", "fp-1"); err != nil {
			t.Fatal(err)
		}
		beforeFlags := strings.Count(h.Stdin(), `"subtype":"apply_flag_settings"`)
		if err := h.Send("turn 2", "", "", "gemini-4-neon-high", "high", "fp-2"); err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(h.Stdin(), `"subtype":"apply_flag_settings"`); got != beforeFlags {
			t.Fatalf("folded switch sent unexpected apply_flag_settings (%d -> %d)", beforeFlags, got)
		}
		if err := h.Send("turn 3", "", "", "claude-sonnet-5-5", "", "fp-3"); err != nil {
			t.Fatal(err)
		}
		if !h.SameProcess() || h.Starts() != 1 {
			t.Fatalf("switching back from folded restarted process (%d starts)", h.Starts())
		}
		if !strings.Contains(h.Stdin(), `"effortLevel":null`) {
			t.Fatalf("expected effortLevel:null when leaving folded model for non-folded default:\n%s", h.Stdin())
		}
		if eff := h.Effort(); eff != "auto" {
			t.Fatalf("modesOf effort = %q, want %q", eff, "auto")
		}
	})
}

// SupervisionProcState snapshots process identity and persisted session state for supervision delivery checks.
type SupervisionProcState struct {
	Supervision      bool
	ToolSearchOff    bool
	PersistedModel   string
	PersistedFP      string
	PersistedFollows bool
	PersistedEffort  string
}

// ToolSearchSupervisionHarness adapts a tool-search refusal CLI fixture for supervision retry identity checks.
type ToolSearchSupervisionHarness struct {
	StartOwner        func() error
	ResetLogs         func() error
	Prepare           func()
	SendSupervision   func() error
	WaitForResendIdle func()
	Inspect           func() SupervisionProcState
}

// CheckToolSearchRefusalOnSupervisionTurn verifies that an automatic same-model tool-search retry keeps the supervision
// delivery identity (process flag and forced tool-search-off restart). Since PR #41500 the manager sends the conversation's
// own execution for existing sessions, so the persisted owner model, fingerprint, FollowsSetting and effort are unchanged.
func CheckToolSearchRefusalOnSupervisionTurn(t *testing.T, h ToolSearchSupervisionHarness) {
	t.Helper()
	if err := h.StartOwner(); err != nil {
		t.Fatal(err)
	}
	if err := h.ResetLogs(); err != nil {
		t.Fatal(err)
	}
	if h.Prepare != nil {
		h.Prepare()
	}
	if err := h.SendSupervision(); err != nil {
		t.Fatal(err)
	}
	h.WaitForResendIdle()
	st := h.Inspect()
	if !st.ToolSearchOff {
		t.Fatalf("supervision tool-search retry did not restart with toolSearch.forceOff: %+v", st)
	}
	if !st.Supervision {
		t.Fatal("tool-search retry lost p.model.supervision=true on restarted process")
	}
	if st.PersistedModel != "claude-owner" || st.PersistedFP != "owner-fp" || !st.PersistedFollows || st.PersistedEffort != "" {
		t.Fatalf("supervision tool-search retry changed the conversation's persisted execution: %+v", st)
	}
}
