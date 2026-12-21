package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

// Closing a session's process is a full device's control: the watch, an extension and a link are refused before the
// node hears of it, and the route is full-credentials-only in the extension scopes.
func TestRestoreModelNeedsAFullDevice(t *testing.T) {
	rn := newRestoreNode(t)
	for _, role := range []string{roleAnswer, roleExtension} {
		if w := rn.post(role, "s1", ``); w.Code != http.StatusForbidden {
			t.Errorf("%s was let through: %d", role, w.Code)
		}
	}
	if allowed(principal{ID: "dev", Role: roleAnswer}, http.MethodPost, "/api/v1/sessions/m1/s1/restore-model") {
		t.Error("an answer-only device may POST the route")
	}
	if allowed(principal{ID: "dev_link", Role: roleLink}, http.MethodPost, "/api/v1/sessions/m1/s1/restore-model") {
		t.Error("a link may POST the route")
	}
	if w := rn.post(roleFull, "pane:w1:p2", ``); w.Code != http.StatusBadRequest {
		t.Errorf("a pane address: %d", w.Code)
	}
	if methods, _ := rn.calls(); len(methods) != 0 {
		t.Fatalf("the node heard of a refused request: %q", methods)
	}
	data, err := os.ReadFile("testdata/route_scopes.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "-                    POST /api/v1/sessions/{mid}/{sid}/restore-model") {
		t.Error("the route is not full-credentials-only in the extension scopes")
	}
}

// The node is sent session.restore_model with the session id alone, once: whatever a body says (a message, a model,
// keys, another session) never reaches it, and nothing else is called — no message, no replay.
func TestRestoreModelSendsOnlyTheSession(t *testing.T) {
	rn := newRestoreNode(t)
	w := rn.post(roleFull, "s1", `{"prompt":"do it again","text":"continue","model":"other-model","keys":["enter"],"session_id":"s2","replay":true}`)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"closed":true,"restore":"next_start","restore_to":"configured-model"}` {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	methods, params := rn.calls()
	if len(methods) != 1 || methods[0] != "session.restore_model" {
		t.Fatalf("the node was called %q", methods)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(params[0]), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["session_id"] != "s1" {
		t.Fatalf("the node was sent %v", got)
	}
}

// The node's refusals (busy, a terminal session, no record) come back as 409 with their words; an older node is
// node_outdated, never a success.
func TestRestoreModelRefusalsAndOldNodes(t *testing.T) {
	rn := newRestoreNode(t)
	for _, code := range []string{"restore_busy", "restore_unsupported", "restore_nothing", "restore_unknown", "restore_gone"} {
		rn.mu.Lock()
		rn.err = &rpc.Error{Code: code, Message: "说明 " + code}
		rn.mu.Unlock()
		w := rn.post(roleFull, "s1", ``)
		var body struct{ Code, Error string }
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != http.StatusConflict || body.Code != code || body.Error != "说明 "+code {
			t.Errorf("%s: %d %s", code, w.Code, w.Body.String())
		}
	}
	rn.mu.Lock()
	rn.err = &rpc.Error{Message: "unknown method session.restore_model"}
	rn.mu.Unlock()
	w := rn.post(roleFull, "s1", ``)
	var old struct{ Code, Error string }
	_ = json.Unmarshal(w.Body.Bytes(), &old)
	if w.Code != http.StatusConflict || old.Code != "node_outdated" || old.Error == "" || strings.Contains(old.Error, "hub-restoremodel") {
		t.Fatalf("old node: %d %s", w.Code, w.Body.String())
	}
}

// The route is registered on the hub's mux, as a relay with the session ops (session_routes.go).
func TestRestoreModelRouteRegistered(t *testing.T) {
	data, err := os.ReadFile("session_routes.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"POST /api/v1/sessions/{mid}/{sid}/restore-model", h.withClientOp("restore_model", h.withMachine(h.restoreSessionModel))`) {
		t.Fatal("restore-model is not registered as a relay of restoreSessionModel")
	}
}

func TestPrivateOutboxPermissions(t *testing.T) {
	rn := newRestoreNode(t)
	mux := http.NewServeMux()
	rn.hub.sessionRoutes(mux)
	post := func(role, sid, body string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/"+sid+"/focus", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{ID: "dev", Role: role}))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%q %q: got %d, want %d", role, sid, w.Code, want)
		}
	}
	const status = `{"action":"status"}`
	for _, role := range []string{"", roleAnswer, roleExtension, roleReadOnly, roleScoped, roleLink, roleLinkPair, rolePeer, rolePeerPair} {
		post(role, "s1", status, http.StatusForbidden)
		post(role, "s1", `{"action":"release-once","id":"m","revision":"1"}`, http.StatusForbidden)
	}
	post(roleFull, "pane:123", status, http.StatusForbidden)
	for _, bad := range []string{`{"action":"hold","revision":"0","id":"m","text":"x","owner_input":true}`, `{"action":"status","session_id":"s2"}`, `{"action":"release-once","id":"m"}`, `{"action":"cancel","revision":1,"id":"m"}`, `{"action":"unknown"}`} {
		post(roleFull, "s1", bad, http.StatusBadRequest)
	}
	if calls, _ := rn.calls(); len(calls) != 0 {
		t.Fatal("rejected request reached node", calls)
	}
	post(roleFull, "s1", status, http.StatusOK)
	if calls, _ := rn.calls(); len(calls) != 1 || calls[0] != "session.focus" {
		t.Fatal(calls)
	}
}
