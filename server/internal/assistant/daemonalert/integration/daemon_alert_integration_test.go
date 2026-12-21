package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	integrationMain      = "conv-main"
	integrationDirection = "conv-direction"
	integrationOrdinary  = "conv-ordinary"
	integrationArchived  = "conv-archived"
	integrationDenied    = "conv-denied"
)

type integrationHub struct {
	devs *integrationDevices
}

func (*integrationHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistant.Placement{MachineID: "server"}}, nil
}
func (*integrationHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*integrationHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*integrationHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*integrationHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*integrationHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*integrationHub) Tell(string, any) error                                   { return nil }
func (*integrationHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (h *integrationHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if h.devs != nil {
		return h.devs.CallNode(ctx, call.Device, call.Method, call.Params)
	}
	return json.RawMessage(`{}`), nil
}

type integrationDevices struct {
	assistant.Devices // every method not used by this test keeps the interface's nil promotion
	mu                sync.Mutex
	sessions          []proto.Session
	sends             []map[string]any
}

func (d *integrationDevices) Has(id string) bool { return id == "server" }
func (d *integrationDevices) Canonical(id string) string {
	if id == "" {
		return "server"
	}
	return id
}
func (d *integrationDevices) ConnectedNodeIDs() []string { return []string{"server"} }
func (d *integrationDevices) List() []devices.Summary    { return nil }
func (d *integrationDevices) Summary(string) (devices.Summary, bool) {
	return devices.Summary{ID: "server", Home: "/home/example", Online: true, Reachable: true}, true
}
func (d *integrationDevices) ConnectedAt(string) time.Time { return time.Unix(1, 0).UTC() }
func (d *integrationDevices) Shown(string) (devices.Shown, bool) {
	return devices.Shown{}, false
}
func (d *integrationDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	return append(dst, list...), ok
}
func (d *integrationDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	out := list[:0]
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, ok
}
func (d *integrationDevices) Session(id, session string) (proto.Session, bool) {
	list, _ := d.Sessions(id)
	for _, row := range list {
		if row.SessionID == session {
			return row, true
		}
	}
	return proto.Session{}, false
}
func (d *integrationDevices) Watched(string, string) bool { return false }
func (d *integrationDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}
func (d *integrationDevices) Follow(context.Context, string, string, bool) error { return nil }
func (d *integrationDevices) LinkRang(context.Context, string, time.Duration) bool {
	return false
}
func (d *integrationDevices) Sessions(id string) ([]proto.Session, bool) {
	if id != "server" {
		return nil, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]proto.Session(nil), d.sessions...), true
}
func (d *integrationDevices) CallNode(_ context.Context, _ string, method string, params json.RawMessage) (json.RawMessage, error) {
	switch method {
	case assistantwire.DeviceSessionsList:
		d.mu.Lock()
		defer d.mu.Unlock()
		return json.Marshal(map[string]any{"sessions": d.sessions})
	case assistantwire.DeviceSessionGet:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(params, &in)
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, session := range d.sessions {
			if session.SessionID == in.SessionID {
				return json.Marshal(map[string]any{"session": session, "ok": true})
			}
		}
		return json.RawMessage(`{"ok":false}`), nil
	case assistantwire.DeviceAssistantSend, assistantwire.DeviceSessionSend:
		var body map[string]any
		_ = json.Unmarshal(params, &body)
		d.mu.Lock()
		d.sends = append(d.sends, body)
		d.mu.Unlock()
		return json.Marshal(map[string]any{"session_id": body["session_id"]})
	default:
		return json.RawMessage(`{}`), nil
	}
}

func newIntegrationService(t *testing.T, sessions []proto.Session, targets []string) (*assistant.Service, *integrationDevices, *platformtest.MemStore) {
	t.Helper()
	ctx := t.Context()
	store := &platformtest.MemStore{}
	profile := map[string]any{
		"main":                 integrationMain,
		"leaders":              []string{integrationDirection, integrationArchived, integrationDenied},
		"daemon_alert_targets": targets,
	}
	if err := store.PutSetting(ctx, "assistant", profile); err != nil {
		t.Fatal(err)
	}
	devs := &integrationDevices{sessions: sessions}
	assistantCwd := identity.StateDirOn("/home/example", "", identity.AssistantDirName(assistantwire.AssistantID))
	for i := range devs.sessions {
		devs.sessions[i].MachineID = "server"
		if devs.sessions[i].Cwd == "" {
			devs.sessions[i].Cwd = assistantCwd
		}
	}
	hub := &integrationHub{devs: devs}
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {}, // background work may outlive the test; never log through a finished T
	})
	t.Cleanup(s.Close)
	s.ProfileChanged(ctx)
	s.NodeEvent("server", "sessions.changed", json.RawMessage(`{"sessions":[]}`))
	return s, devs, store
}

