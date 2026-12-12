package askround

import (
	"context"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"strings"
)

type oralContext struct{}

// IsOral carries verified main-chat provenance through the existing answer transaction.
func IsOral(ctx context.Context) bool { v, _ := ctx.Value(oralContext{}).(bool); return v }

// OralOutside preserves the legacy rejection until explicitly enabled by the owner.
func OralOutside(ctx context.Context, id, self, option, said string, options []assistantwire.TodoDecisionOption, enabled, main bool, commit func(context.Context, assistantwire.OutsideDecisionAnswer) (bool, error)) (string, error) {
	if !enabled {
		return "", fmt.Errorf("task %s is an outside decision: only its owner's Needs-you answer may settle it, not task_decided", id)
	}
	if !main {
		return "", errors.New("outside decision oral settlement requires the owner's main conversation")
	}
	if strings.TrimSpace(said) == "" {
		return "", errors.New("task_decided needs the owner's words")
	}
	for _, o := range options {
		if o.Label != option && (o.ID == "" || string(o.ID) != option) {
			continue
		}
		taken, err := commit(context.WithValue(ctx, oralContext{}, true), assistantwire.OutsideDecisionAnswer{Option: o.Label, OptionID: assistantwire.OutsideDecisionOptionID(o.ID), OralQuote: said, AnsweredBy: assistantwire.OutsideAnswerOralOwnerMain})
		if err != nil {
			return "", err
		}
		if !taken {
			return "", errors.New("outside decision already handled: nothing recorded")
		}
		return fmt.Sprintf("Recorded: the owner chose %q for task %s. The decision is answered and execution is in progress.", o.Label, id), nil
	}
	return "", errors.New("option must match an outside decision option label or option_id")
}
