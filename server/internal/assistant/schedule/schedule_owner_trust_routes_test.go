package schedule

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// An owner app/web create stamps the fingerprint, a forged start_grant body field is ignored, time/title edits keep
// the fingerprint, and a prompt edit re-attests it. The fingerprint is never projected to the client.
func TestOwnerConfigTrustAppRoutes(t *testing.T) {
	c, do := routesL4(t, newFakeHubL4().withMachine(), &platformtest.MemStore{})

	create := `{"title":"Daily", "prompt":"Update deps", "repeat":"daily", "time":"09:00",
		"start_grant":{"config_fingerprint":"forged-by-client"}}`
	rec := do("POST", "/api/v1/assistant/tasks", create)
	if rec.Code != 200 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Task Task `json:"task"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id := created.Task.ID
	task, ok := taskByID(c, id)
	if !ok {
		t.Fatal("task not stored")
	}
	want := OwnerConfigFingerprint(task)
	if !task.HasOwnerTrust() || task.OwnerTrustFingerprint() != want {
		t.Fatalf("app create did not stamp the owner fingerprint: %q", task.OwnerTrustFingerprint())
	}
	if strings.Contains(rec.Body.String(), "start_grant") || strings.Contains(rec.Body.String(), "config_fingerprint") {
		t.Fatalf("the create response projects the internal trust record: %s", rec.Body.String())
	}

	list := do("GET", "/api/v1/assistant/tasks", "")
	if list.Code != 200 {
		t.Fatalf("list: %d", list.Code)
	}
	if strings.Contains(list.Body.String(), "start_grant") || strings.Contains(list.Body.String(), "config_fingerprint") {
		t.Fatalf("the task list projects the internal trust record: %s", list.Body.String())
	}

	// A time/title/enabled-only edit keeps the existing fingerprint.
	edit := do("PUT", "/api/v1/assistant/tasks/"+id, `{"title":"Renamed","enabled":true}`)
	if edit.Code != 200 {
		t.Fatalf("title edit: %d %s", edit.Code, edit.Body.String())
	}
	task, _ = taskByID(c, id)
	if !task.HasOwnerTrust() || task.OwnerTrustFingerprint() != want {
		t.Fatalf("a metadata-only edit rewrote the fingerprint: %q want %s", task.OwnerTrustFingerprint(), want)
	}

	// A prompt change from the app re-attests the new config.
	edit = do("PUT", "/api/v1/assistant/tasks/"+id, `{"prompt":"New prompt after owner review"}`)
	if edit.Code != 200 {
		t.Fatalf("prompt edit: %d %s", edit.Code, edit.Body.String())
	}
	task, _ = taskByID(c, id)
	want2 := OwnerConfigFingerprint(task)
	if !task.HasOwnerTrust() || task.OwnerTrustFingerprint() != want2 || want2 == want {
		t.Fatalf("an app prompt edit did not re-attest: %q", task.OwnerTrustFingerprint())
	}
}

// An unchanged editor save attests a legacy task and rotates the run conversation; a toggle/metadata-only body does
// not attest and must not rotate.
func TestEditorSaveAttestsDefinitionButToggleDoesNot(t *testing.T) {
	c, do := routesL4(t, newFakeHubL4().withMachine(), &platformtest.MemStore{})
	body := `{"title":"Daily","prompt":"Update deps","repeat":"daily","time":"09:00"}`
	rec := do("POST", "/api/v1/assistant/tasks", body)
	if rec.Code != 200 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Task Task `json:"task"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id := created.Task.ID
	// Simulate a legacy task without the fingerprint.
	stored, _ := taskByID(c, id)
	stored.ClearOwnerTrust()
	setTasks(c, stored)

	// A toggle-only edit leaves the task untrusted.
	toggle := do("PUT", "/api/v1/assistant/tasks/"+id, `{"enabled":true}`)
	if toggle.Code != 200 {
		t.Fatalf("toggle: %d %s", toggle.Code, toggle.Body.String())
	}
	afterToggle, _ := taskByID(c, id)
	if afterToggle.HasOwnerTrust() {
		t.Fatal("a toggle-only edit must not attest the definition")
	}

	// Saving the full editor form unchanged attests and rotates the run conversation.
	full := do("PUT", "/api/v1/assistant/tasks/"+id, body)
	if full.Code != 200 {
		t.Fatalf("editor save: %d %s", full.Code, full.Body.String())
	}
	afterSave, _ := taskByID(c, id)
	if !afterSave.HasOwnerTrust() || afterSave.OwnerTrustFingerprint() != OwnerConfigFingerprint(afterSave) {
		t.Fatalf("the unchanged editor save must attest: %+v", afterSave)
	}
	if afterSave.RunSessionID != "" {
		t.Fatalf("a newly attested task must start its next run in a fresh conversation, got %q", afterSave.RunSessionID)
	}
}

