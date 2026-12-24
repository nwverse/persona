package collab

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A resolution's links to todos and decision cards are the owner's (#18605, decision 4). The chair may propose some at
// the end of its summary; a proposal links nothing until the owner confirms it. Links are references: they change
// neither the run nor the todo or card, and nobody is told.

// LinkResolution replaces what runID's resolution links to. The caller has checked that each new target exists.
func (e *Engine) LinkResolution(ctx context.Context, req collabwire.LinkResolutionRequest) (collabwire.GroupRun, error) {
	defer e.lock()()
	var todos []wireids.TodoID
	for _, id := range req.TodoIDs {
		if strings.TrimSpace(string(id)) == "" {
			return collabwire.GroupRun{}, fmt.Errorf("%w: empty todo id", ErrInvalidInput)
		}
		if !slices.Contains(todos, id) {
			todos = append(todos, id)
		}
	}
	if len(todos) > collabwire.MaxLinkedTodos || utf8.RuneCountInString(req.DecisionCardRef) > collabwire.MaxCardRefRunes {
		return collabwire.GroupRun{}, fmt.Errorf("%w: too many links", ErrInvalidInput)
	}
	actor, ok, err := e.store.GetMember(ctx, req.GroupID, req.ActorID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	if !ok || actor.Role != collabwire.GroupMemberRoleOwner {
		return collabwire.GroupRun{}, ErrUnauthorizedSpeaker
	}
	run, ok, err := e.store.GetRun(ctx, req.RunID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	if !ok || run.GroupID != req.GroupID {
		return collabwire.GroupRun{}, fmt.Errorf("%w: run %s", ErrNotFound, req.RunID)
	}
	if run.Resolution == nil {
		return collabwire.GroupRun{}, fmt.Errorf("%w: run %s has no resolution to link", ErrInvalidTransition, req.RunID)
	}
	resolution := *run.Resolution
	resolution.LinkedTodoIds, resolution.DecisionCardRef = todos, req.DecisionCardRef
	run.Resolution, run.UpdatedAt = &resolution, e.now()
	if err := e.commitTurnChange(func() error { return e.store.PutRun(ctx, run) }); err != nil {
		return collabwire.GroupRun{}, err
	}
	e.emit(collabwire.CollabEvent{Kind: collabwire.CollabEventKindPhaseChanged, GroupID: run.GroupID, RunID: run.ID,
		Epoch: run.Epoch, Detail: "resolution links changed", At: run.UpdatedAt})
	return run, nil
}

// linkProposals takes the chair's proposals off the end of its summary: lines of the form "Link todo: <id>" and
// "Link card: <id>", as its prompt asks for. Lines elsewhere in the text are the chair's words and stay.
func linkProposals(text string) (summary string, todos []wireids.TodoID, card string) {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	end := len(lines)
	for ; end > 0; end-- {
		line := strings.TrimSpace(lines[end-1])
		if line == "" {
			continue
		}
		kind, id, ok := strings.Cut(line, ":")
		id = strings.TrimSpace(id)
		if !ok || id == "" || strings.ContainsAny(id, " \t") || utf8.RuneCountInString(id) > collabwire.MaxCardRefRunes {
			break
		}
		switch kind {
		case "Link todo":
			if t := wireids.TodoID(id); !slices.Contains(todos, t) && len(todos) < collabwire.MaxProposedTodos {
				todos = append(todos, t)
			}
			continue
		case "Link card":
			card = id
			continue
		}
		break
	}
	if summary = strings.TrimSpace(strings.Join(lines[:end], "\n")); summary == "" {
		return strings.TrimSpace(text), nil, "" // nothing but proposals is no summary: keep the answer as it came
	}
	slices.Reverse(todos)
	return summary, todos, card
}
