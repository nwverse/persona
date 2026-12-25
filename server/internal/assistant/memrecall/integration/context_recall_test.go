package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/modapi"
)

type recallTestHub struct{}

func (*recallTestHub) Hello(context.Context) (assistantwire.Hello, error) {
	return assistantwire.Hello{
		Owner:     "owner",
		Locale:    "en",
		Assistant: assistantwire.Placement{MachineID: "qa-machine", Machines: []string{"qa-machine"}},
	}, nil
}

func (*recallTestHub) DeviceCall(context.Context, assistantwire.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (*recallTestHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }

func (*recallTestHub) AppCall(context.Context, assistantwire.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (*recallTestHub) NotifyRequest(context.Context, assistantwire.NotifyRequest) (assistantwire.NotifyResult, error) {
	return assistantwire.NotifyResult{OK: true}, nil
}

func (*recallTestHub) Broadcast(context.Context, assistantwire.Broadcast) {}

func (*recallTestHub) Snapshot(context.Context, assistantwire.Snapshot) (assistantwire.SnapshotResult, error) {
	return assistantwire.SnapshotResult{}, nil
}

func (*recallTestHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}

func (*recallTestHub) Tell(string, any) error { return nil }

type recallTestExtensions struct {
	assistant.ExtensionTools
	mu    sync.Mutex
	reads []extmgr.MemorySourceRead
	calls []wire.MemoryRecallParams
	res   wire.MemoryRecallResult
}

func (e *recallTestExtensions) MemorySourceReads(context.Context, extmgr.MemoryReadBounds) []extmgr.MemorySourceRead {
	return e.reads
}

func (*recallTestExtensions) MemorySourcesGeneration() uint64 { return 1 }

func (e *recallTestExtensions) MemoryRecall(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
	e.mu.Lock()
	e.calls = append(e.calls, p)
	res := e.res
	e.mu.Unlock()
	return res, nil
}

func (e *recallTestExtensions) snapshotCalls() []wire.MemoryRecallParams {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]wire.MemoryRecallParams(nil), e.calls...)
}

func (e *recallTestExtensions) resetCalls() {
	e.mu.Lock()
	e.calls = nil
	e.mu.Unlock()
}

func TestContextUnifiedRecallDecoupledFromEntityRecallOpen(t *testing.T) {
	ctx := t.Context()
	st := &platformtest.MemStore{}
	if err := st.PutSetting(ctx, settings.ProfileKey, map[string]any{
		"main":    "qa-main",
		"leaders": []string{"qa-leader"},
	}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     &recallTestHub{},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	ext := &recallTestExtensions{
		reads: []extmgr.MemorySourceRead{{
			Extension: "qa-memory",
			Pages: []wire.MemoryEntriesResult{{
				Tagged: true,
				Entries: []wire.MemoryEntry{
					{ID: "qa-gateway", Domain: "work", Text: "qa: acme-gateway runs on port 8443", Subjects: []string{"acme-gateway"}, Rank: 800, Status: "active"},
				},
			}},
		}},
		res: wire.MemoryRecallResult{
			Items: []wire.MemoryRecallItem{
				{ID: "rec-work-1", Text: "qa-recall: verify canary metrics before rollout", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
			},
			TotalBytes: 64,
		},
	}
	svc.SetExtensions(ext)

	t.Run("switch off keeps direction leader quiet when MemoryEntityNonMain is nil", func(t *testing.T) {
		t.Setenv(memrecall.EnvMemoryRecall, "")
		ext.resetCalls()
		got := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-leader", Query: "Review acme-gateway rollout"}).Text
		if calls := ext.snapshotCalls(); len(calls) != 0 {
			t.Fatalf("expected zero recall calls when switch off, got %d", len(calls))
		}
		if strings.Contains(got, "qa-recall:") || strings.Contains(got, "acme-gateway runs on port 8443") {
			t.Fatalf("unexpected memory injection when both switches off:\n%s", got)
		}
	})

	t.Run("switch on triggers unified recall for direction leader and side chat while keeping legacy entity gated", func(t *testing.T) {
		t.Setenv(memrecall.EnvMemoryRecall, "1")
		ext.resetCalls()
		leaderCtx := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-leader", Query: "Review acme-gateway rollout"}).Text
		calls := ext.snapshotCalls()
		if len(calls) != 1 {
			t.Fatalf("direction leader recall calls = %d, want 1", len(calls))
		}
		if calls[0].Domain != wire.MemoryBriefDomainWork || calls[0].IsOwnerPrivateSpace {
			t.Fatalf("direction leader params = %+v, want domain=work private=false", calls[0])
		}
		if !strings.Contains(leaderCtx, "qa-recall: verify canary metrics before rollout") {
			t.Fatalf("direction leader context missing unified recall item:\n%s", leaderCtx)
		}
		if strings.Contains(leaderCtx, "qa: acme-gateway runs on port 8443") {
			t.Fatalf("legacy entity entry leaked while MemoryEntityNonMain is nil:\n%s", leaderCtx)
		}

		ext.resetCalls()
		sideCtx := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-side", Query: "Check acme-gateway logs"}).Text
		calls = ext.snapshotCalls()
		if len(calls) != 1 || calls[0].IsOwnerPrivateSpace {
			t.Fatalf("side chat recall calls = %+v, want 1 non-private call", calls)
		}
		if !strings.Contains(sideCtx, "qa-recall: verify canary metrics before rollout") || strings.Contains(sideCtx, "qa: acme-gateway runs on port 8443") {
			t.Fatalf("side chat context unexpected:\n%s", sideCtx)
		}

		ext.resetCalls()
		_ = svc.Context(ctx, assistant.ContextParams{MachineID: "qa-other", SessionID: "qa-side", Query: "Check acme-gateway logs"})
		if calls := ext.snapshotCalls(); len(calls) != 0 {
			t.Fatalf("non-owner machine must make zero recall calls, got %d", len(calls))
		}
	})
}
