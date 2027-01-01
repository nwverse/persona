package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/aside"
	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type logicalAsideStore struct {
	*handoffTestStore
}

func (s *logicalAsideStore) LogicalConversation(ctx context.Context, machine, sid string) (*db.LogicalConversation, error) {
	conversations, err := s.LogicalConversations(ctx)
	if err != nil {
		return nil, err
	}
	for i, c := range conversations {
		if c.MachineID == machine && c.SessionID == sid {
			return &conversations[i], nil
		}
		for _, segment := range c.Segments {
			if segment.MachineID == machine && segment.SessionID == sid {
				return &conversations[i], nil
			}
		}
	}
	return nil, nil
}

func (s *logicalAsideStore) AcquireConversationLease(ctx context.Context, req db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	c, err := s.LogicalConversation(ctx, req.Machine, req.Session)
	if err != nil {
		return nil, nil, err
	}
	if c == nil || c.Epoch != req.Epoch {
		return nil, nil, db.ErrConversationEpoch
	}
	return &db.ConversationLease{
		ID: "lease-" + req.Purpose, Token: "tok-" + req.Purpose,
		Machine: req.Machine, Session: req.Session, Epoch: c.Epoch,
		Kind: req.Kind, InputMsgID: req.InputMsgID, ExpiresAt: time.Now().Add(time.Minute),
	}, c, nil
}

type logicalAsideNodeCall struct {
	machine string
	method  string
	params  map[string]any
}

type logicalAsideDevices struct {
	*lookupTestDevices
	callMu sync.Mutex
	calls  []logicalAsideNodeCall
	onCall func(machine, method string, params map[string]any) (any, error)
}

func (*logicalAsideDevices) NodeAnnounced(string, string) bool { return true }

func (d *logicalAsideDevices) CallNode(_ context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	var p map[string]any
	_ = json.Unmarshal(raw, &p)
	d.callMu.Lock()
	d.calls = append(d.calls, logicalAsideNodeCall{machine: machine, method: method, params: p})
	fn := d.onCall
	d.callMu.Unlock()
	if fn != nil {
		out, err := fn(machine, method, p)
		if err != nil {
			return nil, err
		}
		if out == nil {
			return json.RawMessage(`{}`), nil
		}
		b, err := json.Marshal(out)
		return b, err
	}
	return json.RawMessage(`{}`), nil
}

func (d *logicalAsideDevices) recordedCalls() []logicalAsideNodeCall {
	d.callMu.Lock()
	defer d.callMu.Unlock()
	return slices.Clone(d.calls)
}

type fleetRowsCapture struct {
	mu      sync.Mutex
	byMid   map[string][]proto.Session
	changed chan struct{}
}

func (c *fleetRowsCapture) take(event string, params json.RawMessage) {
	if event != assistantwire.EventFleetSessions {
		return
	}
	var list assistantwire.FleetSessions
	if json.Unmarshal(params, &list) != nil {
		return
	}
	c.mu.Lock()
	if c.byMid == nil {
		c.byMid = map[string][]proto.Session{}
	}
	c.byMid[string(list.MachineID)] = slices.Clone(list.Sessions)
	c.mu.Unlock()
	select {
	case c.changed <- struct{}{}:
	default:
	}
}

func (c *fleetRowsCapture) rows(machine string) []proto.Session {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.byMid[machine])
}

func rowByID(rows []proto.Session, id string) (proto.Session, bool) {
	for _, r := range rows {
		if r.SessionID == id {
			return r, true
		}
	}
	return proto.Session{}, false
}

