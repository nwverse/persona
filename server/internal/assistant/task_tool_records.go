package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/freshness"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (s *Service) toolTaskGates(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var in struct {
		taskToolTarget
		Action string                      `json:"action"`
		GateID assistantwire.TodoBlockerID `json:"gate_id"`
		assistantwire.TaskGateInput
	}
	if err := decodeTaskToolArgs(args, &in); err != nil {
		return "", err
	}
	id, title, closed, err := s.toolTask(ctx, in.ID)
	if err != nil {
		return "", err
	}
	switch in.Action {
	case "list":
		gates, err := s.readTaskGates(ctx, id)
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
	if refusal, ok, err := s.confirmToolWrite(ctx, machine, self, "task_gates", title, args); !ok {
		return refusal, err
	}
	if in.Action == "add" {
		gate, err := s.addTaskGateRecord(ctx, id, in.TaskGateInput)
		if err != nil {
			return "", err
		}
		return taskToolJSON(assistantwire.TaskGateReply{Gate: gate}, nil)
	}
	err = s.finishTodoBlocker(ctx, id, strings.TrimSpace(string(in.GateID)), in.Action == "satisfy")
	return taskToolJSON(assistantwire.TaskWriteOK{OK: true}, err)
}

func (s *Service) toolTaskLinks(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var in struct {
		taskToolTarget
		Action string                      `json:"action"`
		Link   assistantwire.TaskLinkInput `json:"link"`
	}
	if err := decodeTaskToolArgs(args, &in); err != nil {
		return "", err
	}
	id, title, _, err := s.toolTask(ctx, in.ID)
	if err != nil {
		return "", err
	}
	switch in.Action {
	case "list":
		if s.outwardCall(ctx) {
			return "", i18n.Err("http-status.forbidden")
		}
		links, err := s.listTaskLinks(ctx, id)
		return taskToolJSON(assistantwire.TaskLinksReply{Links: links}, err)
	case "add", "update", "remove":
	default:
		return "", errors.New("action must be list, add, update or remove")
	}
	if refusal, ok, err := s.confirmToolWrite(ctx, machine, self, "task_links", title, args); !ok {
		return refusal, err
	}
	if in.Action == "remove" {
		err := s.deleteTaskLink(ctx, id, string(in.Link.ID))
		return taskToolJSON(assistantwire.TaskWriteOK{OK: true}, err)
	}
	link, err := s.saveTaskLink(ctx, id, in.Link, in.Action == "add")
	return taskToolJSON(assistantwire.TaskLinkReply{Link: link}, err)
}

func (s *Service) toolTaskDecisions(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var in struct {
		taskToolTarget
		Action   string `json:"action"`
		All      bool   `json:"all"`
		Question string `json:"question"`
		Choice   string `json:"choice"`
		Reason   string `json:"reason"`
	}
	if err := decodeTaskToolArgs(args, &in); err != nil {
		return "", err
	}
	id, title, _, err := s.toolTask(ctx, in.ID)
	if err != nil {
		return "", err
	}
	if err := s.decisionStoreMissing(); err != nil {
		return "", err
	}
	switch in.Action {
	case "list":
		rows, err := s.taskDecisions(ctx, id, in.All)
		return taskToolJSON(map[string]any{"decisions": nonNilSlice(rows)}, err)
	case "record":
	default:
		return "", errors.New("action must be list or record")
	}
	row := s.newTaskDecision(id, in.Question, in.Choice, in.Reason, machine, self)
	if row.Question == "" || row.Choice == "" {
		return "", errors.New("question and choice are required to record an outcome")
	}
	if refusal, ok, err := s.confirmToolWrite(ctx, machine, self, "task_decisions", title, args); !ok {
		return refusal, err
	}
	inserted, err := s.saveTaskDecision(ctx, row)
	return taskToolJSON(map[string]any{"decision": row, "inserted": inserted}, err)
}

func (s *Service) toolTaskExternalRun(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var in struct {
		taskToolTarget
		Action string                        `json:"action"`
		Run    assistantwire.TaskExternalRun `json:"run"`
	}
	if err := decodeTaskToolArgs(args, &in); err != nil {
		return "", err
	}
	switch in.Action {
	case externalRunLink, externalRunUpdate, "unlink":
	default:
		return "", errors.New("action must be link, update or unlink")
	}
	id, title, _, err := s.toolTask(ctx, in.ID)
	if err != nil {
		return "", err
	}
	if refusal, ok, err := s.confirmToolWrite(ctx, machine, self, "task_external_run", title, args); !ok {
		return refusal, err
	}
	var task assistantwire.TaskWritten
	var changed bool
	if in.Action == "unlink" {
		task, changed, err = s.clearTaskExternalRun(ctx, id)
	} else {
		task, changed, err = s.putTaskExternalRun(ctx, id, freshness.TodoExternalRunFromTask(in.Run), in.Action)
	}
	return taskToolJSON(assistantwire.TaskExternalRunReply{Task: task, Changed: changed}, err)
}
