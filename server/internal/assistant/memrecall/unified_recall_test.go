package memrecall_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
)

type fakeRecallCaller struct {
	mu     sync.Mutex
	calls  []wire.MemoryRecallParams
	handle func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error)
}

func (f *fakeRecallCaller) MemoryRecall(ctx context.Context, provider string, params wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, params)
	h := f.handle
	f.mu.Unlock()
	if h != nil {
		return h(ctx, provider, params)
	}
	return wire.MemoryRecallResult{Items: []wire.MemoryRecallItem{}}, nil
}

func (f *fakeRecallCaller) snapshot() []wire.MemoryRecallParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]wire.MemoryRecallParams(nil), f.calls...)
}

func TestMemoryRecallEnabledSwitch(t *testing.T) {
	if memrecall.MemoryRecallEnabled(nil) {
		t.Fatal("nil getenv must keep memory.recall off")
	}
	cases := []struct {
		raw  string
		want bool
	}{
		{"", false},
		{"0", false},
		{"false", false},
		{"off", false},
		{"no", false},
		{"1", true},
		{"true", true},
		{"ON", true},
		{" yes ", true},
	}
	for _, tc := range cases {
		got := memrecall.MemoryRecallEnabled(func(k string) string {
			if k == memrecall.EnvMemoryRecall {
				return tc.raw
			}
			return ""
		})
		if got != tc.want {
			t.Errorf("MemoryRecallEnabled(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestIsOwnerPrivateSpaceStrictDefaults(t *testing.T) {
	cases := []struct {
		name string
		in   memrecall.SpaceOwnership
		want bool
	}{
		{name: "zero value defaults false", in: memrecall.SpaceOwnership{}, want: false},
		{name: "owner main personal space", in: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true, Space: "", Domain: "general"}, want: true},
		{name: "owner main empty domain", in: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true, Space: "", Domain: ""}, want: true},
		{name: "owner explicit life space", in: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true, Space: "life", Domain: "life"}, want: true},
		{name: "named work space is false", in: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true, Space: "team-alpha", Domain: "work"}, want: false},
		{name: "named space unknown domain is false", in: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true, Space: "shared-room", Domain: ""}, want: false},
		{name: "unknown space fails closed", in: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: false, Space: "", Domain: "general"}, want: false},
		{name: "guest session is false", in: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true, Guest: true}, want: false},
		{name: "visitor session is false", in: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true, Visitor: true}, want: false},
		{name: "background session is false", in: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true, Background: true}, want: false},
		{name: "outward session is false", in: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true, Outward: true}, want: false},
		{name: "cross space is false", in: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true, CrossSpace: true}, want: false},
		{name: "non-owner device is false", in: memrecall.SpaceOwnership{OwnerPersonal: false, SpaceKnown: true}, want: false},
		{name: "health space is false", in: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true, Space: "health", Domain: "health"}, want: false},
		{name: "work domain on empty space is false", in: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true, Space: "", Domain: "work"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := memrecall.IsOwnerPrivateSpace(tc.in); got != tc.want {
				t.Fatalf("IsOwnerPrivateSpace(%+v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestUnifiedRecallPassesThroughAllTaskTypesWithoutAllowlist(t *testing.T) {
	cases := []struct {
		name     string
		query    string
		explicit wire.MemoryRecallTaskType
		domain   string
		want     wire.MemoryRecallTaskType
	}{
		{name: "incident debug", query: "Investigate panic and timeout regression in worker pool", want: memrecall.TaskTypeIncidentDebug},
		{name: "solution design", query: "Draft an architecture proposal and wire schema contract", want: memrecall.TaskTypeSolutionDesign},
		{name: "build and ship", query: "Implement the retry middleware and open a PR to release it", want: memrecall.TaskTypeBuildAndShip},
		{name: "problem discovery", query: "Profile and benchmark memory allocation in the cache layer", want: memrecall.TaskTypeProblemDiscovery},
		{name: "cross party coord", query: "Coordinate handoff and align with the partner stakeholder team", want: memrecall.TaskTypeCrossPartyCoord},
		{name: "review and retro", query: "Write the postmortem lessons learned after yesterday's rollout", want: memrecall.TaskTypeReviewAndRetro},
		{name: "personal affair", query: "Organize flight and hotel itinerary for next month", domain: "life", want: memrecall.TaskTypePersonalAffair},
		{name: "open deliberation", query: "What are the pros and cons of remote-first hiring culture?", want: memrecall.TaskTypeOpenDeliberation},
		{name: "custom explicit type", query: "Compare vendor options", explicit: "vendor_evaluation", want: "vendor_evaluation"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caller := &fakeRecallCaller{}
			ledger := memrecall.NewTurnRecallLedger(16)
			domain := tc.domain
			if domain == "" {
				domain = "work"
			}
			out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, memrecall.NewTurnDedup(), memrecall.UnifiedRecallInput{
				Enabled:   true,
				SessionID: wire.MemoryBriefSessionID("sess-" + tc.name),
				Query:     tc.query,
				TaskType:  tc.explicit,
				Ownership: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true, Space: "team-a", Domain: domain},
			}, nil, nil)
			if !out.Called {
				t.Fatalf("case %d: expected memory.recall call for task_type %q", i, tc.want)
			}
			calls := caller.snapshot()
			if len(calls) != 1 || calls[0].TaskType != tc.want {
				t.Fatalf("forwarded task_type = %+v, want %q", calls, tc.want)
			}
		})
	}
}