// Only the owner's own signed-in device confirms a task, which lets its rounds start work without Start. Any other
// credential that may write tasks leaves it unconfirmed on every write route, and its change to a confirmed task's
// prompt takes the confirmation away. The headers are those the hub sets; it drops a caller's own.
func TestOnlyTheOwnersDeviceConfirmsATask(t *testing.T) {
	c, owner := routesL4(t, newFakeHubL4().withMachine(), &platformtest.MemStore{})
	base := c.host.(*tagsTestHost).FakeBase
	body := func(prompt string) string {
		return `{"title":"Daily","prompt":"` + prompt + `","repeat":"daily","time":"09:00","enabled":true,"start_grant":{"config_fingerprint":"forged"}}`
	}
	for name, headers := range map[string]map[string]string{
		"no identity":        nil,
		"master token":       {assistantwire.RoleHeader: "full"},
		"extension":          {assistantwire.RoleHeader: "extension", assistantwire.ExtensionHeader: "example-automation"},
		"extension as owner": {assistantwire.RoleHeader: "full", assistantwire.PersonHeader: "1", assistantwire.ExtensionHeader: "example-automation"},
		"answer-only device": {assistantwire.RoleHeader: "answer", assistantwire.PersonHeader: "1"},
	} {
		t.Run(name, func(t *testing.T) {
			do := func(method, pattern, id, body string) []byte {
				t.Helper()
				r := httptest.NewRequest(method, strings.Replace(pattern, "{id}", id, 1), strings.NewReader(body))
				r.SetPathValue("id", id)
				for k, v := range headers {
					r.Header.Set(k, v)
				}
				w := httptest.NewRecorder()
				base.Route(method+" "+pattern)(w, r)
				if w.Code != 200 {
					t.Fatalf("%s %s: %d %s", method, pattern, w.Code, w.Body)
				}
				return w.Body.Bytes()
			}
			const tasks, one = "/api/v1/assistant/tasks", "/api/v1/assistant/tasks/{id}"
			var created struct{ Task Task }
			if err := json.Unmarshal(do("POST", tasks, "", body("Update deps")), &created); err != nil {
				t.Fatal(err)
			}
			id := created.Task.ID
			confirmed := func() bool {
				task, ok := taskByID(c, id)
				if !ok {
					t.Fatalf("no task %q", id)
				}
				return ownerConfigTrusted(task)
			}
			if confirmed() {
				t.Fatal("its own new task is confirmed")
			}
			if do("PUT", one, id, body("Delete old branches")); confirmed() {
				t.Fatal("its edit confirmed the task")
			}
			if do("PUT", "/api/v1/assistant/routines", "", `{"routines":[{"id":"`+id+`",`+body("Update deps")[1:]+`]}`); confirmed() {
				t.Fatal("its save of the legacy list confirmed the task")
			}
			if rec := owner("PUT", tasks+"/"+id, body("Update deps")); rec.Code != 200 || !confirmed() {
				t.Fatalf("the owner's save did not confirm the task: %d %s", rec.Code, rec.Body)
			}
			if do("PUT", one, id, `{"title":"Renamed"}`); !confirmed() {
				t.Fatal("a rename took the owner's confirmation away")
			}
			if do("PUT", one, id, body("Delete old branches")); confirmed() {
				t.Fatal("its new prompt kept the owner's confirmation")
			}
		})
	}
}
