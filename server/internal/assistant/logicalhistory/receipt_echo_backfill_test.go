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

var _ receiptItemBackfillStore = (*echoBackfillStore)(nil)

type echoBackfillStore struct {
	*platformtest.MemStore
	ports.LogicalConversationStore
	mu       sync.Mutex
	calls    []echoReceiptCall
	mirrors  []echoMirrorCall
	mirrorCh chan echoMirrorCall
	ch       chan echoReceiptCall
	lc       *db.LogicalConversation
}

// LogicalConversation implements the store seam after the Host narrowing: Component.physicalLogicalConversation
// resolves through the store rather than a Host method. A nil lc means the event's session is not logical.
func (s *echoBackfillStore) LogicalConversation(_ context.Context, _, _ string) (*db.LogicalConversation, error) {
	return s.lc, nil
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

type echoMirrorCall struct {
	rootMachine string
	rootSession string
	physMachine string
	physSession string
	segID       string
	clientMsgID string
	itemID      string
}

func (s *echoBackfillStore) MirrorReceiptItemID(_ context.Context, rootMachine, rootSession, clientMsgID, itemID, segID, physMachine, physSession string) error {
	call := echoMirrorCall{
		rootMachine: rootMachine, rootSession: rootSession,
		physMachine: physMachine, physSession: physSession, segID: segID,
		clientMsgID: clientMsgID, itemID: itemID,
	}
	s.mu.Lock()
	s.mirrors = append(s.mirrors, call)
	s.mu.Unlock()
	if s.mirrorCh != nil {
		s.mirrorCh <- call
	}
	return nil
}

func (s *echoBackfillStore) snapshotMirrors() []echoMirrorCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]echoMirrorCall(nil), s.mirrors...)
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

// TestSessionEchoBackfillMirrorsRootBindToPhysicalSegment verifies that an echo from a later physical segment
// skips the plain root UPDATE and atomically writes the root sentinel lock plus the physical-segment mirror with the
// real stem, so the share projection's per-segment receipt load can reach it without polluting seg1 keys.
func TestSessionEchoBackfillMirrorsRootBindToPhysicalSegment(t *testing.T) {
	ch := make(chan echoReceiptCall, 8)
	mirrorCh := make(chan echoMirrorCall, 8)
	c, store := newEchoSetup(t, nil, nil, ch)
	store.mirrorCh = mirrorCh
	store.lc = &db.LogicalConversation{
		MachineID: "mac", SessionID: "root",
		Segments: []logwire.Segment{
			{ID: "seg1", Ordinal: 1, MachineID: "mac", SessionID: "root"},
			{ID: "seg2", Ordinal: 2, MachineID: "mac", SessionID: "phys-2"},
		},
	}

	c.NodeEvent("mac", "session.echo",
		json.RawMessage(`{"session_id":"phys-2","client_msg_id":"app-uuid-1","line":"line-42"}`))

	calls := waitEchoCalls(t, ch, 1)
	for _, call := range calls {
		if call.machine == "mac" && call.session == "root" {
			t.Fatalf("seg2 echo must not bind the root row item_id: %+v", calls)
		}
	}

	select {
	case mirror := <-mirrorCh:
		want := echoMirrorCall{
			rootMachine: "mac", rootSession: "root",
			physMachine: "mac", physSession: "phys-2", segID: "seg2",
			clientMsgID: "app-uuid-1", itemID: "line-42",
		}
		if mirror != want {
			t.Fatalf("mirror = %+v, want %+v", mirror, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no segment mirror received; mirrors=%+v", store.snapshotMirrors())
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
	mirrorCh := make(chan echoMirrorCall, 8)
	base := platformtest.NewBase(t)
	store := &echoBackfillStore{MemStore: base.MemStore(), ch: ch, mirrorCh: mirrorCh}
	base.SetStore(store)
	lc := &db.LogicalConversation{
		MachineID: "root-mac", SessionID: "logical-root",
		Segments: []logwire.Segment{
			{ID: "seg1", MachineID: "root-mac", SessionID: "seg-phys-1"},
			{ID: "seg2", MachineID: "other-mac", SessionID: "seg-phys-2"},
		},
	}
	store.lc = lc
	host := echoLogicalHost{fakeHost: fakeHost{FakeBase: base}, lc: lc}
	svc := &echoBackfillServices{aliases: []string{"server"}}
	c := New(host, WithDeviceServices(svc), WithHistoryFeedServices(svc))

	c.NodeEvent("server", "session.echo",
		json.RawMessage(`{"session_id":"seg-phys-1","client_msg_id":"feishu-om-1","line":"line-9"}`))

	// The root UPDATE is skipped for a later segment; the physical and other segment pairs still get the
	// best-effort backfill, and the atomic segment mirror is written for the echo's own pair.
	calls := waitEchoCalls(t, ch, 3)
	got := map[string]bool{}
	for _, call := range calls {
		if call.clientMsgID != "feishu-om-1" || call.itemID != "line-9" {
			t.Fatalf("bad call %+v", call)
		}
		if call.machine == "root-mac" && call.session == "logical-root" {
			t.Fatalf("seg2 echo must not backfill the root row: %+v", calls)
		}
		got[call.machine+"/"+call.session] = true
	}
	for _, want := range []string{"server/seg-phys-1", "root-mac/seg-phys-1", "other-mac/seg-phys-2"} {
		if !got[want] {
			t.Fatalf("missing pair %s; calls=%+v", want, calls)
		}
	}

	select {
	case mirror := <-mirrorCh:
		if mirror.rootMachine != "root-mac" || mirror.rootSession != "logical-root" ||
			mirror.physMachine != "root-mac" || mirror.physSession != "seg-phys-1" ||
			mirror.segID != "seg1" || mirror.clientMsgID != "feishu-om-1" || mirror.itemID != "line-9" {
			t.Fatalf("unexpected mirror %+v", mirror)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no segment mirror received; mirrors=%+v", store.snapshotMirrors())
	}
}
