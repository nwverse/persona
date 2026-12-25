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
	ownerPrivate := memrecall.NewSpaceOwnership("", "general").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	cases := []struct {
		name string
		in   memrecall.SpaceOwnership
		want bool
	}{
		{name: "zero value defaults false", in: memrecall.SpaceOwnership{}, want: false},
		{name: "owner main personal space", in: ownerPrivate, want: true},
		{name: "owner main empty domain", in: memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main"), want: true},
		{name: "owner explicit life space", in: memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true), want: true},
		{name: "owner life space supervisor", in: memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader"), want: true},
		{name: "unclassified non-main space defaults false", in: memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true), want: false},
		{name: "direction leader outside life is false", in: memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader"), want: false},
		{name: "task worker is false", in: memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("worker"), want: false},
		{name: "work-scoped main session is false", in: ownerPrivate.WithWorkScope(true), want: false},
		{name: "named work space is false", in: memrecall.NewSpaceOwnership("team-alpha", "work").WithOwnerPersonal(true).WithSpaceKnown(true), want: false},
		{name: "named workspace alias domain is false", in: memrecall.NewSpaceOwnership("team-alpha", "workspace").WithOwnerPersonal(true).WithSpaceKnown(true), want: false},
		{name: "named space unknown domain is false", in: memrecall.NewSpaceOwnership("shared-room", "").WithOwnerPersonal(true).WithSpaceKnown(true), want: false},
		{name: "unknown space fails closed", in: memrecall.NewSpaceOwnership("", "general").WithOwnerPersonal(true).WithSpaceKnown(false).WithRole("main"), want: false},
		{name: "unknown named space fails closed", in: memrecall.NewSpaceOwnership("unregistered", "").WithOwnerPersonal(true).WithSpaceKnown(false), want: false},
		{name: "guest session is false", in: ownerPrivate.WithGuest(true), want: false},
		{name: "visitor session is false", in: ownerPrivate.WithVisitor(true), want: false},
		{name: "background session is false", in: ownerPrivate.WithBackground(true), want: false},
		{name: "outward session is false", in: ownerPrivate.WithOutward(true), want: false},
		{name: "cross space is false", in: ownerPrivate.WithCrossSpace(true), want: false},
		{name: "non-owner device is false", in: memrecall.NewSpaceOwnership("", "general").WithOwnerPersonal(false).WithSpaceKnown(true).WithRole("main"), want: false},
		{name: "health space is false", in: memrecall.NewSpaceOwnership("health", "health").WithOwnerPersonal(true).WithSpaceKnown(true), want: false},
		{name: "work domain on empty space is false", in: memrecall.NewSpaceOwnership("", "work").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main"), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := memrecall.IsOwnerPrivateSpace(tc.in); got != tc.want {
				t.Fatalf("IsOwnerPrivateSpace(%+v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestUnifiedRecallExplicitWorkDomainAndUnknownSpaceGuard(t *testing.T) {
	cases := []struct {
		name        string
		own         memrecall.SpaceOwnership
		projects    []string
		wantDomain  wire.MemoryBriefDomain
		wantPrivate bool
	}{
		{
			name:        "named workspace explicit work domain",
			own:         memrecall.NewSpaceOwnership("workspace-alpha", "work").WithOwnerPersonal(true).WithSpaceKnown(true),
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "named workspace empty domain still passes explicit work",
			own:         memrecall.NewSpaceOwnership("workspace-beta", "").WithOwnerPersonal(true).WithSpaceKnown(true),
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "named workspace general domain normalized to explicit work",
			own:         memrecall.NewSpaceOwnership("workspace-gamma", "general").WithOwnerPersonal(true).WithSpaceKnown(true),
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "project direction leader without space passes explicit work",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader"),
			projects:    []string{"platform-core"},
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "project direction leader without bound project passes explicit work",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader"),
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "task worker passes explicit work",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("worker"),
			projects:    []string{"release-pipeline"},
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "project-bound session passes explicit work",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main"),
			projects:    []string{"service-mesh"},
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "unknown space never guesses is_owner_private_space true",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(false).WithRole("main"),
			wantDomain:  wire.MemoryBriefDomainGeneral,
			wantPrivate: false,
		},
		{
			name:        "unclassified non-main session never guesses is_owner_private_space true",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true),
			wantDomain:  wire.MemoryBriefDomainGeneral,
			wantPrivate: false,
		},
		{
			name:        "verified owner main personal space passes general and private true",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main"),
			wantDomain:  wire.MemoryBriefDomainGeneral,
			wantPrivate: true,
		},
		{
			name:        "verified owner life space passes life and private true",
			own:         memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true),
			wantDomain:  wire.MemoryBriefDomainLife,
			wantPrivate: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caller := &fakeRecallCaller{}
			in := memrecall.NewUnifiedRecallInput(true, wire.MemoryBriefSessionID("sess-"+tc.name), "Review deployment checklist and trade-offs", tc.own).
				WithProjects(tc.projects)
			out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
			if !out.Called() {
				t.Fatalf("expected memory.recall call")
			}
			calls := caller.snapshot()
			if len(calls) != 1 {
				t.Fatalf("calls = %d, want 1", len(calls))
			}
			if calls[0].Domain != tc.wantDomain || calls[0].IsOwnerPrivateSpace != tc.wantPrivate {
				t.Fatalf("wire params = (domain=%q, is_owner_private_space=%v), want (%q, %v)",
					calls[0].Domain, calls[0].IsOwnerPrivateSpace, tc.wantDomain, tc.wantPrivate)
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
			own := memrecall.NewSpaceOwnership("team-a", domain).WithOwnerPersonal(true).WithSpaceKnown(true)
			in := memrecall.NewUnifiedRecallInput(true, wire.MemoryBriefSessionID("sess-"+tc.name), tc.query, own).
				WithTaskType(tc.explicit)
			out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, memrecall.NewTurnDedup(), in, nil, nil)
			if !out.Called() {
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
	ownerPrivate := memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")

	t.Run("disabled switch makes zero calls", func(t *testing.T) {
		caller := &fakeRecallCaller{}
		in := memrecall.NewUnifiedRecallInput(false, "sess-off", "Debug failing unit test", ownerPrivate)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
		if out.Called() || !out.FallbackLegacy() || len(caller.snapshot()) != 0 {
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

		out1 := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, memrecall.NewTurnDedup(),
			memrecall.NewUnifiedRecallInput(true, "sess-flow", "Debug a crash in the worker", ownerPrivate), nil, nil)
		if out1.Trigger() != wire.MemoryRecallTriggerTurnOpen || len(out1.Lines()) != 1 {
			t.Fatalf("turn 1 unexpected outcome: %+v", out1)
		}

		// Same phase skips redundant recall RPC.
		out2 := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, memrecall.NewTurnDedup(),
			memrecall.NewUnifiedRecallInput(true, "sess-flow", "Still debugging the same crash error", ownerPrivate), nil, nil)
		if out2.Called() {
			t.Fatalf("steady phase should not issue redundant recall: %+v", out2)
		}

		// Phase shift fires with max_bytes=600 and previous item-1 in exclude_ids.
		out3 := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, memrecall.NewTurnDedup(),
			memrecall.NewUnifiedRecallInput(true, "sess-flow", "Now design the architecture proposal and schema", ownerPrivate), nil, nil)
		if !out3.Called() || out3.Trigger() != wire.MemoryRecallTriggerPhaseShift || len(out3.Lines()) != 1 {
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
		in := memrecall.NewUnifiedRecallInput(true, "sess-legacy", "Discuss roadmap trade-offs", ownerPrivate)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in,
			func(err error) bool { return errors.Is(err, errUndeclared) }, nil)
		if !out.FallbackLegacy() || len(out.Lines()) != 0 {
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
		in := memrecall.NewUnifiedRecallInput(true, "sess-timeout", "Design a new protocol contract", ownerPrivate).
			WithTimeout(25 * time.Millisecond)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
		if !out.Degraded() || len(out.Lines()) != 0 {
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
	workOwn := memrecall.NewSpaceOwnership("team-ops", "work").WithOwnerPersonal(true).WithSpaceKnown(true)
	in := memrecall.NewUnifiedRecallInput(true, "sess-filter", "Coordinate build rollout in team space", workOwn).
		WithMaxBytes(128)
	out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), dedup, in, nil, nil)
	if len(out.Lines()) != 1 || out.Lines()[0] != "Run targeted tests on remote CI." {
		t.Fatalf("unexpected filtered lines: %+v", out.Lines())
	}
}
