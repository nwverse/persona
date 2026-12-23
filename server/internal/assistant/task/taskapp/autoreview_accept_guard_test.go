package taskapp

import (
	"encoding/json"
	"testing"
)

func TestAutoReviewRefCurrent(t *testing.T) {
	raw := json.RawMessage(`{"id":"rv_a","state":"blocking","round":0}`)
	if !AutoReviewRefCurrent(raw, 1, 1, "rv_a", 0) {
		t.Fatal("matching run and rounds must be current")
	}
	for _, tc := range []struct {
		name                string
		raw                 json.RawMessage
		ledger, task, round int
		id                  string
	}{
		{"review id changed", raw, 1, 1, 0, "rv_b"},
		{"review round changed", raw, 1, 1, 1, "rv_a"},
		{"task round changed", raw, 1, 2, 0, "rv_a"},
		{"ledger round changed", raw, 2, 1, 0, "rv_a"},
		{"malformed json", json.RawMessage(`{`), 1, 1, 0, "rv_a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if AutoReviewRefCurrent(tc.raw, tc.ledger, tc.task, tc.id, tc.round) {
				t.Fatal("changed review reference must not be current")
			}
		})
	}
}
