package entrysources

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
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
			extension: memoryapp.StandingOnly(extension),
			want:      []string{"memory-extension:ext-general", "ledger-general"},
		},
		{
			name:      "leader",
			scene:     RecallSceneLeader(),
			assembly:  memoryapp.NewAssembly(base, memoryapp.RoleStanding, "shared memory").WithSource("", true, nil, false).WithMemory(false, place, false, "leader", time.Time{}, "English", nil).WithBudget(4096, false),
			extension: memoryapp.StandingOnly(extension),
			want:      []string{"memory-extension:ext-general", "ledger-general"},
		},
		{
			name:      "task",
			scene:     RecallSceneTask(),
			assembly:  memoryapp.NewAssembly(base.ForTask(), memoryapp.RoleStanding, "shared memory").WithSource("", true, nil, false).WithMemory(true, place, false, "worker", time.Now(), "English", nil).WithBudget(4096, false),
			extension: memoryapp.StandingOnly(extension),
			want:      []string{"memory-extension:ext-general", "ledger-general"},
		},
		{
			name:          "worker",
			scene:         RecallSceneWorker(),
			assembly:      memoryapp.NewAssembly(base, memoryapp.RoleHandOff, "shared memory").WithSource("", true, []string{"finance"}, true).WithMemory(false, place, false, "worker", time.Time{}, "English", nil).WithBudget(4096, false),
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
			if !tc.scene.valid() {
				t.Fatal("fixture scene is invalid")
			}
			legacy, legacySensitive, unified, unifiedSensitive := memoryapp.SelectRecall(
				ledger, tc.extension, true, tc.assembly, "English", fixedRecallLedgerUse, fixedRecallExtensionUse, fixedRecallUsage,
			)
			if got := memoryapp.EntryIDs(legacy); !slices.Equal(got, tc.want) {
				t.Fatalf("legacy ids=%v want=%v", got, tc.want)
			}
			if got := memoryapp.EntryIDs(unified); !slices.Equal(got, tc.want) {
				t.Fatalf("unified ids=%v want=%v", got, tc.want)
			}
			if !slices.Equal(legacySensitive, tc.wantSensitive) || !slices.Equal(unifiedSensitive, tc.wantSensitive) {
				t.Fatalf("sensitive legacy=%v unified=%v want=%v", legacySensitive, unifiedSensitive, tc.wantSensitive)
			}
		})
	}
}
