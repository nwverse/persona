package taskapp

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestUnconfirmedSideRow(t *testing.T) {
	t.Run("degraded non-assistant row is unconfirmed", func(t *testing.T) {
		// The #33509 shape: a Codex home snapshot_expired rebuilds the row without its
		// Assistant identity while it still carries the live herdr pane id.
		row := proto.Session{SessionID: "01a27977-a2ec-7331-afc4-d9dd3e830b7c", Agent: "codex", PaneID: "herdr:1"}
		if !UnconfirmedSideRow(row) {
			t.Fatal("degraded row without Assistant must be unconfirmed, not gone")
		}
	})
	t.Run("live assistant row is confirmed", func(t *testing.T) {
		row := proto.Session{SessionID: "side1", Assistant: true, Agent: "codex"}
		if UnconfirmedSideRow(row) {
			t.Fatal("an assistant row is not an unconfirmed degraded row")
		}
	})
	t.Run("explicit deletion stays authoritative", func(t *testing.T) {
		row := proto.Session{SessionID: "side1"}
		row.SetDeleted(true)
		if UnconfirmedSideRow(row) {
			t.Fatal("a deleted row must remain an authoritative gone signal")
		}
	})
}

func TestSideConversationListedStatus(t *testing.T) {
	degraded := proto.Session{SessionID: "s", Agent: "codex", PaneID: "p"}
	if got := SideConversationListedStatus(degraded); got != "" {
		t.Fatalf("degraded row status = %q, want empty", got)
	}
	live := proto.Session{SessionID: "s", Assistant: true}
	if got := SideConversationListedStatus(live); got != "" {
		t.Fatalf("live row status = %q, want empty", got)
	}
	gone := proto.Session{SessionID: "s"}
	gone.SetDeleted(true)
	if got := SideConversationListedStatus(gone); got != "gone" {
		t.Fatalf("deleted row status = %q, want gone", got)
	}
}

func TestConfirmMissingSamples(t *testing.T) {
	if !ConfirmMissingSamples(true, true) {
		t.Fatal("a complete list and a fresh authoritative missing probe must confirm gone")
	}
	for _, pair := range [][2]bool{{false, true}, {true, false}, {false, false}} {
		if ConfirmMissingSamples(pair[0], pair[1]) {
			t.Fatalf("samples %v must not confirm gone", pair)
		}
	}
}

func TestAwayFromList(t *testing.T) {
	working := proto.Session{SessionID: "s", Assistant: true, Status: proto.StatusWorking}
	idle := proto.Session{SessionID: "s", Assistant: true, Status: proto.StatusIdle}
	degraded := proto.Session{SessionID: "s", Agent: "codex", PaneID: "p", Status: proto.StatusUnknown}
	if found, away := AwayFromList([]proto.Session{working}, "s"); !found || away {
		t.Fatalf("working row found=%v away=%v, want found not away", found, away)
	}
	if found, away := AwayFromList([]proto.Session{idle}, "s"); !found || !away {
		t.Fatalf("idle row found=%v away=%v, want away", found, away)
	}
	if found, away := AwayFromList([]proto.Session{degraded}, "s"); !found || away {
		t.Fatalf("degraded row found=%v away=%v, want found but not away", found, away)
	}
	if found, _ := AwayFromList([]proto.Session{idle}, "other"); found {
		t.Fatal("missing id must report not found")
	}
}

func TestPlanRestore(t *testing.T) {
	type facts struct {
		callerMain, hasTarget, open, ordinarySide, targetLive, currentMain, targetIsOrigin bool
	}
	allow := func(mut func(*facts)) int {
		f := facts{true, true, true, true, true, true, true}
		mut(&f)
		return PlanRestore(f.callerMain, f.hasTarget, f.open, f.ordinarySide, f.targetLive, f.currentMain, f.targetIsOrigin)
	}
	if d := allow(func(*facts) {}); d != RestoreAllowed {
		t.Fatalf("happy path = %d, want allowed", d)
	}
	cases := []struct {
		name string
		mut  func(*facts)
		want int
	}{
		{"not main", func(f *facts) { f.callerMain = false }, RestoreNotMainCaller},
		{"no target", func(f *facts) { f.hasTarget = false }, RestoreNoTarget},
		{"closed", func(f *facts) { f.open = false }, RestoreClosed},
		{"leader target", func(f *facts) { f.ordinarySide = false }, RestoreNotOrdinarySide},
		{"non-origin target", func(f *facts) { f.targetIsOrigin = false }, RestoreNotOrdinarySide},
		{"offline", func(f *facts) { f.targetLive = false }, RestoreTargetOffline},
		{"reassigned", func(f *facts) { f.currentMain = false }, RestoreReassigned},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := allow(tc.mut); got != tc.want {
				t.Fatalf("PlanRestore = %d, want %d", got, tc.want)
			}
		})
	}
}
