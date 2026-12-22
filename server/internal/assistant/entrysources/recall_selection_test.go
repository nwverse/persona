package entrysources

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/proto"
)

func fixedRecallLedger() []proto.AssistantEntry {
	return []proto.AssistantEntry{
		{ID: "ledger-general", Text: "shared memory ledger", OriginSpace: "", Scope: proto.AssistantEntryScope{Personal: true}, Status: "active"},
		{ID: "ledger-sensitive", Text: "shared memory finance private", OriginSpace: "other", Category: []string{"finance"}, Scope: proto.AssistantEntryScope{Personal: true}, Status: "active"},
	}
}

func fixedRecallExtension(t *testing.T) []memoryapp.Entry {
	t.Helper()
	rows := []wire.MemoryEntry{
		{ID: "ext-general", Text: "shared memory extension", Status: "active", Standing: true},
		{ID: "ext-fact", Text: "shared memory fact", Status: "active"},
	}
	out := make([]memoryapp.Entry, 0, len(rows))
	for _, row := range rows {
		entry, ok, _ := memoryapp.FromWire(row)
		if !ok {
			t.Fatalf("invalid extension fixture %q", row.ID)
		}
		out = append(out, entry)
	}
	return out
}

func fixedRecallLedgerUse(e proto.AssistantEntry) sceneuse.InfoUse {
	return sceneuse.InfoUse{Known: true, Categories: slices.Clone(e.Category), SourceTrack: e.OriginSpace}
}

func fixedRecallExtensionUse(e proto.AssistantEntry) sceneuse.InfoUse {
	return sceneuse.InfoUse{Known: true, Categories: slices.Clone(e.Category), SourceTrack: e.OriginSpace}
}

func fixedRecallUsage(info sceneuse.InfoUse, scene sceneuse.Scene) sceneuse.UsageRule {
	return sceneuse.BaseUsage(info, scene, nil)
}

func TestRecallSelectionFixedLedgerExtensionAcrossScenes(t *testing.T) {
	ledger := fixedRecallLedger()
	extension := fixedRecallExtension(t)
	taskExtension := slices.Clone(extension)
	for _, taskID := range []string{"task-a", "task-b"} {
		entry, ok, _ := memoryapp.FromWire(wire.MemoryEntry{ID: taskID, Text: "shared memory for " + taskID, Standing: true, Status: "active",
			Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "task", ID: wire.MemoryPlaceID(taskID)}}}})
		if !ok {
			t.Fatalf("invalid extension fixture for %s", taskID)
		}
		taskExtension = append(taskExtension, entry)
	}
	place := memoryapp.CurrentPlace(memoryapp.SystemPersona, "", "", "task-a")
	base := memoryapp.NewScene("", "", nil, "")
	cases := []struct {
		name          string
		scene         RecallScene
		assembly      memoryapp.Assembly
		extension     []memoryapp.Entry
		want          []string
		wantSensitive []string
	}{
		{
			name:      "main",
			scene:     RecallSceneMain(),
			assembly:  memoryapp.NewAssembly(base, memoryapp.RoleStanding, "shared memory").WithSource("", true, nil, false).WithMemory(false, place, true, "main", time.Time{}, "English", nil).WithBudget(4096, false),
			extension: extension,
			want:      []string{"memory-extension:ext-general", "ledger-general"},
		},
		{
			name:      "leader",
			scene:     RecallSceneLeader(),
			assembly:  memoryapp.NewAssembly(base, memoryapp.RoleStanding, "shared memory").WithSource("", true, nil, false).WithMemory(false, place, false, "leader", time.Time{}, "English", nil).WithBudget(4096, false),
			extension: extension,
			want:      []string{"memory-extension:ext-general", "ledger-general"},
		},
		{
			name:      "task",
			scene:     RecallSceneTask(),
			assembly:  memoryapp.NewAssembly(base.ForTask(), memoryapp.RoleStanding, "shared memory").WithSource("", true, nil, false).WithMemory(true, place, false, "worker", time.Time{}, "English", nil).WithBudget(4096, false),
			extension: taskExtension,
			want:      []string{"memory-extension:ext-general", "memory-extension:task-a", "ledger-general"},
		},
		{
			name:          "worker",
			scene:         RecallSceneWorker(),
			assembly:      memoryapp.NewAssembly(base, memoryapp.RoleHandOff, "shared memory").WithSource("", true, []string{"finance"}, true).WithMemory(false, place, false, "worker", time.Time{}, "English", nil).WithBudget(4096, false).WithHandoffRules(true),
			extension:     extension,
			want:          []string{"memory-extension:ext-general", "memory-extension:ext-fact", "ledger-general", "ledger-sensitive"},
			wantSensitive: []string{"ledger-sensitive"},
		},
		{
			name:      "inbox",
			scene:     RecallSceneInbox(),
			assembly:  memoryapp.NewAssembly(base, memoryapp.RoleInbox, "shared memory").WithSource("", true, nil, false).WithMemory(false, place, false, "background", time.Time{}, "English", nil).WithBudget(4096, false),
			extension: extension,
			want:      []string{"memory-extension:ext-general", "memory-extension:ext-fact", "ledger-general"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ext := tc.extension
			if tc.assembly.Role() == memoryapp.RoleStanding {
				ext = memoryapp.StandingOnly(ext)
			}
			all, info := memoryapp.Sources(ledger, ext, tc.assembly.Scene(), "English", fixedRecallLedgerUse, fixedRecallExtensionUse)
			var legacy []proto.AssistantEntry
			var sensitive []string
			if tc.assembly.HandoffRules() {
				legacy, sensitive = memoryapp.SelectHandoff(all, ext, tc.assembly, info, fixedRecallUsage)
			} else {
				legacy, sensitive = memoryapp.SelectEntries(all, tc.assembly, info, fixedRecallUsage)
			}
			port := NewRecallPort(nil, nil, nil, func(_ context.Context, req RecallRequest, sources RecallSources) RecallResult {
				entries, sensitive := memoryapp.SelectRecall(sources.Ledger(), sources.Extension(), req.Assembly(), fixedRecallLedgerUse, fixedRecallExtensionUse, fixedRecallUsage)
				return NewRecallResult(entries, sensitive)
			}, nil)
			req, failure := outcome.Unpack(NewRecallRequest(tc.scene, tc.assembly, proto.AssistantEntriesParams{}, true))
			if failure != nil {
				t.Fatal(failure)
			}
			req = req.WithSources(NewRecallSources(ledger, tc.extension, true, 4096, nil))
			shadow, failure := outcome.Unpack(port.Recall(t.Context(), req.WithShadowResult(NewRecallResult(legacy, sensitive))))
			if failure != nil || shadow.Trace().Mode() != RecallShadow() || shadow.Trace().Changed() || !slices.Equal(shadow.Trace().LegacyIDs(), tc.want) || !slices.Equal(shadow.Trace().UnifiedIDs(), tc.want) {
				t.Fatalf("shadow trace = %+v, failure = %v, want ids %v", shadow.Trace(), failure, tc.want)
			}
			unified, failure := outcome.Unpack(port.Recall(t.Context(), req))
			if failure != nil || !slices.Equal(memoryapp.EntryIDs(unified.Entries()), tc.want) || !slices.Equal(shadow.SensitiveIDs(), tc.wantSensitive) || !slices.Equal(unified.SensitiveIDs(), tc.wantSensitive) || unified.Bytes() != shadow.Bytes() {
				t.Fatalf("scene selection: shadow=%+v unified=%+v failure=%v want ids=%v sensitive=%v", shadow, unified, failure, tc.want, tc.wantSensitive)
			}
		})
	}
}