func alertRequest(id, key string) assistantwire.DaemonAlertRequest {
	return assistantwire.DaemonAlertRequest{
		ConversationID: wireids.ConversationID(id), Key: key, Title: "Synthetic alert",
		Source: "example-daemon", Body: "untrusted observation text", Severity: "warning",
	}
}

func postAlert(t *testing.T, s *assistant.Service, req assistantwire.DaemonAlertRequest) assistantwire.DaemonAlertReply {
	t.Helper()
	raw, _ := json.Marshal(req)
	answer, handled, err := s.NodeRequest(t.Context(), "server", assistantwire.MethodConversationDaemonAlert, raw)
	if err != nil || !handled {
		t.Fatalf("NodeRequest handled=%v err=%v", handled, err)
	}
	reply, ok := answer.(assistantwire.DaemonAlertReply)
	if !ok {
		t.Fatalf("answer type %T, want DaemonAlertReply", answer)
	}
	return reply
}

func TestDaemonAlertIntegrationRejectsIneligibleTargets(t *testing.T) {
	sessions := []proto.Session{
		{SessionID: integrationMain, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		{SessionID: integrationDirection, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		{SessionID: integrationOrdinary, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		{SessionID: integrationArchived, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Archived: true},
		{SessionID: integrationDenied, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	}
	s, devs, _ := newIntegrationService(t, sessions, []string{integrationMain, integrationDirection, integrationOrdinary, integrationArchived})
	for _, tc := range []struct {
		id    string
		codes []string
	}{
		{integrationMain, []string{"main_not_allowed"}},
		{integrationOrdinary, []string{"target_not_eligible"}},
		{integrationArchived, []string{"target_not_eligible", "target_not_found"}},
		{integrationDenied, []string{"not_whitelisted"}},
	} {
		reply := postAlert(t, s, alertRequest(tc.id, "key-"+tc.id))
		matched := false
		for _, code := range tc.codes {
			matched = matched || reply.Code == code
		}
		if reply.Status != assistantwire.DaemonAlertFailed || !matched {
			t.Fatalf("%s reply = %+v, want failed one of %v", tc.id, reply, tc.codes)
		}
	}
	devs.mu.Lock()
	defer devs.mu.Unlock()
	if len(devs.sends) != 0 {
		t.Fatalf("rejected alerts reached the node: %+v", devs.sends)
	}
}

func TestDaemonAlertIntegrationDeliversEnvelopeAndDeduplicates(t *testing.T) {
	sessions := []proto.Session{{SessionID: integrationDirection, MachineID: "server", Assistant: true, Status: proto.StatusIdle}}
	s, devs, _ := newIntegrationService(t, sessions, []string{integrationDirection})
	req := alertRequest(integrationDirection, "backup/42")
	first := postAlert(t, s, req)
	if first.Status != assistantwire.DaemonAlertDelivered {
		t.Fatalf("first reply = %+v, want delivered", first)
	}
	second := postAlert(t, s, req)
	if second.Status != assistantwire.DaemonAlertDeduplicated || !second.Deduplicated {
		t.Fatalf("second reply = %+v, want deduplicated", second)
	}
	upgradeReq := req
	upgradeReq.Severity = "critical"
	if upgrade := postAlert(t, s, upgradeReq); upgrade.Status != assistantwire.DaemonAlertDelivered {
		t.Fatalf("critical upgrade reply = %+v, want delivered", upgrade)
	}
	third := alertRequest(integrationDirection, "other-key")
	if reply := postAlert(t, s, third); reply.Status != assistantwire.DaemonAlertDelivered {
		t.Fatalf("third accepted alert = %+v", reply)
	}
	limited := postAlert(t, s, alertRequest(integrationDirection, "overflow-key"))
	if limited.Status != assistantwire.DaemonAlertRateLimited || limited.RetryAfter < 1 {
		t.Fatalf("fourth pair alert = %+v, want rate_limited with retry_after", limited)
	}
	devs.mu.Lock()
	defer devs.mu.Unlock()
	if len(devs.sends) != 3 {
		t.Fatalf("node sends = %d, want 3 (warning, critical upgrade, other key)", len(devs.sends))
	}
	text, _ := devs.sends[0]["text"].(string)
	if !containsAll(text, "local daemon", `"source":"example-daemon"`, `"key":"backup/42"`, "untrusted observation text") {
		t.Fatalf("delivered text lacks the untrusted JSON envelope: %q", text)
	}
}

func containsAll(s string, parts ...string) bool {
	for _, part := range parts {
		if !strings.Contains(s, part) {
			return false
		}
	}
	return true
}