func TestUnifiedRecallTurnOpenPhaseShiftAndLegacyFallback(t *testing.T) {
	t.Run("disabled switch makes zero calls", func(t *testing.T) {
		caller := &fakeRecallCaller{}
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), memrecall.UnifiedRecallInput{
			Enabled:   false,
			SessionID: "sess-off",
			Query:     "Debug failing unit test",
			Ownership: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true},
		}, nil, nil)
		if out.Called || !out.FallbackLegacy || len(caller.snapshot()) != 0 {
			t.Fatalf("disabled switch called extension: out=%+v calls=%d", out, len(caller.snapshot()))
		}
	})

	t.Run("turn_open then steady skip then phase_shift with exclude_ids", func(t *testing.T) {
		caller := &fakeRecallCaller{}
		caller.handle = func(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			if p.Trigger == wire.MemoryRecallTriggerTurnOpen {
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "item-1", Text: "Verify read-only facts before editing.", Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
					},
					TotalBytes: 40,
				}, nil
			}
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "item-2", Text: "Keep schema additive for rolling upgrades.", Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
				},
				TotalBytes: 44,
			}, nil
		}
		ledger := memrecall.NewTurnRecallLedger(8)
		own := memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true}

		out1 := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, memrecall.NewTurnDedup(), memrecall.UnifiedRecallInput{
			Enabled: true, SessionID: "sess-flow", Query: "Debug a crash in the worker", Ownership: own,
		}, nil, nil)
		if out1.Trigger != wire.MemoryRecallTriggerTurnOpen || len(out1.Lines) != 1 {
			t.Fatalf("turn 1 unexpected outcome: %+v", out1)
		}

		// Same phase skips redundant recall RPC.
		out2 := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, memrecall.NewTurnDedup(), memrecall.UnifiedRecallInput{
			Enabled: true, SessionID: "sess-flow", Query: "Still debugging the same crash error", Ownership: own,
		}, nil, nil)
		if out2.Called {
			t.Fatalf("steady phase should not issue redundant recall: %+v", out2)
		}

		// Phase shift fires with max_bytes=600 and previous item-1 in exclude_ids.
		out3 := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, memrecall.NewTurnDedup(), memrecall.UnifiedRecallInput{
			Enabled: true, SessionID: "sess-flow", Query: "Now design the architecture proposal and schema", Ownership: own,
		}, nil, nil)
		if !out3.Called || out3.Trigger != wire.MemoryRecallTriggerPhaseShift || len(out3.Lines) != 1 {
			t.Fatalf("phase_shift unexpected outcome: %+v", out3)
		}
		calls := caller.snapshot()
		if len(calls) != 2 {
			t.Fatalf("calls = %d, want 2", len(calls))
		}
		if calls[0].MaxBytes != memrecall.UnifiedRecallTurnOpenMaxBytes || !calls[0].IsOwnerPrivateSpace {
			t.Fatalf("turn_open params wrong: %+v", calls[0])
		}
		if calls[1].MaxBytes != memrecall.UnifiedRecallPhaseShiftMaxBytes || len(calls[1].ExcludeIds) != 1 || calls[1].ExcludeIds[0] != "item-1" {
			t.Fatalf("phase_shift params wrong: %+v", calls[1])
		}
	})

	t.Run("legacy undeclared extension falls back cleanly", func(t *testing.T) {
		errUndeclared := errors.New("method_undeclared")
		caller := &fakeRecallCaller{
			handle: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{}, errUndeclared
			},
		}
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), memrecall.UnifiedRecallInput{
			Enabled:   true,
			SessionID: "sess-legacy",
			Query:     "Discuss roadmap trade-offs",
			Ownership: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true},
		}, func(err error) bool { return errors.Is(err, errUndeclared) }, nil)
		if !out.FallbackLegacy || len(out.Lines) != 0 {
			t.Fatalf("legacy fallback failed: %+v", out)
		}
	})

	t.Run("timeout fails open without stalling", func(t *testing.T) {
		caller := &fakeRecallCaller{
			handle: func(ctx context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				<-ctx.Done()
				return wire.MemoryRecallResult{}, ctx.Err()
			},
		}
		start := time.Now()
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), memrecall.UnifiedRecallInput{
			Enabled:   true,
			SessionID: "sess-timeout",
			Query:     "Design a new protocol contract",
			Ownership: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true},
			Timeout:   25 * time.Millisecond,
		}, nil, nil)
		if !out.Degraded || len(out.Lines) != 0 {
			t.Fatalf("timeout did not fail open: %+v", out)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("timeout blocked for %s", elapsed)
		}
	})
}

