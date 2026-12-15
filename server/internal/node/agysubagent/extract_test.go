package agysubagent

import (
	"encoding/json"
	"testing"
	"time"
)

func TestExtractLifecycleAndAuthorization(t *testing.T) {
	parent := "11111111-1111-4111-8111-111111111111"
	sub1 := "22222222-2222-4222-8222-222222222222"
	sub2 := "33333333-3333-4333-8333-333333333333"
	subOld := "44444444-4444-4444-8444-444444444444"
	now := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
	idx := func(n int) *int { return &n }

	steps := []Step{
		// Old finished subagent > 24h ago: still in Children (authorized for deep link) but omitted from live Subagents list.
		{
			Seq: 1, Index: idx(0), Type: "PLANNER_RESPONSE", CreatedAt: now.Add(-30 * time.Hour).Format(time.RFC3339), Key: "1",
			ToolCalls: []*ToolCall{{Name: "invoke_subagent", Args: json.RawMessage(`{"Role":"Old Worker","TypeName":"research"}`)}},
		},
		{
			Seq: 2, Index: idx(1), Type: "GENERIC", Status: "DONE", CreatedAt: now.Add(-30 * time.Hour).Format(time.RFC3339),
			Content: `{"conversationId":"` + subOld + `"}`,
		},
		// Recent parallel subagents: sub1 finishes via idle notice, sub2 stays running.
		{
			Seq: 3, Index: idx(2), Type: "PLANNER_RESPONSE", CreatedAt: now.Add(-5 * time.Minute).Format(time.RFC3339), Key: "3",
			ToolCalls: []*ToolCall{
				{Name: "invoke_subagent", Args: json.RawMessage(`{"Role":"Codebase Researcher","TypeName":"research"}`)},
				{Name: "default_api:invoke_subagent", Args: json.RawMessage(`{"Role":"Test Runner","TypeName":"self"}`)},
			},
		},
		{
			Seq: 4, Index: idx(3), Type: "GENERIC", Status: "DONE", CreatedAt: now.Add(-5 * time.Minute).Format(time.RFC3339),
			Content: "Created At: 2026-12-15T18:55:00Z\nOutput:\nconversationId=" + sub1 + " parent=" + parent,
		},
		{
			Seq: 5, Index: idx(4), Type: "GENERIC", Status: "DONE", CreatedAt: now.Add(-4 * time.Minute).Format(time.RFC3339),
			Content: "conversationId=" + sub2,
		},
		{
			Seq: 6, Index: idx(5), Type: "SYSTEM_MESSAGE", CreatedAt: now.Add(-2 * time.Minute).Format(time.RFC3339),
			Content: "<SYSTEM_MESSAGE>\nSubagent " + sub1 + " has gone idle. This was the subagent's most recent response:\nFound 3 root causes.\n</SYSTEM_MESSAGE>",
		},
	}

	res := Extract(parent, steps, nil, now)
	if !res.HasInvoke {
		t.Fatal("HasInvoke = false, want true")
	}
	if !res.Children[sub1] || !res.Children[sub2] || !res.Children[subOld] || res.Children[parent] {
		t.Fatalf("unexpected Children set: %+v", res.Children)
	}
	if len(res.Subagents) != 2 {
		t.Fatalf("Subagents len = %d, want 2 (subOld pruned): %+v", len(res.Subagents), res.Subagents)
	}
	// Running sub2 sorts first, then finished sub1 with idle preview.
	if res.Subagents[0].ID != sub2 || !res.Subagents[0].Running || res.Subagents[0].Description != "Test Runner" || res.Subagents[0].ToolUseID != "call_3_1" {
		t.Fatalf("Subagents[0] = %+v, want running sub2", res.Subagents[0])
	}
	if res.Subagents[1].ID != sub1 || res.Subagents[1].Running || res.Subagents[1].Description != "Codebase Researcher" || res.Subagents[1].LastText != "Found 3 root causes." {
		t.Fatalf("Subagents[1] = %+v, want idle sub1 with preview", res.Subagents[1])
	}

	applied := Apply("agy-w1-p2", false, res.Subagents, now)
	if len(applied) != 2 || applied[0].SessionID != "agy-w1-p2@"+sub2 || !applied[0].Running {
		t.Fatalf("Apply(working) = %+v", applied)
	}
	stopped := Apply("agy-w1-p2", true, res.Subagents, now)
	if len(stopped) != 2 || stopped[0].Running || stopped[1].Running {
		t.Fatalf("Apply(offline) left running subagent: %+v", stopped)
	}
	// Cached entry ages out dynamically past 20m (running->false) and 24h (pruned).
	aged := Apply("agy-w1-p2", false, res.Subagents, now.Add(30*time.Minute))
	if len(aged) != 2 || aged[0].Running || aged[1].Running {
		t.Fatalf("Apply(+30m) left stale running subagent: %+v", aged)
	}
	if expired := Apply("agy-w1-p2", false, res.Subagents, now.Add(25*time.Hour)); len(expired) != 0 {
		t.Fatalf("Apply(+25h) = %+v, want empty", expired)
	}
}

