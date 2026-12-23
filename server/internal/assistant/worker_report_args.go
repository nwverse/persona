package assistant

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type workerReportArgs struct {
	assistantwire.WorkerReportBase
	ReportID   string                 `json:"report_id"`
	ReportTask string                 `json:"report_todo_id"`
	ReportedAt reportTime             `json:"reported_at"`
	Criteria   []criterionReport      `json:"criteria"`
	Handoff    *taskHandoffReceipt    `json:"handoff_receipt"`
	Findings   *[]json.RawMessage     `json:"findings"`
	Watch      *agentParkWatchRequest `json:"watch"`
}

// reportTime accepts an empty string only at worker-report admission.
type reportTime struct{ time.Time }

func (t *reportTime) UnmarshalJSON(raw []byte) error {
	if string(raw) == `""` {
		*t = reportTime{}
		return nil
	}
	return t.Time.UnmarshalJSON(raw)
}

func decodeWorkerReport(raw json.RawMessage) (workerReportArgs, error) {
	var a workerReportArgs
	// Shadow only the wait deadline; keep the shared TaskWaitState wire codec strict.
	input := struct {
		*workerReportArgs
		Wait *struct {
			assistantwire.TaskWaitState
			Until reportTime `json:"until"`
		} `json:"wait_state"`
	}{workerReportArgs: &a}
	if err := json.Unmarshal(raw, &input); err != nil {
		return a, err
	}
	if a.Phase != nil && *a.Phase == "" {
		a.Phase = nil
	}
	var padded bool
	if w := input.Wait; w != nil {
		w.TaskWaitState.Until = w.Until.Time
		if (a.Phase == nil || *a.Phase != assistantwire.TaskPhaseWaiting) &&
			(w.WaitingOn == "" || w.WaitingOn.Valid()) && (w.Target.Kind == "" || w.Target.Kind.Valid()) &&
			strings.TrimSpace(w.Reason) == "" && strings.TrimSpace(w.Target.Ref) == "" && strings.TrimSpace(w.Target.Summary) == "" {
			padded = true
		} else {
			a.Wait = &w.TaskWaitState
		}
	}
	if h := a.Handoff; h != nil && *h == (taskHandoffReceipt{}) {
		a.Handoff, padded = nil, true
	}
	if w := a.Watch; w != nil && isWorkerWatchPlaceholder(*w) {
		a.Watch, padded = nil, true
	}
	// A standalone empty quiet_until explicitly clears a previously declared window.
	if padded && a.QuietUntil != nil && *a.QuietUntil == "" {
		a.QuietUntil = nil
	}
	return a, nil
}

func isWorkerWatchPlaceholder(w agentParkWatchRequest) bool {
	c := w.Condition
	if c.Machine != "" || c.Command != "" || w.Target != "" || w.Wake != "" ||
		c.Match != "" || len(c.MatchAny) != 0 || c.MatchRegex != "" || c.Risk != "" ||
		c.ExitCode != 0 || c.MaxWaitS != 0 || c.StallAfterS != 0 ||
		(c.Trigger != "" && c.Trigger != "changed" && c.Trigger != "exit_code") ||
		(c.Interval != 0 && c.Interval != 60 && c.Interval != 300) || (c.Timeout != 0 && c.Timeout != 5 && c.Timeout != 30) {
		return false
	}
	if w.Until == "" {
		return true
	}
	// A well-formed timestamp alone does not identify an observation.
	_, err := time.Parse(time.RFC3339, w.Until)
	return err == nil
}