func startLogicalAsideHarness(t *testing.T, store assistant.Store, devs assistant.Devices) (context.Context, *rpc.Peer, *assistant.Service, *fleetRowsCapture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	up := make(chan *rpc.Peer, 1)
	capRows := &fleetRowsCapture{changed: make(chan struct{}, 1)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("hub", conn)
		peer.OnEvent = capRows.take
		peer.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodHello:
				select {
				case up <- peer:
				default:
				}
				return assistant.Hello{
					Owner: "owner", Locale: "en", ArchivedApart: true, IncompleteSessions: true,
					Assistant: assistant.Placement{MachineID: "box", Machines: []string{"box"}},
				}, nil
			case assistantwire.MethodDevice:
				return json.RawMessage(`{}`), nil
			}
			return struct{}{}, nil
		}
		_ = peer.Serve(r.Context(), conn)
	}))
	link := assistant.NewBusHub(assistant.BusOptions{ID: "assistant", Hub: server.URL, Token: "test"})
	svc := assistant.New(assistant.Options{
		ID: "assistant", Hub: link, Devices: devs, Store: func() assistant.Store { return store }, Modules: []modapi.Module{},
	})
	served := make(chan error, 1)
	go func() { served <- link.Serve(ctx, svc) }()
	t.Cleanup(func() {
		cancel()
		<-served
		server.Close()
		svc.Close()
	})
	if err := link.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	return ctx, <-up, svc, capRows
}

func waitFleetCondition(t *testing.T, desc string, capRows *fleetRowsCapture, trigger func(), check func() bool) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if check() {
			return
		}
		if trigger != nil {
			trigger()
		}
		select {
		case <-capRows.changed:
		case <-ticker.C:
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}