func TestUnifiedRecallDedupsStandingAndFiltersNonPrivateItems(t *testing.T) {
	caller := &fakeRecallCaller{
		handle: func(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			if p.IsOwnerPrivateSpace {
				t.Fatalf("work space must pass is_owner_private_space=false")
			}
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "standing-1", Text: "Always check status.", Status: wire.MemoryRecallItemStatusActive, Standing: true, Kind: wire.MemoryRecallKindRuleScoped},
					{ID: "dup-1", Text: "Already injected standing rule.", Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindRuleScoped},
					{ID: "life-1", Text: "Personal family note.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainLife, Kind: wire.MemoryRecallKindPersonProfile},
					{ID: "health-1", Text: "Medical note.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainHealth, Kind: wire.MemoryRecallKindEntityFact},
					{ID: "work-1", Text: "Run targeted tests on remote CI.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork, Kind: wire.MemoryRecallKindWorkflowCard},
					{ID: "oversize-1", Text: strings.Repeat("x", 300), Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork, Kind: wire.MemoryRecallKindWorkflowCard},
				},
				TotalBytes: 400,
			}, nil
		},
	}
	dedup := memrecall.NewTurnDedup()
	dedup.Add("memory-extension:dup-1", "already injected standing rule.")
	out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), dedup, memrecall.UnifiedRecallInput{
		Enabled:   true,
		SessionID: "sess-filter",
		Query:     "Coordinate build rollout in team space",
		Ownership: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true, Space: "team-ops", Domain: "work"},
		MaxBytes:  128,
	}, nil, nil)
	if len(out.Lines) != 1 || out.Lines[0] != "Run targeted tests on remote CI." {
		t.Fatalf("unexpected filtered lines: %+v", out.Lines)
	}
}
