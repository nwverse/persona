package entrysources

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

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
	if ParseRecallScene("future").IsOk() || ParseRecallMode("future") != RecallLegacy() || ParseRecallMode("shadow") != RecallShadow() || ParseRecallMode("on") != RecallUnified() {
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
	t.Setenv(EnvRecallPort, "shadow")
	port := NewRecallPort(nil, nil, func(context.Context, RecallRequest, RecallSources) (RecallSelection, error) {
		return NewRecallSelection([]proto.AssistantEntry{{ID: "legacy-a", Text: "alpha"}}, []string{"legacy-a"}, 5,
			[]proto.AssistantEntry{{ID: "unified-a", Text: "beta"}}, nil, 7, nil), nil
	}, func(format string, args ...any) { logs = append(logs, format) })
	result, failure := outcome.Unpack(port.Recall(t.Context(), request.WithSources(sources)))
	if failure != nil || !slices.Equal(memoryapp.EntryIDs(result.Entries()), []string{"legacy-a"}) ||
		!slices.Equal(result.Trace().LegacyIDs(), []string{"legacy-a"}) || !slices.Equal(result.Trace().UnifiedIDs(), []string{"unified-a"}) ||
		result.Trace().Mode() != RecallShadow() || result.Trace().Scene() != RecallSceneMain() || !result.Trace().Changed() || len(logs) != 1 {
		t.Fatalf("shadow result = %+v, failure=%v, logs=%v", result, failure, logs)
	}
	t.Setenv(EnvRecallPort, "unified")
	result, failure = outcome.Unpack(port.Recall(t.Context(), request.WithSources(sources)))
	if failure != nil || !slices.Equal(memoryapp.EntryIDs(result.Entries()), []string{"unified-a"}) || result.Trace().Mode() != RecallUnified() {
		t.Fatalf("unified result = %+v, failure=%v", result, failure)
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
	t.Setenv(EnvRecallPort, "")
	port := NewRecallPort(
		func(context.Context, RecallRequest) ([]proto.AssistantEntry, error) {
			return []proto.AssistantEntry{{ID: "legacy-a"}}, ledgerErr
		},
		func(context.Context, RecallRequest) (RecallSources, error) {
			return RecallSources{}, extErr
		},
		func(context.Context, RecallRequest, RecallSources) (RecallSelection, error) {
			return NewRecallSelection([]proto.AssistantEntry{{ID: "legacy-a"}}, nil, 1, nil, nil, 0, nil), nil
		}, nil)
	result, failure := outcome.Unpack(port.Recall(t.Context(), request))
	if failure != nil || !errors.Is(result.ProviderError(), ledgerErr) || !errors.Is(result.ProviderError(), extErr) || !result.Trace().ProviderError() {
		t.Fatalf("provider errors = %v, trace=%+v, failure=%v", result.ProviderError(), result.Trace(), failure)
	}
	if _, failure := outcome.Unpack(NewRecallPort(nil, nil, nil, nil).Recall(t.Context(), request)); failure == nil {
		t.Fatal("missing selector was accepted")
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
		port := NewRecallPort(nil, nil, func(_ context.Context, got RecallRequest, sources RecallSources) (RecallSelection, error) {
			called = true
			if got.Scene() != scene || len(sources.Ledger()) != 0 || len(sources.Extension()) != 0 {
				t.Fatalf("scene request = %v, sources = %+v", got.Scene().Name(), sources)
			}
			row := proto.AssistantEntry{ID: proto.AssistantEntryID(scene.Name())}
			return NewRecallSelection([]proto.AssistantEntry{row}, nil, len(row.ID), []proto.AssistantEntry{row}, nil, len(row.ID), nil), nil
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
	port := NewRecallPort(nil, nil, func(context.Context, RecallRequest, RecallSources) (RecallSelection, error) {
		return NewRecallSelection(nil, nil, 0, nil, nil, 0, nil), nil
	}, nil)
	result, failure := outcome.Unpack(port.Recall(t.Context(), request.WithSources(NewRecallSources(nil, nil, false, 0, nil).WithAgentNotes(notes))))
	if failure != nil || len(result.AgentNotes().Full()) != 1 || result.AgentNotes().Full()[0].Path != "projects/app/agent-notes.md" {
		t.Fatalf("worker notes = %+v, failure=%v", result.AgentNotes(), failure)
	}
	if got := result.AgentNotes().Append("prompt", "en"); !strings.Contains(got, "Run checks.") {
		t.Fatalf("rendered notes = %q", got)
	}
}
