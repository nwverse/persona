package main

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// P1-5: evidence session classes must flow through the adapter so the Gate 3
// dispatched_task / meta_dev / scheduled blacklist actually rejects them.
func TestBuildIndexFromState_SessionClassBlacklist(t *testing.T) {
	for _, class := range []string{"dispatched_task", "meta_dev", "scheduled"} {
		st := &store.State{Entries: map[string]*entry.Entry{
			"wf-noise": {
				ID: "wf-noise", Facet: entry.Workflow, Status: entry.Stable,
				TaskType:   "incident_debug",
				Steps:      []string{"read facts", "locate cause"},
				ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2,
				Last:     "2026-12-20",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionClass(class)}},
			},
		}}
		idx := BuildRecallIndexFromState(st, nil, memsrc.RecallIndexOptions{
			FocusOnly: true, NowDay: "2026-12-24",
			WorkflowHardCap: 60, ToolHardCap: 40, FocusWorkflowCap: 20, FocusToolCap: 15,
		})
		if idx.Stats().WorkflowAdmitted != 0 {
			t.Fatalf("class %s must be rejected by Gate 3, admitted=%d reasons=%v",
				class, idx.Stats().WorkflowAdmitted, idx.Stats().WorkflowRejected)
		}
	}
}

// P1-6: the MemoryClass fallback must prefer V06 and only use the legacy
// MemoryClass when V06 is empty.
func TestRecallSourceMemoryClassFallback(t *testing.T) {
	// V06 present wins.
	e1 := &entry.Entry{ID: "e1", MemoryClassV06: entry.ClassWorkflowPolicy, MemoryClass: entry.ClassPrinciple}
	s1 := recallSourceFromEntry(&store.State{}, e1)
	if s1.MemoryClass != string(entry.ClassWorkflowPolicy) {
		t.Fatalf("v06 must win, got %q", s1.MemoryClass)
	}
	// V06 empty -> legacy class used.
	e2 := &entry.Entry{ID: "e2", MemoryClassV06: "", MemoryClass: entry.ClassEnvProcedure}
	s2 := recallSourceFromEntry(&store.State{}, e2)
	if s2.MemoryClass != string(entry.ClassEnvProcedure) {
		t.Fatalf("legacy fallback must apply when v06 empty, got %q", s2.MemoryClass)
	}
}

// P1-10: session registry is TTL/LRU bounded rather than random eviction.
func TestRecallSessionRegistryLRUAndTTL(t *testing.T) {
	a := newApp()
	t.Cleanup(a.Close)
	a.recallSess = map[string]*recallSessionState{}
	a.recallMaxSessions = 3

	s1 := a.recallSessionFor("s1")
	s2 := a.recallSessionFor("s2")
	s3 := a.recallSessionFor("s3")
	// Touch s1 so it is newer than s2.
	s1.lastSeen = time.Now()
	s2.lastSeen = time.Now().Add(-time.Minute)
	// s4 creation evicts the oldest (s2), not a random key.
	a.recallSessionFor("s4")
	a.recallSessMu.Lock()
	_, hasS2 := a.recallSess["s2"]
	_, hasS1 := a.recallSess["s1"]
	_, hasS4 := a.recallSess["s4"]
	a.recallSessMu.Unlock()
	if hasS2 {
		t.Fatal("oldest session s2 should be LRU-evicted")
	}
	if !hasS1 || !hasS4 {
		t.Fatalf("recent sessions must remain: s1=%v s4=%v", hasS1, hasS4)
	}
	_ = s3
}

// P1-10: per-session injected cap trims FIFO.
func TestRecallSessionInjectedCap(t *testing.T) {
	s := newRecallSessionState(time.Now())
	items := make([]memsrc.RecallItem, recallMaxInjectedPerSession+10)
	for i := range items {
		items[i] = memsrc.RecallItem{ID: "id-" + string(rune('a'+i%26)) + "-" + itoaRoot(i), Kind: memsrc.RecallKindEntityFact}
	}
	s.commitLocked(items, memsrc.RecallTriggerTurnOpen)
	if len(s.order) != recallMaxInjectedPerSession {
		t.Fatalf("order len %d want exactly cap %d", len(s.order), recallMaxInjectedPerSession)
	}
	if len(s.injected) != recallMaxInjectedPerSession {
		t.Fatalf("injected map len %d want cap %d", len(s.injected), recallMaxInjectedPerSession)
	}
	// The earliest ids must have been evicted FIFO.
	if _, ok := s.injected["id-a-0"]; ok {
		t.Fatal("oldest injected id should be evicted")
	}
}

func itoaRoot(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}
