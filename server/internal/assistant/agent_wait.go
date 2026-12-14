package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/proto"
)

// agentWaitTarget is the machine and session a wait watches: both "" while they are not known yet, an error when the
// dispatch failed.
type agentWaitTarget func(context.Context) (string, string, error)

// agentWaitResult is the inline observation a wait reports after the receipt, as JSON.
type agentWaitResult struct {
	State       string `json:"state"`
	AgentState  string `json:"agent_state,omitempty"`
	InputID     string `json:"input_id"`
	Machine     string `json:"machine,omitempty"`
	Session     string `json:"session_id,omitempty"`
	Link        string `json:"link,omitempty"`
	Reply       string `json:"reply,omitempty"`
	Question    string `json:"question,omitempty"`
	Interaction string `json:"interaction_id,omitempty"`
	Detail      string `json:"detail,omitempty"`
}

// agentWaitLoop waits up to wait for the reply to the input inputID that target's session got, reading it every poll
// through base, and returns the receipt with the outcome it observed appended, and that outcome; the receipt alone and
// nil when there is no wait or no input. summary is a question's one-line summary for the outcome.
func agentWaitLoop(ctx context.Context, base platform.Base, receipt, inputID string, wait, poll time.Duration, target agentWaitTarget, summary func(proto.Interaction) string) (string, *agentWaitResult) {
	if wait <= 0 || inputID == "" {
		return receipt, nil
	}
	result := agentWaitResult{State: "timeout", InputID: inputID}
	loggedListErr := false
	var gate agentwait.PollGate
	var lastInputTS time.Time
	fallback := agentwait.FallbackPollMultiplier * poll
	matchQuestion := func(pollCtx context.Context, machine, session string, since time.Time) (proto.Interaction, bool) {
		if since.IsZero() {
			return proto.Interaction{}, false
		}
		var pending struct {
			Interactions []proto.Interaction `json:"interactions"`
		}
		if err := base.Call(pollCtx, DeviceAll, DeviceInteractionsList, map[string]any{}, &pending); err != nil {
			if !loggedListErr && pollCtx.Err() == nil {
				loggedListErr = true
				base.Logf("assistant: agent_wait %s/%s: %s: %v", machine, session, DeviceInteractionsList, err)
			}
			return proto.Interaction{}, false
		}
		return agentwait.MatchQuestion(pending.Interactions, machine, session, since)
	}
	// pollOnce runs one bounded observation round against the node and reports (decided, stop).
	pollOnce := func(pollCtx context.Context, force bool) (bool, bool) {
		machine, session, failure := target(pollCtx)
		if failure != nil {
			result.State, result.Detail = "failed", failure.Error()
			return pollCtx.Err() == nil, true
		}
		if machine == "" || session == "" {
			return false, false
		}
		result.Machine, result.Session = machine, session
		result.Link = deeplink.Web(base.WebBase(pollCtx), deeplink.Session(machine, session))
		if !force && gate.HasRead() {
			if pre, ok := base.Session(pollCtx, machine, session); ok {
				result.AgentState = pre.Status
				if !gate.ShouldRead(machine, session, time.Now(), fallback, pre) {
					if _, matched := matchQuestion(pollCtx, machine, session, lastInputTS); !matched {
						return false, false
					}
				}
			}
		}
		var page struct {
			Items []proto.Item `json:"items"`
		}
		// Read bounded recent exchanges, without folding away the input correlator.
		// If an older input has fallen outside this window, report unknown/timeout,
		// never substitute the most recent reply.
		err := base.Call(pollCtx, machine, DeviceSessionItems, map[string]any{"session_id": session, "turns": 10, "lazy_images": true}, &page)
		if err != nil {
			result.State, result.Detail = "unavailable", "The dispatched input was not resent; read the agent before trying again."
			return pollCtx.Err() == nil, true
		}
		c, ok := base.Session(pollCtx, machine, session)
		if ok {
			result.AgentState = c.Status
			if state, reply, detail, found := agentwait.Observe(page.Items, inputID, c); found {
				observed := agentWaitResult{State: state, Reply: reply, Detail: detail}
				observed.InputID, observed.Machine, observed.Session, observed.Link = inputID, machine, session, result.Link
				observed.AgentState = c.Status
				result = observed
				return true, true
			}
			// Only this input's transcript line can open the question path. A question
			// from the previous turn must not satisfy a send still in the runtime queue.
			if at, found := agentwait.FindInput(page.Items, inputID); found {
				lastInputTS = at.TS
				if ix, matched := matchQuestion(pollCtx, machine, session, at.TS); matched {
					result.State, result.Question, result.Interaction = "question", summary(ix), ix.ID
					if result.Question == "" {
						result.Question = ix.Summary
					}
					return true, true
				}
			} else {
				lastInputTS = time.Time{}
			}
		}
		gate.Record(machine, session, time.Now(), c, ok)
		return false, false
	}
	if endState := agentwait.RunLoop(ctx, wait, poll, pollOnce); endState != "" {
		result.State = endState
	}
	raw, _ := json.Marshal(result)
	return receipt + "\n\nInline observation (normal supervision and task_review still apply):\n" + string(raw), &result
}
