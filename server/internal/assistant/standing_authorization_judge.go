package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type standingCardAssessment struct {
	WithinTask bool              `json:"within_task"`
	Complete   bool              `json:"complete"`
	Proceed    bool              `json:"proceed"`
	Actions    []string          `json:"actions"`
	Answers    map[string]string `json:"answers"`
	Reason     string            `json:"reason"`
}

func standingCardText(ix proto.Interaction) string { return cardpolicy.StandingCardText(ix) }

func assessStandingWith(ctx context.Context, m jsonModel, ix proto.Interaction, task string, directory ...string) (standingCardAssessment, error) {
	if !standingCardCandidate(ix) {
		return standingCardAssessment{}, nil
	}
	cwd := ""
	if len(directory) > 0 {
		cwd = strings.Join(directory, ", ")
	}
	var out struct {
		WithinTask bool                       `json:"within_task"`
		Complete   bool                       `json:"complete"`
		Proceed    bool                       `json:"proceed"`
		Actions    []string                   `json:"actions"`
		Answers    map[string]json.RawMessage `json:"answers"`
		Reason     string                     `json:"reason"`
	}
	if err := m.JSON(ctx, prompts.RenderStandingActions(), prompts.RenderStandingActionsInput(prompts.StandingActionsInput{Task: task, Card: standingCardText(ix), Directory: cwd}), &out); err != nil {
		return standingCardAssessment{}, err
	}
	a := standingCardAssessment{WithinTask: out.WithinTask, Complete: out.Complete, Proceed: out.Proceed, Actions: out.Actions, Reason: out.Reason}
	if !a.WithinTask || !a.Complete || !a.Proceed {
		return a, nil
	}
	if strings.TrimSpace(a.Reason) == "" || len(a.Actions) == 0 {
		return standingCardAssessment{}, errors.New("incomplete standing action classification")
	}
	for _, action := range a.Actions {
		if !cardpolicy.StandingKnownAction(action) {
			return standingCardAssessment{}, errors.New("unknown standing action classification")
		}
	}
	if ix.Kind == proto.IxQuestion {
		hasOptions := true
		for _, q := range ix.Questions {
			if len(q.Options) == 0 {
				hasOptions = false
			}
		}
		if hasOptions {
			raw, _ := json.Marshal(out.Answers)
			answers, err := interactionAnswers(ix, raw)
			if err != nil {
				return standingCardAssessment{}, err
			}
			a.Answers = answers
		} else {
			a.Answers = map[string]string{}
			for _, q := range ix.Questions {
				var answer string
				if json.Unmarshal(out.Answers[q.Question], &answer) != nil || strings.TrimSpace(answer) == "" {
					return standingCardAssessment{}, errors.New("missing standing question answer")
				}
				if len(q.Options) > 0 && checkOptions(q, answer) != nil {
					return standingCardAssessment{}, errors.New("invalid standing question answer")
				}
				a.Answers[q.Question] = answer
			}
		}
		for _, q := range ix.Questions {
			answer := a.Answers[q.Question]
			for _, picked := range strings.Split(answer, ", ") {
				if cardpolicy.StandingNegativeAnswer(picked) {
					return standingCardAssessment{}, errors.New("standing answer holds off the action")
				}
				for _, option := range q.Options {
					if option.Label == picked && option.Action != "" {
						return standingCardAssessment{}, errors.New("selected answer has a runtime action")
					}
				}
			}
		}
	}
	for _, action := range cardpolicy.StandingSensitiveActions(standingCardText(ix)) {
		if !slices.Contains(a.Actions, action) {
			a.Actions = append(a.Actions, action)
		}
	}
	return a, nil
}

func standingAssessmentAllowed(grant StandingAuthorization, a standingCardAssessment, ix proto.Interaction) bool {
	return a.WithinTask && a.Complete && a.Proceed && cardpolicy.StandingActionsAllowed(grant.Actions, grant.Reversible, a.Actions, ix)
}

func (s *Service) assessStandingInteraction(ctx context.Context, ix proto.Interaction, task string, directory ...string) (standingCardAssessment, error) {
	if action, _, question, ok := standingInteractionAction(ix); ok {
		answers := map[string]string{question: ""}
		if ix.Kind == proto.IxQuestion && len(ix.Questions[0].Options) > 0 {
			picked := ""
			for _, option := range ix.Questions[0].Options {
				if !cardpolicy.StandingNegativeAnswer(option.Label) {
					if picked != "" {
						return standingCardAssessment{}, errors.New("ambiguous confirmation options")
					}
					picked = option.Label
				}
			}
			if picked == "" {
				return standingCardAssessment{}, errors.New("no affirmative confirmation option")
			}
			answers[question] = picked
		}
		return standingCardAssessment{WithinTask: true, Complete: true, Proceed: true, Actions: []string{action}, Answers: answers, Reason: "Plain action confirmation"}, nil
	}
	m := s.standingJudgeModel
	if m == nil {
		m = s.models().PurposeModel("agent.delegate")
	}
	return assessStandingWith(ctx, m, ix, task, directory...)
}
