package assistant

import (
	"context"
	"fmt"
	"time"

	dc "github.com/nwverse/persona/server/internal/assistant/dispatchcontrol"
)

// dispatchEvidence joins a validated session binding and one request. No
// launcher default, selected candidate or session label proves actual service.
func dispatchEvidence(a TodoAgent, todo, attempt, key string, when time.Time, want, got dc.Receipt, source string) (map[string]any, bool) {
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
	row["request_id"] = "r_" + dc.Digest(want.Request)
	if want.Request == got.Request && got.Model != "" && (source == "header" || source == "usage_event") {
		row["served_model"] = got.Model
		if got.Effort != "" {
			row["served_effort"] = got.Effort
		}
		row["evidence"], row["match"] = source, dc.Match(want, got)
	}
	return row, true
}

// Record the binding only after the normal membership write succeeded.
// Usage can be enabled independently of dispatch observation.
func (s *Service) recordDispatchBinding(ctx context.Context, t PlanTask, mid, sid string) {
	if t.run == nil {
		return
	}
	cfg := s.settings(ctx)
	if cfg.UsageTaskOutcomes == nil || !*cfg.UsageTaskOutcomes {
		return
	}
	todo, ok := s.todoNow(t.TodoID)
	if !ok {
		return
	}
	attempt := fmt.Sprintf("%d.%d", t.run.ReopenEpoch, t.run.RunEpoch)
	key := t.dispatchActionKey
	if key == "" {
		key = dc.Digest(t.TodoID, attempt, mid, sid)
	}
	want := dc.Receipt{Model: t.Model, Effort: t.Effort}
	if t.Dispatch != nil {
		want.Model, want.Effort = t.Dispatch.Model, t.Dispatch.Effort
	}
	for _, a := range todo.Agents {
		if a.MachineID != mid || a.SessionID != sid || a.ReleasedAt != nil {
			continue
		}
		if detail, ok := dispatchEvidence(a, t.TodoID, attempt, key, a.LinkedAt, want, dc.Receipt{}, "none"); ok {
			s.workEvent(mid, sid, "dispatch_binding", detail)
			return
		}
	}
}
