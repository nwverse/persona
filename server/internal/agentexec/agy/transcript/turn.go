package transcript

import (
	"slices"
	"strings"
	"time"

	agytext "github.com/nwverse/persona/server/internal/agentexec/agy/agyfulltext"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/agentexec/agy/promptnotice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ScreenErrorGap is how many steps after the input a screen error index may be.
const ScreenErrorGap = 32

// Preview remembers when a pane row's last text changed.
type AgyPreview struct {
	Text string
	At   time.Time
}

// NextPreviews carries forward previews whose text is unchanged and whose time
// only moved forward, mirroring the companion's snapshot behavior.
func NextPreviews(previous map[string]AgyPreview, rows []proto.Session) map[string]AgyPreview {
	current := make(map[string]AgyPreview, len(rows))
	for i := range rows {
		row := &rows[i]
		if row.LastText == "" {
			continue
		}
		preview := AgyPreview{Text: row.LastText, At: row.UpdatedAt}
		if old := previous[row.SessionID]; old.Text == preview.Text && old.At.Before(preview.At) {
			preview.At = old.At
		}
		current[row.SessionID] = preview
	}
	return current
}

// TurnEvidence is the summarized terminal state of one AGY turn.
type AgyTurnEvidence struct {
	InputDigest  string
	InputAt      time.Time
	InputSeq     int
	LastSeq      int
	ReplyAt      time.Time
	LastTextAt   time.Time
	FinalSeq     int
	CancelledSeq int
	LastText     string
	// Activity / ActivityAt / ActivityWords describe the newest landed tool call
	// no assistant text or new prompt came after.
	Activity           string
	ActivityAt         time.Time
	ActivityWords      string
	TurnError          string
	TurnErrorKind      string
	TurnErrorCode      string
	TurnErrorResetsAt  *time.Time
	TurnErrorAfterWork bool
	TurnErrorResumes   bool
}

// ClassifyTurnErrorKind classifies a turn error into a product error category.
func ClassifyTurnErrorKind(text string) string {
	if assistantwire.UsageLimitText(text) {
		return proto.TurnErrorUsageLimit
	}
	switch kind, _ := proto.CLIErrorKind(text); kind {
	case proto.CLIErrorQuota:
		return proto.TurnErrorUsageLimit
	case proto.CLIErrorSignedOut:
		return proto.TurnErrorUser
	}
	switch {
	case modelretry.Temporary(text):
		return proto.TurnErrorTransient
	case assistantwire.UserTurnErrorText(text):
		return proto.TurnErrorUser
	case modelretry.Permanent(text):
		lower := strings.ToLower(text)
		if strings.Contains(lower, "usage limit") || strings.Contains(lower, "usage_limit") ||
			strings.Contains(lower, "quota_exhausted") || strings.Contains(lower, "insufficient_quota") {
			return proto.TurnErrorUsageLimit
		}
		return proto.TurnErrorUser
	default:
		return ""
	}
}

func snippet(s string) string { return hooks.Snippet(s, 200) }

func userText(text string) string { return cleanUserText(text) }

// SummarizeTurn uses the same explicit inputs, visible assistant text, and
// trailing error steps as the pane history.
func SummarizeTurn(steps []AgyStep) AgyTurnEvidence {
	steps = PrepareInputs(steps, nil, nil)
	var input, reply, final, turnErrStep, promptErrStep *AgyStep
	var afterWork, turnErrAfterWork, inCompactTurn bool
	var cancelledSeq int
	var out AgyTurnEvidence
	var actStep *AgyStep
	var actCall *AgyToolCall
	clearActivity := func() { actStep, actCall = nil, nil }
	for i := range steps {
		step := &steps[i]
		out.LastSeq = step.Seq
		switch step.Type {
		case "USER_INPUT":
			text := userText(step.Content)
			explicit := step.Source == "" || step.Source == "USER_EXPLICIT"
			if explicit && step.Steered && !agytext.IsCompactCommand(text) {
				inCompactTurn, final = false, nil
				if step.PromptNotice != nil && step.PromptNotice.Err() != nil && strings.TrimSpace(step.PromptNotice.Err().TurnError()) != "" {
					promptErrStep = step
				}
				continue
			}
			if explicit && agytext.IsCompactCommand(text) {
				inCompactTurn = true
				input, final, turnErrStep, promptErrStep, cancelledSeq = step, nil, nil, nil, 0
				afterWork, turnErrAfterWork = false, false
				clearActivity()
				continue
			}
			inCompactTurn = false
			input, reply, final, turnErrStep, promptErrStep, cancelledSeq = nil, nil, nil, nil, nil, 0
			afterWork, turnErrAfterWork = false, false
			clearActivity()
			if explicit {
				input = step
				if step.PromptNotice != nil && step.PromptNotice.Err() != nil && strings.TrimSpace(step.PromptNotice.Err().TurnError()) != "" {
					promptErrStep = step
				}
			}
		case "PLANNER_RESPONSE":
			final, turnErrStep, turnErrAfterWork, cancelledSeq = nil, nil, false, 0
			if failure := promptnotice.PlannerFailure(step.Status, step.Error, step.Content); failure.Kind() != "" {
				clearActivity()
				if failure.Kind() == promptnotice.FailureError {
					turnErrStep, turnErrAfterWork = step, afterWork
				} else {
					cancelledSeq = step.Seq
				}
				continue
			}
			if strings.TrimSpace(step.Content) != "" {
				if !inCompactTurn {
					reply = step
				}
				afterWork = true
				clearActivity()
				if !inCompactTurn && stepIsDone(step.Status) && len(step.ToolCalls) == 0 {
					final = step
				}
			}
			if len(step.ToolCalls) != 0 {
				afterWork = true
			}
			for _, call := range step.ToolCalls {
				if call == nil {
					continue
				}
				actStep, actCall = step, call
			}
		case "GENERIC":
			final, cancelledSeq = nil, 0
			afterWork = true
		case "ERROR_MESSAGE":
			final = nil
			clearActivity()
			if CancelledErrorStep(*step) || InterruptedErrorStep(*step) {
				cancelledSeq = step.Seq
				continue
			}
			turnErrStep = step
			turnErrAfterWork = afterWork
		case "SYSTEM_MESSAGE", "CORTEX_STEP_TYPE_SYSTEM_MESSAGE":
			final = nil
		case "CHECKPOINT":
			if final != nil {
				inCompactTurn = true
			}
			final = nil
		}
	}
	if actCall != nil {
		actName, actArgs := agyinput.ToolInput(actCall.Name, actCall.Args, slices.Contains(actStep.TruncatedFields, "tool_calls"))
		out.Activity, out.ActivityWords = transcript.ActivityWords(actName, actArgs)
		out.ActivityAt, _ = time.Parse(time.RFC3339Nano, actStep.CreatedAt)
	}
	if reply != nil {
		out.LastText = snippet(agytext.AssistantText(reply.Content))
		out.LastTextAt, _ = time.Parse(time.RFC3339Nano, reply.CreatedAt)
		if edited, err := time.Parse(time.RFC3339Nano, reply.UpdatedAt); err == nil && edited.After(out.LastTextAt) {
			out.LastTextAt = edited
		}
	}
	if turnErrStep == nil && promptErrStep != nil {
		e := promptErrStep.PromptNotice.Err()
		turnErrStep = &AgyStep{Error: e.TurnError(), TurnError: &AgyStepTurnError{TurnError: e.TurnError(),
			TurnErrorKind: e.TurnErrorKind(), TurnErrorCode: e.TurnErrorCode(), TurnErrorResetsAt: e.TurnErrorResetsAt(),
			TurnErrorAfterWork: e.TurnErrorAfterWork(), TurnErrorResumes: e.TurnErrorResumes()}}
		turnErrAfterWork = afterWork
	}
	if turnErrStep != nil {
		out.NoteTurnError(turnErrStep, turnErrAfterWork)
	}
	if input != nil && input.Index != nil {
		out.InputAt, _ = time.Parse(time.RFC3339Nano, input.CreatedAt)
		out.InputDigest = nodeclient.AgyPromptDigest(userText(input.Content))
		out.InputSeq = input.Seq
	}
	if final != nil && final.Index != nil && out.LastText != "" {
		out.ReplyAt, _ = time.Parse(time.RFC3339Nano, final.CreatedAt)
		out.FinalSeq = final.Seq
	}
	out.CancelledSeq = cancelledSeq
	return out
}

// NoteTurnError records the error step that ended the turn.
func (out *AgyTurnEvidence) NoteTurnError(step *AgyStep, afterWork bool) {
	text := strings.TrimSpace(step.Error)
	if text == "" {
		text = strings.TrimSpace(step.Content)
	}
	if step.TurnError != nil && strings.TrimSpace(step.TurnError.TurnError) != "" {
		text = strings.TrimSpace(step.TurnError.TurnError)
	}
	if text == "" {
		text = "Error"
	}
	out.TurnError = text
	out.TurnErrorAfterWork = afterWork
	if step.TurnError != nil {
		out.TurnErrorKind = strings.TrimSpace(step.TurnError.TurnErrorKind)
		out.TurnErrorCode = strings.TrimSpace(step.TurnError.TurnErrorCode)
		if step.TurnError.TurnErrorAfterWork {
			out.TurnErrorAfterWork = true
		}
		out.TurnErrorResumes = step.TurnError.TurnErrorResumes
		if ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(step.TurnError.TurnErrorResetsAt)); err == nil {
			out.TurnErrorResetsAt = &ts
		}
	}
	if out.TurnErrorKind == "" {
		out.TurnErrorKind = ClassifyTurnErrorKind(text)
	}
	if out.TurnErrorCode == "" && assistantwire.InlineMediaBudgetErrorText(text) {
		out.TurnErrorKind, out.TurnErrorCode = proto.TurnErrorUser, proto.TurnErrorMediaBudgetExceeded
	}
	if out.TurnErrorCode == "" && out.TurnErrorKind == proto.TurnErrorTransient && modelretry.CapacityUnavailable(text) {
		out.TurnErrorCode = proto.TurnErrorCapacityUnavailable
	}
}

// WithScreenError applies a screen-only error as the turn's last step when it
// lands within the allowed gap and no other error is recorded.
func (out AgyTurnEvidence) WithScreenError(step AgyStep) AgyTurnEvidence {
	if out.InputSeq == 0 || out.LastSeq != out.InputSeq || step.Seq <= out.InputSeq || step.Seq-out.InputSeq > ScreenErrorGap || out.TurnError != "" {
		return out
	}
	out.LastSeq = step.Seq
	out.NoteTurnError(&step, false)
	return out
}
