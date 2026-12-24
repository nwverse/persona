package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type switchAliasDevices struct {
	*lookupTestDevices
	hub *handoffTestHub
}

func (d *switchAliasDevices) Canonical(id string) string {
	if id == "former" {
		return "server"
	}
	return id
}

func (d *switchAliasDevices) PhysicalAliases(id string) []string {
	if d.Canonical(id) == "server" {
		return []string{"former", "server"}
	}
	return []string{id}
}

func (d *switchAliasDevices) CallNode(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: d.Canonical(machine), Method: method, Params: params})
}

func switchAliasService(store assistant.Store) *assistant.Service {
	hub := newHandoffTestHub()
	row := proto.Session{MachineID: "server", SessionID: "chat", Cwd: "/home/user/.persona/assistant", Assistant: true, Agent: "claude", Launcher: "claude", Status: proto.StatusIdle}
	rows := map[string][]proto.Session{"server": {row}, "former": {row}}
	for machine := range rows {
		hub.sessions[[2]string{machine, "chat"}] = row
	}
	devs := &switchAliasDevices{&lookupTestDevices{Devices: devices.New(devices.Options{}), rows: rows}, hub}
	return assistant.New(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
}

func aliasRoot(machine string) *db.LogicalConversation {
	return &db.LogicalConversation{MachineID: machine, SessionID: "chat", Epoch: 1, Segments: []logwire.Segment{
		makeTestSegment("first", 1, machine, "chat", "claude", "claude", "", "", "history", "active"),
	}}
}

func aliasRequest(s *assistant.Service, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/assistant/"+path, strings.NewReader(body)))
	return w
}

func startAliasSwitch(s *assistant.Service, machine string) *httptest.ResponseRecorder {
	return aliasRequest(s, http.MethodPost, "conversations/chat/switch", `{"source_machine_id":"`+machine+`","operation_id":"change","expected_epoch":1,"machine_id":"server","launcher":"codex"}`)
}

func TestLogicalSwitchMachineAlias(t *testing.T) {
	for _, pair := range [][2]string{{"former", "server"}, {"server", "former"}} {
		root, alias := pair[0], pair[1]
		t.Run(root+"-via-"+alias, func(t *testing.T) {
			st := newHandoffTestStore()
			st.putConv(aliasRoot(root))
			s := switchAliasService(st)
			for _, machine := range []string{alias, root, alias} {
				w := startAliasSwitch(s, machine)
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"preparing"`) {
					t.Fatalf("switch via %s: %d %s", machine, w.Code, w.Body)
				}
			}
			ops := st.startedSwitches()
			if len(ops) != 1 || decodeSwitchReq(t, ops[0]).Launcher != "codex" {
				t.Fatalf("started %+v", ops)
			}
			op, err := st.ConversationSwitch(t.Context(), root, "chat", "change")
			if err != nil || op == nil {
				t.Fatalf("missing root operation: %+v %v", op, err)
			}
			s = switchAliasService(st)
			for _, machine := range []string{alias, root} {
				w := aliasRequest(s, http.MethodGet, "conversations/chat/switch/change?machine_id="+machine, "")
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"preparing"`) {
					t.Fatalf("observe via %s: %d %s", machine, w.Code, w.Body)
				}
			}
		})
	}
}

