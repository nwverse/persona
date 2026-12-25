package hub

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/hubttft"
)

func TestHubOrdersOwnerInputAndStop(t *testing.T) {
	h, m, _ := undeliveredHub(t, func(context.Context) error { return nil })
	calls := make(chan json.RawMessage, 2)
	pipeNodeRPC(t, h, "box", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "session.send" || method == "session.interrupt" {
			calls <- raw
		}
		return map[string]any{"ok": true}, nil
	})
	received := time.Now().Add(-time.Second).UTC()
	for _, stop := range []bool{false, true} {
		r := httptest.NewRequest("POST", sendPath, strings.NewReader(`{"text":"hello","client_msg_id":"ordered","hub_input_at":"2000-01-01T00:00:00Z"}`))
		r.SetPathValue("sid", "s1")
		r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: roleFull, ID: "owner"}))
		w := httptest.NewRecorder()
		before := time.Now()
		if stop {
			h.interruptSession(w, r, m)
		} else {
			_, r = hubttft.Admitted(r, h.logger, true, "ordered", received)
			h.sendMessage(w, r, m)
		}
		if w.Code != 200 {
			t.Fatalf("stop %v: %d %s", stop, w.Code, w.Body)
		}
		var p struct {
			At time.Time `json:"hub_input_at"`
		}
		select {
		case raw := <-calls:
			if err := json.Unmarshal(raw, &p); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("missing node call")
		}
		if stop && (p.At.Before(before) || p.At.After(time.Now())) || !stop && !p.At.Equal(received) {
			t.Errorf("stop %v: got %v", stop, p.At)
		}
	}
}

func TestHubKeepsOwnerInputTime(t *testing.T) {
	h, m, k := undeliveredHub(t, func(context.Context) error { return nil })
	k.mu.Lock()
	k.ahead = true
	k.mu.Unlock()
	r := httptest.NewRequest("POST", sendPath, strings.NewReader(`{"text":"hello","client_msg_id":"kept","hub_input_at":"2000-01-01T00:00:00Z"}`))
	r.SetPathValue("sid", "s1")
	r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: roleFull, ID: "owner"}))
	received := time.Now().Add(-time.Second).UTC()
	_, r = hubttft.Admitted(r, h.logger, true, "kept", received)
	w := httptest.NewRecorder()
	h.sendMessage(w, r, m)
	kept := k.keeps()
	if w.Code != 202 || len(kept) != 1 || kept[0].Params["hub_input_at"] != received.Format(time.RFC3339Nano) {
		t.Fatalf("status=%d kept=%v", w.Code, kept)
	}
}
