//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/push"
)

// A to-do whose conclusion waits for the owner's decision with a recommended option is pushed with the category whose OK
// takes it (#2056), and with what OK needs: the to-do, the round's asked_at, the recommendation.

// decideNotification is a "decide" push as the assistant sends it over the bus.
func decideNotification(t *testing.T) assistantwire.Notification {
	t.Helper()
	var n assistantwire.Notification
	if err := json.Unmarshal([]byte(`{"id":"ntf_1","kind":"decide","title":"结论：修登录崩溃","subtitle":"Persona",
		"body":"🤔 要你拍板：先灰度还是直接全量\n推荐：先灰度 10%","device_id":"m","session_id":"conv1",
		"todo":{"id":"todo_1","asked_at":"2026-11-09T05:06:07.123456789Z","recommend":"先灰度 10%"}}`), &n); err != nil {
		t.Fatal(err)
	}
	return n
}

var decideTodo = map[string]any{"id": "todo_1", "asked_at": "2026-11-09T05:06:07.123456789Z", "recommend": "先灰度 10%", "manager": assistantwire.AssistantID}

// decideHub is a hub with one device, pushed directly (a fake APNs) and connected with ws_notify, taking "needs you"
// pushes or not.
func decideHub(t *testing.T, input bool) (*Hub, *client, *fakeAPNs) {
	t.Helper()
	f := &fakeAPNs{gone: map[string]bool{}}
	c := &client{device: "phone", out: make(chan []byte, 8)}
	h := testPush(&Hub{clients: map[*client]struct{}{c: {}}}, withAPNs(apnsKeyFor(t, f)))
	register(h.push, push.Device{DeviceID: "phone", Name: "phone", APNSToken: "tok-phone", Topic: "app.example"})
	if err := setPrefs(h.push, "phone", push.NotifyPrefs{Input: input, Done: push.DoneOff}); err != nil {
		t.Fatal(err)
	}
	h.onClientMessage(context.Background(), c, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
	<-c.out // client_hello_ack
	return h, c, f
}

// On the WebSocket it is an "assistant" notify (a client that does not know decisions shows it as any other) with the
// same `todo`.
func TestDecisionPushOnTheWebSocket(t *testing.T) {
	h, c, _ := decideHub(t, true)
	if err := h.deliverPush(decideNotification(t)); err != nil {
		t.Fatal(err)
	}
	select {
	case raw := <-c.out:
		var got map[string]any
		_ = json.Unmarshal(raw, &got)
		if got["type"] != "notify" || got["kind"] != "assistant" || got["session_id"] != "conv1" || !reflect.DeepEqual(got["todo"], decideTodo) {
			t.Fatalf("notify %v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("no notify on the WebSocket")
	}
}
