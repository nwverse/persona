package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestLarkxDMAdmission(t *testing.T) {
	raw := json.RawMessage(`{
		"guest_dm_enabled": true,
		"guest_dm_mode": "shadow",
		"guest_dm_allowed_senders": ["u_guest"],
		"guest_dm_allowed_chats": ["oc_dm"],
		"guest_dm_project_summaries": ["project-a"],
		"guest_dm_main_chat_summaries": ["published work facts"]
	}`)
	cfg := larkxDMConfig(raw)
	owner := true
	guestOwner := false
	valid := larkxDMGuestMessage{ID: "om_1", Text: "What is new?", ChatID: "oc_dm", ChatKind: channel.ChatKindDirect,
		Owner: &guestOwner, Guest: &larkxDMGuestDescriptor{Version: 1, SenderID: "u_guest", ChatID: "oc_dm", Trigger: "agent", RequestID: "om_1"}}
	if why := larkxDMAdmission(cfg, valid); why != "" {
		t.Fatalf("valid request refused: %s", why)
	}

	cases := []struct {
		name   string
		change func(*larkxDMGuestMessage, *larkxDMGuestConfig)
		want   string
	}{
		{"disabled", func(_ *larkxDMGuestMessage, c *larkxDMGuestConfig) { c.Enabled = false }, "off"},
		{"empty mode", func(_ *larkxDMGuestMessage, c *larkxDMGuestConfig) { c.Mode = "" }, "off"},
		{"unknown sender", func(m *larkxDMGuestMessage, _ *larkxDMGuestConfig) { m.Guest.SenderID = "u_stranger" }, "sender_not_allowed"},
		{"wrong chat", func(m *larkxDMGuestMessage, _ *larkxDMGuestConfig) { m.ChatID, m.Guest.ChatID = "oc_other", "oc_other" }, "chat_not_allowed"},
		{"group", func(m *larkxDMGuestMessage, _ *larkxDMGuestConfig) { m.ChatKind = channel.ChatKindGroup }, "not_guest_dm"},
		{"owner attestation", func(m *larkxDMGuestMessage, _ *larkxDMGuestConfig) { m.Owner = &owner }, "not_guest_dm"},
		{"missing descriptor", func(m *larkxDMGuestMessage, _ *larkxDMGuestConfig) { m.Guest = nil }, "not_guest_dm"},
		{"request id mismatch", func(m *larkxDMGuestMessage, _ *larkxDMGuestConfig) { m.Guest.RequestID = "om_other" }, "bad_identity"},
		{"chat id mismatch", func(m *larkxDMGuestMessage, _ *larkxDMGuestConfig) { m.Guest.ChatID = "oc_other" }, "bad_identity"},
		{"bad trigger", func(m *larkxDMGuestMessage, _ *larkxDMGuestConfig) { m.Guest.Trigger = "history" }, "bad_descriptor"},
		{"quoted owner context", func(m *larkxDMGuestMessage, _ *larkxDMGuestConfig) { m.Quote = "private words" }, "unsupported_context"},
		{"gathered context", func(m *larkxDMGuestMessage, _ *larkxDMGuestConfig) { m.Context = "recent messages" }, "unsupported_context"},
		{"thread", func(m *larkxDMGuestMessage, _ *larkxDMGuestConfig) { m.Thread = "oc_dm:om_root" }, "unsupported_context"},
		{"empty question", func(m *larkxDMGuestMessage, _ *larkxDMGuestConfig) { m.Text = "  " }, "bad_question"},
		{"review failure must be explicit", func(_ *larkxDMGuestMessage, c *larkxDMGuestConfig) { c.ReviewError = "send" }, "bad_review_policy"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := valid
			if m.Guest != nil {
				g := *m.Guest
				m.Guest = &g
			}
			c := cfg
			c.Senders = map[string]bool{"u_guest": true}
			c.Chats = map[string]bool{"oc_dm": true}
			tc.change(&m, &c)
			if got := larkxDMAdmission(c, m); got != tc.want {
				t.Fatalf("admission = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLarkxDMReceiveForwardsOnlyAdmittedGuest(t *testing.T) {
	w := newChannelWorld(t)
	reg := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	manifest := &extension.Manifest{ManifestVersion: extension.ManifestVersion, ID: "larkx", Name: "larkx", Version: "1.0.0",
		Engines: extension.Engines{ExtensionProtocol: extension.Protocol}, ActivationEvents: []string{extension.OnStartup},
		Configuration: testLarkxDMConfigSchema()}
	if err := reg.AddBuiltin(manifest, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetConfig(context.Background(), "larkx", json.RawMessage(`{"guest_dm_enabled":true,"guest_dm_mode":"shadow","guest_dm_allowed_senders":["u_guest"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	w.h.extensions.reg = reg

	owner := false
	raw, _ := json.Marshal(larkxDMGuestMessage{ID: "om_1", Text: "hello", ChatID: "oc_dm", ChatKind: channel.ChatKindDirect,
		Owner: &owner, Guest: &larkxDMGuestDescriptor{Version: 1, SenderID: "u_guest", ChatID: "oc_dm", Trigger: "agent", RequestID: "om_1"}})
	handled, err := w.h.receiveLarkxDM(context.Background(), raw)
	if !handled || err != nil {
		t.Fatalf("receive handled=%v err=%v", handled, err)
	}
	got := w.a.got(assistantwire.MethodLarkxDMGuest)
	if len(got) != 1 {
		t.Fatalf("larkx.guest calls=%d", len(got))
	}
	var turn assistantwire.LarkxDMGuestTurn
	if err := json.Unmarshal(got[0], &turn); err != nil || turn.RequestID != "om_1" || turn.Mode != "shadow" {
		t.Fatalf("turn=%+v err=%v", turn, err)
	}
	if len(w.a.got(assistantwire.MethodChannelReceive)) != 0 {
		t.Fatal("visitor entered the owner channel receive path")
	}

	// A redelivered id and a non-allowlisted sender do not start another turn.
	if _, err := w.h.receiveLarkxDM(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	other := larkxDMGuestMessage{}
	_ = json.Unmarshal(raw, &other)
	other.ID = "om_2"
	other.Guest = &larkxDMGuestDescriptor{Version: 1, SenderID: "u_stranger", ChatID: "oc_dm", Trigger: "agent", RequestID: "om_2"}
	raw2, _ := json.Marshal(other)
	if _, err := w.h.receiveLarkxDM(context.Background(), raw2); err != nil {
		t.Fatal(err)
	}
	if len(w.a.got(assistantwire.MethodLarkxDMGuest)) != 1 {
		t.Fatal("duplicate or stranger started another guest turn")
	}
}

func testLarkxDMConfigSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{
		"guest_dm_enabled":{"type":"boolean"},
		"guest_dm_mode":{"type":"string"},
		"guest_dm_allowed_senders":{"type":"array","items":{"type":"string"}}
	}}`)
}

func TestLarkxDMConfigFailsClosedOnInvalidJSON(t *testing.T) {
	c := larkxDMConfig(json.RawMessage(`{"guest_dm_enabled":true,`))
	if c.Enabled || c.Mode != larkxDMModeOff || len(c.Senders) != 0 {
		t.Fatalf("invalid config did not fail closed: %+v", c)
	}
}

// A visitor request the assistant refuses as busy is reported as guest_busy and fails, so larkx retries it; the retry
// of the same id is delivered, not refused as a duplicate, and the refused attempt does not use up the visitor's quota.
func TestLarkxDMGuestBusyIsRetriedNotDropped(t *testing.T) {
	w := newChannelWorld(t)
	reg := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	manifest := &extension.Manifest{ManifestVersion: extension.ManifestVersion, ID: "larkx", Name: "larkx", Version: "1.0.0",
		Engines: extension.Engines{ExtensionProtocol: extension.Protocol}, ActivationEvents: []string{extension.OnStartup},
		Configuration: testLarkxDMConfigSchema()}
	if err := reg.AddBuiltin(manifest, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetConfig(context.Background(), "larkx", json.RawMessage(`{"guest_dm_enabled":true,"guest_dm_mode":"auto","guest_dm_allowed_senders":["u_guest"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	w.h.extensions.reg = reg
	busy := true
	w.a.on(assistantwire.MethodLarkxDMGuest, func(json.RawMessage) (any, error) {
		if busy {
			return nil, &rpc.Error{Code: assistantwire.CodeGuestBusy, Message: "the previous question is still being answered"}
		}
		return map[string]any{}, nil
	})
	owner := false
	raw, _ := json.Marshal(larkxDMGuestMessage{ID: "om_q", Text: "status?", ChatID: "oc_dm", ChatKind: channel.ChatKindDirect,
		Owner: &owner, Guest: &larkxDMGuestDescriptor{Version: 1, SenderID: "u_guest", ChatID: "oc_dm", Trigger: "mention", RequestID: "om_q"}})
	w.st.takeAudit()
	if _, err := w.h.receiveLarkxDM(context.Background(), raw); err == nil {
		t.Fatal("a busy refusal must fail so the extension retries")
	}
	var reasons []string
	for _, row := range w.st.takeAudit() {
		reasons = append(reasons, row.Action+":"+fmt.Sprint(row.Detail["reason"]))
	}
	if !slices.Contains(reasons, "larkx_dm_failed:guest_busy") {
		t.Fatalf("audit = %v, want larkx_dm_failed:guest_busy", reasons)
	}
	busy = false
	if _, err := w.h.receiveLarkxDM(context.Background(), raw); err != nil {
		t.Fatalf("retry of the same id: %v", err)
	}
	if n := len(w.a.got(assistantwire.MethodLarkxDMGuest)); n != 2 {
		t.Fatalf("assistant calls = %d, want the retry delivered", n)
	}
	if got := len(w.h.larkxDMLimits.hours["u_guest/oc_dm"]); got != 1 {
		t.Fatalf("hourly count = %d, want only the accepted attempt", got)
	}
	// Once accepted, the same id is a duplicate.
	if _, err := w.h.receiveLarkxDM(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if n := len(w.a.got(assistantwire.MethodLarkxDMGuest)); n != 2 {
		t.Fatalf("accepted id handed over again: %d", n)
	}
}

// A second request while one hand-over is in flight fails with guest_busy instead of being marked seen.
func TestLarkxDMStateBusyDoesNotMarkSeen(t *testing.T) {
	var s larkxDMState
	s.init()
	now := time.Now()
	if why := s.take("k", "m1", now, 8, 30); why != "" {
		t.Fatalf("first take = %q", why)
	}
	if why := s.take("k", "m2", now, 8, 30); why != "busy" {
		t.Fatalf("concurrent take = %q, want busy", why)
	}
	s.done("k")
	if why := s.take("k", "m2", now, 8, 30); why != "" {
		t.Fatalf("m2 after busy = %q, want accepted", why)
	}
	s.done("k")
	if why := s.take("k", "m1", now, 8, 30); why != "duplicate" {
		t.Fatalf("m1 again = %q, want duplicate", why)
	}
	s.release("k", "m1", now)
	if why := s.take("k", "m1", now, 8, 30); why != "" {
		t.Fatalf("released m1 = %q, want accepted", why)
	}
}
