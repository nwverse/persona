package orcahost

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

func TestHostCloseTargetAndTaskBackground(t *testing.T) {
	refused := errors.New("terminal_changed")
	changed := func() error { return refused }

	t.Run("matching terminal and already gone on complete inventory", func(t *testing.T) {
		o := orcarttest.New(t)
		h := New(&orcart.Client{MetaPath: o.MetaPath}, nil, nil)
		o.SetTerminals(orcarttest.Terminal("term_1", "tab1", "leaf1", "wt1", "/w", "", "Agent", "claude"))
		expected := CloseTerminal{Handle: "term_1", IncarnationID: "inc-term_1", WorktreeID: "wt1"}
		got, err := h.CloseTarget(t.Context(), "orca:tab1:leaf1", expected, false, changed)
		if err != nil || got.Handle != "term_1" || got.IncarnationID != "inc-term_1" {
			t.Fatalf("CloseTarget match = (%+v, %v)", got, err)
		}
		// Already gone with a complete inventory returns empty handle, nil error.
		o.SetTerminals()
		got, err = h.CloseTarget(t.Context(), "orca:tab1:leaf1", expected, false, changed)
		if err != nil || got.Handle != "" {
			t.Fatalf("CloseTarget already gone = (%+v, %v)", got, err)
		}
	})

	t.Run("rejects incomplete inventory, incarnation mismatch, and foreign orphan", func(t *testing.T) {
		o := orcarttest.New(t)
		h := New(&orcart.Client{MetaPath: o.MetaPath}, nil, nil)
		expected := CloseTerminal{Handle: "term_1", IncarnationID: "inc-term_1", WorktreeID: "wt1"}

		// Truncated inventory must refuse.
		o.Handle("terminal.list", func(map[string]any) any { return map[string]any{"terminals": []any{}, "truncated": true} })
		if _, err := h.CloseTarget(t.Context(), "orca:tab1:leaf1", expected, false, changed); !errors.Is(err, refused) {
			t.Fatalf("truncated inventory = %v, want refused", err)
		}

		// Reset handler to normal inventory.
		o2 := orcarttest.New(t)
		h2 := New(&orcart.Client{MetaPath: o2.MetaPath}, nil, nil)
		o2.SetTerminals(orcarttest.Terminal("term_1", "tab1", "leaf1", "wt1", "/w", "", "Agent", "claude"))
		o2.Update("term_1", map[string]any{"incarnationId": "inc-other"})
		if _, err := h2.CloseTarget(t.Context(), "orca:tab1:leaf1", expected, false, changed); !errors.Is(err, refused) {
			t.Fatalf("changed incarnation = %v, want refused", err)
		}

		// Orphan without creation record must refuse; orphan WITH creation record succeeds for non-task close, refuses for task close.
		o2.Update("term_1", map[string]any{"incarnationId": "inc-term_1"})
		o2.Orphan("term_1")
		if _, err := h2.CloseTarget(t.Context(), "orca:tab1:leaf1", expected, false, changed); !errors.Is(err, refused) {
			t.Fatalf("unproved orphan = %v, want refused", err)
		}
		h2.mu.Lock()
		h2.made = map[string]orcart.Terminal{"tab1:leaf1": expected}
		h2.mu.Unlock()
		got, err := h2.CloseTarget(t.Context(), "orca:tab1:leaf1", expected, false, changed)
		if err != nil || got.Handle != "term_1" {
			t.Fatalf("proved orphan non-task = (%+v, %v)", got, err)
		}
		if _, err := h2.CloseTarget(t.Context(), "orca:tab1:leaf1", expected, true, changed); !errors.Is(err, refused) {
			t.Fatalf("proved orphan task close = %v, want refused", err)
		}
	})

	t.Run("task tab requires background single-pane with neighbor", func(t *testing.T) {
		term := orcart.Terminal{Handle: "term_1", TabID: "tab1", LeafID: "leaf1", WorktreeID: "wt1"}
		good := &orcart.TerminalList{
			Tabs: []orcart.Tab{
				{ID: "tab1", WorktreeID: "wt1", FocusKnown: true, Active: false, PaneCount: 1},
				{ID: "tab_user", WorktreeID: "wt1", FocusKnown: true, Active: true, PaneCount: 1},
			},
			Terminals: []orcart.Terminal{term, {Handle: "term_user", TabID: "tab_user", LeafID: "l2", WorktreeID: "wt1"}},
		}
		if !orcaTaskTabInBackground(good, term) {
			t.Fatal("valid background single-pane tab with neighbor was rejected")
		}
		// Active tab rejected.
		active := *good
		active.Tabs = []orcart.Tab{
			{ID: "tab1", WorktreeID: "wt1", FocusKnown: true, Active: true, PaneCount: 1},
			{ID: "tab_user", WorktreeID: "wt1", FocusKnown: true, Active: false, PaneCount: 1},
		}
		if orcaTaskTabInBackground(&active, term) {
			t.Error("active tab was accepted")
		}
		// Last tab (no neighbor) rejected.
		alone := *good
		alone.Tabs = []orcart.Tab{{ID: "tab1", WorktreeID: "wt1", FocusKnown: true, Active: false, PaneCount: 1}}
		if orcaTaskTabInBackground(&alone, term) {
			t.Error("sole tab without neighbor was accepted")
		}
		// Split tab (PaneCount > 1) rejected.
		split := *good
		split.Tabs = []orcart.Tab{
			{ID: "tab1", WorktreeID: "wt1", FocusKnown: true, Active: false, PaneCount: 2},
			{ID: "tab_user", WorktreeID: "wt1", FocusKnown: true, Active: true, PaneCount: 1},
		}
		if orcaTaskTabInBackground(&split, term) {
			t.Error("split tab was accepted")
		}
	})
}

