//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A physical fleet whose former entry was absorbed into the connected computer.
// No model, CLI, or network listener is involved.
type logicalAbsorbedDevices struct{ *aliasDevs }

func (d *logicalAbsorbedDevices) PhysicalAliases(id string) []string {
	out := []string{id, d.Canonical(id)}
	for from, to := range d.alias {
		if to == d.Canonical(id) {
			out = append(out, from)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
func (d *logicalAbsorbedDevices) Has(id string) bool { return d.fleetDevs.Has(d.Canonical(id)) }
func (d *logicalAbsorbedDevices) Session(machine, session string) (proto.Session, bool) {
	return d.fleetDevs.Session(d.Canonical(machine), session)
}
func (d *logicalAbsorbedDevices) Sessions(machine string) ([]proto.Session, bool) {
	return d.fleetDevs.Sessions(d.Canonical(machine))
}
func (d *logicalAbsorbedDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	return d.fleetDevs.CallNode(ctx, d.Canonical(machine), method, raw)
}

func absorbedPair(t *testing.T) (*Service, *fakeHub, *db.DB, *logicalAbsorbedDevices) {
	t.Helper()
	s, f, st, _ := logicalPair(t, "codex")
	activatePair(t, st)
	raw := &logicalAbsorbedDevices{&aliasDevs{fleetDevs: newFleetDevs(), alias: map[string]string{"server": "connected"}}}
	raw.add("connected", "Computer")
	raw.setSessions("connected", []proto.Session{{SessionID: "side-chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Agent: "claude", Rev: 100}, {SessionID: "target-chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Agent: "codex", Rev: 100}, {SessionID: "coding-only", Cwd: "/code/repo", Agent: "claude", Rev: 1}})
	s.devs = logicalTestDevices(raw, s)
	s.logicalChanged() // direct test DB activation precedes the installed physical fleet
	return s, f, st, raw
}

func TestLogicalAbsorptionPreservesAuthorityAndLiveProjection(t *testing.T) {
	s, f, st, _ := absorbedPair(t)
	ctx := t.Context()
	machine, session, _, err := s.logicalCaller(ctx, "connected", "target-chat")
	if err != nil || machine != "server" || session != "side-chat" {
		t.Fatalf("active alias: %s/%s %v", machine, session, err)
	}
	if _, _, _, err = s.logicalCaller(ctx, "connected", "side-chat"); err == nil {
		t.Fatal("retired source escaped fencing through its new machine ID")
	}
	if _, handled, err := s.logicalCall(ctx, "connected", DeviceSessionItems, json.RawMessage(`{"session_id":"target-chat"}`)); !handled || err == nil {
		t.Fatal("physical alias exposed private segment")
	}
	if list, ok := s.devs.Sessions("connected"); !ok || len(list) != 1 || list[0].SessionID != "coding-only" {
		t.Fatalf("physical list leaked segments or dropped ordinary session: %+v %v", list, ok)
	}
	if list, ok := s.devs.Sessions("server"); !ok || len(list) != 1 || list[0].SessionID != "side-chat" {
		t.Fatalf("stable public list (must not duplicate ordinary session onto alias): %+v %v", list, ok)
	}
	summary, ok := s.devs.Summary("server")
	if !ok || summary.ID != "server" {
		t.Fatalf("public summary identity: %+v %v", summary, ok)
	}
	s.NodeEvent("connected", "session.items", json.RawMessage(`{"session_id":"target-chat","history":"h2","from_seq":0,"to_seq":1,"items":[{"id":"line1#0","seq":1,"role":"assistant","kind":"text","text":"live"}]}`))
	f.mu.Lock()
	projected := false
	for _, told := range f.told {
		if told.event != devicewire.EventNode {
			continue
		}
		var event devicewire.NodeEvent
		_ = json.Unmarshal(told.params, &event)
		projected = projected || event.MachineID == "server" && strings.Contains(string(event.Params), "segment:two:line1#0")
	}
	f.mu.Unlock()
	if !projected {
		t.Fatal("absorbed callback did not reach the public stream")
	}
	// Active approval routes recorded under the former physical identity remain
	// answerable, while source approvals cannot settle today's target turn.
	if err := st.PutConversationInteraction(ctx, "active", "server", "side-chat", "server", "target-chat", 2); err != nil {
		t.Fatal(err)
	}
	called := false
	if err := s.logicalHistory().LogicalInteractionAnswer(ctx, "active", proto.Resolution{Dismiss: true}, func() error { called = true; return nil }); err != nil || !called {
		t.Fatalf("active card: %v %v", called, err)
	}
	states := s.logicalHistory().LogicalProjectStates(devicewire.States{Machines: []devicewire.State{{Machine: proto.Machine{ID: "connected"}, Connected: true}}, Absorbed: map[string]string{"server": "connected"}})
	if len(states.Machines) != 2 || states.Machines[1].Machine.ID != "server" || states.Machines[1].TransportFor != "connected" || states.Absorbed["server"] != "connected" {
		t.Fatalf("retained root transport: %+v", states)
	}
}

func TestLogicalAbsorptionKeepsDurableHistorySourceKeys(t *testing.T) {
	s, hub, st, raw := absorbedPair(t)
	rt := &historyRuntime{history: "h2", items: []proto.Item{{ID: "line1#0", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "persisted after reconnect"}}}
	raw.machines["connected"].call = func(method string, params json.RawMessage) (any, error) {
		switch method {
		case DeviceSessionItems:
			var p historyParams
			_ = json.Unmarshal(params, &p)
			if p.SessionID != "target-chat" {
				return nil, errors.New("retired fake source is offline")
			}
			return rt.page("connected", params)
		case DeviceAssistantHandoff:
			return map[string]any{"summary": "source summary"}, nil
		}
		return map[string]any{}, nil
	}
	// Production BusHub.DeviceCall uses the configured physical devices. This
	// fixture's Hub is separate; wire it to the same fake physical transport.
	for _, method := range []string{DeviceSessionItems, DeviceAssistantHandoff} {
		hub.answerNode(method, func(machine string, params json.RawMessage) (any, error) {
			return raw.CallNode(t.Context(), machine, method, params)
		})
	}
	s.NodeEvent("connected", "session.items", json.RawMessage(`{"session_id":"target-chat","items":[]}`))
	if !s.historyDirty(searchKey{"server", "target-chat"}) {
		t.Fatal("source-key history did not receive the synchronization hint")
	}
	s.historySweep(t.Context(), st)
	h, err := st.ConversationHistory(t.Context(), "server", "target-chat")
	if err != nil || h == nil || h.History != "h2" {
		t.Fatalf("lost original source coverage: %+v %v", h, err)
	}
	if h, err := st.ConversationHistory(t.Context(), "connected", "target-chat"); err != nil || h != nil {
		t.Fatalf("duplicated durable history under absorbed identity: %+v %v", h, err)
	}
	if !s.sameMachine("server", "connected") {
		t.Fatal("logical transport root overrode physical provider scope equivalence")
	}
}

func TestLogicalAbsorptionFailsClosedOnConflictingRootsAndDeletion(t *testing.T) {
	s, _, st, _ := absorbedPair(t)
	ctx := t.Context()
	if err := st.AdoptConversation(ctx, "connected", "target-chat", "conflicting-root", "codex", "h3"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.logicalCaller(ctx, "connected", "target-chat"); !errors.Is(err, db.ErrConversationEpoch) {
		t.Fatalf("conflicting roots granted authority: %v", err)
	}
	s.logicalChanged()
	if _, ok := s.devs.Session("connected", "target-chat"); ok {
		t.Fatal("conflicting physical session became public")
	}
	for _, row := range []deletedConversation{{Machine: "server", ID: "deleted-chat"}, {Machine: "server", ID: "hidden-segment", Hidden: true}} {
		raw, _ := json.Marshal(row)
		if err := st.PutConversationDeletion(ctx, row.Machine, row.ID, raw); err != nil {
			t.Fatal(err)
		}
		if err := s.conversationAvailable(ctx, "connected", row.ID); err == nil {
			t.Fatal("absorbed callback resurrected deleted conversation")
		}
	}
	rows := s.deletionRows(ctx, "connected", []proto.Session{{SessionID: "deleted-chat", Assistant: true}, {SessionID: "hidden-segment", Assistant: true}}, true)
	if len(rows) != 1 || !rows[0].IsDeleted() || rows[0].MachineID != "connected" {
		t.Fatalf("deletion projection after absorption: %+v", rows)
	}
}

func TestLogicalTransportProjectionDoesNotInventPhysicalReachability(t *testing.T) {
	s, _, st, _ := historyFixture(t)
	ctx := t.Context()
	for _, p := range []struct{ root, source, target, session string }{{"a-public", "a-source", "connected", "first-target"}, {"z-public", "z-source", "a-public", "second-target"}} {
		if err := st.AdoptConversation(ctx, p.root, p.source, p.source, "claude", "history"); err != nil {
			t.Fatal(err)
		}
		if err := st.BeginConversationSwitch(ctx, p.root, p.source, db.ConversationSwitch{OperationID: "switch", ExpectedEpoch: 1, SourceSegment: p.source, Request: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
		if err := st.PrepareConversationSegment(ctx, p.root, p.source, "switch", logwire.Segment{ID: p.session, MachineID: p.target, SessionID: p.session, Engine: "codex"}, db.SegmentRoute{}, 1); err != nil {
			t.Fatal(err)
		}
		if err := st.ActivateConversationSegment(ctx, p.root, p.source, "switch", 1); err != nil {
			t.Fatal(err)
		}
	}
	s.logicalChanged()
	states := s.logicalHistory().LogicalProjectStates(devicewire.States{Machines: []devicewire.State{{Machine: proto.Machine{ID: "connected"}, Connected: true}, {Machine: proto.Machine{ID: "a-public"}, Connected: false}}})
	for _, state := range states.Machines {
		if state.Machine.ID == "a-public" && !state.Connected {
			t.Fatal("retained public root did not reach its own connected target")
		}
		if state.Machine.ID == "z-public" && state.Connected {
			t.Fatal("another logical root's projected connection impersonated an offline physical target")
		}
	}
}

// aliasRootsFixture is one computer whose id former was absorbed by current. "root" is registered under registered and
// runs in the private segment "segment"; "other" is a root under former, which keeps former a listed machine; "split"
// names a different root under each id.
func aliasRootsFixture(t *testing.T, registered string) (*Service, *logicalExecutionMemStore) {
	t.Helper()
	root := func(machine, session string, segments ...logwire.Segment) db.LogicalConversation {
		return db.LogicalConversation{MachineID: machine, SessionID: session, Epoch: int64(len(segments)), Segments: segments}
	}
	st := &logicalExecutionMemStore{memStore: &memStore{}, convs: []db.LogicalConversation{
		root(registered, "root", placeholderSegment("one", 1, registered, "root", "claude", "retired"), placeholderSegment("two", 2, "current", "segment", "claude", "active")),
		root("former", "other", placeholderSegment("three", 1, "current", "other", "claude", "active")),
		root("former", "split", placeholderSegment("four", 1, "former", "split-former", "claude", "active")),
		root("current", "split", placeholderSegment("five", 1, "current", "split-current", "claude", "active")),
	}}
	raw := &logicalAbsorbedDevices{&aliasDevs{fleetDevs: newFleetDevs(), alias: map[string]string{"former": "current"}}}
	raw.add("current", "Computer")
	var rows []proto.Session
	for _, id := range []string{"segment", "other", "split-former", "split-current"} {
		rows = append(rows, proto.Session{SessionID: id, Cwd: "/home/u/.persona/assistant", Assistant: true, Agent: "claude", Status: proto.StatusWorking, Rev: 1})
	}
	rows[1].Status = proto.StatusIdle // "other" can be deleted
	raw.setSessions("current", rows)
	f := newFakeHub()
	f.hello.Assistant.MachineID, f.hello.Assistant.Machines = "current", []string{"current", "former"}
	f.devices = []Device{{ID: "current", Name: "Computer", Home: "/home/u", Online: true}, {ID: "former", Name: "Computer", Home: "/home/u", Online: true}}
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	s.devs = logicalTestDevices(raw, s)
	s.logicalChanged()
	return s, st
}

func TestLogicalAliasReadsTheSessionOfOneRoot(t *testing.T) {
	for _, registered := range []string{"former", "current"} {
		s, st := aliasRootsFixture(t, registered)
		s.logicalHistory().RefreshLogicalIndex()
		for _, machine := range []string{"former", "current"} {
			t.Run(registered+" through "+machine, func(t *testing.T) {
				row, ok, err := fetchSession(t.Context(), s, machine, "root") // session.get
				if err != nil || !ok || row.MachineID != registered || row.SessionID != "root" || row.Status != proto.StatusWorking || row.State != proto.StateWorking {
					t.Errorf("session.get: %s/%s %s %s %v %v", row.MachineID, row.SessionID, row.Status, row.State, ok, err)
				}
				if _, ok, _ := fetchSession(t.Context(), s, machine, "segment"); ok {
					t.Error("session.get read a private segment")
				}
				if _, ok, err := fetchSession(t.Context(), s, machine, "split"); ok || !errors.Is(err, db.ErrConversationEpoch) {
					t.Errorf("session.get of conflicting roots: %v %v", ok, err)
				}
				reads := st.reads.Load()
				if row, ok := s.logicalHistory().NodeSessionNoDB(machine, "root"); !ok || row.MachineID != registered || row.SessionID != "root" || row.Status != proto.StatusWorking {
					t.Errorf("NodeSessionNoDB: %s/%s %s %v", row.MachineID, row.SessionID, row.Status, ok)
				}
				for _, id := range []string{"segment", "split"} {
					if row, ok := s.logicalHistory().NodeSessionNoDB(machine, id); ok {
						t.Errorf("NodeSessionNoDB read %s: %+v", id, row)
					}
				}
				if got := st.reads.Load(); got != reads {
					t.Errorf("NodeSessionNoDB read the store: %d -> %d", reads, got)
				}
			})
		}
		if _, ok := s.session(t.Context(), "elsewhere", "root"); ok {
			t.Error("another computer read the root")
		}
	}
}

// What is saved for a conversation keeps the id its root is registered under, whichever id found it.
func TestLogicalAliasKeepsTheRegisteredMachine(t *testing.T) {
	ctx := t.Context()
	for _, registered := range []string{"former", "current"} {
		s, _ := aliasRootsFixture(t, registered)
		for _, machine := range []string{"former", "current"} {
			if got := s.confirmedMainMachine(ctx, Settings{Main: "root", MachineID: machine}); got != registered {
				t.Errorf("main registered as %s, assistant on %s: confirmed on %q", registered, machine, got)
			}
			if got, _, ok := s.findSession(ctx, "root", machine); !ok || got != registered {
				t.Errorf("registered as %s, found through %s: %q %v", registered, machine, got, ok)
			}
			if got := s.conversationMachine(ctx, "root", machine); got != registered {
				t.Errorf("registered as %s, resolved through %s: %q", registered, machine, got)
			}
			if got := s.conversationMachine(ctx, "split", machine); got != machine {
				t.Errorf("a conflicting root of %s became %q", machine, got)
			}
			setSettings(t, s, func(v *Settings) { v.Main, v.MachineID, v.MainMachineID = "root", machine, "" })
			if !s.models().KeepsPickOn(ctx, "root", "former") || !s.models().KeepsPickOn(ctx, "root", "current") || s.models().KeepsPickOn(ctx, "root", "elsewhere") {
				t.Errorf("main registered as %s, assistant on %s: pick refused", registered, machine)
			}
			setSettings(t, s, func(v *Settings) { v.Main, v.MainMachineID = "split", machine })
			if former, current := s.models().KeepsPickOn(ctx, "split", "former"), s.models().KeepsPickOn(ctx, "split", "current"); former != (machine == "former") || current != (machine == "current") {
				t.Errorf("main on %s's conflicting root: former %v, current %v", machine, former, current)
			}
		}
		// On a third computer, the one root its two ids answer to is no second copy.
		if got := s.confirmedMainMachine(ctx, Settings{Main: "root", MachineID: "elsewhere"}); got != registered {
			t.Errorf("main registered as %s, assistant elsewhere: confirmed on %q", registered, got)
		}
	}
	s, _ := aliasRootsFixture(t, "former")
	if err := s.deleteConversation(ctx, "current", "other"); err != nil {
		t.Fatal(err)
	}
	if row, ok, err := s.deletedConversation(ctx, "former", "other"); err != nil || !ok || row.Machine != "former" {
		t.Fatalf("deletion kept under %q: %v %v", row.Machine, ok, err)
	}
}
