package memoryapp

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Ticket numbers are identifiers, not fuzzy terms. Compare complete digit runs
// so neither a truncated prefix nor a different last digit can match.
var recallNumber = lazyre.New(`[0-9]{5,}`)

func (e Entry) evidenceText() string {
	// Source coordinates are structured fields, never part of the searched text:
	// an internal ref prefix polluted term scoring and leaked ids into prompts.
	return e.record.Text
}

// inferredMarker marks a synthesized observation for the model without naming
// its internal source coordinates. It is model-facing data, not user UI copy.
const inferredMarker = "[Inferred summary, not a verbatim quote] "

// PromptText is the entry text as it reaches a model prompt. Inferred records
// carry a short content-kind marker; SourceRefs remain available structurally
// for authorization and the UI, never embedded in the text.
func (e Entry) PromptText(lang string) string {
	text := e.Guarded(lang)
	if e.record.Observation {
		text = inferredMarker + text
	}
	return text
}

// RankedRecall keeps semantic-only hits. Prefer direct evidence, then refine
// just the first two groups of three using distinct query terms. Preserve the
// provider order on ties and leave the long tail in semantic order.
func (m Merged) RankedRecall(query string) []Entry {
	return m.rankedRecall(query, FactCandidates)
}

// Undated facts retain provider order against each other.
func compareFactScore(scores map[string]int, a, b Entry) int {
	if diff := scores[b.ID()] - scores[a.ID()]; diff != 0 {
		return diff
	}
	left, _ := time.Parse(time.RFC3339Nano, a.record.UpdatedAt)
	right, _ := time.Parse(time.RFC3339Nano, b.record.UpdatedAt)
	return right.Compare(left)
}

func (m Merged) rankedRecall(query string, window int) []Entry {
	ids := recallNumber.FindAllString(query, -1)
	var facts, observations []Entry
	for _, e := range m.entries {
		if len(ids) > 0 && !matchesRecallNumber(ids, e.evidenceText()) {
			continue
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
	slices.SortStableFunc(head, func(a, b Entry) int { return compareFactScore(scores, a, b) })
	return append(facts, observations...)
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

// Operational verbs and scope labels describe many unrelated assignments.
// i18n-ignore: query vocabulary, not UI copy.
var taskFiller = lazyre.New(`(?i)工作|项目|卡片|页面|评审|验收|核对|检查|共享|决定|其他|上次|任务|确认|发布|\b(?:cards?|pages?|review|verify|project|acceptance|release|task|check)\b`)

// ProjectWorkerCandidates filters only authorized entries. A project name
// identifies a partition, not the topic of every fact in that partition.
func ProjectWorkerCandidates(query string, entries []Entry) []Entry {
	topic := taskFiller.ReplaceAllString(query, " ")
	terms := slices.DeleteFunc(sceneTerms(topic), func(t string) bool { return memrecall.EntityStopwords[t] })
	if len(terms) == 0 {
		return entries
	}
	lower := strings.ToLower(topic)
	short := len(sceneTerms(query)) <= relevantTerms
	return slices.DeleteFunc(entries, func(e Entry) bool {
		if e.where == nil && short {
			return false
		}
		var scope []string
		if e.where != nil && len(e.where.Places) == 1 {
			slug := strings.ToLower(string(e.where.Places[0].ID))
			scope = append(strings.FieldsFunc(slug, func(r rune) bool { return r == '-' || r == '_' }), slug)
		}
		for _, subject := range e.subjects() {
			if slices.Contains(scope, strings.ToLower(subject)) {
				continue
			}
			if _, ok := memrecall.MatchEntityInQuery(lower, subject); ok {
				return false
			}
		}
		text := sceneFiller.Replace(e.evidenceText())
		if e.where != nil {
			return !scanTerms(text, true, func(term string) bool {
				_, ok := slices.BinarySearch(terms, term)
				return ok && !slices.Contains(scope, strings.ToLower(term))
			})
		}
		match := termMatch{terms: terms, scene: true}
		return !scanTerms(text, true, match.hit)
	})
}

// RankedWorkerFacts applies the recall window after authorization and relevance filtering.
func RankedWorkerFacts(query string, entries []Entry) []Entry {
	return (Merged{entries: entries}).rankedRecall(taskFiller.ReplaceAllString(query, " "), len(entries))
}

// HasFactAnchor checks for a non-filler term in an already corroborated turn.
func HasFactAnchor(query string) bool { return len(sceneTerms(query)) > 0 }

// HasFactSubject rules out filler and one incidental keyword.
func HasFactSubject(query string) bool { return len(sceneTerms(query)) >= relevantTerms }

// LocalFacts preserves search order. Only complete identifiers can
// supplement a completed engine read, including an empty result.
func LocalFacts(query string, local []Entry, completed bool) []Entry {
	ids := recallNumber.FindAllString(query, -1)
	if !completed && len(ids) == 0 {
		return local
	}
	return slices.DeleteFunc(local, func(e Entry) bool { return !matchesRecallNumber(ids, e.evidenceText()) })
}

func matchesRecallNumber(ids []string, text string) bool {
	if len(ids) == 0 {
		return false
	}
	found := recallNumber.FindAllString(text, -1)
	return slices.ContainsFunc(ids, func(id string) bool { return slices.Contains(found, id) })
}

// OrderMainFacts puts the engine's accepted results in its own order. Shared words
// neither drop nor reorder them. One visible place stays open for a selected
// local record: an exact number or a fallback when the engine fails.
func OrderMainFacts(engine, local []Entry) []Entry {
	seen := map[string]bool{}
	fresh := func(e Entry) bool {
		key := factKey(e)
		repeated := seen[key]
		seen[key] = true
		return !repeated
	}
	var out, records []Entry
	for _, e := range engine {
		if fresh(e) {
			out = append(out, e)
		}
	}
	for _, e := range local {
		if fresh(e) {
			records = append(records, e)
		}
	}
	if len(out) >= FactCount && len(records) > 0 {
		out = slices.Insert(out, FactCount-1, records[0])
		records = records[1:]
	}
	out = append(out, records...)
	return out[:min(len(out), FactCandidates)]
}

func factKey(e Entry) string {
	return strings.TrimRight(strings.ToLower(strings.Join(strings.Fields(e.evidenceText()), " ")), ".!?。！？") // i18n-ignore: sentence punctuation cutset, not copy
}
