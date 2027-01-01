package agentdelivery

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestRenderSuccessorPrompt(t *testing.T) {
	base := prompts.TaskSuccessor{Previous: "prior-agent", PreviousID: "sess-1", LastReply: "done part 1"}
	decisions := func() string { return "Settled decisions:\n- Use PostgreSQL" }

	normal := RenderSuccessorPrompt("claude", "finish part 2", "English", base, false, true, decisions)
	if !strings.Contains(normal, "finish part 2") || !strings.Contains(normal, "Use PostgreSQL") {
		t.Fatalf("normal successor prompt missing text or decisions:\n%s", normal)
	}

	nonOwner := RenderSuccessorPrompt("claude", "finish part 2", "English", base, false, false, decisions)
	if strings.Contains(nonOwner, "Use PostgreSQL") {
		t.Fatalf("non-owner successor must not include decisions:\n%s", nonOwner)
	}

	agy := RenderSuccessorPrompt(agentprompt.Antigravity, "/goal finish it\nkeep the body", "English", base, false, true, decisions)
	if !strings.HasPrefix(agy, "/goal finish it\n") {
		t.Fatalf("antigravity successor must keep workflow command at byte 0:\n%s", agy)
	}
	if !strings.Contains(agy, "keep the body") || !strings.Contains(agy, "Use PostgreSQL") || !strings.Contains(agy, "prior-agent") {
		t.Fatalf("antigravity successor missing body, decisions, or handoff:\n%s", agy)
	}
}

func TestResolvePlanTaskPicksNewestBoundPlan(t *testing.T) {
	type plan struct {
		name    string
		updated time.Time
		created time.Time
	}
	base := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	plans := []plan{
		{name: "older", created: base, updated: base},
		{name: "newest", created: base.Add(time.Minute), updated: base.Add(2 * time.Minute)},
		{name: "middle", created: base.Add(30 * time.Second), updated: base.Add(time.Minute)},
	}
	got := ResolvePlanTask(nil, plans, func(p plan) (string, time.Time, time.Time, bool) {
		return p.name, p.updated, p.created, true
	}, func() (string, bool) { return "fallback", true })
	if got == nil || *got != "newest" {
		t.Fatalf("ResolvePlanTask = %v, want newest", got)
	}
	confirmed := "confirmed"
	if got := ResolvePlanTask(&confirmed, plans, func(p plan) (string, time.Time, time.Time, bool) {
		return p.name, p.updated, p.created, true
	}, nil); got == nil || *got != "confirmed" {
		t.Fatalf("ResolvePlanTask(confirmed) = %v, want confirmed", got)
	}
}