// A saved batch keeps the caller's address even if a restart loses the progress
// write. The operation itself and its epoch fence belong to the registered root.
func TestLogicalSwitchAliasBatchRecovery(t *testing.T) {
	for _, pair := range [][2]string{{"former", "server"}, {"server", "former"}} {
		root, alias := pair[0], pair[1]
		for _, cancel := range []bool{false, true} {
			action, phase := "accept", "accepted"
			if cancel {
				action, phase = "cancel", "rejected"
			}
			t.Run(root+"/"+action, func(t *testing.T) {
				ctx := t.Context()
				st, _, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
				must(t, st.AdoptConversation(ctx, root, "chat", "first", "claude", "history"))
				item := convswitch.ConversationSwitchItem{Machine: alias, ConversationID: "chat", OperationID: "change", ExpectedEpoch: 1, Outcome: convswitch.Queued,
					Before: models.ConversationExecution{Machine: alias, Launcher: "claude"}, Target: models.ConversationExecution{Machine: "server", Launcher: "codex"}}
				run := func(want string) {
					t.Helper()
					batch := convswitch.ConversationSwitchBatch{ID: "batch", Items: []convswitch.ConversationSwitchItem{item}}
					must(t, st.PutSetting(ctx, convswitch.SwitchesKey, convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{batch}}))
					w := aliasRequest(switchAliasService(st), http.MethodGet, "conversation-switches/batch", "")
					var report convswitch.ConversationSwitchReport
					if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &report) != nil || len(report.Items) != 1 || report.Items[0].Outcome != want {
						t.Fatalf("want %s, got %d %s", want, w.Code, w.Body)
					}
				}
				run(convswitch.Switching)
				if cancel {
					item.Cancel = true
				} else {
					target := logwire.Segment{ID: "second", MachineID: "server", SessionID: "target", Engine: "codex", Launcher: "codex", SourceHistory: "next"}
					must(t, st.PrepareConversationSegment(ctx, root, "chat", "change", target, db.SegmentRoute{}, 7))
					must(t, st.ActivateConversationSegment(ctx, root, "chat", "change", 1))
				}
				run(convswitch.Switched)
				// Lose the settlement write too. The next pass must recognize its own cancellation or acceptance.
				run(convswitch.Switched)
				op, err := st.ConversationSwitch(ctx, root, "chat", "change")
				must(t, err)
				if op == nil || op.Phase != phase {
					t.Fatalf("root receipt: %+v, want %s", op, phase)
				}
				other, err := st.ConversationSwitch(ctx, alias, "chat", "change")
				must(t, err)
				if other != nil {
					t.Fatalf("duplicate receipt under alias: %+v", other)
				}
				s := switchAliasService(st)
				for _, machine := range pair {
					w := aliasRequest(s, http.MethodGet, "conversations/chat/switch/change?machine_id="+machine, "")
					if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"`+phase+`"`) {
						t.Fatalf("settled receipt via %s: %d %s", machine, w.Code, w.Body)
					}
				}
			})
		}
	}
}

func TestLogicalSwitchAliasRefusals(t *testing.T) {
	for _, scenario := range []string{"private segment", "deleted", "other computer", "conflicting roots", "index error"} {
		t.Run(scenario, func(t *testing.T) {
			st := &failingLogicalStore{handoffTestStore: newHandoffTestStore()}
			root := aliasRoot("former")
			machine := "server"
			switch scenario {
			case "private segment":
				root.SessionID = "public"
			case "deleted":
				root.Deleted = true
			case "other computer":
				machine = "elsewhere"
			case "conflicting roots":
				st.putConv(aliasRoot("server"))
			case "index error":
				failure := errors.New("logical index unavailable")
				st.failErr.Store(&failure)
			}
			st.putConv(root)
			s := switchAliasService(st)
			w := startAliasSwitch(s, machine)
			if w.Code < 400 || len(st.startedSwitches()) != 0 {
				t.Fatalf("switch: %d %s", w.Code, w.Body)
			}
			read := aliasRequest(s, http.MethodGet, "conversations/chat/switch/change?machine_id="+machine, "")
			if read.Code < 400 {
				t.Fatalf("unexpected receipt: %d %s", read.Code, read.Body)
			}
			if scenario == "index error" {
				if read.Code != http.StatusBadGateway || w.Code != http.StatusBadGateway {
					t.Fatalf("index failure mistaken for absence: start %d %s, read %d %s", w.Code, w.Body, read.Code, read.Body)
				}
			}
		})
	}
}
