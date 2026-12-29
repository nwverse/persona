package livefeaturestest

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/extwire"
)

const tabletToken = "jd_live_features_tablet"

func TestPhoneToolsReadyOnManagerBus(t *testing.T) {
	url := startHub(t)
	page := dial(t, url, ownerToken, "features_changed")
	events := make(chan extwire.Emit, 8)
	m := connectWithEvents(t, url, func(name string, data json.RawMessage) {
		var e extwire.Emit
		if name == extwire.EventEmit && json.Unmarshal(data, &e) == nil && e.Event == "phone.tools.ready" {
			events <- e
		}
	})
	m.notify(t, extwire.EventReport, extwire.Report{PhoneToolsReady: true, Features: []string{"test-marker"}})
	eventually(t, "manager report", func() bool {
		for _, feature := range page.told() {
			if feature == "test-marker" {
				return true
			}
		}
		return false
	})

	// Both the credential kind and the platform are shared with phones.
	// Only the authenticated credential and the socket's OS identify this tablet.
	tablet := dial(t, url, tabletToken, "")
	send := func(message string) {
		t.Helper()
		if err := tablet.conn.Write(t.Context(), websocket.MessageText, []byte(message)); err != nil {
			t.Fatal(err)
		}
	}
	send(`{"type":"client_hello","platform":"ios","os":{"name":"iPadOS"},"client_protocol":2}`)
	send(`{"type":"register_phone","simulator":true,"tools":[{"name":"phone_example"}]}`)
	send(`{"type":"register_phone","simulator":false,"tools":[{"name":"phone_runtime_cli"}]}`)
	send(`{"type":"register_phone","simulator":false,"tools":[]}`)
	send(`{"type":"register_phone","device_id":"push-example","device_name":"iPhone","simulator":false,"tools":[{"name":"phone_example"}]}`)
	select {
	case e := <-events:
		var got map[string]string
		if err := json.Unmarshal(e.Params, &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 4 || got["device_id"] != "dev_tablet" || got["device_type"] != "ipad" || len(got["event_id"]) != 32 {
			t.Fatalf("unexpected readiness payload: %v", got)
		}
		if _, err := time.Parse(time.RFC3339Nano, got["ready_at"]); err != nil {
			t.Fatal(err)
		}
	case <-time.After(limit):
		t.Fatal("no phone readiness event while another client was already online")
	}
}
