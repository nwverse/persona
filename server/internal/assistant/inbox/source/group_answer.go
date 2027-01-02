package source

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// groupEvent is an event as the events tool lists it, and as the model's answer may name it.
type groupEvent struct {
	ID      string          `json:"id"`
	Title   string          `json:"title"`
	Summary string          `json:"summary,omitempty"`
	Tier    string          `json:"tier,omitempty"`
	Version string          `json:"version"`
	Done    bool            `json:"done"`
	Meta    json.RawMessage `json:"meta"`
}

// GroupEvent names the event shape outside this package. Its fields stay exported for the model's JSON, while the
// defined type itself stays unexported so it is not an exported record of this package.
type GroupEvent = groupEvent

type groupAssign struct {
	Message string `json:"message"`
	Event   string `json:"event"`
}
type groupEventDesc struct {
	Event        string `json:"event"`
	Title        string `json:"title"`
	Summary      string `json:"summary"`
	Tier         string `json:"tier"`
	ResponseTier string `json:"response_tier"`
	Reason       string `json:"reason"`
	Urgent       bool   `json:"urgent"`
	Reopen       *bool  `json:"reopen"`
	Continues    string `json:"continues"`
	Settled      any    `json:"settled"` // "replied" | "over"; anything else (false, null…) is ignored
}

// groupAnswer is one model reply: a tool call, or the answer.
type groupAnswer struct {
	Tool   string           `json:"tool"`
	Args   json.RawMessage  `json:"args"`
	Assign []groupAssign    `json:"assign"`
	Events []groupEventDesc `json:"events"`
}

// GroupAnswer names the model reply outside this package (the model decoder fills its exported fields).
type GroupAnswer = groupAnswer

// GroupEventViews are the conversation's events as the model and the connector are given them.
func (d *Desk) GroupEventViews(connectorID, thread, query string, visibility *assistantwire.InboxVisibilityConfig) []GroupEvent {
	items := d.GroupEvents(connectorID, thread, query, visibility)
	out := make([]GroupEvent, 0, len(items))
	for i := range items {
		it := &items[i]
		out = append(out, GroupEvent{ID: it.ID, Title: it.Title, Summary: it.Summary, Tier: it.Tier,
			Version: record.VersionOf(it), Done: it.DoneAt != nil, Meta: it.Meta})
	}
	return out
}

// CheckGroupAnswer holds the model's answer to the rules: every new message in exactly one event; an existing event
// only one it was shown, whether open or done; a new one (new:<n>) may continue a done one it was shown; every event
// used described, with a known tier and a title. Reopen is retained only for an event shown done. The prompt's
// new-event limit is guidance, not a validation failure.
func CheckGroupAnswer(out GroupAnswer, fresh []string, seen map[string]GroupEvent) (*GroupPlan, error) {
	events, err := inboxreconcile.ValidateGroupAnswer(fresh, out.Assign,
		func(a groupAssign) (string, string) { return a.Message, a.Event },
		out.Events, func(d groupEventDesc) string { return d.Event },
		seen, func(s groupEvent) bool { return s.Done },
		func(ev string, msgs []string, d groupEventDesc, isNew bool, s groupEvent, _ bool) (Planned, error) {
			if !connector.Tier(d.Tier).Known() {
				return Planned{}, fmt.Errorf("事件 %q 的分级 %q 不对", ev, d.Tier)
			}
			if strings.TrimSpace(d.Title) == "" {
				return Planned{}, fmt.Errorf("事件 %q 没有标题", ev)
			}
			id := ev
			if isNew {
				id = ""
			}
			pe := Plan(id, msgs...).Worded(d.Title, d.Summary, d.Reason).
				Ranked(d.Tier, inboxautoagent.NormalizeResponseTier(d.ResponseTier), d.Urgent && d.Tier == record.TierAction)
			if isNew && d.Continues != "" {
				if cs, ok := seen[d.Continues]; !ok || !cs.Done {
					return Planned{}, fmt.Errorf("事件 %q 接着的 %q 不是查到的已处理的事", ev, d.Continues)
				}
				pe = pe.Continuing(d.Continues)
			}
			if !isNew && s.Done {
				pe = pe.Reopening(d.Reopen)
			}
			if how, _ := d.Settled.(string); (how == SettledReplied || how == SettledOver) && d.Tier != record.TierAction && !isNew && !s.Done {
				pe = pe.Settling(how)
			}
			return pe, nil
		})
	if err != nil {
		return nil, err
	}
	return ModelPlan(events...), nil
}
