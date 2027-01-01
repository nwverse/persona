package toolcaps

import "testing"

// CapsForTest constructs a declaration for an isolated counterexample. It exists only in test builds.
func CapsForTest(round RoundAccess, knowledge Knowledge, question QuestionClass) Caps {
	return Caps{roundAccess: round, knowledge: knowledge, question: question}
}

// RegisterForTest adds a synthetic built-in name for one test and removes it during cleanup. It exists only in test
// builds; production code and peers cannot populate the authoritative table.
func RegisterForTest(t *testing.T, name string, caps Caps) {
	t.Helper()
	if _, exists := builtin[name]; exists {
		t.Fatalf("synthetic tool %q already declared", name)
	}
	builtin[name] = caps
	t.Cleanup(func() { delete(builtin, name) })
}

// UnregisterForTest removes a declaration early for a negative control.
func UnregisterForTest(name string) { delete(builtin, name) }
