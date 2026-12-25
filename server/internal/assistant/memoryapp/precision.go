package memoryapp

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// Ticket numbers are identifiers, not fuzzy terms. Compare complete digit runs
// so neither a truncated prefix nor a different last digit can match.
var recallNumber = lazyre.New(`[0-9]{5,}`)

func (e Entry) evidenceText() string {
	if e.record.Observation {
		return strings.TrimPrefix(e.record.Text, inferencePrefix(e.record.SourceRefs))
	}
	return e.record.Text
}

func inferencePrefix(refs []string) string {
	return "[Inference from " + strings.Join(refs, ", ") + "] "
}

// RankedRecall keeps semantic-only hits. Prefer direct evidence, then refine
// just the first two groups of three using distinct query terms. Preserve the
// provider order on ties and leave the long tail in semantic order.
func (m Merged) RankedRecall(query string) []Entry {
	ids := recallNumber.FindAllString(query, -1)
	var facts, observations []Entry
	for _, e := range m.entries {
		if len(ids) > 0 {
			found := recallNumber.FindAllString(e.evidenceText(), -1)
			if !slices.ContainsFunc(ids, func(id string) bool { return slices.Contains(found, id) }) {
				continue
			}
		}
		if e.record.Observation {
			observations = append(observations, e)
		} else {
			facts = append(facts, e)
		}
	}
	terms := sceneTerms(query)
	head := facts[:min(len(facts), 6)]
	scores := make(map[string]int, len(head))
	for _, e := range head {
		// Standing instructions are not direct answers.
		if e.IsStanding() {
			continue
		}
		seen := map[string]bool{}
		scanTerms(e.evidenceText(), true, func(term string) bool {
			if _, ok := slices.BinarySearch(terms, term); ok && !seen[term] {
				seen[term] = true
				scores[e.ID()]++
			}
			return false
		})
	}
	slices.SortStableFunc(head, func(a, b Entry) int { return scores[b.ID()] - scores[a.ID()] })
	return append(facts, observations...)
}
