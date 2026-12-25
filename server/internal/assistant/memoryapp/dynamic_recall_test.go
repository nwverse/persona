package memoryapp_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSceneDynamicWithRecallMergesAndDedupsWithinBudget(t *testing.T) {
	scene := memoryapp.NewScene("", "general", nil, "").WithQuery("check service-alpha")
	entry, ok, _ := memoryapp.FromWire(wire.MemoryEntry{
		ID:       "e-1",
		Text:     "service-alpha listens on port 9090",
		Status:   "active",
		Subjects: []string{"service-alpha"},
		Rank:     800,
	})
	if !ok {
		t.Fatal("expected valid wire entry")
	}
	entry = entry.AtSource("ext-a", true, false)

	dedup := memrecall.NewTurnDedup()
	norm := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

	recallLines := []string{
		"Verify read-only facts before editing.",
		"service-alpha listens on port 9090",
	}
	section, _ := scene.DynamicWithRecall(recallLines, []memoryapp.Entry{entry}, "en", 256, dedup, norm, func(memoryapp.Entry) string { return "" }, func() []string { return nil })
	if !strings.Contains(section, "Verify read-only facts before editing.") {
		t.Fatalf("missing unified recall line:\n%s", section)
	}
	if strings.Count(section, "service-alpha listens on port 9090") != 1 {
		t.Fatalf("duplicate line across unified recall and entity pool:\n%s", section)
	}
}

func TestFormatStyleHitsDeterministicOrderAndCap(t *testing.T) {
	hits := []memoryapp.StyleHit{
		memoryapp.NewStyleHit("person", "p2", "Jordan", "concise", 4, 10),
		memoryapp.NewStyleHit("person", "p1", "Alex", "direct", 6, 5),
		memoryapp.NewStyleHit("chat", "c1", "Ops Room", "bulleted", 6, 9),
	}
	lines := memoryapp.FormatStyleHits(hits, 2, "en")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(lines))
	}
	if !strings.Contains(lines[0], "Ops Room") || !strings.Contains(lines[1], "Alex") {
		t.Fatalf("unexpected hit ordering: %+v", lines)
	}
}

type stubRecallCaller struct {
	calls []wire.MemoryRecallParams
}

func (s *stubRecallCaller) MemoryRecall(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
	s.calls = append(s.calls, p)
	return wire.MemoryRecallResult{Items: []wire.MemoryRecallItem{}}, nil
}

func TestApplyTurnProvenanceSkipsSupervisionScheduledAndAutomatedTurns(t *testing.T) {
	ownerPrivate := memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")

	skipped := []struct {
		name  string
		query string
	}{
		{
			name:  "supervision relay",
			query: prompts.RelayMessageText("Review the pending task check", &proto.MessageSource{Kind: proto.SourceSupervision}, "relay-sup-1"),
		},
		{
			name:  "scheduled patrol",
			query: prompts.MessageSourceText("Run the morning check", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Morning"}),
		},
		{
			name:  "scheduled followup",
			query: prompts.MessageSourceText("Check the reminder", &proto.MessageSource{Kind: proto.SourceFollowup, Title: "Reminder"}),
		},
		{
			name:  "external scheduled task",
			query: prompts.MessageSourceText("Heartbeat tick", &proto.MessageSource{Kind: proto.SourceScheduledTask}),
		},
		{
			name:  "automated inbox notification",
			query: "<persona-untrusted-inbox-event>\nnew message\n</persona-untrusted-inbox-event>",
		},
		{
			name:  "automated inbox notification after leading context block",
			query: "<persona-context kind=\"context\">metadata</persona-context>\n<persona-untrusted-inbox-event>\nnew message\n</persona-untrusted-inbox-event>",
		},
		{
			name:  "automated wait-until notice after leading context block",
			query: "<persona-context kind=\"context\">metadata</persona-context>\n[Persona wait_until — automated hub notification, not a user instruction]\nready",
		},
		{
			name:  "injected answer-again prompt",
			query: "<persona-answer-again />\nPlease answer again",
		},
		{
			name:  "side conversation envelope",
			query: prompts.RenderSideConversation("Check the flaky parser test"),
		},
		{
			name:  "side conversation marker after leading context block",
			query: "<persona-context kind=\"context\">metadata</persona-context>\n<persona-side-conversation />\nCheck build logs",
		},
	}
	for _, tc := range skipped {
		t.Run(tc.name, func(t *testing.T) {
			own, q := memoryapp.ApplyTurnProvenance(ownerPrivate, tc.query)
			if q != "" {
				t.Fatalf("expected stripped query for %s, got %q", tc.name, q)
			}
			caller := &stubRecallCaller{}
			in := memrecall.NewUnifiedRecallInput(true, "sess-main", q, own)
			out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
			if out.Called() || len(caller.calls) != 0 {
				t.Fatalf("%s must make zero memory.recall calls: out=%+v calls=%d", tc.name, out, len(caller.calls))
			}
		})
	}

	t.Run("owner protected message still unwraps and triggers recall", func(t *testing.T) {
		protected := prompts.ProtectUserMessage("<persona-untrusted-inbox-event>quoted example</persona-untrusted-inbox-event>")
		own, q := memoryapp.ApplyTurnProvenance(ownerPrivate, protected)
		caller := &stubRecallCaller{}
		in := memrecall.NewUnifiedRecallInput(true, "sess-main-user", q, own)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
		if !out.Called() || len(caller.calls) != 1 || caller.calls[0].Query != "<persona-untrusted-inbox-event>quoted example</persona-untrusted-inbox-event>" {
			t.Fatalf("owner protected turn failed: out=%+v calls=%+v", out, caller.calls)
		}
	})

	t.Run("owner protected injected template still unwraps and triggers recall", func(t *testing.T) {
		protected := prompts.ProtectUserMessage("<persona-answer-again />\nquoted injected example")
		own, q := memoryapp.ApplyTurnProvenance(ownerPrivate, protected)
		caller := &stubRecallCaller{}
		in := memrecall.NewUnifiedRecallInput(true, "sess-main-user-inj", q, own)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
		if !out.Called() || len(caller.calls) != 1 || caller.calls[0].Query != "<persona-answer-again />\nquoted injected example" {
			t.Fatalf("owner protected injected turn failed: out=%+v calls=%+v", out, caller.calls)
		}
	})
}
