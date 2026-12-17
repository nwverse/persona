package dispatchmatch

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	SimilarityMax             = 12
	SimilarityMaxTokens       = 1024
	SimilarityTimeout         = 18 * time.Second
	SimilarityLauncherTimeout = 50 * time.Second
)

type SimilarityCandidate struct {
	id         string
	subject    string
	background string
	rank       float64
}

type SimilarityJSONModel interface {
	JSON(ctx context.Context, system, user string, out any) error
}

type similarityNoThinkingModel interface {
	JSONMaxNoThinking(ctx context.Context, system, user string, maxTokens int, out any) error
}

type similarityChoice struct {
	Number int    `json:"number"`
	Text   string `json:"text"`
}

// NewSimilarityCandidate constructs an immutable similarity candidate for RankSimilarityCandidates
// and JudgeSimilarity.
func NewSimilarityCandidate(id, subject, background string) SimilarityCandidate {
	return SimilarityCandidate{id: id, subject: subject, background: background}
}

// SimilarityBudget returns the timeout for a dispatch similarity check: CLI launchers (model.run)
// get SimilarityLauncherTimeout so cold or warm CLI runs are not cut off at the API budget, while
// direct API connections and direct-API fallbacks keep SimilarityTimeout.
func SimilarityBudget(runLauncher string) time.Duration {
	if runLauncher != "" {
		return SimilarityLauncherTimeout
	}
	return SimilarityTimeout
}

// RankSimilarityCandidates filters and ranks candidates by inverse-frequency bigram overlap against
// proposed, returning at most SimilarityMax candidates in deterministic order.
func RankSimilarityCandidates(proposed string, items []SimilarityCandidate) []SimilarityCandidate {
	grams := make(map[string]struct{})
	for _, gram := range textfmt.Bigrams(proposed) {
		grams[gram] = struct{}{}
	}
	var candidates []SimilarityCandidate
	var sharedGrams [][]string
	var textSizes []int
	frequency := make(map[string]int)
	for _, item := range items {
		// Count distinct overlap so long repeated notes cannot dominate shorter task descriptions.
		seen := make(map[string]struct{})
		var shared []string
		for _, gram := range textfmt.Bigrams(item.subject + "\n" + item.background) {
			if _, counted := seen[gram]; counted {
				continue
			}
			seen[gram] = struct{}{}
			if _, present := grams[gram]; present {
				frequency[gram]++
				shared = append(shared, gram)
			}
		}
		if len(shared) >= 2 {
			candidates = append(candidates, item)
			sharedGrams = append(sharedGrams, shared)
			textSizes = append(textSizes, len(seen))
		}
	}
	// Terms found in many tasks are weak clues. The model still decides whether the work actually overlaps.
	for i := range candidates {
		for _, gram := range sharedGrams[i] {
			candidates[i].rank += 1 / float64(frequency[gram]+1)
		}
		candidates[i].rank /= math.Sqrt(float64(textSizes[i]))
	}
	slices.SortFunc(candidates, func(a, b SimilarityCandidate) int {
		return cmp.Or(cmp.Compare(b.rank, a.rank), cmp.Compare(a.id, b.id))
	})
	return candidates[:min(SimilarityMax, len(candidates))]
}

// JudgeSimilarity asks model whether proposed substantially overlaps any candidate and requires
// exact grounded quotes from both proposed and the candidate's subject before accepting a match.
func JudgeSimilarity(ctx context.Context, model SimilarityJSONModel, proposed string, candidates []SimilarityCandidate) (string, bool, error) {
	input := struct {
		Proposed   string             `json:"proposed"`
		Candidates []similarityChoice `json:"candidates"`
	}{Proposed: proposed}
	for i, candidate := range candidates {
		text := candidate.subject
		if candidate.background != "" {
			text += "\n" + candidate.background
		} else {
			text += "\n"
		}
		input.Candidates = append(input.Candidates, similarityChoice{Number: i + 1, Text: text})
	}
	raw, _ := json.Marshal(input)
	var result struct {
		Candidate        int    `json:"candidate"`
		ProposedEvidence string `json:"proposed_evidence"`
		ExistingEvidence string `json:"existing_evidence"`
	}
	var err error
	if nt, ok := model.(similarityNoThinkingModel); ok {
		err = nt.JSONMaxNoThinking(ctx, prompts.RenderDispatchReuse(), string(raw), SimilarityMaxTokens, &result)
	} else {
		err = model.JSON(ctx, prompts.RenderDispatchReuse(), string(raw), &result)
	}
	if err != nil {
		return "", false, err
	}
	if result.Candidate < 1 || result.Candidate > len(candidates) {
		return "", false, nil
	}
	candidate := candidates[result.Candidate-1]
	// Notes can explain a task, but a checklist reference does not establish its scope.
	subject := candidate.subject
	if subject == "" {
		subject = candidate.background
	}
	for _, pair := range [][2]string{{proposed, result.ProposedEvidence}, {subject, result.ExistingEvidence}} {
		quote := strings.TrimSpace(pair[1])
		if utf8.RuneCountInString(quote) < 4 || !strings.Contains(pair[0], quote) {
			return "", false, nil
		}
	}
	return candidate.id, true, nil
}
