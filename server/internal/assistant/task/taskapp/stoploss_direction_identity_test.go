package taskapp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	wire "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

type stopLossIDs struct {
	of   map[string]string
	lead map[string]string
}

func (s stopLossIDs) Known(id string) bool { return s.of[id] != "" }

func (s stopLossIDs) Fixed(id string) string { return cmp.Or(s.of[id], id) }

func (s stopLossIDs) Stored(key string) string { return s.Fixed(key) }

func (s stopLossIDs) Filed(id string) (string, bool) {
	if v, ok := s.lead[id]; ok {
		return v, true
	}
	return id, id != ""
}

func TestStopLossDirectionTargetUsesStableID(t *testing.T) {
	ctrl := stoploss.NewController(nil)
	mux := http.NewServeMux()
	ids := stopLossIDs{of: map[string]string{"lead-y": "dir-x"}, lead: map[string]string{"dir-x": "lead-y"}}
	RegisterStopLoss(func(p string, h http.HandlerFunc) { mux.HandleFunc(p, h) },
		func(*http.Request) bool { return true },
		func() *stoploss.Controller { return ctrl },
		nil, nil,
		func(context.Context) (supervisionstore.DirectionKeys, error) { return ids, nil })

	post := func(target string) int {
		body, _ := json.Marshal(wire.StopLossCreateRequest{
			Scope: proto.StopLossScopeDirection, Target: target,
			Action: proto.StopLossActionDrain, TTLSeconds: 60,
		})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/stoploss", bytes.NewReader(body)))
		return rec.Code
	}
	if code := post("lead-y"); code != http.StatusOK {
		t.Fatalf("create lead-y: %d", code)
	}
	if snap := ctrl.Snapshot(); len(snap.Directives) != 1 || snap.Directives[0].Target != "dir-x" {
		t.Fatalf("stored target = %+v, want dir-x", snap.Directives)
	}
	// Output names the current lead conversation.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/stoploss", nil))
	var listed wire.StopLossListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("list: %d %v", rec.Code, err)
	}
	if len(listed.Items) != 1 || listed.Items[0].Target != "lead-y" {
		t.Fatalf("listed target = %+v, want lead-y", listed.Items)
	}
	// An unknown id is refused rather than stored as a conversation spelling.
	if code := post("nobody"); code != http.StatusBadRequest {
		t.Fatalf("unknown direction create code = %d, want 400", code)
	}
}
