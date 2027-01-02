//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

// A meeting's minutes push names the recording (#3862 phase 6): the push and the notify carry `recording_id`, so an
// app that knows it opens the meeting's thread; one that is not a recording id is left out, and other pushes have none.
// A reminder while the meeting records (#22603) is the iPhone's MEETING_GUARD push, whose End ends it (#22604).
func TestManagerPushCarriesItsRecording(t *testing.T) {
	h, f, attempts := localizedHub(t)
	if err := setPrefs(h.push, "phone", push.NotifyPrefs{Input: true}); err != nil {
		t.Fatal(err)
	}
	app := &client{device: "tablet", out: make(chan []byte, 8)}
	h.mu.Lock()
	h.clients[app] = struct{}{}
	h.mu.Unlock()
	h.onClientMessage(context.Background(), app, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
	<-app.out // client_hello_ack
	const rid = "22222222-2222-4222-8222-222222222222"
	for i, c := range []struct{ sent, want, key, category string }{{strings.ToUpper(rid), rid, "", "SESSION_DONE"},
		{"../not-a-recording", "", "", "SESSION_DONE"}, {"", "", "", "SESSION_DONE"},
		{rid, rid, assistantwire.MeetingReminderKeyPrefix + rid + ":quiet", assistantwire.MeetingReminderCategory}} {
		if _, err := h.deliverPushFrom(assistantwire.AssistantID, assistantwire.Notification{ID: "ntf_minutes_" + strconv.Itoa(i),
			Kind: assistantwire.NotifyPush, Title: "Minutes ready", RecordingID: c.sent, RelatedKey: c.key}); err != nil {
			t.Fatal(err)
		}
		var push, notify map[string]any
		if err := json.Unmarshal(sentPushes(t, f, attempts, i+1)[i].Body, &push); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(<-app.out, &notify); err != nil {
			t.Fatal(err)
		}
		for what, p := range map[string]map[string]any{"push": push, "notify": notify} {
			if got, ok := p["recording_id"]; c.want == "" && ok || c.want != "" && got != c.want {
				t.Fatalf("%q: the %s carries recording_id %v, want %q", c.sent, what, got, c.want)
			}
		}
		if aps, _ := push["aps"].(map[string]any); aps["category"] != c.category {
			t.Fatalf("%q %q: the push's category is %v, want %s", c.sent, c.key, aps["category"], c.category)
		}
	}
}

// A push names the page it opens (#19126): the push, the notify and the Web Push message carry `link` as sent when it
// is an app path, and leave out anything else (a URL with a scheme, a path with "..", a query, too long).
func TestManagerPushCarriesItsLink(t *testing.T) {
	h, f, attempts := localizedHub(t)
	if err := setPrefs(h.push, "phone", push.NotifyPrefs{Input: true}); err != nil {
		t.Fatal(err)
	}
	app := &client{device: "tablet", out: make(chan []byte, 8)}
	h.mu.Lock()
	h.clients[app] = struct{}{}
	h.mu.Unlock()
	h.onClientMessage(context.Background(), app, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
	<-app.out // client_hello_ack
	for i, c := range []struct{ sent, want string }{
		{"/reviews/2026-W49", "/reviews/2026-W49"},
		{"https://example.com/reviews", ""},
		{"//example.com/x", ""},
		{"/reviews/../settings", ""},
		{"/reviews?id=1", ""},
		{"/" + strings.Repeat("a", 200), ""},
		{"", ""},
	} {
		if _, err := h.deliverPushFrom(assistantwire.AssistantID, assistantwire.Notification{ID: "ntf_link_" + strconv.Itoa(i),
			Kind: assistantwire.NotifyPush, Level: assistantwire.LevelP0, Title: "Your weekly review is ready", Link: c.sent}); err != nil {
			t.Fatal(err)
		}
		var push, notify map[string]any
		if err := json.Unmarshal(sentPushes(t, f, attempts, i+1)[i].Body, &push); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(<-app.out, &notify); err != nil {
			t.Fatal(err)
		}
		web := pushburst.WebMessage("assistant", notify, false)
		for what, p := range map[string]map[string]any{"push": push, "notify": notify, "web push": web} {
			if got, ok := p["link"]; c.want == "" && ok || c.want != "" && got != c.want {
				t.Fatalf("%q: the %s carries link %v, want %q", c.sent, what, got, c.want)
			}
		}
	}
}
