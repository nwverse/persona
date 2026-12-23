package ownercard

import (
	"encoding/json"
	"testing"
)

func TestOwnerActionCanonicalPayload(t *testing.T) {
	a, err := CanonicalAction(json.RawMessage(` {"subject":"hello","to":[{"email":"a@example.test"}],"n":1} `))
	if err != nil {
		t.Fatal(err)
	}
	b, err := CanonicalAction(json.RawMessage(`{"n":1,"to":[{"email":"a@example.test"}],"subject":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatalf("equivalent objects must have one canonical form:\n%s\n%s", a, b)
	}
	changed, err := CanonicalAction(json.RawMessage(`{"n":1,"to":[{"email":"b@example.test"}],"subject":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) == string(changed) {
		t.Fatal("a changed recipient must change the canonical payload")
	}
	if _, err := CanonicalAction(json.RawMessage(`{"to":"a@example.test","to":"b@example.test"}`)); err == nil {
		t.Fatal("duplicate object keys are ambiguous and must be rejected")
	}
}

func TestTaskUpdatePlanValidationAndAliases(t *testing.T) {
	if !IsTodoUpdateTool(TaskUpdateTool) || !IsTodoUpdateTool(LegacyTodoUpdateTool) || IsTodoUpdateTool("todo_create") {
		t.Fatal("task_update alias set is incorrect")
	}
	if id, err := ValidateTaskUpdatePlan(json.RawMessage(`{"id":"task_1","notes":"ready","quiet":false}`)); err != nil || id != "task_1" {
		t.Fatalf("task_update validation = %q, %v", id, err)
	}
	if _, err := ValidateTaskUpdatePlan(json.RawMessage(`{"id":"task_1"}`)); err == nil {
		t.Fatal("task_update without a changed field must be rejected")
	}
}
