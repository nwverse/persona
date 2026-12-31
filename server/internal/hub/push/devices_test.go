package push

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// fleet.clients' `elicitation_push`: a phone registered for MCP forms and links whose card push would go now. Not an
// app from before (or the watch), which never registers it; not a device without a way to push it (notifications off,
// Android and browsers, which have no token); not while "Needs you" is off or Phone Muted holds pushes back for an
// open desktop app. An older hub, which knew only the names before it, drops the feature: nothing waits there.
func TestPushesElicitation(t *testing.T) {
	if (*Pusher)(nil).PushesElicitation(false) {
		t.Fatal("no pusher")
	}
	p := newPusher(nil, func(string, ...any) {})
	relayed := func(id, token string, features ...string) Device {
		return Device{DeviceID: id, Name: id, Kind: "iphone", APNSToken: token, APNSEnv: "sandbox", Topic: "app.example",
			PushKey: "key-" + id, RelayURL: "https://relay.example.com/relay", RelayGrant: "grant-" + id, Features: features}
	}
	register := func(d Device) {
		t.Helper()
		if err := p.register(d); err != nil {
			t.Fatal(err)
		}
	}
	register(relayed("older", "c1b2c3d4e5f60718a1b2c3d4e5f60718", "withdraw"))
	register(relayed("watch", "d1b2c3d4e5f60718a1b2c3d4e5f60718"))
	register(relayed("no-token", "", "elicitation"))
	if p.PushesElicitation(false) {
		t.Fatal("no phone that takes them can be pushed")
	}
	register(relayed("phone", "e1b2c3d4e5f60718a1b2c3d4e5f60718", "withdraw", "elicitation"))
	if !p.PushesElicitation(false) {
		t.Fatal("the phone that takes them")
	}
	if err := p.setPrefs("phone", NotifyPrefs{Input: true, MuteWhileDesktop: true}); err != nil {
		t.Fatal(err)
	}
	if !p.PushesElicitation(false) || p.PushesElicitation(true) {
		t.Fatal("Phone Muted holds them back only while a desktop app is open")
	}
	if err := p.setPrefs("phone", NotifyPrefs{Input: false}); err != nil {
		t.Fatal(err)
	}
	if p.PushesElicitation(false) {
		t.Fatal(`"Needs you" off`)
	}
	if err := p.setPrefs("phone", NotifyPrefs{Input: true}); err != nil {
		t.Fatal(err)
	}

	known := knownFeatures
	knownFeatures = map[string]bool{featureWithdraw: true, compat.Feature: true} // an older hub's
	t.Cleanup(func() { knownFeatures = known })
	register(relayed("phone", "e1b2c3d4e5f60718a1b2c3d4e5f60718", "withdraw", "elicitation"))
	if d, _ := p.DeviceByID("phone"); HasFeature(d, featureElicitation) || p.PushesElicitation(false) {
		t.Fatalf("an older hub kept %v", d.Features)
	}
}

// relayPhone registers another phone with the relay h's phone uses (relayHub), with its own token and key.
func relayPhone(t *testing.T, h *desk, id, token string, features ...string) {
	t.Helper()
	phone, _ := h.push.DeviceByID("phone")
	resp, err := http.Post(phone.RelayURL+"/v1/register", "application/json",
		strings.NewReader(`{"apns_token":"`+token+`","env":"sandbox","topic":"app.example"}`))
	if err != nil {
		t.Fatal(err)
	}
	var reg struct{ Grant string }
	_ = json.NewDecoder(resp.Body).Decode(&reg)
	resp.Body.Close()
	priv, _ := ecdh.P256().GenerateKey(rand.Reader)
	if err := h.push.register(Device{DeviceID: id, Name: id, Kind: "iphone", APNSToken: token, APNSEnv: "sandbox", Topic: "app.example",
		PushKey: base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()), RelayURL: phone.RelayURL + "/", RelayGrant: reg.Grant,
		Features: features}); err != nil {
		t.Fatal(err)
	}
}

// cardWentTo is the devices a card's push went to, as sendCard noted them for taking it back.
func cardWentTo(h *desk, id string) map[string]bool {
	w := &h.push.withdrawals
	w.mu.Lock()
	defer w.mu.Unlock()
	return maps.Clone(w.pushed[id].devices)
}

