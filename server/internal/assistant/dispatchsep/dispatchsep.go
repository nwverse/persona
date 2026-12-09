// Package dispatchsep is the one coverage rule for declarations that explain why new dispatch is separate from
// matching existing to-dos. task_plan, agent_start and their Start rechecks all use it: every candidate that blocks
// the new task must be named exactly once with a nonempty reason, and the caller's reasons are then kept on the new
// task's brief. An unmentioned candidate or an empty reason is missing coverage, not a generic duplicate.
//
// The declarations travel as a map from the existing to-do id to its trimmed reason. This package never decides
// whether two tasks are similar and never judges the prose: matching identifies the candidates, while a covered
// declaration is the authorized caller's explicit choice to start separate work.
//
//persona:layer library
package dispatchsep

import "strings"

// Covered reports whether reasons contains a nonempty declaration for todoID.
func Covered(todoID string, reasons map[string]string) bool {
	return strings.TrimSpace(reasons[strings.TrimSpace(todoID)]) != ""
}

// Missing returns, in candidate order, the ids with no nonempty declaration. Duplicate candidate ids are reported
// once. Empty candidate ids are ignored; matchers only pass real to-do ids.
func Missing(candidateIDs []string, reasons map[string]string) []string {
	seen := make(map[string]bool, len(candidateIDs))
	var missing []string
	for _, id := range candidateIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if !Covered(id, reasons) {
			missing = append(missing, id)
		}
	}
	return missing
}

// NeedsReason names every uncovered to-do in one actionable sentence for a tool error. It returns "" when every id
// is covered.
func NeedsReason(missing []string) string {
	if len(missing) == 0 {
		return ""
	}
	return "distinct_from needs a nonempty reason for todo_id(s) " + strings.Join(missing, ", ") + "."
}
