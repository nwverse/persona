package integration_test

import (
	"net/http"
	"testing"
)

// An older build could park a task for the owner's priority; the watch turned such a park into "needs the owner" (#9564).
// Its supervisor asks again with a complete question: the owner gets it at once, and its card's button answers it (#41870).
func TestARestatedOwnerPriorityParkIsAnsweredFromItsCard(t *testing.T) {
	e, cardID, _ := newLarkGrantEnv(t, decisionSeed{
		recommend: grantResearchChoice,
		options: []map[string]any{
			{"label": grantResearchChoice, "leads_to": "Keep inspecting read-only on box"},
			{"label": grantDeferChoice, "leads_to": "Pause until later"},
		},
		reviews: `[{"at":"2026-11-10T08:00:00Z","verdict":"parked","round":0,"reason":"Whether to fix it now","waiting_on":"owner_priority"}]`,
	})
	if resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID}, "", cardID, true); err != nil {
		t.Fatalf("the card's button: %v (%+v)", err, resp)
	}
	rows := e.decisions()
	if len(rows) != 1 || rows[0].Choice != grantResearchChoice {
		t.Fatalf("the owner's answer was not taken: %+v", rows)
	}
}

// The owner closes the to-do while its question's card is on the way. The question is kept with that card: a question of a
// closed to-do is over for whoever reads it, and is not pushed. Its claim left in the book instead would hold back later
// "Please verify" cards.
func TestAQuestionWhoseToDoClosesWhileItsCardGoesOutIsKept(t *testing.T) {
	closed := 0
	e, cardID, _ := newLarkGrantEnv(t, decisionSeed{posting: func(svc http.Handler, todoID string) {
		closed = asRole(svc)(http.MethodPatch, "/api/v1/todos/"+todoID, `{"done":true}`, "full").Code
	}})
	if row, err := e.store.GetTodo(t.Context(), e.todoID); closed != http.StatusOK || err != nil || row.DoneAt == nil {
		t.Fatalf("the to-do is not closed: %d, %+v, %v", closed, row, err)
	}
	var asks map[string]struct {
		MessageID string `json:"message_id"`
	}
	if ok, err := e.store.Setting(t.Context(), "assistant.acceptance", &asks); err != nil || !ok || asks[e.todoID].MessageID != cardID {
		t.Fatalf("the question has card %q, want %q (kept=%v err=%v)", asks[e.todoID].MessageID, cardID, ok, err)
	}
	if e.hub.pushes != 0 {
		t.Fatalf("%d pushes went out about a to-do the owner just closed", e.hub.pushes)
	}
}
