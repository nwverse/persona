package conflict

import (
	"fmt"
	"strings"
)

// FormatPairs says which tasks of one repository declared or touched the same files, for the tool result that planned
// them; labels names a task by its title.
func FormatPairs(conflicts []PairConflict, labels map[string]string) string {
	if len(conflicts) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nWrite-scope conflicts (same repository):")
	for _, c := range conflicts {
		labelA := c.TodoA
		if l := labels[c.TodoA]; l != "" {
			labelA = l
		}
		labelB := c.TodoB
		if l := labels[c.TodoB]; l != "" {
			labelB = l
		}
		var details []string
		if len(c.StaticOverlaps) > 0 {
			details = append(details, "static overlaps: "+strings.Join(c.StaticOverlaps, ", "))
		}
		if len(c.RuntimeFiles) > 0 {
			details = append(details, "runtime files: "+strings.Join(c.RuntimeFiles, ", "))
		}
		var guidance string
		switch c.Action {
		case ActionWarnOverridden:
			guidance = "static overlap explicitly allowed via force_parallel"
		default:
			if c.Layer == LayerRuntime || c.Layer == LayerBoth {
				guidance = "runtime file intersection detected; downgrade to serial execution/merge (force_parallel does not override runtime intersections)"
			} else {
				guidance = "recommend running serially or setting force_parallel=true if write scopes are actually disjoint"
			}
		}
		fmt.Fprintf(&b, "\n- %s <-> %s [repo=%s, layer=%s, action=%s] (%s): %s",
			labelA, labelB, c.RepoKey, c.Layer, c.Action, strings.Join(details, "; "), guidance)
	}
	return b.String()
}
