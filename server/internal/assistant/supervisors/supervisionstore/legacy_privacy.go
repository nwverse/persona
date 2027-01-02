package supervisionstore

import (
	"encoding/json"

	"github.com/nwverse/persona/sdk/go/wire"
)

// RedactLegacyGroups removes private work from every legacy display home before
// the conversation groups can be folded into the secretary projection. Raw fields
// preserve the existing group/task contract, including fields outside the SDK view.
func RedactLegacyGroups[G any](groups []G, hiddenTasks map[string]bool, hiddenSession func(string) bool, userCheck func(string) bool) ([]G, error) {
	if len(groups) == 0 {
		return groups, nil
	}
	raw, err := json.Marshal(groups)
	if err != nil {
		return nil, err
	}
	var rows []map[string]json.RawMessage
	if err = json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	kept := make([]map[string]json.RawMessage, 0, len(rows))
	for _, row := range rows {
		var id string
		if err = json.Unmarshal(row["id"], &id); err != nil {
			return nil, err
		}
		if hiddenSession(id) {
			continue
		}
		var tasks []json.RawMessage
		if err = json.Unmarshal(row["tasks"], &tasks); err != nil {
			return nil, err
		}
		visible := make([]json.RawMessage, 0, len(tasks))
		counts, activity := wire.SupervisorProjectionCounts{}, legacyActivity{}
		for _, task := range tasks {
			var view struct {
				ID     string            `json:"id"`
				State  string            `json:"state"`
				Agents []json.RawMessage `json:"agents"`
			}
			if err = json.Unmarshal(task, &view); err != nil {
				return nil, err
			}
			if hiddenTasks[view.ID] {
				continue
			}
			agents, changed, agentActivity, err := redactLegacyAgents(view.Agents, hiddenSession)
			if err != nil {
				return nil, err
			}
			if changed {
				var fields map[string]json.RawMessage
				if err = json.Unmarshal(task, &fields); err != nil {
					return nil, err
				}
				fields["agents"], err = json.Marshal(agents)
				if err != nil {
					return nil, err
				}
				task, err = json.Marshal(fields)
				if err != nil {
					return nil, err
				}
			}
			AddTreeCount(&counts, view.State)
			if view.State == "review" && userCheck(view.ID) {
				counts.UserCheck++
			}
			activity.include(agentActivity)
			visible = append(visible, task)
		}
		row["tasks"], err = json.Marshal(visible)
		if err != nil {
			return nil, err
		}
		if rawDeferred, ok := row["deferred_tasks"]; ok {
			var deferred []json.RawMessage
			if err = json.Unmarshal(rawDeferred, &deferred); err != nil {
				return nil, err
			}
			shown := make([]json.RawMessage, 0, len(deferred))
			for _, task := range deferred {
				var view struct {
					ID string `json:"id"`
				}
				if err = json.Unmarshal(task, &view); err != nil {
					return nil, err
				}
				if hiddenTasks[view.ID] {
					continue
				}
				shown = append(shown, task)
			}
			counts.CanWait = len(shown)
			if len(shown) == 0 {
				delete(row, "deferred_tasks")
			} else {
				row["deferred_tasks"], err = json.Marshal(shown)
				if err != nil {
					return nil, err
				}
			}
		}
		row["counts"], err = json.Marshal(counts)
		if err != nil {
			return nil, err
		}
		if rawSessions, ok := row["sessions"]; ok {
			var sessions []json.RawMessage
			if err = json.Unmarshal(rawSessions, &sessions); err != nil {
				return nil, err
			}
			shown := make([]json.RawMessage, 0, len(sessions))
			for _, session := range sessions {
				var view legacySessionView
				if err = json.Unmarshal(session, &view); err != nil {
					return nil, err
				}
				if !hiddenSession(view.SessionID) {
					shown = append(shown, session)
					activity.include(view.activity())
				}
			}
			if len(shown) == 0 {
				delete(row, "sessions")
			} else {
				row["sessions"], err = json.Marshal(shown)
				if err != nil {
					return nil, err
				}
			}
		}
		row["running"], err = json.Marshal(activity.running)
		if err != nil {
			return nil, err
		}
		row["executing"], err = json.Marshal(activity.executing)
		if err != nil {
			return nil, err
		}
		kept = append(kept, row)
	}
	raw, err = json.Marshal(kept)
	if err != nil {
		return nil, err
	}
	var out []G
	err = json.Unmarshal(raw, &out)
	return out, err
}

type legacySessionView struct {
	SessionID         string `json:"session_id"`
	State             string `json:"state"`
	BackgroundWaiting bool   `json:"background_waiting"`
}

type legacyActivity struct {
	running, executing bool
}

func (a *legacyActivity) include(b legacyActivity) {
	a.running = a.running || b.running
	a.executing = a.executing || b.executing
}

func (v legacySessionView) activity() legacyActivity {
	running := v.State == "working"
	return legacyActivity{running: running, executing: running && !v.BackgroundWaiting}
}

// redactLegacyAgents inspects only the fields needed for visibility and activity.
// Keep the raw row unless a descendant is removed, and then replace only children.
func redactLegacyAgents(agents []json.RawMessage, hidden func(string) bool) (rows []json.RawMessage, changed bool, activity legacyActivity, err error) {
	rows = make([]json.RawMessage, 0, len(agents))
	for _, agent := range agents {
		var view struct {
			legacySessionView
			Children []json.RawMessage `json:"children"`
		}
		if err := json.Unmarshal(agent, &view); err != nil {
			return nil, false, legacyActivity{}, err
		}
		if hidden(view.SessionID) {
			changed = true
			continue
		}
		children, nested, childActivity, err := redactLegacyAgents(view.Children, hidden)
		if err != nil {
			return nil, false, legacyActivity{}, err
		}
		if nested {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(agent, &fields); err != nil {
				return nil, false, legacyActivity{}, err
			}
			if len(children) == 0 {
				delete(fields, "children")
			} else {
				fields["children"], err = json.Marshal(children)
				if err != nil {
					return nil, false, legacyActivity{}, err
				}
			}
			agent, err = json.Marshal(fields)
			if err != nil {
				return nil, false, legacyActivity{}, err
			}
			changed = true
		}
		activity.include(view.activity())
		activity.include(childActivity)
		rows = append(rows, agent)
	}
	return rows, changed, activity, nil
}
