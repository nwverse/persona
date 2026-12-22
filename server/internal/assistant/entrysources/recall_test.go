package entrysources

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRecallSceneModeAndFailureClosed(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want RecallScene
	}{{"main", RecallSceneMain()}, {"leader_context", RecallSceneLeader()}, {"task", RecallSceneTask()}, {"worker_handoff", RecallSceneWorker()}, {"inbox_helper", RecallSceneInbox()}} {
		got, failure := outcome.Unpack(ParseRecallScene(tc.raw))
		if failure != nil || got != tc.want {
			t.Fatalf("scene %q = %v, %v", tc.raw, got, failure)
		}
	}
	if ParseRecallScene("future").IsOk() || RecallModeFromEnvironment(func(string) string { return "" }) != RecallLegacy() || ParseRecallMode("future") != RecallLegacy() || ParseRecallMode("shadow") != RecallShadow() || ParseRecallMode("on") != RecallUnified() {
		t.Fatal("scene or mode failed closed")
	}
	if SceneFor(memoryapp.RoleInbox, "background", false) != RecallSceneInbox() ||
		SceneFor(memoryapp.RoleStanding, "leader", false) != RecallSceneLeader() ||
		SceneFor(memoryapp.RoleStanding, "worker", true) != RecallSceneTask() ||
		SceneFor(memoryapp.RoleHandOff, "worker", false) != RecallSceneWorker() ||
		SceneFor(memoryapp.RoleStanding, "future", false).valid() {
		t.Fatal("scene mapping was not closed")
	}
	assembly := memoryapp.NewAssembly(memoryapp.Scene{}, memoryapp.RoleRecall, "qa")
	if _, failure := outcome.Unpack(NewRecallRequest(RecallScene{}, assembly, proto.AssistantEntriesParams{}, true)); failure == nil {
		t.Fatal("zero scene was accepted")
	}
	port := NewRecallPort(nil, nil, nil, func(context.Context, RecallRequest, RecallSources) RecallResult {
		t.Fatal("invalid scene reached the selector")
		return RecallResult{}
	}, nil)
	if port.Recall(t.Context(), RecallRequest{}).IsOk() {
		t.Fatal("port accepted a zero-valued request")
	}
}

func TestRecallPortCopiesSourcesAndComparesShadow(t *testing.T) {
	entries := []proto.AssistantEntry{{ID: "ledger-a", Text: "alpha"}}
	sources := NewRecallSources(entries, nil, true, 128, []string{"legacy"})
	entries[0].Text = "changed"
	if sources.Ledger()[0].Text != "alpha" || sources.ExtensionBytes() != 128 || !slices.Equal(sources.ExtensionNames(), []string{"legacy"}) {
		t.Fatal("source snapshot was not detached")
	}
	assembly := memoryapp.NewAssembly(memoryapp.Scene{}, memoryapp.RoleRecall, "qa")
	request, failure := outcome.Unpack(NewRecallRequest(RecallSceneMain(), assembly, proto.AssistantEntriesParams{}, true))
	if failure != nil {
		t.Fatal(failure)
	}
	var logs []string
	legacy := NewRecallResult([]proto.AssistantEntry{{ID: "legacy-a", Text: "alpha"}}, []string{"legacy-a"})
	port := NewRecallPort(nil, nil, nil, func(context.Context, RecallRequest, RecallSources) RecallResult {
		return NewRecallResult([]proto.AssistantEntry{{ID: "unified-a", Text: "beta"}}, nil)
	}, func(format string, args ...any) { logs = append(logs, format) })
	request = request.WithSources(sources)
	result, failure := outcome.Unpack(port.Recall(t.Context(), request.WithShadowResult(legacy)))
	if failure != nil || !slices.Equal(memoryapp.EntryIDs(result.Entries()), []string{"legacy-a"}) ||
		!slices.Equal(result.Trace().LegacyIDs(), []string{"legacy-a"}) || !slices.Equal(result.Trace().UnifiedIDs(), []string{"unified-a"}) ||
		result.Trace().LegacyBytes() != 5 || result.Trace().UnifiedBytes() != 4 || !slices.Equal(result.SensitiveIDs(), []string{"legacy-a"}) ||
		result.Trace().Mode() != RecallShadow() || result.Trace().Scene() != RecallSceneMain() || !result.Trace().Changed() || len(logs) != 1 {
		t.Fatalf("shadow result = %+v, failure=%v, logs=%v", result, failure, logs)
	}
	result, failure = outcome.Unpack(port.Recall(t.Context(), request))
	if failure != nil || !slices.Equal(memoryapp.EntryIDs(result.Entries()), []string{"unified-a"}) || result.Trace().Mode() != RecallUnified() {
		t.Fatalf("unified result = %+v, failure=%v", result, failure)
	}
}

