package logicalhistory

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

type backfillReadHost struct {
	fakeHost
}

func (h backfillReadHost) ReadPhysical(ctx context.Context, machine, method string, params any) (json.RawMessage, error) {
	var raw json.RawMessage
	if err := h.Call(ctx, machine, method, params, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func TestLogicalHistoryPagePreservesForegroundAndBackfillContext(t *testing.T) {
	base := platformtest.NewBase(t)
	var mu sync.Mutex
	var gotBackfill []bool
	var gotLimits []int
	base.HandleCalls(func(ctx context.Context, _ string, method string, params any) (any, error) {
		if method == assistantwire.DeviceSessionItems {
			raw, _ := json.Marshal(params)
			var p durablehistory.Params
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			gotBackfill = append(gotBackfill, devicewire.IsBackfillRead(ctx))
			gotLimits = append(gotLimits, p.Limit)
			mu.Unlock()
		}
		return map[string]any{
			"history":  "h1",
			"from_seq": 0,
			"to_seq":   2,
			"items": []proto.Item{
				{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"},
				{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "hello"},
			},
		}, nil
	})

	conv := &db.LogicalConversation{
		MachineID: "server",
		SessionID: "chat-1",
		History:   "logical-h1",
		Segments: []logwire.Segment{
			{Ordinal: 1, ID: "seg-1", State: "active", MachineID: "server", SessionID: "chat-1", SourceHistory: "h1"},
		},
	}
	st := &struct {
		*platformtest.MemStore
		inputStore
	}{base.MemStore(), inputStore{conv: conv}}
	base.SetStore(st)

	c := New(backfillReadHost{fakeHost{base}})

	// 1. Live foreground after_seq polling (fills limit=500 internally) must stay foreground.
	after := 0
	if _, err := c.Page(t.Context(), st, conv, durablehistory.Params{
		SessionID:  "chat-1",
		After:      &after,
		LazyImages: true,
	}); err != nil {
		t.Fatalf("foreground logicalhistory.Page: %v", err)
	}

	// 2. Explicit backfill caller (e.g. searchindex) must preserve backfill mark through logicalhistory.Page.
	if _, err := c.Page(devicewire.WithBackfillRead(t.Context()), st, conv, durablehistory.Params{
		SessionID:  "chat-1",
		After:      &after,
		LazyImages: true,
	}); err != nil {
		t.Fatalf("backfill logicalhistory.Page: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotBackfill) != 2 {
		t.Fatalf("expected 2 physical session.items calls, got %d", len(gotBackfill))
	}
	if gotLimits[0] < 200 {
		t.Fatalf("expected logicalhistory.Page to populate large default limit (>=200), got %d", gotLimits[0])
	}
	if gotBackfill[0] {
		t.Fatal("foreground logicalhistory.Page must not mark physical session.items as backfill")
	}
	if !gotBackfill[1] {
		t.Fatal("explicit backfill logicalhistory.Page must preserve backfill mark on physical session.items")
	}
}
