package codexdaemon

import (
	"cmp"
	"context"
	"errors"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type inputOptions struct {
	Steer   bool
	Literal bool // a card answer never selects skills
}

func (n *Registry) Send(ctx context.Context, id, text string, images []proto.Image) error {
	return n.SendInput(ctx, id, text, images, false)
}

// A question answer belongs to the current turn, not a new turn behind it.
// Use the protocol directly; never type into the app-server client's composer.
func (n *Registry) SendInterjection(ctx context.Context, id, text string) error {
	return n.sendInput(ctx, id, text, nil, inputOptions{Steer: true, Literal: true})
}

func (n *Registry) SendInput(ctx context.Context, id, text string, images []proto.Image, steer bool) error {
	return n.sendInput(ctx, id, text, images, inputOptions{Steer: steer})
}

func (n *Registry) sendInput(ctx context.Context, id, text string, images []proto.Image, opts inputOptions) error {
	n.suggestions.DropNative(id)
	decision, planDecision := ctx.Value(codexPlanDecisionKey{}).(codexPlanDecision)
	selectionText := text
	if opts.Literal {
		selectionText = ""
	} // a question answer is literal data, not a skill selection
	selected, err := n.inputs.Skills(ctx, id, selectionText)
	if err != nil {
		return err
	}
	c, t, err := n.OwnerCtx(ctx, id)
	if planDecision && (err != nil || decision.owner != c || !t.joined) {
		return ErrPlanSuperseded
	}
	if !planDecision && errors.Is(err, ErrNoOwner) {
		if src, ok := n.Source(id); ok && n.desktop.Chat(src) {
			steer := opts.Steer && !opts.Literal
			if steer {
				_, blocked := n.inputs.Restrictions(ctx, id)
				steer = !blocked
			}
			return n.app.Send(ctx, src.Desktop(), text, images, steer, n.media)
		}
	}
	if err != nil {
		return ownerRefusal(err, "仅查看")
	}
	exited := n != nil && n.exits.IsExited(id)
	unreserve := c.reserveSend(t.id)
	turnActive := false
	defer func() {
		unreserve()
		if exited && !turnActive {
			c.enqueueBackgroundReleases([]string{id})
		}
	}()
	if err = c.joinWithMode(ctx, id, true, !exited, false); err != nil {
		if conflict := WriterBusy(err); conflict != nil {
			return conflict
		}
		return codexdesktop.Refusal("codex_read_only", err.Error())
	}
	if exited {
		n.exits.NoteTransientJoin(id)
	}
	if codexCompactCommand(text, images) { // Codex's own command, not words for the model (codex_remote_compact.go)
		return n.compactCodex(ctx, id)
	}
	if len(selected) > 0 {
		selected, err = n.inputs.Skills(ctx, id, text)
		if err != nil {
			return err
		}
	}
	wireText, paths, err := n.media.PrepareImages(text, images)
	if err != nil {
		return codexdesktop.Refusal("bad_image", err.Error())
	}

	var skills []Skill
	for _, skill := range selected {
		skills = append(skills, Skill{Name: skill.Name, Path: skill.Path})
	}
	previous := c
	release, err := c.settings.Enter(ctx, t.id)
	if err != nil {
		return err
	}
	defer release()
	c, t, err = n.OwnerCtx(ctx, id)
	if planDecision && (err != nil || decision.owner != c) {
		return ErrPlanSuperseded
	}
	if err != nil {
		return ownerRefusal(err, "仅查看")
	}
	if len(selected) > 0 && c != previous {
		return codexdesktop.Refusal("skill_unavailable", assistantskills.ErrReference.Error())
	}
	if c != previous || t.permissions.Uncertain() {
		return settingsUnknown(ctx)
	}

	clientID := sessionexec.SendTrace(ctx)
	answer, err := c.turns.Send(ctx, Message{Session: id, Thread: t.id, Now: NewThreadState(t.status, t.turn, t.startingPersonaTurn),
		ID: wireids.ClientMsgID(cmp.Or(clientID, newUUID())), Skills: skills, Text: wireText, Pictures: paths, WhenBusy: n.codexWhenBusy(ctx, id, c, t, opts)})
	took := answer.Settings
	picked := took.Model != "" || took.Effort != ""
	if answer.Refused && picked {
		// Codex refused a turn that carried the choice: drop it, so it does not fail every message after this one.
		n.dropCodexPending(id, c.generation, t.id)
	}
	if err != nil {
		if answer.Began {
			c.mu.Lock()
			cur := c.threads[t.id]
			cur.startingPersonaTurn = false
			c.threads[t.id] = cur
			c.mu.Unlock()
		}
		if errors.Is(err, ErrBusy) {
			return codexdesktop.Refusal("a2a_session_busy", "A2A delivery is waiting for a live, idle session")
		}
		return err
	}
	turnActive = true
	if answer.Outcome == agentexec.SendQueued {
		sessionexec.MarkQueued(ctx, false)
		if clientID != "" {
			n.delivery.WireQueued(id, c.spec.Home, t.id, clientID)
		}
		c.mu.Lock()
		if cur, ok := c.threads[t.id]; ok && cur.queueEpoch == t.queueEpoch && !cur.queueClosed && !cur.archived {
			c.queues.Append(id, text, time.Now(), QueueCacheTTL)
			c.refreshQueueLocked(cur)
		}
		c.mu.Unlock()
	}
	if took.LeavesReadOnly {
		n.state.LeaveReadonly(id, decision.afterMode, codex.ModeIsReadOnly)
	}
	if picked {
		n.codexTurnSettingsTaken(id, c, t.id, took.Model, took.Effort)
	}
	if answer.Began {
		c.mu.Lock()
		t = c.threads[t.id]
		t.startingPersonaTurn = false
		t.externalTurn = false
		t.interrupted = false
		if answer.Turn != "" {
			t.personaTurn = answer.Turn
			t.turn = answer.Turn
			t.status = proto.StatusWorking
			t.revision++
		}
		c.threads[t.id] = t
		c.mu.Unlock()
	}
	n.Notify()
	return nil
}

func (n *Registry) codexWhenBusy(ctx context.Context, id string, c *Remote, t Thread, opts inputOptions) WhenBusy {
	_, planDecision := ctx.Value(codexPlanDecisionKey{}).(codexPlanDecision)
	a2a, steerBlocked := n.inputs.Restrictions(ctx, id)
	blocked := t.status == proto.StatusBlocked || t.plan != nil || c.HasThreadAsk(t.id) || steerBlocked
	return SelectWhenBusy(planDecision, a2a, opts.Literal, blocked, opts.Steer, sessionassistant.QueuesExplicitly(ctx))
}

func (c *Remote) activeTurn(ctx context.Context, thread string) string {
	turn, _, _ := c.turnState(ctx, thread)
	return turn
}

func (c *Remote) turnState(ctx context.Context, thread string) (string, bool, bool) {
	turn, interrupted, hasTurns, ok := ReadTurnState(ctx, c.wire.Call, thread)
	if !ok {
		return "", false, false
	}
	c.mu.Lock()
	if t, exists := c.threads[thread]; exists {
		if turn != "" {
			if turn == t.ended {
				turn, interrupted = "", t.interrupted
			} else if t.turn == "" {
				t.turn, t.interrupted = turn, false
				t.revision++
				c.threads[thread] = t
			}
		} else if !hasTurns {
			interrupted = t.interrupted
		} else if t.turn == "" && t.interrupted != interrupted {
			t.interrupted = interrupted
			t.revision++
			c.threads[thread] = t
		}
	}
	c.mu.Unlock()
	return turn, interrupted, true
}

// BeginTurn reads what the turn takes along when it is about to start, not before: a message may first have tried to
// join the turn before it. The last look at a confirmed plan shares the critical section of the mark.
func (c *Remote) BeginTurn(ctx context.Context, id, thread string) (TurnSettings, error) {
	var take, none TurnSettings
	n := c.pool
	decision, planDecision := ctx.Value(codexPlanDecisionKey{}).(codexPlanDecision)
	c.mu.Lock()
	t := c.threads[thread]
	c.mu.Unlock()
	// Model and/or effort the phone chose that its app-server could not take on its own (codex_effort.go): a turn
	// takes them for itself and the turns after; a steer cannot, so they wait for the next turn.
	take.Model, take.Effort = n.PendingSettings(id, c, t, nil).Values()
	if planDecision {
		current, err := c.verifyPlan(ctx, t, decision.plan)
		if err != nil {
			return none, err
		}
		if decision.afterMode != "" {
			model := cmp.Or(take.Model, current.Model, t.model)
			effort := cmp.Or(take.Effort, current.Effort, t.effort)
			if model == "" {
				path := cmp.Or(localpath.StripWinExtendedPath(current.Path), t.path)
				if st, err := os.Stat(path); err == nil {
					savedModel, savedEffort := n.history.Current(path, st)
					model, effort = savedModel, cmp.Or(effort, savedEffort)
				}
				if model == "" {
					return none, errors.New("Codex did not report the plan's model")
				}
			}
			st, _ := n.state.Get(id)
			take.LeavesReadOnly = codex.ModeIsReadOnly(st.AppMode())
			collaboration, policy := codex.ContinuePlan(model, effort, c.Efforts(model), decision.afterMode, take.LeavesReadOnly)
			take.Collaboration, take.Policy = &collaboration, policy
		}
	}
	if (!planDecision || decision.afterMode == "") && n.state != nil {
		if st, ok := n.state.Get(id); ok && codex.ModeIsReadOnly(st.AppMode()) {
			take.Policy = codex.PolicyFor(st.AppMode()).Turn("")
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cur := c.threads[thread]
	if planDecision {
		if !c.planCurrent(cur, decision.plan) || ctx.Err() != nil {
			return none, ErrPlanSuperseded
		}
		cur.plan = nil // this decision's own turn should not cancel its in-flight reply
	}
	cur.startingPersonaTurn = true
	c.threads[thread] = cur
	return take, nil
}

// SeenTurn, ReadTurn, Call and BeginTurn above are what the connection's own turn driver works with (TurnConn).
func (c *Remote) SeenTurn(thread string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.threads[thread].turn
}

func (c *Remote) ReadTurn(ctx context.Context, thread string) string {
	return c.activeTurn(ctx, thread)
}

func (c *Remote) Call(ctx context.Context, method string, params, reply any) error {
	return c.wire.Call(ctx, method, params, reply)
}

func (n *Registry) InterruptSession(ctx context.Context, id string) error {
	_, err := n.Interrupt(ctx, agentexec.SessionBinding(id), agentexec.InterruptRequest{})
	return err
}

// interruptCodexActiveTurn stops a running app-server turn for callers like quitAgent that already hold n.typing.lock;
// returns true when turn/interrupt was taken (#12389).
func (n *Registry) InterruptActiveTurn(ctx context.Context, id string) bool {
	c, t, err := n.OwnerCtx(ctx, id)
	return err == nil && t.id != "" && t.parent == "" && c.turns.StopSoon(ctx, t.id)
}

type Inputs interface {
	Skills(context.Context, string, string) ([]assistantskills.Entry, error)
	Take(context.Context, string) (func(), error)
	Restrictions(context.Context, string) (a2a, blocked bool)
}
