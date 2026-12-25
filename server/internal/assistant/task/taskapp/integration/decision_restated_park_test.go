package integration_test

import "testing"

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
