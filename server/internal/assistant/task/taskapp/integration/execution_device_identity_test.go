package integration_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestExecutionModeRequiresOwnerPersonDevice proves the execution grant on an answer can only
// come from the owner's own full device (full role plus exactly one person header, no extension
// marker). An extension-marked relay or a full device without the person header gets 400 before any
// decision is recorded, on both the accept and the asks-answer endpoints. The owner device succeeds.
func TestExecutionModeRequiresOwnerPersonDevice(t *testing.T) {
	const choice = "Repair"

	for _, endpoint := range []string{"accept", "asks"} {
		t.Run(endpoint, func(t *testing.T) {
			_, svc, database, todoID, askedAt, offer := executionDecisionFixture(t, "claude", proto.ModeBypass)

			path := "/api/v1/todos/" + todoID + "/accept"
			body := map[string]any{
				"option":             choice,
				"execution_mode":     proto.ModeDefault,
				"execution_revision": offer.Revision,
			}
			if endpoint == "accept" {
				body["asked_at"] = askedAt
			} else {
				path = "/api/v1/todos/" + todoID + "/asks/todo:decision@" + askedAt + "/answer"
			}

			post := func(role, person, extension string) *httptest.ResponseRecorder {
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
				req.Header.Set("Content-Type", "application/json")
				if role != "" {
					req.Header.Set(assistant.RoleHeader, role)
				}
				if person != "" {
					req.Header.Set(assistantwire.PersonHeader, person)
				}
				if extension != "" {
					req.Header.Set(assistantwire.ExtensionHeader, extension)
				}
				rec := httptest.NewRecorder()
				svc.ServeHTTP(rec, req)
				return rec
			}

			assertNoDecision := func(step string) {
				t.Helper()
				rows, err := database.ListTodoDecisions(t.Context(), todoID, false)
				if err != nil {
					t.Fatal(err)
				}
				if len(rows) != 0 {
					t.Fatalf("%s recorded %d decisions after a refused answer: %+v", step, len(rows), rows)
				}
			}

			// Extension-marked request: a full role does not make it the owner's own device.
			if rec := post("full", "", "caller-extension"); rec.Code != http.StatusBadRequest {
				t.Fatalf("extension answer = HTTP %d: %s, want 400", rec.Code, rec.Body.String())
			}
			assertNoDecision("extension")

			// Full device without the signed-in owner person header.
			if rec := post("full", "", ""); rec.Code != http.StatusBadRequest {
				t.Fatalf("non-person device answer = HTTP %d: %s, want 400", rec.Code, rec.Body.String())
			}
			assertNoDecision("non-person device")

			// The ask is still open for the owner device.
			getReq := httptest.NewRequest(http.MethodGet, "/api/v1/todos/"+todoID, nil)
			getReq.Header.Set(assistant.RoleHeader, "full")
			getReq.Header.Set(assistantwire.PersonHeader, "1")
			getRec := httptest.NewRecorder()
			svc.ServeHTTP(getRec, getReq)
			if getRec.Code != http.StatusOK {
				t.Fatalf("GET todo after refusals = %d %s", getRec.Code, getRec.Body.String())
			}
			var detail struct {
				Todo struct {
					Ask *struct {
						AskedAt string `json:"asked_at"`
					} `json:"ask"`
				} `json:"todo"`
			}
			if err := json.Unmarshal(getRec.Body.Bytes(), &detail); err != nil || detail.Todo.Ask == nil ||
				detail.Todo.Ask.AskedAt != askedAt {
				t.Fatalf("ask did not remain open after refused answers: %s", getRec.Body.String())
			}

			// Owner's own full device carries the grant and records exactly one decision.
			rec := post("full", "1", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("owner device answer = HTTP %d: %s, want 200", rec.Code, rec.Body.String())
			}
			rows, err := database.ListTodoDecisions(t.Context(), todoID, false)
			if err != nil || len(rows) != 1 {
				t.Fatalf("owner answer decisions = %+v err=%v, want 1", rows, err)
			}
			if rows[0].ExecutionMode != proto.ModeDefault {
				t.Fatalf("recorded execution mode = %q, want %q", rows[0].ExecutionMode, proto.ModeDefault)
			}
		})
	}
}
