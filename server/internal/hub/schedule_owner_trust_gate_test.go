package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
)

// Only the owner's own signed-in device confirms a scheduled task, which lets its rounds start work without Start.
// Every other credential that may write tasks leaves it unconfirmed, whichever write route it uses and whatever headers
// or fields it forges, and its change to a confirmed task takes the confirmation away.
func TestOnlyTheOwnersDeviceConfirmsASchedule(t *testing.T) {
	h := newTestHub(t)
	tokens := newPairStore()
	h.store = tokens
	h.cfg.Token = "synthetic-master"
	if err := tokens.CreateDeviceToken(t.Context(), db.DeviceToken{ID: "dev_phone", Name: "Phone", Role: roleFull}, hashToken("synthetic-phone")); err != nil {
		t.Fatal(err)
	}
	if err := tokens.CreatePairToken(t.Context(), hashToken("jp_synthetic-pair"), time.Now().Add(time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	f := extTokensOf(t, h)
	ext := f.issue("example-automation", "Example automation", extension.HubScopes)
	f.mu.Lock()
	f.openAll = true
	f.mu.Unlock()
	store := &settingsStore{vals: map[string][]byte{}}
	connectAssistant(t, h, store)
	routes := h.routes()

	do := func(method, path, token, body string) []byte {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1"
		r.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		if token != "synthetic-phone" {
			r.Header.Set(assistantwire.PersonHeader, "1")
			r.Header.Set(assistantwire.RoleHeader, roleFull)
		}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	confirmed := func(id string) bool {
		t.Helper()
		var tasks []schedule.Task
		raw, err := store.Setting(t.Context(), schedule.TasksKey, &tasks)
		if err != nil || !raw {
			t.Fatalf("read the stored tasks: %v %v", raw, err)
		}
		for _, task := range tasks {
			if task.ID == id {
				return task.HasOwnerTrust() && task.OwnerTrustFingerprint() == schedule.OwnerConfigFingerprint(task)
			}
		}
		t.Fatalf("no stored task %s", id)
		return false
	}
	task := func(prompt string) string {
		return `{"title":"Daily","prompt":"` + prompt + `","repeat":"daily","time":"09:00","enabled":true,"start_grant":{"config_fingerprint":"forged"}}`
	}
	create := func(token string) string {
		t.Helper()
		var out struct {
			Task struct {
				ID string `json:"id"`
			} `json:"task"`
		}
		if err := json.Unmarshal(do(http.MethodPost, "/api/v1/assistant/tasks", token, task("Update the dependencies")), &out); err != nil || out.Task.ID == "" {
			t.Fatalf("create: %v", err)
		}
		return out.Task.ID
	}
	const path = "/api/v1/assistant/tasks/"

	for name, token := range map[string]string{"master token": "synthetic-master", "pairing code": "jp_synthetic-pair", "extension": ext} {
		t.Run(name, func(t *testing.T) {
			id := create(token)
			if confirmed(id) {
				t.Fatal("its own new task is confirmed")
			}
			do(http.MethodPut, path+id, token, task("Update the dependencies"))
			do(http.MethodPatch, path+id, token, task("Delete the old branches"))
			if confirmed(id) {
				t.Fatal("its edit confirmed the task")
			}
			list := func(prompt string) string { return `{"routines":[{"id":"` + id + `",` + task(prompt)[1:] + `]}` }
			do(http.MethodPut, "/api/v1/assistant/routines", token, list("Update the dependencies"))
			if confirmed(id) {
				t.Fatal("its save of the legacy list confirmed the task")
			}
			do(http.MethodPut, path+id, "synthetic-phone", task("Update the dependencies"))
			if !confirmed(id) {
				t.Fatal("the owner's save did not confirm the task")
			}
			do(http.MethodPut, path+id, token, `{"title":"Renamed"}`)
			if !confirmed(id) {
				t.Fatal("a rename took the owner's confirmation away")
			}
			do(http.MethodPut, path+id, token, task("Delete the old branches"))
			if confirmed(id) {
				t.Fatal("its new prompt kept the owner's confirmation")
			}
		})
	}
	if !confirmed(create("synthetic-phone")) {
		t.Fatal("the owner's new task is not confirmed")
	}
}
