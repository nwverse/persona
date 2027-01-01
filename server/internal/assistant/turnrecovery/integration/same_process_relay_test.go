package integration_test

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// relayHub is a recoveryHub whose node "box" answers for one conversation: its record and whether its turn still runs.
type relayHub struct {
	*recoveryHub
	relayMu   sync.Mutex
	items     []proto.Item
	execution string
	probes    int    // times the node was asked whether the turn still runs, since the last list
	dones     int    // finished pushes
	shown     string // the conversation's status in the last list the manager told
}

func (h *relayHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.recoveryHub.Hello(ctx)
	hello.Notify = assistantwire.NotifyTimings{DoneDelayMS: 50, LongTurnMS: 60_000}
	return hello, err
}

func (h *relayHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.relayMu.Lock()
	items, execution := h.items, h.execution
	if call.Method == "assistant.execution" {
		h.probes++
	}
	h.relayMu.Unlock()
	switch call.Method {
	case "assistant.execution":
		return json.Marshal(proto.AssistantExecution{State: execution, Source: "runtime", Harness: "agy", RuntimeConnected: true})
	case assistant.DeviceSessionItems:
		return json.Marshal(map[string]any{"items": items, "has_more": false})
	}
	return h.recoveryHub.DeviceCall(ctx, call)
}

func (h *relayHub) NotifyRequest(_ context.Context, r assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.relayMu.Lock()
	defer h.relayMu.Unlock()
	if r.Notification.Kind == assistantwire.NotifyDone {
		h.dones++
	}
	return assistant.NotifyResult{OK: true}, nil
}

func (h *relayHub) Tell(event string, payload any) error {
	if event == assistantwire.EventFleetSessions {
		var list assistantwire.FleetSessions
		if raw, err := json.Marshal(payload); err == nil && json.Unmarshal(raw, &list) == nil && len(list.Sessions) == 1 {
			h.relayMu.Lock()
			h.shown = list.Sessions[0].Status
			h.relayMu.Unlock()
		}
	}
	return h.recoveryHub.Tell(event, payload)
}

// relayDevices is the manager's own connection to "box", whose calls the hub answers.
type relayDevices struct {
	assistant.Devices
	hub       *relayHub
	mu        sync.Mutex
	rows      []proto.Session
	connected time.Time
}

func (d *relayDevices) Has(id string) bool                                 { return id == "box" }
func (d *relayDevices) Canonical(id string) string                         { return id }
func (d *relayDevices) Watched(string, string) bool                        { return false }
func (d *relayDevices) SetKeep(map[string][]string)                        {}
func (d *relayDevices) Follow(context.Context, string, string, bool) error { return nil }
func (d *relayDevices) ConnectedNodeIDs() []string                         { return []string{"box"} }
func (d *relayDevices) Shown(id string) (devices.Shown, bool)              { return devices.Shown{}, id == "box" }
func (d *relayDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: params})
}
func (d *relayDevices) List() []devices.Summary {
	box, _ := d.Summary("box")
	return []devices.Summary{box}
}
func (d *relayDevices) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: "box", Name: "box", Online: true, Reachable: true}, id == "box"
}
func (d *relayDevices) MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool) {
	return nil, nil, nil
}
func (d *relayDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}
func (d *relayDevices) ConnectedAt(string) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.connected
}
func (d *relayDevices) Sessions(id string) ([]proto.Session, bool) {
	return d.SessionsWhere(id, func(*proto.Session) bool { return true })
}
func (d *relayDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	rows, ok := d.Sessions(id)
	return append(dst, rows...), ok
}
func (d *relayDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	d.mu.Lock()
	rows := slices.Clone(d.rows)
	d.mu.Unlock()
	return slices.DeleteFunc(rows, func(s proto.Session) bool { return !keep(&s) }), id == "box"
}
func (d *relayDevices) Session(id, session string) (proto.Session, bool) {
	rows, _ := d.SessionsWhere(id, func(s *proto.Session) bool { return s.SessionID == session })
	if len(rows) == 0 {
		return proto.Session{}, false
	}
	return rows[0], true
}

