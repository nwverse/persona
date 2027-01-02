package startflow

import (
	"encoding/json"
	"testing"
)

func TestClearContentTaintExact(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"exact true", `{"session_id":"s","clear_content_taint":true}`, true},
		{"exact false", `{"session_id":"s","clear_content_taint":false}`, false},
		{"uppercase spoof", `{"session_id":"s","CLEAR_CONTENT_TAINT":true}`, false},
		{"mixed case spoof", `{"session_id":"s","Clear_Content_Taint":true}`, false},
		{"duplicate key spoof", `{"clear_content_taint":true,"CLEAR_CONTENT_TAINT":true}`, false},
		{"duplicate exact key", `{"clear_content_taint":true,"clear_content_taint":true}`, false},
		{"nested does not count", `{"nested":{"clear_content_taint":true}}`, false},
		{"empty", ``, false},
		{"malformed", `{`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClearContentTaintExact(json.RawMessage(tc.raw)); got != tc.want {
				t.Fatalf("ClearContentTaintExact(%s) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}
