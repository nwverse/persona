package dispatchmatch

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

type cannedSimilarityModel struct {
	answer string
	err    error
}

func (m *cannedSimilarityModel) JSON(_ context.Context, _, _ string, out any) error {
	if m.err != nil {
		return m.err
	}
	return json.Unmarshal([]byte(m.answer), out)
}

type noThinkingSimilarityModel struct {
	answer     string
	noThinking bool
	maxTokens  int
}

func (m *noThinkingSimilarityModel) JSON(_ context.Context, _, _ string, out any) error {
	return json.Unmarshal([]byte(m.answer), out)
}

func (m *noThinkingSimilarityModel) JSONMaxNoThinking(_ context.Context, _, _ string, maxTokens int, out any) error {
	m.noThinking = true
	m.maxTokens = maxTokens
	return json.Unmarshal([]byte(m.answer), out)
}

func TestSimilarityBudget(t *testing.T) {
	if got := SimilarityBudget(""); got != SimilarityTimeout {
		t.Fatalf("direct API budget = %s, want %s", got, SimilarityTimeout)
	}
	for _, launcher := range []string{"agy", "claude", "codex"} {
		if got := SimilarityBudget(launcher); got != SimilarityLauncherTimeout {
			t.Fatalf("launcher %q budget = %s, want %s", launcher, got, SimilarityLauncherTimeout)
		}
	}
}

func TestJudgeSimilarityRequiresGroundedEvidence(t *testing.T) {
	const grounded = `{"candidate":1,"proposed_evidence":"landscape login crash","existing_evidence":"landscape crash on login"}`
	candidates := []SimilarityCandidate{NewSimilarityCandidate("first", "Fix the landscape crash on login", "")}
	for _, tt := range []struct {
		name, answer string
		matched      bool
	}{
		{"grounded", grounded, true},
		{"weak", `{"candidate":0}`, false},
		{"out of range", `{"candidate":2,"proposed_evidence":"landscape login crash","existing_evidence":"landscape crash on login"}`, false},
		{"invented", `{"candidate":1,"proposed_evidence":"unrelated work","existing_evidence":"landscape crash on login"}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id, found, err := JudgeSimilarity(t.Context(), &cannedSimilarityModel{answer: tt.answer},
				"Reproduce the landscape login crash", candidates)
			if err != nil || found != tt.matched || found && id != "first" {
				t.Fatalf("got %q, found=%t, err=%v", id, found, err)
			}
		})
	}
	wantErr := errors.New("deadline exceeded")
	if _, found, err := JudgeSimilarity(t.Context(), &cannedSimilarityModel{err: wantErr}, "Reproduce the landscape login crash", candidates); !errors.Is(err, wantErr) || found {
		t.Fatalf("error propagation: found=%v err=%v, want false %v", found, err, wantErr)
	}
}

func TestJudgeSimilarityPrefersNoThinking(t *testing.T) {
	model := &noThinkingSimilarityModel{
		answer: `{"candidate":1,"proposed_evidence":"landscape login crash","existing_evidence":"landscape crash on login"}`,
	}
	id, found, err := JudgeSimilarity(t.Context(), model, "Reproduce the landscape login crash",
		[]SimilarityCandidate{NewSimilarityCandidate("first", "Fix the landscape crash on login", "")})
	if err != nil || !found || id != "first" {
		t.Fatalf("got %q found=%v err=%v", id, found, err)
	}
	if !model.noThinking || model.maxTokens != SimilarityMaxTokens {
		t.Fatalf("noThinking=%v maxTokens=%d, want true %d", model.noThinking, model.maxTokens, SimilarityMaxTokens)
	}
}