// A relay from another conversation that a restart cut off while the manager kept running is continued once, along
// every path its stop can be listed. No such stop counts as a finished turn. A turn that still runs, and an owner's
// turn, stay as they are (#52755).
func TestSameProcessRelayIsContinuedFromTheSessionList(t *testing.T) {
	const notice = "[Notice] All your subagents and background tasks have been stopped due to server restart."
	type node struct {
		list      func(change func(*proto.Session)) // lists the working row with a change
		reconnect func()
		judged    func() // waits until the manager has judged the last list's stop
	}
	killed := func(s *proto.Session) {
		s.TurnError, s.TurnErrorKind = "agy acp exited (SIGTERM)", proto.TurnErrorStopped
	}
	restarted := func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart} }
	working := func(*proto.Session) {}
	for _, tc := range []struct {
		name      string
		owner     bool
		execution string
		loaded    string // what the node says of the turn once it has loaded its state; a sweep follows
		extra     []proto.Item
		drive     func(node)
		want      string // the ledger's state
		sends     int
	}{
		{name: "a new connection lists the worker killed", execution: proto.ExecutionStopped, want: db.TurnResuming, sends: 1,
			drive: func(n node) {
				n.list(working)
				n.reconnect()
				n.list(func(s *proto.Session) {
					s.Status, s.Rev = proto.StatusIdle, 2
					killed(s)
				})
			}},
		{name: "the node still loads its state", execution: proto.ExecutionUnknown, loaded: proto.ExecutionStopped, want: db.TurnResuming, sends: 1,
			drive: func(n node) {
				n.list(working)
				n.reconnect()
				n.list(func(s *proto.Session) { s.Status, s.Rev = proto.StatusIdle, 2; restarted(s) })
			}},
		{name: "interrupted on the same connection", execution: proto.ExecutionStopped, want: db.TurnResuming, sends: 1,
			drive: func(n node) {
				n.list(working)
				n.list(func(s *proto.Session) { s.Status, s.Rev = proto.StatusInterrupted, 2; restarted(s) })
			}},
		{name: "interrupted, the worker kill listed late", execution: proto.ExecutionStopped, want: db.TurnResuming, sends: 1,
			drive: func(n node) {
				stop := func(s *proto.Session) { s.Status, s.Rev = proto.StatusInterrupted, 2 }
				n.list(working)
				n.list(func(s *proto.Session) { stop(s) })
				n.judged()
				n.list(func(s *proto.Session) { stop(s); killed(s) })
			}},
		{name: "interrupted, the kill classified late", execution: proto.ExecutionStopped, want: db.TurnResuming, sends: 1,
			drive: func(n node) {
				stop := func(s *proto.Session) { s.Status, s.Rev = proto.StatusInterrupted, 2 }
				n.list(working)
				n.list(func(s *proto.Session) { stop(s); killed(s); s.TurnErrorKind = proto.TurnErrorTransient })
				n.judged()
				n.list(func(s *proto.Session) { stop(s); killed(s) })
			}},
		{name: "interrupted, the restart listed late", execution: proto.ExecutionStopped, want: db.TurnResuming, sends: 1,
			drive: func(n node) {
				stop := func(s *proto.Session) { s.Status, s.Rev = proto.StatusInterrupted, 2 }
				n.list(working)
				n.list(func(s *proto.Session) { stop(s) })
				n.judged()
				n.list(func(s *proto.Session) { stop(s); restarted(s) })
			}},
		{name: "idle after offline, the kill classified late", execution: proto.ExecutionStopped, want: db.TurnResuming, sends: 1,
			drive: func(n node) {
				stop := func(s *proto.Session) { s.Status, s.Rev = proto.StatusIdle, 2; killed(s) }
				n.list(working)
				n.list(func(s *proto.Session) { s.Status, s.Rev = proto.StatusOffline, 2 })
				n.list(func(s *proto.Session) { stop(s); s.TurnErrorKind = proto.TurnErrorTransient })
				n.judged()
				n.list(stop)
			}},
		{name: "interrupted, listed again without evidence", execution: proto.ExecutionStopped, want: db.TurnPending,
			drive: func(n node) {
				n.list(working)
				n.list(func(s *proto.Session) { s.Status, s.Rev = proto.StatusInterrupted, 2 })
				n.judged()
				n.list(func(s *proto.Session) { s.Status, s.Rev = proto.StatusInterrupted, 2 })
			}},
		{name: "offline, then idle", execution: proto.ExecutionStopped, want: db.TurnResuming, sends: 1,
			extra: []proto.Item{{ID: "sr#0", Seq: 13, Role: "system", Kind: proto.KindNotice, Text: notice}},
			drive: func(n node) {
				n.list(working)
				n.list(func(s *proto.Session) { s.Status, s.Rev = proto.StatusOffline, 2 })
				n.list(func(s *proto.Session) { s.Status, s.Rev = proto.StatusIdle, 3 })
			}},
		{name: "the turn still runs", execution: proto.ExecutionRunning, want: db.TurnPending,
			extra: []proto.Item{{ID: "mid#0", Seq: 13, Role: "assistant", Kind: proto.KindThinking, Text: "still investigating"}},
			drive: func(n node) {
				n.list(working)
				n.reconnect()
				n.list(func(s *proto.Session) { s.Status, s.Rev = proto.StatusDone, 2; restarted(s) })
			}},
		{name: "an owner's turn", owner: true, execution: proto.ExecutionStopped, want: db.TurnPending,
			drive: func(n node) {
				n.list(working)
				n.reconnect()
				n.list(func(s *proto.Session) { s.Status, s.Rev = proto.StatusDone, 2; restarted(s) })
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := os.Getenv(dbtest.Env)
			if base == "" {
				t.Skip(dbtest.Env + " not set")
			}
			ctx := t.Context()
			url, drop, err := dbtest.Own(ctx, base)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(drop)
			database, sql, _ := pooltest.OpenObserved(t, url)
			st := repositorystore.New(database)
			seedConfig(t, st, "", true, nil)
			if err := database.AdoptConversation(ctx, "box", "s1", "segment-1", "agy", "h1"); err != nil {
				t.Fatal(err)
			}

			now := time.Now()
			const relay = "relay-1"
			id, input := transcript.SystemTurnClientIDPrefix+relay, proto.Item{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText,
				Text: prompts.RelayMessageText("Investigate the upgrade logs and report back.",
					&proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "origin", Title: "Origin", OwnerQuoted: true}, relay)}
			if tc.owner {
				id, input.Text, input.ClientMsgID = "owner-1", "check logs", "owner-1"
			}
			items := append([]proto.Item{input,
				{ID: "t1#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: "Read"},
				{ID: "r1#0", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "ok"}}, tc.extra...)
			for i := range items {
				items[i].TS = now.Add(time.Duration(i-60) * time.Second)
			}
			hub := &relayHub{recoveryHub: newRecoveryHub(nil), items: items, execution: tc.execution}
			box := &relayDevices{hub: hub, connected: now.Add(-time.Hour)}
			svc := newService(t, hub, st, box)
			if tc.owner {
				err = database.RecordOwnerTurnInput(ctx, "box", "s1", id, 1, nil, nil, nil)
			} else {
				err = database.RecordSystemTurnInput(ctx, "box", "s1", id, 1, nil, nil, nil)
			}
			if err != nil {
				t.Fatal(err)
			}

			ledger := func() (state, reason string) {
				_ = sql.QueryRow(ctx, "SELECT state, reason FROM conversation_turn_executions WHERE client_msg_id=$1", id).Scan(&state, &reason)
				return state, reason
			}
			wait := func(what string, done func() bool) {
				t.Helper()
				look, end := time.NewTicker(10*time.Millisecond), time.NewTimer(10*time.Second)
				defer look.Stop()
				defer end.Stop()
				for !done() {
					select {
					case <-look.C:
					case <-end.C:
						state, reason := ledger()
						t.Fatalf("%s: the ledger keeps the relay %q (%q), %d went out", what, state, reason, len(hub.takeSends()))
					}
				}
			}
			tc.drive(node{
				list: func(change func(*proto.Session)) {
					row := proto.Session{SessionID: "s1", MachineID: "box", Assistant: true, Agent: "agy", Launcher: "agy",
						SourceKind: proto.SourceRuntime, SourceInstanceID: "antigravity", Status: proto.StatusWorking, UpdatedAt: now, Rev: 1}
					change(&row)
					hub.setSessions("box", row)
					box.mu.Lock()
					box.rows = []proto.Session{row}
					box.mu.Unlock()
					hub.relayMu.Lock()
					hub.probes = 0
					hub.relayMu.Unlock()
					svc.NodeEvent("box", "sessions.changed", json.RawMessage(`{}`))
					wait("the list is taken", func() bool { // a later list would replace one still waiting
						hub.relayMu.Lock()
						defer hub.relayMu.Unlock()
						return hub.shown == row.Status
					})
				},
				judged: func() {
					wait("the stop is judged", func() bool { // its row is read before the probe
						hub.relayMu.Lock()
						defer hub.relayMu.Unlock()
						return hub.probes > 0
					})
				},
				reconnect: func() {
					box.mu.Lock()
					box.connected = time.Now()
					box.mu.Unlock()
				},
			})
			if tc.loaded != "" {
				wait("the node loads", func() bool { _, reason := ledger(); return reason != "" })
				if _, err := sql.Exec(ctx, "UPDATE conversation_turn_executions SET updated_at=now()-interval '1 minute'"); err != nil {
					t.Fatal(err)
				}
				hub.relayMu.Lock()
				hub.execution = tc.loaded
				hub.relayMu.Unlock()
				serve, stop := context.WithCancel(ctx)
				stopped := make(chan struct{})
				go func() { defer close(stopped); svc.Run(serve) }() // its first sweep: the relay came after this manager started
				defer func() { stop(); <-stopped }()
			}
			if tc.sends > 0 {
				wait("the continuation", func() bool { state, _ := ledger(); return state == tc.want })
			}
			quiet := time.NewTimer(400 * time.Millisecond) // for a second continuation, or a finished push
			defer quiet.Stop()
			<-quiet.C
			sends := hub.takeSends()
			if state, reason := ledger(); state != tc.want || len(sends) != tc.sends {
				t.Fatalf("the ledger keeps the turn %q (%q), want %q; %d went out, want %d: %v", state, reason, tc.want, len(sends), tc.sends, sends)
			}
			for _, sent := range sends {
				if cid, _ := sent["client_msg_id"].(string); !transcript.IsAutoResumeContinuationID(cid) {
					t.Errorf("%q went out, want a continuation", cid)
				}
			}
			hub.relayMu.Lock()
			defer hub.relayMu.Unlock()
			if hub.dones != 0 {
				t.Errorf("%d finished pushes for a turn that did not finish", hub.dones)
			}
		})
	}
}
