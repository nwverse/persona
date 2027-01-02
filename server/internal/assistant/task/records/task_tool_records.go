package records

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/freshness"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const decisionTextMax = 4000 // a question, a choice or a reason (assistant/todo_decisions.go)

var (
	errNoDecisionStore  = errors.New("decisions need the hub's database")
	errLinksUnavailable = errors.New("task links service unavailable")
	errHostUnavailable  = errors.New("task records host unavailable")
)

type decisionStore interface {
	ListTodoDecisions(ctx context.Context, todoID string, all bool) ([]db.TodoDecisionRow, error)
}

func (c *Component) decisionDB() decisionStore {
	if c == nil || c.host == nil {
		return nil
	}
	st, _ := c.host.Store().(decisionStore)
	return st
}

func (c *Component) confirmToolWrite(ctx context.Context, machine, self, tool, title string, args json.RawMessage) (string, bool, error) {
	if c == nil || c.outbound == nil {
		return outboundonce.NotDone("", "The user did not allow it on the phone: nothing changed.", "nothing changed"), false, nil
	}
	gate := c.outbound()
	if gate == nil {
		return outboundonce.NotDone("", "The user did not allow it on the phone: nothing changed.", "nothing changed"), false, nil
	}
	if ok, outcome, err := gate.Confirm(ctx, machine, self, tool, string(args), title, args); err != nil || !ok {
		if err != nil {
			return "", false, err
		}
		return outboundonce.NotDone(outcome, "The user did not allow it on the phone: nothing changed.", "nothing changed"), false, nil
	}
	return "", true, nil
}

func newTaskDecision(id, question, choice, reason, machine, self string) db.TodoDecisionRow {
	return db.TodoDecisionRow{
		ID:            "dec_" + randomHex(8),
		TodoID:        id,
		Question:      decisionText(question),
		Choice:        decisionText(choice),
		Reason:        decisionText(reason),
		Source:        db.DecisionOutcome,
		SourceMachine: machine,
		SourceSession: self,
		CreatedAt:     time.Now().UTC().Truncate(time.Microsecond),
	}
}

func decisionText(s string) string { return textfmt.Clip(strings.TrimSpace(s), decisionTextMax) }

// GatesTool runs task_gates for conversation self on machine: it lists the task's gates, or, once the owner allows
// the change, adds one, removes one or marks one satisfied.
func (c *Component) GatesTool(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	if c == nil || c.host == nil {
		return "", errHostUnavailable
	}
	var in struct {
		taskToolTarget
		Action string                      `json:"action"`
		GateID assistantwire.TodoBlockerID `json:"gate_id"`
		assistantwire.TaskGateInput
	}
	if err := decodeTaskToolArgs(args, &in, "id*, action*, gate_id, kind, target, condition"); err != nil {
		return "", err
	}
	id, title, closed, err := c.host.ToolTask(ctx, in.ID)
	if err != nil {
		return "", err
	}
	switch in.Action {
	case "list":
		gates, err := c.host.TaskGates(ctx, id)
		return taskToolJSON(assistantwire.TaskGatesReply{Gates: gates}, err)
	case "add":
		if closed {
			return "", db.ErrTodoCompleted
		}
	case "remove", "satisfy":
		if strings.TrimSpace(string(in.GateID)) == "" {
			return "", errors.New("gate_id is required")
		}
	default:
		return "", errors.New("action must be list, add, remove or satisfy")
	}
	if refusal, ok, err := c.confirmToolWrite(ctx, machine, self, "task_gates", title, args); !ok {
		return refusal, err
	}
	if in.Action == "add" {
		gate, err := c.host.AddTaskGate(ctx, id, in.TaskGateInput)
		if err != nil {
			return "", err
		}
		return taskToolJSON(assistantwire.TaskGateReply{Gate: gate}, nil)
	}
	err = c.host.FinishTaskGate(ctx, id, strings.TrimSpace(string(in.GateID)), in.Action == "satisfy")
	return taskToolJSON(assistantwire.TaskWriteOK{OK: true}, err)
}