func TestExtractManageSubagentsAndStaleCutoff(t *testing.T) {
	parent := "11111111-1111-4111-8111-111111111111"
	sub1 := "22222222-2222-4222-8222-222222222222"
	now := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
	idx := func(n int) *int { return &n }

	// Explicit kill marks sub1 not running.
	killed := Extract(parent, []Step{
		{Seq: 1, Index: idx(0), Type: "PLANNER_RESPONSE", CreatedAt: now.Add(-2 * time.Minute).Format(time.RFC3339),
			ToolCalls: []*ToolCall{{Name: "invoke_subagent", Args: json.RawMessage(`{"Role":"Worker"}`)}}},
		{Seq: 2, Index: idx(1), Type: "GENERIC", Status: "DONE", CreatedAt: now.Add(-2 * time.Minute).Format(time.RFC3339), Content: sub1},
		{Seq: 3, Index: idx(2), Type: "PLANNER_RESPONSE", CreatedAt: now.Add(-1 * time.Minute).Format(time.RFC3339),
			ToolCalls: []*ToolCall{{Name: "manage_subagents", Args: json.RawMessage(`{"Action":"kill","ConversationIds":["` + sub1 + `"]}`)}}},
		{Seq: 4, Index: idx(3), Type: "GENERIC", Status: "DONE", CreatedAt: now.Add(-1 * time.Minute).Format(time.RFC3339), Content: "Killed"},
	}, nil, now)
	if len(killed.Subagents) != 1 || killed.Subagents[0].Running {
		t.Fatalf("killed subagent still running: %+v", killed.Subagents)
	}

	// Running subagent silent for >20m is marked not running.
	stale := Extract(parent, []Step{
		{Seq: 1, Index: idx(0), Type: "PLANNER_RESPONSE", CreatedAt: now.Add(-25 * time.Minute).Format(time.RFC3339),
			ToolCalls: []*ToolCall{{Name: "invoke_subagent", Args: json.RawMessage(`{"Role":"Stale"}`)}}},
		{Seq: 2, Index: idx(1), Type: "GENERIC", Status: "DONE", CreatedAt: now.Add(-25 * time.Minute).Format(time.RFC3339), Content: sub1},
	}, nil, now)
	if len(stale.Subagents) != 1 || stale.Subagents[0].Running {
		t.Fatalf("stale subagent still running: %+v", stale.Subagents)
	}
}

func TestSplitID(t *testing.T) {
	p, sub, ok := SplitID("agy-w1-p2@22222222-2222-4222-8222-222222222222")
	if !ok || p != "agy-w1-p2" || sub != "22222222-2222-4222-8222-222222222222" {
		t.Fatalf("SplitID valid = (%q, %q, %v)", p, sub, ok)
	}
	if _, _, ok := SplitID("11111111-1111-4111-8111-111111111111@agent-abc"); ok {
		t.Fatal("non-UUID Claude subagent ID must not match AGY SplitID")
	}
	if _, _, ok := SplitID("@22222222-2222-4222-8222-222222222222"); ok {
		t.Fatal("empty parent must fail SplitID")
	}
}
