package memoryapp

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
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
	return m.rankedRecall(query, FactCandidates)
}

// MainRecall looks beyond the automatic shortlist for corroborated direct
// evidence. The caller still checks live sources and gates the visible results.
func (m Merged) MainRecall(query string) []Entry {
	return m.rankedRecall(query, 64)
}

func (m Merged) rankedRecall(query string, window int) []Entry {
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
	lower := strings.ToLower(query)
	head := facts[:min(len(facts), window)]
	scores := make(map[string]int, len(head))
	for i, e := range head {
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
		// A single incidental word cannot promote a distant result.
		if window > FactCandidates && e.matchesRecallSubject(lower) {
			scores[e.ID()] += relevantTerms
		} else if i >= FactCandidates && scores[e.ID()] < relevantTerms {
			delete(scores, e.ID())
		}
	}
	slices.SortStableFunc(head, func(a, b Entry) int { return scores[b.ID()] - scores[a.ID()] })
	return append(facts, observations...)
}

// MainFactCandidates checks the visible shortlist only. Rank is relative, so
// a descriptive query needs at least one shared term or named subject. Keep
// semantic recall for terse topics and exact IDs already checked by RankedRecall.
func MainFactCandidates(query string, entries []Entry) []Entry {
	if len(entries) == 0 || recallNumber.MatchString(query) {
		return entries
	}
	terms := slices.DeleteFunc(sceneTerms(query), func(term string) bool { return memrecall.EntityStopwords[term] })
	if len(terms) < 2 {
		return entries
	}
	lower := strings.ToLower(query)
	match := func(term string) bool {
		_, ok := slices.BinarySearch(terms, term)
		return ok
	}
	return slices.DeleteFunc(entries, func(e Entry) bool {
		if scanTerms(e.evidenceText(), true, match) {
			return false
		}
		return !e.matchesRecallSubject(lower)
	})
}

func (e Entry) matchesRecallSubject(lower string) bool {
	// AutoFact admits only a single project for scoped records.
	if e.where != nil && len(e.where.Places) == 1 {
		if _, ok := memrecall.MatchEntityInQuery(lower, string(e.where.Places[0].ID)); ok {
			return true
		}
	}
	for _, subject := range e.subjects() {
		if _, ok := memrecall.MatchEntityInQuery(lower, subject); ok {
			return true
		}
	}
	return false
}

// ProjectWorkerCandidates keeps scoped facts and terse semantic lookups.
// For a descriptive task, global material needs independent topic evidence.
// Call only after project and source authorization.
func ProjectWorkerCandidates(query string, entries []Entry) []Entry {
	terms := sceneTerms(query)
	if len(terms) <= relevantTerms {
		return entries
	}
	lower := strings.ToLower(query)
	return slices.DeleteFunc(entries, func(e Entry) bool {
		match := termMatch{terms: terms, scene: true}
		return e.where == nil && !e.matchesRecallSubject(lower) && !scanTerms(sceneFiller.Replace(e.evidenceText()), true, match.hit)
	})
}