// LinksTool runs task_links for conversation self on machine: it lists the task's links (never to a conversation that
// writes to other people), or, once the owner allows the change, adds, updates or removes one.
func (c *Component) LinksTool(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	if c == nil || c.host == nil {
		return "", errHostUnavailable
	}
	var in struct {
		taskToolTarget
		Action string                      `json:"action"`
		Link   assistantwire.TaskLinkInput `json:"link"`
	}
	if err := decodeTaskToolArgs(args, &in, "id*, action*, link"); err != nil {
		return "", err
	}
	id, title, _, err := c.host.ToolTask(ctx, in.ID)
	if err != nil {
		return "", err
	}
	switch in.Action {
	case "list":
		if requestrole.Outward(ctx) {
			return "", i18n.Err("http-status.forbidden")
		}
		if c.links == nil {
			return "", errLinksUnavailable
		}
		links, err := c.links.List(ctx, id)
		return taskToolJSON(assistantwire.TaskLinksReply{Links: links}, err)
	case "add", "update", "remove":
	default:
		return "", errors.New("action must be list, add, update or remove")
	}
	if refusal, ok, err := c.confirmToolWrite(ctx, machine, self, "task_links", title, args); !ok {
		return refusal, err
	}
	if c.links == nil {
		return "", errLinksUnavailable
	}
	if in.Action == "remove" {
		err := c.links.Delete(ctx, id, string(in.Link.ID))
		return taskToolJSON(assistantwire.TaskWriteOK{OK: true}, err)
	}
	link, err := c.links.Save(ctx, id, in.Link, in.Action == "add")
	return taskToolJSON(assistantwire.TaskLinkReply{Link: link}, err)
}

// DecisionsTool runs task_decisions for conversation self on machine: it lists the task's decisions (the settled ones
// too with all), or, once the owner allows it, records an outcome.
func (c *Component) DecisionsTool(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	if c == nil || c.host == nil {
		return "", errHostUnavailable
	}
	var in struct {
		taskToolTarget
		Action   string `json:"action"`
		All      bool   `json:"all"`
		Question string `json:"question"`
		Choice   string `json:"choice"`
		Reason   string `json:"reason"`
	}
	if err := decodeTaskToolArgs(args, &in, "id*, action*, all, question, choice, reason"); err != nil {
		return "", err
	}
	id, title, _, err := c.host.ToolTask(ctx, in.ID)
	if err != nil {
		return "", err
	}
	if c.decisionDB() == nil {
		return "", errNoDecisionStore
	}
	switch in.Action {
	case "list":
		st := c.decisionDB()
		if st == nil {
			return "", errNoDecisionStore
		}
		rows, err := st.ListTodoDecisions(ctx, id, in.All)
		return taskToolJSON(map[string]any{"decisions": nonNilSlice(rows)}, err)
	case "record":
	default:
		return "", errors.New("action must be list or record")
	}
	row := newTaskDecision(id, in.Question, in.Choice, in.Reason, machine, self)
	if row.Question == "" || row.Choice == "" {
		return "", errors.New("question and choice are required to record an outcome")
	}
	if refusal, ok, err := c.confirmToolWrite(ctx, machine, self, "task_decisions", title, args); !ok {
		return refusal, err
	}
	inserted, err := c.host.SaveTaskDecision(ctx, row)
	return taskToolJSON(map[string]any{"decision": row, "inserted": inserted}, err)
}

// ExternalRunTool runs task_external_run for conversation self on machine: once the owner allows the change, it links,
// updates or unlinks the task's external run.
func (c *Component) ExternalRunTool(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	if c == nil || c.host == nil {
		return "", errHostUnavailable
	}
	var in struct {
		taskToolTarget
		Action string                        `json:"action"`
		Run    assistantwire.TaskExternalRun `json:"run"`
	}
	if err := decodeTaskToolArgs(args, &in, "id*, action*, run"); err != nil {
		return "", err
	}
	switch in.Action {
	case externalRunLink, externalRunUpdate, "unlink":
	default:
		return "", errors.New("action must be link, update or unlink")
	}
	id, title, _, err := c.host.ToolTask(ctx, in.ID)
	if err != nil {
		return "", err
	}
	if refusal, ok, err := c.confirmToolWrite(ctx, machine, self, "task_external_run", title, args); !ok {
		return refusal, err
	}
	var task assistantwire.TaskWritten
	var changed bool
	if in.Action == "unlink" {
		task, changed, err = c.host.ClearTaskExternalRun(ctx, id)
	} else {
		task, changed, err = c.host.PutTaskExternalRun(ctx, id, freshness.TodoExternalRunFromTask(in.Run), in.Action)
	}
	return taskToolJSON(assistantwire.TaskExternalRunReply{Task: task, Changed: changed}, err)
}
