package codexdaemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/transcript"

	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"

	"github.com/nwverse/persona/server/internal/node/sessionexec/goalpause"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Goal parking used to infer waiting from rollout reports and poll the manager every few seconds.
// A failed terminal command was not remembered, so an unchanged active goal was retyped on every
// pass. This file is the event-driven replacement: the manager names the wait generation, and the
// node attempts that transition once. Only a pause this node owns is resumed, except by a live hub
// wake, which resumes every pause its ledger does not record as the owner's own (goalpause, #33849).

const codexGoalSyncTimeout = 30 * time.Second

// Codex 0.172 added status-only /goal pause and /goal resume to the TUI.
var codexGoalPauseMinVersion = [3]int{0, 172, 0}

// goalBook keeps one attempt per session and wait generation. A record.Store
// retains the separate evidence of pause ownership across connections.
type goalBook struct {
	mu       sync.Mutex
	sessions map[string]codexhome.SyncState
}

func (b *goalBook) get(id string) codexhome.SyncState {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sessions[id]
}

func (b *goalBook) update(id string, change func(*codexhome.SyncState)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sessions == nil {
		b.sessions = make(map[string]codexhome.SyncState)
	}
	s := b.sessions[id]
	change(&s)
	b.sessions[id] = s
}

// GoalWire carries the two status-only requests on a resolved session.
type GoalWire interface {
	Call(ctx context.Context, method string, params, out any) error
}

type GoalInput interface {
	CheckGoalInput(context.Context, string) error
	TypeGoal(context.Context, string, string, string, string) (bool, error)
}

type goalAttempt struct {
	route    *Registry
	rollout  func(string) string
	terminal GoalInput
}

func (r *Registry) SyncGoal(ctx context.Context, p assistantwire.GoalSyncParams, terminal GoalInput, rollout func(string) string) (assistantwire.GoalSyncReply, error) {
	n := goalAttempt{r, rollout, terminal}
	id := p.SessionID.String()
	if id == "" {
		return assistantwire.GoalSyncReply{}, errors.New("session_id is required")
	}
	return codexhome.RunGoalSync(ctx, id, p, codexhome.NewSyncRunPorts(
		r.logf, r.goals.get, r.goals.update,
		func(id string) (bool, bool) {
			saved, _ := r.state.Get(id)
			stored := cmp.Or(saved.CodexGoalPause(), &recordwire.GoalPause{})
			return stored.Generation != "" || stored.Digest != "", stored.Released
		},
		goalpause.LedgerOf,
		func(id string, released bool, generation, digest string) {
			r.state.NoteCodexGoalPause(id, released, generation, digest)
		},
		goalpause.Guard,
		goalpause.Released,
		goalpause.Resumable,
		goalpause.Next,
		n.syncCodexGoal,
		n.checkCodexGoalWakeInput,
		r.codexGoalErrorCode,
		rollout,
		func(path string) string {
			latest, err := codexhome.LatestGoalUpdate(path, 0)
			if err != nil {
				return ""
			}
			return latest.Digest()
		},
		codexGoalSyncTimeout,
	)), nil
}

// checkCodexGoalWakeInput distinguishes "no goal needs resuming" from "the terminal cannot accept a wake". It never
// answers a trust, hooks, permission or usage dialog; the existing send policy owns those decisions.
func (n goalAttempt) checkCodexGoalWakeInput(ctx context.Context, id string) error {
	if _, _, err := n.route.goalOwner(ctx, id); err == nil {
		return nil // app-server delivery does not type into the terminal
	} else if !errors.Is(err, ErrNoOwner) && !errors.Is(err, ErrMultipleOwners) {
		return err
	}
	return n.terminal.CheckGoalInput(ctx, id)
}