func TestRecallTraceComparesTextAndSensitivity(t *testing.T) {
	legacyRows := []proto.AssistantEntry{{ID: "rule", Text: "first"}}
	legacy := NewRecallResult(legacyRows, nil)
	for _, candidate := range []RecallResult{
		NewRecallResult([]proto.AssistantEntry{{ID: "rule", Text: "other"}}, nil),
		NewRecallResult(legacyRows, []string{"rule"}),
	} {
		trace := newRecallTrace(RecallSceneMain(), &legacy, candidate, false)
		if !trace.Changed() || trace.LegacyBytes() != trace.UnifiedBytes() || !slices.Equal(trace.LegacyIDs(), trace.UnifiedIDs()) {
			t.Fatalf("shadow missed a difference with the same ids and size: %+v", trace)
		}
	}
}

func TestRecallPortPreservesLegacyProviderErrorsAndRejectsMissingSelector(t *testing.T) {
	ledgerErr := errors.New("ledger unavailable")
	extErr := errors.New("extension unavailable")
	assembly := memoryapp.NewAssembly(memoryapp.Scene{}, memoryapp.RoleRecall, "qa")
	request, failure := outcome.Unpack(NewRecallRequest(RecallSceneMain(), assembly, proto.AssistantEntriesParams{}, true))
	if failure != nil {
		t.Fatal(failure)
	}
	port := NewRecallPort(
		func(context.Context, proto.AssistantEntriesParams, bool) ([]proto.AssistantEntry, error) {
			return []proto.AssistantEntry{{ID: "legacy-a"}}, ledgerErr
		},
		func(context.Context, RecallRequest) (RecallSources, error) {
			return RecallSources{}, extErr
		},
		nil,
		func(_ context.Context, _ RecallRequest, sources RecallSources) RecallResult {
			return NewRecallResult(sources.Ledger(), nil)
		}, nil)
	result, failure := outcome.Unpack(port.Recall(t.Context(), request))
	if failure != nil || !errors.Is(result.ProviderError(), ledgerErr) || !errors.Is(result.ProviderError(), extErr) || !result.Trace().ProviderError() || !slices.Equal(memoryapp.EntryIDs(result.Entries()), []string{"legacy-a"}) {
		t.Fatalf("provider errors = %v, trace=%+v, failure=%v", result.ProviderError(), result.Trace(), failure)
	}
	if _, failure := outcome.Unpack(NewRecallPort(nil, nil, nil, nil, nil).Recall(t.Context(), request)); failure == nil {
		t.Fatal("missing selector was accepted")
	}
}

func TestRecallPortRejectsStaleExtensionBatches(t *testing.T) {
	extension, ok, _ := memoryapp.FromWire(wire.MemoryEntry{ID: "cached", Text: "cached rule", Status: "active"})
	if !ok {
		t.Fatal("invalid extension fixture")
	}
	ledger := []proto.AssistantEntry{{ID: "ledger", Text: "ledger rule"}}
	assembly := memoryapp.NewAssembly(memoryapp.Scene{}, memoryapp.RoleRecall, "qa")
	request, failure := outcome.Unpack(NewRecallRequest(RecallSceneMain(), assembly, proto.AssistantEntriesParams{}, true))
	if failure != nil {
		t.Fatal(failure)
	}
	const generation = 7
	for _, tc := range []struct {
		name    string
		current uint64
		stamped bool
		keep    bool
	}{
		{"current", generation, true, true},
		{"stale", generation + 1, true, false},
		{"legacy provider", generation + 1, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := NewRecallSources(ledger, []memoryapp.Entry{extension}, true, 128, []string{"memory"})
			if tc.stamped {
				snapshot = snapshot.WithExtensionGeneration(generation)
			}
			port := NewRecallPort(
				func(context.Context, proto.AssistantEntriesParams, bool) ([]proto.AssistantEntry, error) {
					return ledger, nil
				},
				func(context.Context, RecallRequest) (RecallSources, error) { return snapshot, nil },
				func() uint64 { return tc.current },
				func(_ context.Context, _ RecallRequest, sources RecallSources) RecallResult {
					if !tc.keep && (sources.ExtensionTagged() || sources.ExtensionBytes() != 0 || len(sources.ExtensionNames()) != 0) {
						t.Fatalf("stale batch metadata was retained: %+v", sources)
					}
					selected := sources.Ledger()
					for _, entry := range sources.Extension() {
						selected = append(selected, entry.Assistant("English"))
					}
					return NewRecallResult(selected, nil)
				}, nil)
			want := []string{"ledger"}
			if tc.keep {
				want = append(want, memoryapp.ExtensionEntryIDPrefix+"cached")
			}
			for _, req := range []RecallRequest{request, request.WithSources(snapshot)} {
				result, failure := outcome.Unpack(port.Recall(t.Context(), req))
				if got := memoryapp.EntryIDs(result.Entries()); failure != nil || !slices.Equal(got, want) {
					t.Fatalf("recall entries = %v, failure = %v, want %v", got, failure, want)
				}
				shadow, failure := outcome.Unpack(port.Recall(t.Context(), req.WithShadowResult(NewRecallResult(ledger, nil))))
				if got := shadow.Trace().UnifiedIDs(); failure != nil || !slices.Equal(got, want) {
					t.Fatalf("shadow candidates = %v, failure = %v, want %v", got, failure, want)
				}
			}
		})
	}
}

