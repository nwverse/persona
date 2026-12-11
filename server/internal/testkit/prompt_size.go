package testkit

import (
	"sort"
	"strings"
)

// PromptSizeChange is one baseline entry that grew, with its old and new size in bytes.
type PromptSizeChange struct {
	Key      string
	From, To int
}

// PromptSizeVerdict is whether the baseline may be rewritten for the measured sizes, with the entries that grew
// and the two totals the decision was made on.
type PromptSizeVerdict struct {
	Accept                      bool
	Raised                      []PromptSizeChange
	BaselineTotal, CurrentTotal int
}

// DecidePromptSizeUpdate reports whether the baseline may be rewritten for the measured sizes: yes when the total
// does not grow, so text can move between entries (one rises while others fall by more, as when a rule leaves the
// supervision events for the shared instructions), no when the total grows. The totals are the sums over the whole
// maps less the fixed prefixes (sums of the other entries), so a new entry counts against the baseline and a removed
// one stops counting. A fixed prefix that grows is refused whatever the total: it only goes down.
func DecidePromptSizeUpdate(baseline, current map[string]int) PromptSizeVerdict {
	verdict := PromptSizeVerdict{Accept: true}
	for key, size := range baseline {
		if !strings.HasPrefix(key, "fixed_prefix.") {
			verdict.BaselineTotal += size
		}
	}
	for key, size := range current {
		if !strings.HasPrefix(key, "fixed_prefix.") {
			verdict.CurrentTotal += size
		}
	}
	for key, from := range baseline {
		if to, ok := current[key]; ok && to > from {
			verdict.Raised = append(verdict.Raised, PromptSizeChange{Key: key, From: from, To: to})
			if strings.HasPrefix(key, "fixed_prefix.") {
				verdict.Accept = false
			}
		}
	}
	sort.Slice(verdict.Raised, func(i, j int) bool { return verdict.Raised[i].Key < verdict.Raised[j].Key })
	verdict.Accept = verdict.Accept && verdict.CurrentTotal <= verdict.BaselineTotal
	return verdict
}
