package assistantwire

import (
	"encoding/json"
	"testing"
)

func TestReadonlyStopDetailsDecode(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want ReadonlyStopDetails
	}{
		{"known", `{"readonly_tool":"Bash","readonly_reason":"deny_protected_path","report_id":"receipt"}`,
			ReadonlyStopDetails{Tool: ReadonlyStopToolBash, Reason: ReadonlyStopReasonProtectedPath}},
		{"future", `{"readonly_tool":"other tool","readonly_reason":"other reason","report_id":"receipt"}`,
			ReadonlyStopDetails{Tool: ReadonlyStopToolUnknown, Reason: ReadonlyStopReasonUnknown}},
		{"null and legacy empty", `{"readonly_tool":null,"readonly_reason":"","report_id":"receipt"}`,
			ReadonlyStopDetails{Tool: ReadonlyStopToolUnknown, Reason: ReadonlyStopReasonUnknown}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var report struct {
				ReadonlyStopDetails
				ReportID string `json:"report_id"`
			}
			if err := json.Unmarshal([]byte(tc.raw), &report); err != nil {
				t.Fatal(err)
			}
			if report.ReadonlyStopDetails != tc.want || report.ReportID != "receipt" {
				t.Fatalf("decoded %+v, want details %+v and intact receipt", report, tc.want)
			}
			if !report.Tool.Valid() || !report.Reason.Valid() {
				t.Fatal("decoded values must belong to the closed sets")
			}
		})
	}
	if ReadonlyStopTool("unlisted").Valid() || ReadonlyStopReason("unlisted").Valid() {
		t.Fatal("unlisted wire values must be invalid before decoding")
	}
}
