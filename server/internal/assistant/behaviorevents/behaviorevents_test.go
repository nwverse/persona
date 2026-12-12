package behaviorevents

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeStore keeps the recorded actors and answers reads with a fixed body; fail makes both fail.
type fakeStore struct {
	actors []string
	after  int64
	limit  int
	fail   bool
}

func (f *fakeStore) RecordAskBehavior(_ context.Context, machine, session, card, actor string) error {
	if f.fail {
		return errors.New("store down")
	}
	f.actors = append(f.actors, machine+"/"+session+"/"+card+"="+actor)
	return nil
}

func (f *fakeStore) AssistantBehavior(_ context.Context, after int64, limit int) (json.RawMessage, error) {
	if f.fail {
		return nil, errors.New("store down")
	}
	f.after, f.limit = after, limit
	return json.RawMessage(`{"events":[]}`), nil
}

func TestRecordAnswerNamesTheActor(t *testing.T) {
	store := &fakeStore{}
	card := proto.Interaction{ID: "c", MachineID: "m", SessionID: "s"}
	for _, by := range []string{"", proto.AnsweredByDefault, proto.AnsweredByAssistant, proto.AnsweredByTerminal} {
		RecordAnswer(t.Context(), store, card, by, t.Errorf)
	}
	want := "m/s/c=owner m/s/c=default m/s/c=agent m/s/c=system"
	if got := strings.Join(store.actors, " "); got != want {
		t.Fatalf("recorded %q, want %q", got, want)
	}
	logged := 0
	RecordAnswer(t.Context(), &fakeStore{fail: true}, card, "", func(string, ...any) { logged++ })
	RecordAnswer(t.Context(), struct{}{}, card, "", func(string, ...any) { logged++ })
	if logged != 1 {
		t.Fatalf("logged %d failures, want 1 (a store without events is not one)", logged)
	}
}

func TestServeAccessQueryAndStore(t *testing.T) {
	serve := func(store any, role, device, query string) (int, string) {
		request := httptest.NewRequest("GET", "/api/v1/assistant/entries?behavior_after="+query, nil)
		request.Header.Set(assistantwire.RoleHeader, role)
		request.Header.Set(assistantwire.DeviceIDHeader, device)
		response := httptest.NewRecorder()
		Serve(response, request, store)
		return response.Code, response.Body.String()
	}
	store := &fakeStore{}
	for _, tc := range []struct {
		role, device, query string
		want                int
	}{
		{"", "phone", "0", 403}, {"answer_only", "phone", "0", 403}, {"full", "", "0", 403},
		{"full", "phone", "-1", 400}, {"full", "phone", "0&limit=0", 400}, {"full", "phone", "0&limit=201", 400},
		{"full", "phone", "0&behavior_after=1", 400}, {"full", "phone", "0&by=user", 400}, {"full", "phone", "x", 400},
	} {
		if code, body := serve(store, tc.role, tc.device, tc.query); code != tc.want {
			t.Errorf("%+v: %d %s", tc, code, body)
		}
	}
	if code, body := serve(store, "full", "phone", "7"); code != 200 || strings.TrimSpace(body) != `{"events":[]}` ||
		store.after != 7 || store.limit != 50 {
		t.Fatalf("default limit: %d %q, read after %d limit %d", code, body, store.after, store.limit)
	}
	if code, _ := serve(store, "full", "phone", "3&limit=200"); code != 200 || store.after != 3 || store.limit != 200 {
		t.Fatalf("limit 200: %d, read after %d limit %d", code, store.after, store.limit)
	}
	if code, _ := serve(struct{}{}, "full", "phone", "0"); code != 503 {
		t.Fatalf("a store without events: %d, want 503", code)
	}
	if code, _ := serve(&fakeStore{fail: true}, "full", "phone", "0"); code != 500 {
		t.Fatalf("a failing store: %d, want 500", code)
	}
}
