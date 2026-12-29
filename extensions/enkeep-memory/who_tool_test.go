package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

func TestWhoToolSetQueryAndUndo(t *testing.T) {
	r := dispRule("rule-who", ledger.StatusHard)
	a, _ := newDispositionApp(t, nil, r)
	out, err := callDecide(a, dispositionDecision{Action: "who", RuleID: r.ID,
		Executors: []string{"main", "leader"}, ExpectedRevision: dispRev(0)})
	if err != nil {
		t.Fatal(err)
	}
	query := func() map[string]any {
		raw, _ := json.Marshal(correctionListArgs{RuleIDs: []string{r.ID}})
		text, err := a.callTool(context.Background(), "enkeep_correction_list", raw)
		if err != nil {
			t.Fatal(err)
		}
		var response struct {
			Rules []map[string]any `json:"rules"`
		}
		if err := json.Unmarshal([]byte(text), &response); err != nil {
			t.Fatal(err)
		}
		return response.Rules[0]
	}
	got := query()
	who, _ := got["who"].(map[string]any)
	executors, _ := who["executors"].([]any)
	if who["mode"] != "limited" || len(executors) != 2 || executors[0] != "leader" || executors[1] != "main" {
		t.Fatalf("who query %+v", got["who"])
	}
	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	if _, present := query()["who"]; present {
		t.Fatal("who still present after undo")
	}
}

func TestWhoRefusesUserEditedRule(t *testing.T) {
	r := dispRule("rule-who", ledger.StatusActive)
	r.UserEdited = true
	a, _ := newDispositionApp(t, nil, r)
	_, err := callDecide(a, dispositionDecision{Action: "who", RuleID: r.ID,
		Executors: []string{"main"}, ExpectedRevision: dispRev(1)})
	if err == nil || !strings.Contains(err.Error(), "personally edited") {
		t.Fatalf("user-edited who error = %v", err)
	}
}
