package frontlane

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
)

// readMost is how much of one thing it reads an answer is given, in characters.
const readMost = 6000

// reply is the model's (prompts assistant/front_lane_answer).
type reply struct {
	Answer string `json:"answer"`
	Search string `json:"search"`
}

// Answer answers m from what it can read, with at most one look into the notes. "" is no answer.
func Answer(ctx context.Context, m modapi.OwnerMessage) string {
	read := func(what modapi.OwnerMessageRead, query string) string {
		return clip(strings.TrimSpace(m.Read(ctx, what, query)), readMost)
	}
	in := prompts.FrontLaneQuestion{
		Message: clip(strings.TrimSpace(m.Text), messageMost), Doing: clip(strings.TrimSpace(m.Doing), doingMost),
		Now: read(modapi.OwnerMessageNow, ""), Todos: read(modapi.OwnerMessageTodos, ""), Followups: read(modapi.OwnerMessageFollowups, ""),
	}
	for _, l := range m.Leads {
		in.Leads = append(in.Leads, prompts.RouteLeader{Title: l.Title, Project: l.Project})
	}
	for _, e := range m.Earlier {
		if e.Answer == "" {
			continue
		}
		in.Earlier = append(in.Earlier, prompts.FrontLaneAnswered{Said: clip(e.Said, doingMost), Answer: clip(e.Answer, doingMost)})
	}
	for {
		var r reply
		if m.Ask(ctx, prompts.RenderFrontLaneAnswer(), prompts.RenderFrontLaneQuestion(in), &r) != nil {
			return ""
		}
		answer, search := strings.TrimSpace(r.Answer), strings.TrimSpace(r.Search)
		if answer != "" || search == "" || in.Searched {
			return answer
		}
		in.Searched, in.Notes = true, read(modapi.OwnerMessageNotes, clip(search, doingMost))
	}
}

// ReadTool is the main conversation's own tool that reads what an answer asks for, and its arguments; "" for anything
// else. None of them writes.
func ReadTool(what modapi.OwnerMessageRead, query string) (name string, args json.RawMessage) {
	switch what {
	case modapi.OwnerMessageTodos:
		return "todo_list", json.RawMessage("{}")
	case modapi.OwnerMessageFollowups:
		return "list_followups", json.RawMessage("{}")
	case modapi.OwnerMessageNotes:
		if args, err := json.Marshal(map[string]string{"query": query}); err == nil {
			return "kb_search", args
		}
	}
	return "", nil
}
