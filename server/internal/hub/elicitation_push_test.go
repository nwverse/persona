package hub

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/hub/push"
)

// connectClientsManager connects manager id on the bus, handing each fleet.clients it hears to got.
func connectClientsManager(t *testing.T, h *Hub, srv *httptest.Server, id string, got chan<- assistantwire.Clients) *bus.Client {
	t.Helper()
	c := &bus.Client{Hub: srv.URL, Token: busToken(t, h, id, id), HelloMethod: busHello,
		HelloParams: func() any { return map[string]any{"id": id} },
		OnRequest:   echoService,
		OnEvent: func(event string, params json.RawMessage) {
			var v assistantwire.Clients
			if event == assistantwire.EventClients && json.Unmarshal(params, &v) == nil {
				got <- v
			}
		},
		Backoff: 20 * time.Millisecond, MaxBackoff: 300 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = c.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	wctx, wcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer wcancel()
	if err := c.Wait(wctx); err != nil {
		t.Fatal(err)
	}
	return c
}

// The managers hear when a phone that takes MCP forms and links by push comes or goes, and when its settings change,
// as `elicitation_push`; a manager that connects later hears what is true then. `elicitation` keeps meaning a
// connected app, so a manager from before the field, which reads only that, still hands such a request back at once.
func TestFleetClientsSaysWhenAPhoneTakesThemByPush(t *testing.T) {
	h, srv, _ := newBusHub(t)
	testPush(h, func(c *push.Config) { c.DevicesChanged = func() { go h.fleetClientsChanged() } }) // as the hub wires it (pushConfig)
	got := make(chan assistantwire.Clients, 16)
	connectClientsManager(t, h, srv, assistantwire.AssistantID, got)
	waitFor := func(got <-chan assistantwire.Clients, want assistantwire.Clients, what string) {
		t.Helper()
		for {
			select {
			case c := <-got:
				if c.Elicitation == want.Elicitation && c.ElicitationPush == want.ElicitationPush {
					return
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("%s: no fleet.clients %+v", what, want)
			}
		}
	}
	next := func(want assistantwire.Clients, what string) { t.Helper(); waitFor(got, want, what) }
	next(assistantwire.Clients{}, "at the handshake")
	phone := push.Device{DeviceID: "phone", Name: "phone", Kind: "iphone", APNSToken: "f1b2c3d4e5f60718a1b2c3d4e5f60718", APNSEnv: "sandbox",
		Topic: "app.example", PushKey: "key", RelayURL: "https://relay.example.com/relay", RelayGrant: "grant", Credential: "credential-example",
		Features: []string{"elicitation"}}
	if err := register(h.push, phone); err != nil {
		t.Fatal(err)
	}
	next(assistantwire.Clients{ElicitationPush: true}, "a phone registered")
	desk := make(chan assistantwire.Clients, 16)
	d := connectClientsManager(t, h, srv, "desk", desk)
	if err := d.Peer().Notify("test.event", map[string]any{}); err != nil { // its first word after the handshake
		t.Fatal(err)
	}
	waitFor(desk, assistantwire.Clients{ElicitationPush: true}, "another manager connecting after")
	if err := setPrefs(h.push, "phone", push.NotifyPrefs{Input: false}); err != nil {
		t.Fatal(err)
	}
	next(assistantwire.Clients{}, `"Needs you" turned off`)
	if err := setPrefs(h.push, "phone", push.NotifyPrefs{Input: true}); err != nil {
		t.Fatal(err)
	}
	next(assistantwire.Clients{ElicitationPush: true}, `"Needs you" back on`)
	h.push.SignedOut("credential-example")
	next(assistantwire.Clients{}, "the phone signed out")
}