// codexGoalErrorCode classifies a goal-sync failure into a stable wire code. The
// decision table lives in codexhome; the node supplies the terminal sentinel,
// the typed Codex error and the shared goal-pause text rules.
func (r *Registry) codexGoalErrorCode(err error) assistantwire.GoalSyncErrorCode {
	return codexhome.GoalErrorCode(err, codexhome.NewGoalErrorPorts(
		func(e error) bool { return errors.Is(e, termherdr.ErrTerminalFinished) },
		r.wireFactory.Rejection,
		goalpause.TextCode,
	))
}

// syncCodexGoal reads the goal before mutating it. It deliberately returns unchanged for a missing goal and for
// every status this sync may not touch. status is the goal's live status afterwards, as read when nothing changed.
func (n goalAttempt) syncCodexGoal(ctx context.Context, id string, waiting, resumable bool) (action, status string, err error) {
	if c, t, err := n.route.goalOwner(ctx, id); err == nil {
		return n.syncCodexGoalRPC(ctx, c, t, waiting, resumable)
	} else if !errors.Is(err, ErrNoOwner) && !errors.Is(err, ErrMultipleOwners) {
		return "", "", err
	}
	path := n.rollout(id)
	if path == "" {
		return assistantwire.GoalSyncUnchanged, "", nil
	}
	latest, err := codexhome.LatestGoalUpdate(path, 0)
	if err != nil {
		return "", "", err
	}
	action, err = n.syncCodexGoalTerminal(ctx, id, path, latest.Status(), waiting, resumable)
	return action, goalpause.After(action, latest.Status()), err
}

type codexGoalGetResponse struct {
	Goal *struct {
		Status string `json:"status"`
	} `json:"goal"`
}

func (n goalAttempt) syncCodexGoalRPC(ctx context.Context, c GoalWire, thread string, waiting, resumable bool) (string, string, error) {
	return codexhome.SyncGoalRPC(ctx, thread, waiting, resumable, codexhome.NewGoalRPCPorts(
		func(ctx context.Context, thread string) (string, error) {
			var got codexGoalGetResponse
			if err := c.Call(ctx, "thread/goal/get", map[string]string{"threadId": thread}, &got); err != nil {
				return "", err
			}
			if got.Goal == nil {
				return "", nil
			}
			return goalpause.NormalizeStatus(got.Goal.Status), nil
		},
		goalpause.Transition,
		func(ctx context.Context, thread, status string) error {
			// Status-only mutation: objective and budget are absent so Codex preserves them.
			return c.Call(ctx, "thread/goal/set", map[string]string{"threadId": thread, "status": status}, nil)
		},
		func(ctx context.Context, thread string) error {
			// A set answer is not enough when a terminal/dialog race or a stale app-server state prevented the transition.
			var confirmed codexGoalGetResponse
			if err := c.Call(ctx, "thread/goal/get", map[string]string{"threadId": thread}, &confirmed); err != nil {
				return fmt.Errorf("resume was sent but its active state could not be confirmed: %w", err)
			}
			if confirmed.Goal == nil || goalpause.NormalizeStatus(confirmed.Goal.Status) != proto.GoalActive {
				return errors.New("resume was not confirmed: the Codex goal is not active")
			}
			return nil
		},
	))
}

func (n goalAttempt) syncCodexGoalTerminal(ctx context.Context, id, path, status string, waiting, resumable bool) (string, error) {
	action, ok := goalpause.Transition(status, waiting, resumable)
	if !ok {
		return assistantwire.GoalSyncUnchanged, nil
	}
	plan, supported := codexhome.PlanTerminalGoal(action, rolloutVersion(path), codexGoalPauseMinVersion)
	if !supported {
		return assistantwire.GoalSyncUnchanged, nil
	}
	sent, err := n.terminal.TypeGoal(ctx, id, path, plan.Command(), plan.Want())
	if err != nil {
		return "", err
	}
	if !sent {
		return assistantwire.GoalSyncUnchanged, nil
	}
	return plan.Result(), nil
}

var rolloutVersion = codexhome.VersionReader(transcript.OpenRollout)