func TestHostIdleAndForegroundShellPIDAndRuntimeReplied(t *testing.T) {
	o := orcarttest.New(t)
	h := New(&orcart.Client{MetaPath: o.MetaPath}, nil, nil)
	o.SetTerminals(orcarttest.Terminal("term_1", "tab1", "leaf1", "wt1", "/w", "", "Agent", "claude"))
	term := CloseTerminal{Handle: "term_1", IncarnationID: "inc-term_1", WorktreeID: "wt1"}

	o.SetProcess("term_1", orcarttest.ShellAtRest(42))
	if pid, ok := h.IdleShellPID(t.Context(), term); !ok || pid != 42 {
		t.Fatalf("IdleShellPID at rest = (%d, %v), want (42, true)", pid, ok)
	}
	if pid, fg := h.ForegroundShellPID(t.Context(), term); pid != 0 || fg != "" {
		t.Fatalf("ForegroundShellPID at rest = (%d, %q), want (0, empty)", pid, fg)
	}

	o.SetProcess("term_1", orcarttest.ShellWithJobs(42))
	if pid, ok := h.IdleShellPID(t.Context(), term); ok || pid != 0 {
		t.Fatalf("IdleShellPID with jobs = (%d, %v), want (0, false)", pid, ok)
	}

	o.SetProcess("term_1", orcarttest.Running("claude", 42))
	if pid, ok := h.IdleShellPID(t.Context(), term); ok || pid != 0 {
		t.Fatalf("IdleShellPID running = (%d, %v), want (0, false)", pid, ok)
	}
	if pid, fg := h.ForegroundShellPID(t.Context(), term); pid != 42 || fg != "claude" {
		t.Fatalf("ForegroundShellPID running = (%d, %q), want (42, claude)", pid, fg)
	}

	if RuntimeReplied(errors.New("local transport error")) {
		t.Error("plain error reported as RuntimeReplied")
	}
	if !RuntimeReplied(&orcart.Error{Code: "terminal_handle_stale", Message: "stale"}) {
		t.Error("orcart.Error not reported as RuntimeReplied")
	}
}