// Pre-existing unpromoted side chats persisted with side_of=<physical-segment-id> fold under their logical parent
// without modifying node files, survive further engine switches, and detach permanently upon promotion.
func TestLogicalAsideHistoricalHealingAndPromotion(t *testing.T) {
	const (
		logicalID    = "10000000-0000-4000-8000-000000000101"
		agyPhysSeg   = "agy-10000000-0000-4000-8000-000000000102"
		codexPhysSeg = "codex-10000000-0000-4000-8000-000000000103"
		histSideID   = "agy-10000000-0000-4000-8000-000000000104"
		promotedID   = "agy-10000000-0000-4000-8000-000000000105"
	)

	store := &logicalAsideStore{handoffTestStore: newHandoffTestStore()}
	if err := store.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "box", Main: logicalID, MainMachineID: "box"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := store.PutSetting(t.Context(), origins.Key, map[string]any{
		histSideID: map[string]any{"machine_id": "box", "origin": conversationhistory.OriginAside, "ref": logicalID, "by": "start", "at": now},
		promotedID: map[string]any{"machine_id": "box", "origin": conversationhistory.OriginUser, "ref": "", "by": "start", "at": now},
	}); err != nil {
		t.Fatal(err)
	}
	store.putConv(&db.LogicalConversation{
		MachineID: "box", SessionID: logicalID, Epoch: 2, Revision: 5,
		Segments: []logwire.Segment{
			makeTestSegment("seg-1", 1, "box", logicalID, "claude", "claude", "", "", "h1", "retired"),
			makeTestSegment("seg-2", 2, "box", agyPhysSeg, "agy", "agy", "", "", "h2", "active"),
		},
	})

	devs := &logicalAsideDevices{
		lookupTestDevices: &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{"box": nil}},
	}
	dir := lookupAssistantDir(devs.lookupTestDevices, "box")

	histSideRow := proto.Session{MachineID: "box", SessionID: histSideID, Assistant: true, Cwd: dir, Agent: "agy", Status: proto.StatusIdle}
	// Simulates legacy node state.json with side_of pointing to the hidden physical segment.
	histSideRow.SetParentAgentID(agyPhysSeg)
	promotedRow := proto.Session{MachineID: "box", SessionID: promotedID, Assistant: true, Cwd: dir, Agent: "agy", Status: proto.StatusIdle}
	devs.rows["box"] = []proto.Session{
		{MachineID: "box", SessionID: agyPhysSeg, Assistant: true, Cwd: dir, Agent: "agy", Status: proto.StatusIdle, Title: "Switched chat"},
		histSideRow,
		promotedRow,
	}

	devs.onCall = func(machine, method string, params map[string]any) (any, error) {
		if method == "assistant.aside_promote" {
			sid, _ := params["session_id"].(string)
			devs.mu.Lock()
			for i := range devs.rows[machine] {
				if devs.rows[machine][i].SessionID == sid {
					devs.rows[machine][i].SetParentAgentID("")
				}
			}
			devs.mu.Unlock()
			return map[string]string{"session_id": sid}, nil
		}
		return map[string]any{"ok": true}, nil
	}

	ctx, peer, svc, capRows := startLogicalAsideHarness(t, store, devs)
	resync := func() {
		_ = peer.Notify(assistantwire.EventFleetSessionsResync, assistantwire.FleetSessionsResync{MachineID: "box"})
	}

	// 1. Historical unpromoted side folds under logicalID; already-promoted side stays detached.
	waitFleetCondition(t, "historical side folded under logical parent", capRows, resync, func() bool {
		rows := capRows.rows("box")
		parent, okP := rowByID(rows, logicalID)
		side, okS := rowByID(rows, histSideID)
		prom, okPr := rowByID(rows, promotedID)
		if !okP || !okS || !okPr {
			return false
		}
		if _, leaked := rowByID(rows, agyPhysSeg); leaked {
			return false
		}
		return side.ParentAgentID() == logicalID &&
			side.FoldedUnder() == logicalID &&
			side.FoldedAs() == proto.FoldedAsSide &&
			parent.Children().Sides == 1 &&
			parent.Children().Total == 1 &&
			prom.ParentAgentID() == "" &&
			prom.FoldedUnder() == "" &&
			prom.FoldedAs() == ""
	})

	// Point lookup also returns the remapped ParentAgentID and fold placement.
	lookupGot, err := buswire.Call(ctx, peer, assistantwire.FleetSessionLookupMethod, assistantwire.FleetSessionLookupParams{
		MachineID: "box", SessionID: wireids.SessionID(histSideID),
	})
	if err != nil || !lookupGot.Found || lookupGot.Session == nil {
		t.Fatalf("FleetSessionLookup(%s) = %+v, %v", histSideID, lookupGot, err)
	}
	if lookupGot.Session.ParentAgentID() != logicalID || lookupGot.Session.FoldedUnder() != logicalID || lookupGot.Session.FoldedAs() != proto.FoldedAsSide {
		t.Fatalf("lookup row mismatch: parent=%q under=%q as=%q",
			lookupGot.Session.ParentAgentID(), lookupGot.Session.FoldedUnder(), lookupGot.Session.FoldedAs())
	}

	// 2. Parent switches engines again (seg-2 retired and eventually absent from node list): side stays folded.
	store.putConv(&db.LogicalConversation{
		MachineID: "box", SessionID: logicalID, Epoch: 3, Revision: 9,
		Segments: []logwire.Segment{
			makeTestSegment("seg-1", 1, "box", logicalID, "claude", "claude", "", "", "h1", "retired"),
			makeTestSegment("seg-2", 2, "box", agyPhysSeg, "agy", "agy", "", "", "h2", "retired"),
			makeTestSegment("seg-3", 3, "box", codexPhysSeg, "codex", "codex", "", "", "h3", "active"),
		},
	})
	// Node drops agyPhysSeg so LinkPersonaSides emits empty ParentAgentID; RestoreAsideParents restores logicalID.
	histSideDetached := proto.Session{MachineID: "box", SessionID: histSideID, Assistant: true, Cwd: dir, Agent: "agy", Status: proto.StatusIdle}
	devs.mu.Lock()
	devs.rows["box"] = []proto.Session{
		{MachineID: "box", SessionID: codexPhysSeg, Assistant: true, Cwd: dir, Agent: "codex", Status: proto.StatusIdle, Title: "Switched chat"},
		histSideDetached,
		promotedRow,
	}
	devs.mu.Unlock()
	waitFleetCondition(t, "side remains folded after parent switches engines again", capRows, resync, func() bool {
		rows := capRows.rows("box")
		parent, okP := rowByID(rows, logicalID)
		side, okS := rowByID(rows, histSideID)
		return okP && okS && parent.Agent == "codex" &&
			side.ParentAgentID() == logicalID && side.FoldedUnder() == logicalID && side.FoldedAs() == proto.FoldedAsSide &&
			parent.Children().Sides == 1
	})

	// 3. Promote detaches the side permanently and is idempotent on retry.
	for attempt := range 2 {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/"+histSideID+"/aside/promote", nil)
		req.Header.Set(assistant.RoleHeader, "full")
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("promote attempt %d: %d %s", attempt+1, w.Code, w.Body.String())
		}
	}
	waitFleetCondition(t, "promoted side stays detached and parent sides drops to 0", capRows, resync, func() bool {
		rows := capRows.rows("box")
		parent, okP := rowByID(rows, logicalID)
		side, okS := rowByID(rows, histSideID)
		return okP && okS &&
			side.Origin == conversationhistory.OriginUser &&
			side.OriginRef == "" &&
			side.ParentAgentID() == "" &&
			side.FoldedUnder() == "" &&
			side.FoldedAs() == "" &&
			parent.Children().Sides == 0
	})
}

