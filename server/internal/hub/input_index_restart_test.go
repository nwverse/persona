package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

func TestInputIndexRestart(t *testing.T) {
	const refused = `{"delivered":"none"}`
	for _, tc := range []struct {
		name, data, query         string
		warm, expired, persistent bool
		calls                     int32
	}{
		{"attached", refused, "&meta_only=1", true, false, false, 2},
		{"still away", refused, "&meta_only=1", true, false, true, 2},
		{"first install", refused, "&meta_only=1", false, false, false, 1},
		{"expired", refused, "&meta_only=1", true, true, false, 1},
		{"strict", refused, "&meta_only=1&strict=1", true, false, false, 1},
		{"with excerpts", refused, "", true, false, false, 1},
		{"unspecified", `{}`, "&meta_only=1", true, false, false, 1},
		{"quarantined", `{"delivered":"none","reason":"runtime_quarantined"}`, "&meta_only=1", true, false, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			m := wireNodeRPC(t, func(_ context.Context, method string, params json.RawMessage) (any, error) {
				if method != "session.items" {
					t.Errorf("unexpected method %s", method)
				}
				if calls.Add(1) == 1 || tc.persistent {
					return nil, &rpc.Error{Code: "runtime_away", Message: "reconnecting", Data: json.RawMessage(tc.data)}
				}
				return map[string]any{"total": 0, "inputs": []any{}}, nil
			})
			h := &Hub{}
			m.indexWarmUntil = time.Now().Add(time.Minute)
			if tc.expired {
				m.indexWarmUntil = time.Now().Add(-time.Minute)
			}
			if !tc.warm {
				m.indexWarmUntil = time.Time{}
			}
			req := httptest.NewRequest("GET", "/api/v1/sessions/m1/s1/items?user_inputs=1"+tc.query, nil)
			req.SetPathValue("sid", "s1")
			w := httptest.NewRecorder()
			h.sessionItems(w, req, m)
			status := http.StatusConflict
			if tc.calls == 2 && !tc.persistent {
				status = http.StatusOK
			}
			if w.Code != status || calls.Load() != tc.calls {
				t.Fatalf("got status %d after %d calls, want %d after %d", w.Code, calls.Load(), status, tc.calls)
			}
		})
	}
}

func TestInputIndexRestartCancellation(t *testing.T) {
	m := &Machine{indexWarmUntil: time.Now().Add(time.Minute)}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if m.awaitInputRuntime(ctx, &rpc.Error{Code: "runtime_away", Data: json.RawMessage(`{"delivered":"none"}`)}) {
		t.Fatal("canceled read allowed a second call")
	}
}