// An MCP form or link (#2433) is pushed only to the phones that registered `elicitation`: an app from before it gets
// none, as before, while every other card still goes to both. The push names the MCP server and says what it asks,
// without the link it opens or a form's values, has no buttons (a tap opens the conversation), and is taken back
// when the card is over elsewhere.
func TestElicitationPushGoesOnlyToPhonesThatTakeIt(t *testing.T) {
	h, f, priv := relayHub(t)
	h.push.withdrawals.gather = 60 * time.Millisecond
	phone, _ := h.push.DeviceByID("phone")
	phone.Features = []string{"withdraw", "elicitation", "some_future_feature"}
	if err := h.push.register(phone); err != nil {
		t.Fatal(err)
	}
	if d, _ := h.push.DeviceByID("phone"); !slices.Equal(d.Features, []string{"withdraw", "elicitation"}) {
		t.Fatalf("kept features %v", d.Features)
	}
	relayPhone(t, h, "older-phone", "b1b2c3d4e5f60718a1b2c3d4e5f60718", "withdraw") // an app from before #2433
	lang := h.push.langOf(phone)
	alertOf := func(r map[string]any) (map[string]any, map[string]any) {
		aps, _ := r["aps"].(map[string]any)
		alert, _ := aps["alert"].(map[string]any)
		return aps, alert
	}

	form := proto.Interaction{ID: "ix_form", Kind: proto.IxElicitation, MachineID: "m1", SessionID: "s1", SessionTitle: "Fix the login",
		MCPServerName: "example-mcp", Summary: "Choose the environment", Elicitation: &proto.Elicitation{Mode: "form",
			Message: "Choose the environment", RequestedSchema: json.RawMessage(`{"type":"object","properties":{"env":{"type":"string","default":"staging-value"}}}`)}}
	h.notifyInteraction("", form, "Laptop", false)
	if went := cardWentTo(h, form.ID); len(went) != 1 || !went["phone"] {
		t.Fatalf("the form was pushed to %v", went)
	}
	r := f.wait(t, 1)[0]
	if r.Token != phone.APNSToken || r.PushType != "alert" {
		t.Fatalf("push %+v", r)
	}
	p := opened(t, priv, r)
	if raw, _ := json.Marshal(p); strings.Contains(string(raw), "staging-value") || strings.Contains(string(raw), "requested_schema") {
		t.Fatalf("the form is in its push: %s", raw)
	}
	aps, alert := alertOf(p)
	if aps["category"] != "INTERACTION_ELICITATION" || p["ask"] != nil || aps["interruption-level"] != "active" {
		t.Fatalf("aps %v ask %v", aps, p["ask"])
	}
	if alert["title"] != i18n.T(lang, "push.elicitation_server_title", i18n.Args{"server": "example-mcp"}) ||
		alert["body"] != "Choose the environment"+i18n.T(lang, "push.fill_in_suffix") {
		t.Fatalf("alert %v", alert)
	}
	if p["interaction_id"] != form.ID || p["machine_id"] != "m1" || p["session_id"] != "s1" {
		t.Fatalf("where it opens: %v", p)
	}

	link := proto.Interaction{ID: "ix_link", Kind: proto.IxElicitation, MachineID: "m1", SessionID: "s1", MCPServerName: "example-mcp",
		Summary: "Authorize at https://auth.example.com/authorize?token=secret-value.", Elicitation: &proto.Elicitation{Mode: "url",
			Message: "Authorize at https://auth.example.com/authorize?token=secret-value.", URL: "https://auth.example.com/authorize?token=secret-value",
			ID: "request_example"}}
	h.notifyInteraction("", link, "Laptop", false)
	if went := cardWentTo(h, link.ID); len(went) != 1 || !went["phone"] {
		t.Fatalf("the link was pushed to %v", went)
	}
	p = opened(t, priv, f.wait(t, 2)[1])
	if raw, _ := json.Marshal(p); strings.Contains(string(raw), "secret-value") || strings.Contains(string(raw), "/authorize") {
		t.Fatalf("the link is in its push: %s", raw)
	}
	if _, alert := alertOf(p); alert["body"] != "Authorize at auth.example.com." {
		t.Fatalf("alert %v", alert)
	}

	// Answered elsewhere: taken back from the phone it went to.
	h.push.Withdraw(link.ID)
	bg := f.wait(t, 3)[2]
	if ids, _ := opened(t, priv, bg)["resolved_interaction_ids"].([]any); bg.PushType != "background" || len(ids) != 1 || ids[0] != link.ID {
		t.Fatalf("withdrawal %+v %v", bg, ids)
	}

	// Every other card goes to both phones, as ever.
	h.notifyInteraction("", card("ix_permission"), "Laptop", false)
	if went := cardWentTo(h, "ix_permission"); len(went) != 2 {
		t.Fatalf("a permission card was pushed to %v", went)
	}
}
