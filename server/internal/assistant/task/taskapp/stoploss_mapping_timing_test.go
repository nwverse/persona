package taskapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	wire "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

func registerTimingStopLoss(t *testing.T, ctrl *stoploss.Controller, reader func(context.Context) (supervisionstore.DirectionKeys, error)) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	RegisterStopLoss(func(p string, h http.HandlerFunc) { mux.HandleFunc(p, h) },
		func(*http.Request) bool { return true },
		func() *stoploss.Controller { return ctrl },
		nil, nil, reader)
	return mux
}

func stopLossRequest(t *testing.T, mux *http.ServeMux, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, path, &buf))
	return rec
}

func TestStopLossDirectionMappingReadTiming(t *testing.T) {
	ids := stopLossIDs{of: map[string]string{"lead-y": "dir-x"}, lead: map[string]string{"dir-x": "lead-y"}}
	readCount := 0
	failing := false
	reader := func(context.Context) (supervisionstore.DirectionKeys, error) {
		readCount++
		if failing {
			return nil, errors.New("mapping down")
		}
		return ids, nil
	}
	ctrl := stoploss.NewController(nil)
	mux := registerTimingStopLoss(t, ctrl, reader)

	// A non-direction scope never reads the mapping: emergency stop-loss must not be blocked by it.
	readCount = 0
	rec := stopLossRequest(t, mux, http.MethodPost, "/api/v1/assistant/stoploss", wire.StopLossCreateRequest{
		Scope: proto.StopLossScopeMachine, Target: "box", Action: proto.StopLossActionCancel, TTLSeconds: 60,
	})
	if rec.Code != http.StatusOK || readCount != 0 {
		t.Fatalf("machine create code=%d reads=%d", rec.Code, readCount)
	}

	// A direction create reads exactly once, before Activate; a read failure writes nothing.
	failing = true
	readCount = 0
	rec = stopLossRequest(t, mux, http.MethodPost, "/api/v1/assistant/stoploss", wire.StopLossCreateRequest{
		Scope: proto.StopLossScopeDirection, Target: "lead-y", Action: proto.StopLossActionDrain, TTLSeconds: 60,
	})
	if rec.Code != http.StatusServiceUnavailable || readCount != 1 {
		t.Fatalf("failing direction create code=%d reads=%d", rec.Code, readCount)
	}
	if len(ctrl.Snapshot().Directives) != 1 {
		t.Fatalf("failed create wrote a directive: %d", len(ctrl.Snapshot().Directives))
	}

	// Unknown direction target is rejected after the single read.
	failing = false
	readCount = 0
	rec = stopLossRequest(t, mux, http.MethodPost, "/api/v1/assistant/stoploss", wire.StopLossCreateRequest{
		Scope: proto.StopLossScopeDirection, Target: "unknown", Action: proto.StopLossActionDrain, TTLSeconds: 60,
	})
	if rec.Code != http.StatusBadRequest || readCount != 1 {
		t.Fatalf("unknown create code=%d reads=%d", rec.Code, readCount)
	}

	// A valid direction directive exists for the delete timing check.
	readCount = 0
	rec = stopLossRequest(t, mux, http.MethodPost, "/api/v1/assistant/stoploss", wire.StopLossCreateRequest{
		Scope: proto.StopLossScopeDirection, Target: "lead-y", Action: proto.StopLossActionDrain, TTLSeconds: 60,
	})
	if rec.Code != http.StatusOK || readCount != 1 {
		t.Fatalf("valid direction create code=%d reads=%d", rec.Code, readCount)
	}
	var created wire.StopLossMutateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.Directive.ID == "" {
		t.Fatalf("create response: %s %v", rec.Body.String(), err)
	}

	// Delete reads before Clear; a failure leaves the direction directive active.
	failing = true
	readCount = 0
	var existing proto.StopLossDirective
	for _, d := range ctrl.Snapshot().Directives {
		if d.ID == created.Directive.ID {
			existing = d
		}
	}
	if existing.Scope != proto.StopLossScopeDirection {
		t.Fatalf("test directive is %q, want direction", existing.Scope)
	}
	rec = stopLossRequest(t, mux, http.MethodDelete, "/api/v1/assistant/stoploss/"+string(existing.ID), nil)
	if rec.Code != http.StatusServiceUnavailable || readCount != 1 {
		t.Fatalf("delete code=%d reads=%d", rec.Code, readCount)
	}
	active := false
	for _, d := range ctrl.Snapshot().Directives {
		if d.ID == existing.ID && d.State == proto.StopLossStateActive {
			active = true
		}
	}
	if !active {
		t.Fatal("failed delete changed the directive state")
	}

	// Listing reads once only when a direction directive is present and outputs the lead conversation.
	failing = false
	readCount = 0
	rec = stopLossRequest(t, mux, http.MethodGet, "/api/v1/assistant/stoploss", nil)
	if rec.Code != http.StatusOK || readCount != 1 {
		t.Fatalf("list code=%d reads=%d", rec.Code, readCount)
	}
	var listed wire.StopLossListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || listed.Items[0].Target != "lead-y" {
		t.Fatalf("list = %s %v", rec.Body.String(), err)
	}
}
