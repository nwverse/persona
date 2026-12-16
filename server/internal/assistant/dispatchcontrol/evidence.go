package dispatchcontrol

import (
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// dispatchEvidence joins a validated session binding and one request. No
// launcher default, selected candidate or session label proves actual service.
func Evidence(a db.TodoAgentRow, todo, attempt, key string, when time.Time, want, got Receipt, source string) (map[string]any, bool) {
	if todo == "" || attempt == "" || key == "" || a.SessionID == "" || a.MachineID == "" || a.StartError != "" || a.DismissedAt != nil || a.LinkedAt.IsZero() || when.Before(a.LinkedAt) || a.ReleasedAt != nil && !when.Before(*a.ReleasedAt) {
		return nil, false
	}
	row := map[string]any{"todo_id": todo, "attempt_id": attempt, "action_key": key, "machine_id": a.MachineID, "session_id": a.SessionID, "started_at": a.LinkedAt.UTC().Format(time.RFC3339Nano), "ended_at": nil, "request_id": nil, "requested_model": nil, "requested_effort": nil, "served_model": nil, "served_effort": nil, "evidence": "none", "match": "unknown"}
	if a.ReleasedAt != nil {
		row["ended_at"] = a.ReleasedAt.UTC().Format(time.RFC3339Nano)
	}
	if want.Model != "" {
		row["requested_model"] = want.Model
	}
	if want.Effort != "" {
		row["requested_effort"] = want.Effort
	}
	if want.Request == "" {
		return row, true
	}
	row["request_id"] = "r_" + Digest(want.Request)
	if want.Request == got.Request && got.Model != "" && (source == "header" || source == "usage_event") {
		row["served_model"] = got.Model
		if got.Effort != "" {
			row["served_effort"] = got.Effort
		}
		row["evidence"], row["match"] = source, Match(want, got)
	}
	return row, true
}
