package convswitch

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMigrationStartAndNativeRestoreUseProductionResolver(t *testing.T) {
	base := platformtest.NewBase(t)
	base.SetSessions("server", proto.Session{
		SessionID: "side", Assistant: true, MachineID: "server", Status: proto.StatusIdle,
	})
	switches := newStatefulSingleSwitch()
	component := New(chatHost{fakeHost: fakeHost{FakeBase: base}, switches: switches})
	var calls atomic.Int32
	resolver := func(_ context.Context, machine, id string) (proto.Session, error) {
		calls.Add(1)
		if id == "blocked" {
			return proto.Session{}, context.Canceled
		}
		return proto.Session{
			SessionID: id, Assistant: true, MachineID: machine, Status: proto.StatusIdle,
		}, nil
	}
	args := ConversationsSwitchArgs{
		Machine: "server", TargetMachine: "box", ConversationIDs: []string{"side", "blocked"},
		Launcher: proto.ExternalLauncherPrefix + strings.Repeat("a", 32),
	}
	started, err := component.Start(t.Context(), args, resolver)
	if err != nil {
		t.Fatal(err)
	}
	if started.BatchID == "" || len(started.Items) != 2 {
		t.Fatalf("start report = %+v", started)
	}
	restored, err := component.Restore(t.Context(), started.BatchID, resolver)
	if err != nil {
		t.Fatal(err)
	}
	if restored.RestoreOf != started.BatchID {
		t.Fatalf("restore_of = %q, want %q", restored.RestoreOf, started.BatchID)
	}
	mixedRefusal := false
	for _, item := range restored.Items {
		if item.ConversationID == "blocked" && item.Outcome == Refused {
			mixedRefusal = true
		}
	}
	if !mixedRefusal {
		t.Fatalf("restore report did not preserve the non-applied item's refusal: %+v", restored.Items)
	}
	if calls.Load() == 0 {
		t.Fatal("native restore never used the supplied production resolver")
	}
}
