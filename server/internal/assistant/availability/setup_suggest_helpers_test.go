package availability

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestMemoizeConversationBoolDeduplicates(t *testing.T) {
	calls := map[string]int{}
	memo := MemoizeConversationBool(func(conv string) bool {
		calls[conv]++
		return conv == "conv-health"
	})

	for range 5 {
		if !memo("conv-health") {
			t.Fatal("memo(conv-health) = false, want true")
		}
		if memo("conv-main") {
			t.Fatal("memo(conv-main) = true, want false")
		}
	}
	if calls["conv-health"] != 1 || calls["conv-main"] != 1 {
		t.Fatalf("lookup counts = %v, want 1 per distinct conversation", calls)
	}
}

func TestSetupCountPlansDeduplicatesHealthAndAbortsOnCancel(t *testing.T) {
	type syntheticPlan struct {
		conv      string
		dismissed bool
		at        time.Time
		kinds     []string
	}
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	since := now.Add(-7 * 24 * time.Hour)
	inWindow := func(at time.Time) bool { return !at.Before(since) && at.Before(now) }

	plans := []syntheticPlan{
		{conv: "conv-1", at: now.Add(-10 * 24 * time.Hour), kinds: []string{"kind-a"}},
		{conv: "conv-1", at: now.Add(-2 * 24 * time.Hour), kinds: []string{"kind-a"}},
		{conv: "conv-1", at: now.Add(-1 * 24 * time.Hour), kinds: []string{"kind-a"}},
		{conv: "conv-2", at: now.Add(-10 * 24 * time.Hour), kinds: []string{"kind-b"}},
		{conv: "conv-2", at: now.Add(-1 * 24 * time.Hour), kinds: []string{"kind-b"}},
	}

	healthCalls := map[string]int{}
	got := SetupCountPlans(
		context.Background(),
		plans,
		func(p syntheticPlan) []string {
			if p.dismissed {
				return p.kinds
			}
			return nil
		},
		func(p syntheticPlan) (string, time.Time, []string, bool) {
			if p.dismissed {
				return "", time.Time{}, nil, false
			}
			return p.conv, p.at, p.kinds, len(p.kinds) > 0
		},
		func(conv string) bool {
			healthCalls[conv]++
			return conv == "conv-2"
		},
		func(string) bool { return false },
		inWindow,
	)
	if got != 2 {
		t.Fatalf("SetupCountPlans count = %d, want 2", got)
	}
	if healthCalls["conv-1"] != 1 || healthCalls["conv-2"] != 1 {
		t.Fatalf("health lookup counts = %v, want 1 per distinct conversation", healthCalls)
	}

	// Canceled context must stop immediately without scanning remaining plans.
	ctx, cancel := context.WithCancel(context.Background())
	var scanned int
	canceledGot := SetupCountPlans(
		ctx,
		plans,
		func(syntheticPlan) []string { return nil },
		func(p syntheticPlan) (string, time.Time, []string, bool) {
			scanned++
			if scanned == 1 {
				cancel()
			}
			return p.conv, p.at, p.kinds, true
		},
		func(string) bool { return false },
		func(string) bool { return false },
		inWindow,
	)
	if scanned != 1 || canceledGot != 0 {
		t.Fatalf("canceled SetupCountPlans scanned=%d count=%d, want 1 and 0", scanned, canceledGot)
	}
}

func TestSetupCountEventsAbortsOnCancel(t *testing.T) {
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	since := now.Add(-7 * 24 * time.Hour)
	events := []db.WorkEvent{
		{At: now.Add(-time.Hour), Kind: "resumed", Detail: map[string]any{"hand": "wake"}},
		{At: now.Add(-2 * time.Hour), Kind: "review_rework", Detail: map[string]any{"judged_done": true}},
	}
	hands := map[string]string{"wake": "triage_wake"}

	got := SetupCountEvents(context.Background(), events, since, now, hands, "review_rework", "independent_review")
	if got["triage_wake"] != 1 || got["independent_review"] != 1 {
		t.Fatalf("SetupCountEvents = %v, want triage_wake=1 independent_review=1", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	aborted := SetupCountEvents(ctx, events, since, now, hands, "review_rework", "independent_review")
	if len(aborted) != 0 {
		t.Fatalf("SetupCountEvents with canceled ctx = %v, want empty map", aborted)
	}
}
