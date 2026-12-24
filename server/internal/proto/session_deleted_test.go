package proto

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSessionIsUnanswerableClaudeBg(t *testing.T) {
	base := Session{SourceKind: SourceClaudeBg, Status: StatusBlocked, State: StateNeedsYou}
	for _, tc := range []struct {
		name   string
		change func(*Session)
		want   bool
	}{
		{"no capabilities", func(*Session) {}, true},
		{"no terminal or approval", func(s *Session) { s.Capabilities = &SessionCapabilities{Read: true, Send: true} }, true},
		{"ordinary session", func(s *Session) { s.SourceKind = "" }, false},
		{"other source", func(s *Session) { s.SourceKind = SourceRuntime }, false},
		{"working", func(s *Session) { s.Status = StatusWorking }, false},
		{"idle needs you", func(s *Session) { s.Status = StatusIdle }, false},
		{"pending interaction", func(s *Session) { s.PendingInteractions = 1 }, false},
		{"terminal", func(s *Session) { s.Capabilities = &SessionCapabilities{Terminal: true} }, false},
		{"approval", func(s *Session) { s.Capabilities = &SessionCapabilities{Approve: true} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := base
			tc.change(&s)
			if got := s.IsUnanswerableClaudeBg(); got != tc.want {
				t.Fatalf("IsUnanswerableClaudeBg = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSessionIsUnanswerableExternalClaude(t *testing.T) {
	for _, src := range []string{SourceClaudeBg, SourceClaudeTerminal} {
		t.Run(src, func(t *testing.T) {
			base := Session{SourceKind: src, Status: StatusBlocked, State: StateNeedsYou}
			for _, tc := range []struct {
				name   string
				change func(*Session)
				want   bool
			}{
				{"no capabilities", func(*Session) {}, true},
				{"read-only with close", func(s *Session) { s.Capabilities = &SessionCapabilities{Read: true, Close: Bool(true)} }, true},
				{"no terminal or approval", func(s *Session) { s.Capabilities = &SessionCapabilities{Read: true, Send: true} }, true},
				{"ordinary session", func(s *Session) { s.SourceKind = "" }, false},
				{"desktop source", func(s *Session) { s.SourceKind = SourceClaudeDesktop }, false},
				{"other source", func(s *Session) { s.SourceKind = SourceRuntime }, false},
				{"working", func(s *Session) { s.Status = StatusWorking }, false},
				{"idle needs you", func(s *Session) { s.Status = StatusIdle }, false},
				{"pending interaction", func(s *Session) { s.PendingInteractions = 1 }, false},
				{"terminal", func(s *Session) { s.Capabilities = &SessionCapabilities{Terminal: true} }, false},
				{"approval", func(s *Session) { s.Capabilities = &SessionCapabilities{Approve: true} }, false},
				{"starting", func(s *Session) { s.Starting = true }, false},
				{"background working", func(s *Session) { s.BackgroundWorking = true }, false},
				{"running subagent", func(s *Session) { s.Subagents = []Subagent{{Running: true}} }, false},
				{"running workflow", func(s *Session) { s.Workflows = []Workflow{{Running: true}} }, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					s := base
					tc.change(&s)
					if got := s.IsUnanswerableExternalClaude(); got != tc.want {
						t.Fatalf("IsUnanswerableExternalClaude = %v, want %v", got, tc.want)
					}
				})
			}
		})
	}
}

func TestSessionHiddenByDeletionUnanswerableClaudeBg(t *testing.T) {
	at := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	for _, src := range []string{SourceClaudeBg, SourceClaudeTerminal} {
		t.Run(src, func(t *testing.T) {
			base := Session{SessionID: "claude-ext", SourceKind: src, Status: StatusBlocked,
				State: StateNeedsYou, UpdatedAt: at.Add(-time.Hour)}
			deleted := map[string]time.Time{base.ConversationID(): at}
			for _, tc := range []struct {
				name   string
				change func(*Session)
				hidden bool
			}{
				{"unchanged blocked poll", func(*Session) {}, true},
				{"explicit capabilities", func(s *Session) { s.Capabilities = &SessionCapabilities{Read: true, Close: Bool(true)} }, true},
				{"equal timestamp", func(s *Session) { s.UpdatedAt = at }, true},
				{"new activity", func(s *Session) { s.UpdatedAt = at.Add(time.Second) }, false},
				{"working", func(s *Session) { s.Status = StatusWorking }, false},
				{"starting", func(s *Session) { s.Starting = true }, false},
				{"assistant", func(s *Session) { s.Assistant = true }, false},
				{"pending interaction", func(s *Session) { s.PendingInteractions = 1 }, false},
				{"approval", func(s *Session) { s.Capabilities = &SessionCapabilities{Approve: true} }, false},
				{"terminal", func(s *Session) { s.Capabilities = &SessionCapabilities{Terminal: true} }, false},
				{"ordinary blocked", func(s *Session) { s.SourceKind = "" }, false},
				{"explicit restore", func(s *Session) {
					later := at.Add(time.Second)
					s.ArchiveChangedAt = &later
				}, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					s := base
					tc.change(&s)
					if got := SessionHiddenByDeletion(s, deleted); got != tc.hidden {
						t.Fatalf("SessionHiddenByDeletion = %v, want %v", got, tc.hidden)
					}
				})
			}
		})
	}
}

func TestSessionDeletedRareFieldWireAndCopies(t *testing.T) {
	base := Session{SessionID: "ordinary", BypassPending: true}
	base.SetParentAgentID("parent")
	base.SetAliases([]string{"earlier"})
	base.SetCompletedTodo(&TodoRef{ID: "completed"})
	copy := base
	copy.SetDeleted(true)
	if base.IsDeleted() || !copy.IsDeleted() || copy.ParentAgentID() != "parent" || !copy.BypassPending {
		t.Fatal("tombstone changed a shared row or lost main's pending mode")
	}
	copy.SetParentAgentID("other")
	copy.SetAliases([]string{"copy-alias"})
	if base.ParentAgentID() != "parent" || !copy.IsDeleted() {
		t.Fatal("ancestry mutation lost or shared the tombstone")
	}
	if base.Aliases()[0] != "earlier" || copy.Aliases()[0] != "copy-alias" || copy.CompletedTodo().ID != "completed" {
		t.Fatal("tombstone mutation lost or shared sparse metadata")
	}
	raw, err := json.Marshal(copy)
	if err != nil || !strings.Contains(string(raw), `"deleted":true`) || !strings.Contains(string(raw), `"bypass_pending":true`) || strings.Contains(string(raw), `"Hierarchy"`) {
		t.Fatalf("top-level wire: %s %v", raw, err)
	}
	var roundTrip Session
	if err := json.Unmarshal(raw, &roundTrip); err != nil || !roundTrip.IsDeleted() || roundTrip.ParentAgentID() != "other" || !roundTrip.BypassPending {
		t.Fatalf("roundtrip: %+v %v", roundTrip, err)
	}
	var only Session
	only.SetDeleted(true)
	before := only
	only.SetDeleted(false)
	if only.Hierarchy != nil || !before.IsDeleted() {
		t.Fatal("clearing a copy retained empty storage or changed its source")
	}
}

func TestSessionDeletedCopyOnWriteConcurrent(t *testing.T) {
	var base Session
	base.SetParentAgentID("parent")
	base.SetFold("parent", "", "", &SessionChildren{Total: 1})
	var work sync.WaitGroup
	for range 12 {
		work.Go(func() {
			copy := base
			copy.SetDeleted(true)
			copy.SetParentAgentID("copy")
			if !copy.IsDeleted() || copy.ParentAgentID() != "copy" {
				t.Error("copy lost its metadata")
			}
		})
	}
	work.Wait()
	if base.IsDeleted() || base.ParentAgentID() != "parent" || base.Hierarchy.Children.Total != 1 {
		t.Fatal("shared metadata mutated")
	}
}