func TestRecallPortUsesEverySceneWithoutChangingSourceSnapshots(t *testing.T) {
	assembly := memoryapp.NewAssembly(memoryapp.Scene{}, memoryapp.RoleRecall, "qa")
	for _, scene := range []RecallScene{RecallSceneMain(), RecallSceneLeader(), RecallSceneTask(), RecallSceneWorker(), RecallSceneInbox()} {
		request, failure := outcome.Unpack(NewRecallRequest(scene, assembly, proto.AssistantEntriesParams{}, true))
		if failure != nil {
			t.Fatal(failure)
		}
		called := false
		port := NewRecallPort(nil, nil, nil, func(_ context.Context, got RecallRequest, sources RecallSources) RecallResult {
			called = true
			if got.Scene() != scene || len(sources.Ledger()) != 0 || len(sources.Extension()) != 0 {
				t.Fatalf("scene request = %v, sources = %+v", got.Scene().Name(), sources)
			}
			row := proto.AssistantEntry{ID: proto.AssistantEntryID(scene.Name())}
			return NewRecallResult([]proto.AssistantEntry{row}, nil)
		}, nil)
		result, failure := outcome.Unpack(port.Recall(t.Context(), request.WithSources(RecallSources{})))
		if failure != nil || !called || len(result.Entries()) != 1 || result.Trace().Scene() != scene {
			t.Fatalf("scene %q result = %+v, failure=%v, called=%t", scene.Name(), result, failure, called)
		}
	}
}

func TestRecallPortCarriesPublishedWorkerNotesWithOneSnapshot(t *testing.T) {
	assembly := memoryapp.NewAssembly(memoryapp.Scene{}, memoryapp.RoleHandOff, "build")
	request, failure := outcome.Unpack(NewRecallRequest(RecallSceneWorker(), assembly, proto.AssistantEntriesParams{}, false))
	if failure != nil {
		t.Fatal(failure)
	}
	notes := NewRecallAgentNotes([]prompts.AgentNote{{Path: "projects/app/agent-notes.md", Title: "App", Text: "Run checks."}}, nil, 0)
	const generation = 1
	port := NewRecallPort(nil, nil, func() uint64 { return generation + 1 }, func(context.Context, RecallRequest, RecallSources) RecallResult {
		return NewRecallResult(nil, nil)
	}, nil)
	snapshot := NewRecallSources(nil, nil, false, 0, nil).WithExtensionGeneration(generation).WithAgentNotes(notes)
	result, failure := outcome.Unpack(port.Recall(t.Context(), request.WithSources(snapshot)))
	if failure != nil || len(result.AgentNotes().Full()) != 1 || result.AgentNotes().Full()[0].Path != "projects/app/agent-notes.md" {
		t.Fatalf("worker notes = %+v, failure=%v", result.AgentNotes(), failure)
	}
	if got := result.AgentNotes().Append("prompt", "en"); !strings.Contains(got, "Run checks.") {
		t.Fatalf("rendered notes = %q", got)
	}
}