// Opening a new side chat on a switched logical conversation works for both record-based (updated node with
// logical side_of + source_id, and older rolling-upgrade node that ignores side_of/source_id and links to the
// physical segment to keep restriction inheritance intact) and Claude-forked paths.
func TestLogicalAsideOpenRecordAndForkPaths(t *testing.T) {
	const (
		agyLogicalID    = "10000000-0000-4000-8000-000000000201"
		agyPhysSeg      = "agy-10000000-0000-4000-8000-000000000202"
		agyNewSide      = "agy-10000000-0000-4000-8000-000000000203"
		claudeLogicalID = "10000000-0000-4000-8000-000000000211"
		claudePhysSeg   = "10000000-0000-4000-8000-000000000212"
		codexLogicalID  = "10000000-0000-4000-8000-000000000221"
		codexPhysSeg    = "codex-10000000-0000-4000-8000-000000000222"
		codexNewSide    = "codex-10000000-0000-4000-8000-000000000223"
	)

	store := &logicalAsideStore{handoffTestStore: newHandoffTestStore()}
	if err := store.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "box", Main: agyLogicalID, MainMachineID: "box"}); err != nil {
		t.Fatal(err)
	}
	store.putConv(&db.LogicalConversation{
		MachineID: "box", SessionID: agyLogicalID, Epoch: 2, Revision: 4,
		Segments: []logwire.Segment{
			makeTestSegment("a1", 1, "box", agyLogicalID, "claude", "claude", "", "", "h1", "retired"),
			makeTestSegment("a2", 2, "box", agyPhysSeg, "agy", "agy", "", "", "h2", "active"),
		},
	})
	store.putConv(&db.LogicalConversation{
		MachineID: "box", SessionID: claudeLogicalID, Epoch: 2, Revision: 6,
		Segments: []logwire.Segment{
			makeTestSegment("c1", 1, "box", claudeLogicalID, "codex", "codex", "", "", "h3", "retired"),
			makeTestSegment("c2", 2, "box", claudePhysSeg, "claude", "claude", "", "", "h4", "active"),
		},
	})
	store.putConv(&db.LogicalConversation{
		MachineID: "box", SessionID: codexLogicalID, Epoch: 2, Revision: 8,
		Segments: []logwire.Segment{
			makeTestSegment("x1", 1, "box", codexLogicalID, "claude", "claude", "", "", "h5", "retired"),
			makeTestSegment("x2", 2, "box", codexPhysSeg, "codex", "codex", "", "", "h6", "active"),
		},
	})

	devs := &logicalAsideDevices{
		lookupTestDevices: &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{"box": nil}},
	}
	dir := lookupAssistantDir(devs.lookupTestDevices, "box")
	devs.rows["box"] = []proto.Session{
		{MachineID: "box", SessionID: agyPhysSeg, Assistant: true, Cwd: dir, Agent: "agy", Launcher: "agy", Status: proto.StatusIdle, Title: "Agy switched"},
		{MachineID: "box", SessionID: claudePhysSeg, Assistant: true, Cwd: dir, Agent: "claude", Launcher: "claude", Status: proto.StatusIdle, Title: "Claude switched"},
		{MachineID: "box", SessionID: codexPhysSeg, Assistant: true, Cwd: dir, Agent: "codex", Launcher: "codex", Status: proto.StatusIdle, Title: "Codex switched"},
	}

	var forkedSideID string
	devs.onCall = func(machine, method string, params map[string]any) (any, error) {
		switch method {
		case assistant.DeviceAssistantPrepare:
			return map[string]string{"cwd": dir}, nil
		case aside.DeviceAssistantAside:
			sid, _ := params["session_id"].(string)
			if sid == agyPhysSeg {
				// Updated node echoes side_of as parent and returns active segment as source.
				sideOf, _ := params["side_of"].(string)
				return map[string]any{
					"record": "record of agy segment", "agent": "agy", "launcher": "agy",
					"cwd": dir, "parent": sideOf, "source": agyPhysSeg,
				}, nil
			}
			if sid == codexPhysSeg {
				// Older node ignores side_of and returns physical segment ID in parent (no source).
				return map[string]any{
					"record": "record of codex segment", "agent": "codex", "launcher": "codex",
					"cwd": dir, "parent": codexPhysSeg,
				}, nil
			}
			if sid == claudePhysSeg {
				// Older node ignores side_of on Claude fork and binds ParentAgentID to claudePhysSeg.
				newID, _ := params["new_session_id"].(string)
				forkedSideID = newID
				row := proto.Session{MachineID: machine, SessionID: newID, Assistant: true, Cwd: dir, Agent: "claude", Status: proto.StatusIdle}
				row.SetParentAgentID(claudePhysSeg)
				devs.mu.Lock()
				devs.rows[machine] = append(devs.rows[machine], row)
				devs.mu.Unlock()
				return map[string]any{"session_id": newID, "agent": "claude", "parent": claudePhysSeg}, nil
			}
		case assistant.DeviceAssistantSend:
			if params["session_id"] == nil || params["session_id"] == "" {
				launcher, _ := params["launcher"].(string)
				if launcher == "codex" {
					// Older node links codexNewSide to codexPhysSeg; logicalDevices remaps ParentAgentID -> codexLogicalID.
					row := proto.Session{MachineID: machine, SessionID: codexNewSide, Assistant: true, Cwd: dir, Agent: "codex", Status: proto.StatusIdle}
					row.SetParentAgentID(codexPhysSeg)
					devs.mu.Lock()
					devs.rows[machine] = append(devs.rows[machine], row)
					devs.mu.Unlock()
					return map[string]any{"session_id": codexNewSide}, nil
				}
				// Updated node links agyNewSide to agyLogicalID; retired agyLogicalID is absent from node list so
				// LinkPersonaSides leaves ParentAgentID empty and manager restores it from OriginRef.
				devs.mu.Lock()
				devs.rows[machine] = append(devs.rows[machine], proto.Session{
					MachineID: machine, SessionID: agyNewSide, Assistant: true, Cwd: dir, Agent: "agy", Status: proto.StatusIdle,
				})
				devs.mu.Unlock()
				return map[string]any{"session_id": agyNewSide}, nil
			}
			return map[string]any{"ok": true}, nil
		case aside.DeviceAssistantAsideLink:
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{"ok": true}, nil
	}

	_, peer, svc, capRows := startLogicalAsideHarness(t, store, devs)
	resync := func() {
		_ = peer.Notify(assistantwire.EventFleetSessionsResync, assistantwire.FleetSessionsResync{MachineID: "box"})
	}

	for _, tc := range []struct {
		name, id, body string
	}{
		{"agy_updated_node", agyLogicalID, `{"text":"Quick question on agy"}`},
		{"codex_old_node", codexLogicalID, `{"text":"Quick question on codex"}`},
		{"claude_fork", claudeLogicalID, `{"text":"Quick question on claude"}`},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/"+tc.id+"/aside", strings.NewReader(tc.body))
		req.Header.Set(assistant.RoleHeader, "full")
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("open %s aside: %d %s", tc.name, w.Code, w.Body.String())
		}
	}

	var sawAgyAside, sawAgyLink, sawCodexAside, sawCodexLink, sawClaudeAside bool
	for _, c := range devs.recordedCalls() {
		if c.method == aside.DeviceAssistantAside && c.params["session_id"] == agyPhysSeg {
			if c.params["side_of"] != agyLogicalID {
				t.Fatalf("agy assistant.aside side_of = %v, want %s", c.params["side_of"], agyLogicalID)
			}
			sawAgyAside = true
		}
		if c.method == aside.DeviceAssistantAsideLink && c.params["session_id"] == agyNewSide {
			if c.params["side_of"] != agyLogicalID || c.params["source_id"] != agyPhysSeg {
				t.Fatalf("agy assistant.aside_link = %+v, want side_of=%s source_id=%s", c.params, agyLogicalID, agyPhysSeg)
			}
			sawAgyLink = true
		}
		if c.method == aside.DeviceAssistantAside && c.params["session_id"] == codexPhysSeg {
			if c.params["side_of"] != codexLogicalID {
				t.Fatalf("codex assistant.aside side_of = %v, want %s", c.params["side_of"], codexLogicalID)
			}
			sawCodexAside = true
		}
		if c.method == aside.DeviceAssistantAsideLink && c.params["session_id"] == codexNewSide {
			if c.params["side_of"] != codexPhysSeg || c.params["source_id"] != nil {
				t.Fatalf("old-node codex assistant.aside_link = %+v, want side_of=%s without source_id", c.params, codexPhysSeg)
			}
			sawCodexLink = true
		}
		if c.method == aside.DeviceAssistantAside && c.params["session_id"] == claudePhysSeg {
			if c.params["side_of"] != claudeLogicalID {
				t.Fatalf("claude assistant.aside side_of = %v, want %s", c.params["side_of"], claudeLogicalID)
			}
			sawClaudeAside = true
		}
	}
	if !sawAgyAside || !sawAgyLink || !sawCodexAside || !sawCodexLink || !sawClaudeAside || forkedSideID == "" {
		t.Fatalf("missing expected node calls: agyAside=%v agyLink=%v codexAside=%v codexLink=%v claudeAside=%v forkedSideID=%q calls=%+v",
			sawAgyAside, sawAgyLink, sawCodexAside, sawCodexLink, sawClaudeAside, forkedSideID, devs.recordedCalls())
	}

	// All three new side chats fold cleanly under their respective logical parents.
	waitFleetCondition(t, "all new logical side chats folded", capRows, resync, func() bool {
		rows := capRows.rows("box")
		agyParent, okAP := rowByID(rows, agyLogicalID)
		agySide, okAS := rowByID(rows, agyNewSide)
		codexParent, okXP := rowByID(rows, codexLogicalID)
		codexSide, okXS := rowByID(rows, codexNewSide)
		claudeParent, okCP := rowByID(rows, claudeLogicalID)
		claudeSide, okCS := rowByID(rows, forkedSideID)
		return okAP && okAS && okXP && okXS && okCP && okCS &&
			agySide.ParentAgentID() == agyLogicalID && agySide.FoldedUnder() == agyLogicalID && agySide.FoldedAs() == proto.FoldedAsSide &&
			agyParent.Children().Sides == 1 &&
			codexSide.ParentAgentID() == codexLogicalID && codexSide.FoldedUnder() == codexLogicalID && codexSide.FoldedAs() == proto.FoldedAsSide &&
			codexParent.Children().Sides == 1 &&
			claudeSide.ParentAgentID() == claudeLogicalID && claudeSide.FoldedUnder() == claudeLogicalID && claudeSide.FoldedAs() == proto.FoldedAsSide &&
			claudeParent.Children().Sides == 1
	})
}
