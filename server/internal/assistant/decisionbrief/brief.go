// Package decisionbrief enforces and presents the context an owner decision card must carry:
// the owner's earlier position, what changed since it, and the recommendation. Internal
// supervisor decisions and personal action cards are exempt.
//
//persona:layer library
package decisionbrief

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const maxDisplayRunes = 1000

// AskUserRequired reports whether an ask_user call asks the owner to decide rather than the
// internal supervisor or the owner performing a personal action themselves.
func AskUserRequired(decisionScope, ownerAction string) bool {
	return decisionScope != "internal" && strings.TrimSpace(ownerAction) == ""
}

type askUserWire struct {
	PriorDecision string `json:"prior_decision"`
	NewContext    string `json:"new_context"`
	Questions     []struct {
		Recommend string `json:"recommend"`
	} `json:"questions"`
}

// CheckAskUser validates the raw arguments of an owner-decision ask_user call. Exempt calls pass.
func CheckAskUser(raw []byte, decisionScope, ownerAction string) error {
	if !AskUserRequired(decisionScope, ownerAction) {
		return nil
	}
	var a askUserWire
	if json.Unmarshal(raw, &a) != nil {
		return nil // parseAskUserArgs reports malformed arguments before this point
	}
	recommends := make([]string, len(a.Questions))
	for i := range a.Questions {
		recommends[i] = a.Questions[i].Recommend
	}
	return CheckQuestions(a.PriorDecision, a.NewContext, recommends)
}

// WithAskUserContext appends the raw call's prior decision and new context to question text.
func WithAskUserContext(l i18n.Lang, existing string, raw []byte) string {
	var a askUserWire
	if json.Unmarshal(raw, &a) != nil {
		return existing
	}
	return WithContext(l, existing, a.PriorDecision, a.NewContext)
}

// Check validates one decision recommendation. It names every missing item at once.
func Check(priorDecision, newContext, recommend string) error {
	return refuse(missing(priorDecision, newContext, []string{recommend}, false))
}

// Missing returns the same missing-item explanations for a caller that aggregates validation errors.
func Missing(priorDecision, newContext, recommend string) []string {
	return missing(priorDecision, newContext, []string{recommend}, false)
}

// CheckQuestions validates an ask_user call's recommendations, one per question.
func CheckQuestions(priorDecision, newContext string, recommends []string) error {
	return refuse(missing(priorDecision, newContext, recommends, true))
}

func refuse(missing []string) error {
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("owner decision is missing required context: %s. Supply every listed field and retry", strings.Join(missing, "; "))
}

func missing(priorDecision, newContext string, recommends []string, questions bool) []string {
	var out []string
	if strings.TrimSpace(priorDecision) == "" {
		out = append(out, `prior_decision (the owner's earlier decision or position and its date; say "none" or "not previously discussed" when there is none)`)
	}
	if strings.TrimSpace(newContext) == "" {
		out = append(out, "new_context (what changed, or why the earlier decision or rule does not cover this case)")
	}
	for i, recommend := range recommends {
		if strings.TrimSpace(recommend) != "" {
			continue
		}
		field := "recommend"
		if questions {
			field = fmt.Sprintf("questions[%d].recommend", i)
		}
		out = append(out, field+" (the option you recommend and a short reason)")
	}
	return out
}

// CheckEscalation applies the shared rule to the cards an ask_escalate call hands to the owner.
// A batch made only of personal action, credential, secret/form or spending cards is exempt;
// one ordinary decision card makes the batch an owner decision.
func CheckEscalation(cards []proto.Interaction, priorDecision, newContext, recommend string) error {
	for _, ix := range cards {
		if !PersonalAction(ix) {
			return Check(priorDecision, newContext, recommend)
		}
	}
	return nil
}

// PersonalAction reports whether ix asks the owner to act personally rather than choose a
// course of work: unlock, sign in, provide a second factor or secret, fill a form, verify an
// experience or spend money.
func PersonalAction(ix proto.Interaction) bool {
	if ix.Secret || len(ix.Fields) > 0 || ix.Kind == proto.IxElicitation ||
		ix.OwnerProposal || ix.ApprovalBatchID != "" {
		return true
	}
	if ix.DecisionClass == proto.DecisionInPerson || ix.DecisionClass == proto.DecisionMoney {
		return true
	}
	if ix.ToolName == proto.SecretHandoffTool || proto.SecretRunEnvInteraction(ix) {
		return true
	}
	if ix.ToolName == "ask_user" {
		var rights struct {
			OwnerAction string `json:"owner_action"`
		}
		if json.Unmarshal(ix.ToolInput, &rights) == nil && strings.TrimSpace(rights.OwnerAction) != "" {
			return true
		}
	}
	return false
}

// ContextText renders the two context items in the owner's language. Empty values are omitted,
// so historical cards without them keep their original text unchanged.
func ContextText(l i18n.Lang, priorDecision, newContext string) string {
	var parts []string
	if priorDecision = strings.TrimSpace(priorDecision); priorDecision != "" {
		parts = append(parts, i18n.T(l, "assistant-decision_brief.prior", i18n.Args{"text": clipRunes(priorDecision)}))
	}
	if newContext = strings.TrimSpace(newContext); newContext != "" {
		parts = append(parts, i18n.T(l, "assistant-decision_brief.changed", i18n.Args{"text": clipRunes(newContext)}))
	}
	return strings.Join(parts, "\n\n")
}

// WithContext appends the rendered context to an existing card or question text. It returns
// existing unchanged for an empty brief, which keeps old records and non-decision cards as they were.
func WithContext(l i18n.Lang, existing, priorDecision, newContext string) string {
	block := ContextText(l, priorDecision, newContext)
	if block == "" {
		return existing
	}
	if existing = strings.TrimSpace(existing); existing == "" {
		return block
	}
	return existing + "\n\n" + block
}

func clipRunes(s string) string {
	r := []rune(s)
	if len(r) <= maxDisplayRunes {
		return s
	}
	return string(r[:maxDisplayRunes]) + "…"
}
