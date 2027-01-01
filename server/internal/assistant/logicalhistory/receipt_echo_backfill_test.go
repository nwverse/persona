package logicalhistory

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
)

type echoReceiptCall struct {
	machine     string
	session     string
	clientMsgID string
	itemID      string
}

type echoBackfillStore struct {
	*platformtest.MemStore
	ports.LogicalConversationStore
	mu    sync.Mutex
	calls []echoReceiptCall
	ch    chan echoReceiptCall
}

func (s *echoBackfillStore) BackfillReceiptItemID(_ context.Context, machine, session, clientMsgID, itemID string) error {
	call := echoReceiptCall{machine: machine, session: session, clientMsgID: clientMsgID, itemID: itemID}
	s.mu.Lock()
	s.calls = append(s.calls, call)
	s.mu.Unlock()
	if s.ch != nil {
		s.ch <- call
	}
	return nil
}

func (s *echoBackfillStore) snapshot() []echoReceiptCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]echoReceiptCall(nil), s.calls...)
}

type echoBackfillServices struct {
	sessionsWakeServices
	aliases    []string
	nodeEvents int
}

func (e *echoBackfillServices) PhysicalAliases(string) []string { return e.aliases }
func (e *echoBackfillServices) NodeEvent(string, string, json.RawMessage) bool {
	e.nodeEvents++
	return true
}

type echoLogicalHost struct {
	fakeHost
	lc *db.LogicalConversation
}

func (h echoLogicalHost) LogicalConversation(_ context.Context, _ ports.LogicalConversationStore, _, _ string) (*db.LogicalConversation, error) {
	return h.lc, nil
}

func newEchoSetup(t *testing.T, host Host, aliases []string, ch chan echoReceiptCall) (*Component, *echoBackfillStore) {
	t.Helper()
	base := platformtest.NewBase(t)
	store := &echoBackfillStore{MemStore: base.MemStore(), ch: ch}
	base.SetStore(store)
	if host == nil {
		host = fakeHost{FakeBase: base}
	}
	svc := &echoBackfillServices{aliases: aliases}
	c := New(host, WithDeviceServices(svc), WithHistoryFeedServices(svc))
	return c, store
}

func waitEchoCalls(t *testing.T, ch chan echoReceiptCall, want int) []echoReceiptCall {
	t.Helper()
	var got []echoReceiptCall
	deadline := time.After(5 * time.Second)
	for len(got) < want {
		select {
		case call := <-ch:
			got = append(got, call)
		case <-deadline:
			t.Fatalf("only %d/%d backfill calls received", len(got), want)
		}
	}
	return got
}

func TestSessionEchoBackfillsReceiptItemIDForAliases(t *testing.T) {
	ch := make(chan echoReceiptCall, 8)
	c, _ := newEchoSetup(t, nil, []string{"server", "machine-alias"}, ch)

	c.NodeEvent("server", "session.echo",
		json.RawMessage(`{"session_id":"main","client_msg_id":"app-uuid-1","line":"line-abc"}`))

	calls := waitEchoCalls(t, ch, 2)
	want := map[echoReceiptCall]bool{
		{machine: "server", session: "main", clientMsgID: "app-uuid-1", itemID: "line-abc"}:        true,
		{machine: "machine-alias", session: "main", clientMsgID: "app-uuid-1", itemID: "line-abc"}: true,
	}
	for _, call := range calls {
		if !want[call] {
			t.Fatalf("unexpected call %+v", call)
		}
		delete(want, call)
	}
	if len(want) != 0 {
		t.Fatalf("missing calls: %+v", want)
	}
}

func TestSessionEchoBackfillIgnoresEmptyLineA2AAndFirstTurn(t *testing.T) {
	for _, raw := range []string{
		`{"session_id":"main","client_msg_id":"app-uuid-1"}`,
		`{"session_id":"main","client_msg_id":"persona-a2a-relay-1","line":"line-1"}`,
		`{"session_id":"main","client_msg_id":"__first_turn__","line":"line-1"}`,
		`{"session_id":"","client_msg_id":"app-uuid-1","line":"line-1"}`,
		`{"session_id":"main","client_msg_id":"","line":"line-1"}`,
		`{"session_id":"main","client_msg_id":"app-uuid-1","line":"line-1","in":"runtime"}`,
		`{"session_id":"main","client_msg_id":"app-uuid-1","line":"line-1","parts":["line-1#0"]}`,
	} {
		t.Run(raw, func(t *testing.T) {
			// No channel: the scheduler returns before enqueuing any work for these shapes.
			c, store := newEchoSetup(t, nil, []string{"server"}, nil)
			c.NodeEvent("server", "session.echo", json.RawMessage(raw))
			if calls := store.snapshot(); len(calls) != 0 {
				t.Fatalf("unexpected backfill calls: %+v", calls)
			}
		})
	}
}

func TestSessionEchoBackfillIncludesLogicalSegments(t *testing.T) {
	ch := make(chan echoReceiptCall, 8)
	base := platformtest.NewBase(t)
	store := &echoBackfillStore{MemStore: base.MemStore(), ch: ch}
	base.SetStore(store)
	lc := &db.LogicalConversation{
		MachineID: "root-mac", SessionID: "logical-root",
		Segments: []logwire.Segment{
			{MachineID: "root-mac", SessionID: "seg-phys-1"},
			{MachineID: "other-mac", SessionID: "seg-phys-2"},
		},
	}
	host := echoLogicalHost{fakeHost: fakeHost{FakeBase: base}, lc: lc}
	svc := &echoBackfillServices{aliases: []string{"server"}}
	c := New(host, WithDeviceServices(svc), WithHistoryFeedServices(svc))

	c.NodeEvent("server", "session.echo",
		json.RawMessage(`{"session_id":"phys-1","client_msg_id":"feishu-om-1","line":"line-9"}`))

	calls := waitEchoCalls(t, ch, 4)
	got := map[string]bool{}
	for _, call := range calls {
		if call.clientMsgID != "feishu-om-1" || call.itemID != "line-9" {
			t.Fatalf("bad call %+v", call)
		}
		got[call.machine+"/"+call.session] = true
	}
	for _, want := range []string{"server/phys-1", "root-mac/logical-root", "root-mac/seg-phys-1", "other-mac/seg-phys-2"} {
		if !got[want] {
			t.Fatalf("missing pair %s; calls=%+v", want, calls)
		}
	}
}
