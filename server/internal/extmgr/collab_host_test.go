package extmgr

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func collabSourceIDs(t *testing.T, mux http.Handler, tok string) []string {
	t.Helper()
	code, out := call(t, mux, http.MethodGet, "/api/v1/messaging", tok, "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/messaging: %d %v", code, out)
	}
	raw, _ := out["sources"].([]any)
	var ids []string
	for _, s := range raw {
		m, _ := s.(map[string]any)
		id, _ := m["id"].(string)
		ids = append(ids, id)
	}
	return ids
}

// Group collaboration is off by default; turning it on in Settings lists the "collab" source in the Messages tab,
// pushes messaging.changed to the apps, and survives a restart of the manager.
func TestCollabSourceIsOffByDefaultAndAppearsOnceTurnedOn(t *testing.T) {
	h := newTestManager(t)
	store := newMemStore()
	h.store = store
	th := hubOf(h)
	mux := h.routes()
	tok := deviceToken("phone-collab", roleFull)

	code, out := call(t, mux, http.MethodGet, "/api/v1/settings/collab", tok, "")
	if code != http.StatusOK || out["enabled"] != false {
		t.Fatalf("default setting: %d %v", code, out)
	}
	if ids := collabSourceIDs(t, mux, tok); slices.Contains(ids, "collab") {
		t.Fatalf("collab listed while off: %v", ids)
	}
	if code, _ := call(t, mux, http.MethodGet, "/api/v1/messaging/collab/conversations", tok, ""); code != http.StatusNotFound {
		t.Fatalf("collab conversations while off: %d, want 404", code)
	}
	if code, _ := call(t, mux, http.MethodGet, "/api/v1/collab/groups", tok, ""); code != http.StatusNotFound {
		t.Fatalf("collab groups while off: %d, want 404", code)
	}

	if code, out := call(t, mux, http.MethodPut, "/api/v1/settings/collab", tok, `{"enabled":true}`); code != http.StatusOK || out["enabled"] != true {
		t.Fatalf("turning on: %d %v", code, out)
	}
	if ids := collabSourceIDs(t, mux, tok); !slices.Contains(ids, "collab") {
		t.Fatalf("collab missing once on: %v", ids)
	}
	if !slices.Contains(h.features(), messagingFeature) {
		t.Fatal("the messaging feature is missing once collab is on")
	}
	eventually(t, 5*time.Second, "messaging.changed for collab", func() bool {
		for _, ev := range th.broadcastsOf("messaging") {
			if ev["source"] == "collab" && ev["settings_changed"] == true {
				return true
			}
		}
		return false
	})

	// The source answers the messaging protocol, checked against its schema as an extension's answers are.
	code, created := call(t, mux, http.MethodPost, "/api/v1/collab/groups", tok, `{
		"name": "Release room", "topic": "Ship 1.0",
		"members": [{"participant_id": "codex", "display_name": "Codex", "kind": "coding_agent", "role": "member",
			"binding": {"endpoint_kind": "coding_a2a", "agent_ref": {"machine": "mac-1", "session": "sess-codex"}}}]}`)
	if code != http.StatusCreated {
		t.Fatalf("create group: %d %v", code, created)
	}
	groupID := created["group"].(map[string]any)["id"].(string)
	if members, _ := created["members"].([]any); len(members) != 2 {
		t.Fatalf("members = %v, want the owner and codex", created["members"])
	}
	for _, path := range []string{"/api/v1/messaging/collab/status", "/api/v1/messaging/collab/conversations",
		"/api/v1/messaging/collab/conversations/" + groupID + "/messages"} {
		rt, ok := lookupMessagingRoute(http.MethodGet, path[len("/api/v1/messaging/collab/"):])
		if !ok {
			t.Fatalf("no messaging route for %s", path)
		}
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, w.Code, w.Body.String())
		}
		if err := wire.ValidateJSON(rt.Answer, w.Body.Bytes()); err != nil {
			t.Fatalf("GET %s does not hold to %s: %v\n%s", path, rt.Answer, err, w.Body.String())
		}
	}
	code, sent := call(t, mux, http.MethodPost, "/api/v1/messaging/collab/conversations/"+groupID+"/messages", tok,
		`{"client_id":"c-1","text":"kickoff, no mention"}`)
	if code != http.StatusOK || sent["message_id"] == "" {
		t.Fatalf("send: %d %v", code, sent)
	}

	// A write needs one of the owner's own devices: a watch (answer role) cannot create groups.
	watch := deviceToken("watch-collab", "answer")
	if code, _ := call(t, mux, http.MethodPost, "/api/v1/collab/groups", watch, `{"name":"x"}`); code != http.StatusForbidden {
		t.Fatalf("answer-role create: %d, want 403", code)
	}

	// A new manager over the same database sees the setting and the group.
	h2 := newTestManager(t)
	h2.store = store
	mux2 := h2.routes()
	if ids := collabSourceIDs(t, mux2, tok); !slices.Contains(ids, "collab") {
		t.Fatalf("collab missing after restart: %v", ids)
	}
	if code, detail := call(t, mux2, http.MethodGet, "/api/v1/collab/groups/"+groupID, tok, ""); code != http.StatusOK {
		t.Fatalf("group after restart: %d %v", code, detail)
	} else if msgs, _ := detail["messages"].([]any); len(msgs) != 1 {
		t.Fatalf("messages after restart = %v", detail["messages"])
	}

	// Turning it off hides the source again.
	if code, _ := call(t, mux2, http.MethodPut, "/api/v1/settings/collab", tok, `{"enabled":false}`); code != http.StatusOK {
		t.Fatalf("turning off: %d", code)
	}
	if ids := collabSourceIDs(t, mux2, tok); slices.Contains(ids, "collab") {
		t.Fatalf("collab listed after turning off: %v", ids)
	}
}

func TestCollabSettingRejectsBadBodiesAndPartialAccess(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	mux := h.routes()
	tok := deviceToken("phone-collab-2", roleFull)
	for _, body := range []string{`{}`, `{"enabled":"yes"}`, `{"enabled":true,"x":1}`, `{"enabled":true}{}`} {
		if code, _ := call(t, mux, http.MethodPut, "/api/v1/settings/collab", tok, body); code != http.StatusBadRequest {
			t.Fatalf("PUT %s: %d, want 400", body, code)
		}
	}
	watch := deviceToken("watch-collab-2", "answer")
	if code, _ := call(t, mux, http.MethodPut, "/api/v1/settings/collab", watch, `{"enabled":true}`); code != http.StatusForbidden {
		t.Fatalf("answer-role PUT: %d, want 403", code)
	}
	// The owner is the hub's to add; a request cannot add another owner or a human.
	if code, _ := call(t, mux, http.MethodPut, "/api/v1/settings/collab", tok, `{"enabled":true}`); code != http.StatusOK {
		t.Fatal("turning on")
	}
	for _, m := range []string{
		`{"participant_id":"owner","display_name":"Me","kind":"persona_agent","role":"member","binding":{"endpoint_kind":"persona_conversation"}}`,
		`{"participant_id":"bob","display_name":"Bob","kind":"human","role":"member","binding":{"endpoint_kind":"human_device"}}`,
		`{"participant_id":"x","display_name":"X","kind":"persona_agent","role":"owner","binding":{"endpoint_kind":"persona_conversation"}}`,
	} {
		if code, _ := call(t, mux, http.MethodPost, "/api/v1/collab/groups", tok, `{"name":"g","members":[`+m+`]}`); code != http.StatusBadRequest {
			t.Fatalf("create with %s: %d, want 400", m, code)
		}
	}
}
