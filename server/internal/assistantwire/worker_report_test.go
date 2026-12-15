package assistantwire

import (
	"encoding/json"
	"testing"
)

func TestWorkerReportFieldsKeepLegacyJSON(t *testing.T) {
	for _, tc := range []struct {
		input   string
		kind    WorkerReportKind
		valid   bool
		urgency WorkerReportUrgency
		wire    string
	}{
		{`{"kind":"progress"}`, WorkerReportProgress, true, WorkerReportUrgencyDefault, "null"},
		{`{"kind":"question","urgent":false}`, WorkerReportQuestion, true, WorkerReportUrgencyLater, "false"},
		{`{"kind":"blocked","urgent":true}`, WorkerReportBlocked, true, WorkerReportUrgencyNow, "true"},
		{`{"kind":"done","urgent":null}`, WorkerReportDone, true, WorkerReportUrgencyDefault, "null"},
		{`{"kind":"future","urgent":null}`, WorkerReportUnknown, false, WorkerReportUrgencyDefault, "null"},
		{`{"kind":null}`, "", false, WorkerReportUrgencyDefault, "null"},
	} {
		var report WorkerReportFields
		if err := json.Unmarshal([]byte(tc.input), &report); err != nil {
			t.Fatalf("%s: %v", tc.input, err)
		}
		if report.Kind != tc.kind || report.Kind.Valid() != tc.valid || report.Urgent != tc.urgency {
			t.Fatalf("%s: kind=%q valid=%v urgent=%v", tc.input, report.Kind, report.Kind.Valid(), report.Urgent)
		}
		raw, err := json.Marshal(report.Urgent)
		if err != nil || string(raw) != tc.wire {
			t.Fatalf("%s: urgency JSON=%s err=%v, want %s", tc.input, raw, err, tc.wire)
		}
	}
	for _, raw := range []string{`{"kind":1}`, `{"kind":"question","urgent":"false"}`, `{"urgent":0}`} {
		var report WorkerReportFields
		if err := json.Unmarshal([]byte(raw), &report); err == nil {
			t.Fatalf("accepted invalid report %s", raw)
		}
	}
}
