package codexdaemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Shared-server observers answer only when the manager returns an explicit decision. Codex waits for as long as it has
// none, so whatever keeps one from it is noted. An answer that cannot go to it brings the card back, once: second.
func (c *Remote) request(m agentexec.CodexMessage, second bool) {
	r, readable := codexask.ParseRemote(m.Method, json.RawMessage(m.Params))
	unanswered := func(why string) {
		c.pool.logf("codex %s: %s %s left unanswered: %s", r.ThreadID, m.Method, m.ID, why)
	}
	key := codex.RequestKey(json.RawMessage(m.ID))
	if key == "" || !readable {
		unanswered("it cannot be read")
		return
	}
	c.mu.Lock()
	t, ok := c.threads[r.ThreadID]
	if known := c.finished[key] || c.asks[key] != nil; !codexask.CanStartClaim(c.ready, ok, t.joined, c.finished[key], c.asks[key] != nil) {
		c.mu.Unlock()
		if !known {
			unanswered("this connection has not joined the thread") // joining it makes Codex ask again
		}
		return
	}
	paths := append([]string(nil), t.files[r.ItemID]...)
	phoneAsk := !t.externalTurn && (t.personaTurn != "" || t.startingPersonaTurn || c.release.Reserved(r.ThreadID))
	askExitEpoch := c.pool.exits.Epoch(t.publicID)
	c.mu.Unlock()
	machineID := c.pool.prompts.MachineID()
	now := time.Now().UTC()
	ix := proto.Interaction{ID: InteractionID(machineID, c.spec.ID, c.generation, r.ThreadID, json.RawMessage(m.ID)), SessionID: t.publicID, Cwd: cmp.Or(r.Cwd, t.cwd), SessionTitle: t.title, CreatedAt: now, ExpiresAt: now.Add(codexask.RemoteAskWait).UTC(), ToolUseID: r.ItemID,
		Agent: "codex", Reason: strings.TrimSpace(r.Reason)}
	if c.pool.prompts.Blocked(ix.SessionID, ix.Cwd) {
		unanswered("its folder is blocked")
		return // a blocked Agent folder (agentdirs.go): no card; an observer never answers, Codex's own client decides
	}
	plan, ok := codexask.PlanRemoteAsk(codexask.NewRemoteAskInput(
		m.Method,
		r,
		ix,
		paths,
		c.spec.Home,
		codexask.NewRemoteAskPorts(osproc.ShellQuote, c.pool.approvals.Command, i18n.From(c.ctx)),
	))
	if !ok {
		unanswered("there is no card for it")
		return
	}
	if ix = plan.Interaction(); second {
		ix = codexask.CardAgain(ix, i18n.From(c.ctx))
	}
	response := plan.Respond()
	commandOrFileApproval := plan.CommandOrFileApproval()
	ctx, cancel := context.WithCancel(c.ctx)
	ask := &remoteAsk{cancel: cancel, thread: r.ThreadID, interaction: ix.ID, phoneTurn: phoneAsk, exitEpoch: askExitEpoch}
	c.mu.Lock()
	tCur, stillLoaded := c.threads[r.ThreadID]
	staleExited := !stillLoaded || !tCur.joined || (c.pool.exits.IsExited(tCur.publicID) && !phoneAsk)
	if staleExited || !codexask.CanRegisterClaim(c.ready, c.finished[key], c.asks[key] != nil) {
		c.mu.Unlock()
		cancel()
		return
	}
	c.asks[key] = ask
	c.mu.Unlock()
	if ix.ToolName == "Bash" {
		c.noteChildApproval(r.ThreadID, key, ix.Summary)
	}
	go func() {
		var why string // why Codex is left without an answer
		var again bool // its owner can give another
		defer func() {
			c.mu.Lock()
			if c.asks[key] == ask {
				delete(c.asks, key)
			}
			c.mu.Unlock()
			if why != "" && ctx.Err() == nil { // else Codex took the question back, or the connection ended
				unanswered(why)
				if again && !second {
					defer c.request(m, true)
				}
			}
			cancel()
		}()
		parentSession := ""
		if commandOrFileApproval {
			parentSession = c.approvalParentSession(t)
		}
		supervisorAnswers, supervisorDecline := r.SupervisorDecisionPolicy(m.Method)
		supervisorAnswers = commandOrFileApproval && supervisorAnswers
		res, given := c.pool.kept.Answer(r, key, json.RawMessage(m.Params)) // the last connection went before Codex had it
		if !given {
			if res, why, again = c.askRemote(ctx, ix, parentSession, supervisorAnswers, supervisorDecline); why != "" {
				return
			}
		}
		c.mu.Lock()
		waitReady := c.threads[r.ThreadID].ready
		c.mu.Unlock()
		codexask.WaitReady(ctx, waitReady)
		result, valid := response(res)
		if !valid {
			why, again = "Codex does not offer that answer", true
			return
		}
		if commandOrFileApproval && !given {
			c.pool.kept.Keep(r, key, json.RawMessage(m.Params), res)
		}
		// Whichever other connection lists the thread too, this one was asked and has the question open.
		c.mu.Lock()
		cur := c.threads[r.ThreadID]
		if !codexask.CanDeliver(c.asks[key] == ask, c.finished[key], c.ready, cur.joined, cur.provisional, ctx.Err() != nil) {
			if !c.finished[key] {
				unanswered("the connection is gone; Codex is told when it asks again")
			}
			c.mu.Unlock()
			return
		}
		c.finished[key] = true
		delete(c.asks, key)
		c.mu.Unlock()
		if err := c.wire.Reply(json.RawMessage(m.ID), result); err != nil {
			unanswered("the connection broke; Codex is told when it asks again")
			return
		}
		// Legacy denials carry their own feedback.
		if codexask.RefusedFollowUp(m.Method, ix, res) {
			said, owners := codexask.RefusalWords(res)
			if unsaid, err := codexask.TellTurn(c.ctx, c.wire.Call, r, said, owners); unsaid {
				c.sendDecision(t.publicID, said)
			} else if err != nil {
				c.pool.logf("codex %s: the refusal may have gone without its reason: %v", t.publicID, err)
			}
		}
	}()
}

// approvalParentSession resolves the parent in this app-server's Codex home. The app-server's parent-managed
// status alone names no thread. The registered rollout can supply ancestry when the server omits the parent ID.
func (c *Remote) approvalParentSession(t Thread) string {
	src, ok := c.pool.Source(t.publicID)
	if !ok || src.home != c.spec.Home || src.thread != t.id {
		return ""
	}
	parent := t.parent
	if !codexrewrite.IsUUID(parent) {
		if !codexhome.AssistantRolloutIn(src.home, src.path) || codexhistory.RolloutThreadID(src.home, src.path) != src.thread {
			return ""
		}
		origin := codexdesktop.ReadOriginNow(src.path)
		if origin.Guardian() {
			return ""
		}
		parent = origin.Parent()
	}
	if !codexrewrite.IsUUID(parent) || parent == t.id {
		return ""
	}
	return c.pool.RegisterCanonical(src.home, parent, "")
}

// The Codex observer forwards permission and elicitation cancellations as runtime decisions.
func (c *Remote) askRemote(ctx context.Context, ix proto.Interaction, parentSession string, supervisorAnswers, supervisorDecline bool) (res proto.Resolution, why string, helps bool) {
	n := c.pool
	if n.peer == nil || ctx.Err() != nil {
		return res, "no hub", false
	}
	defer n.prompts.Enter(ctx, ix)()
	ctx, cancel := context.WithDeadline(ctx, ix.ExpiresAt)
	defer cancel()
	return codexask.AskHub(ctx, n.peer, n.logf, ix, n.prompts.Origin(ix.SessionID), parentSession, supervisorAnswers, supervisorDecline)
}

// confirmPlan waits off the app-server read loop.
func (c *Remote) confirmPlan(ctx context.Context, t Thread, plan *remotePlan) {
	defer func() {
		plan.cancel()
		shouldRelease := false
		c.mu.Lock()
		if current := c.threads[t.id]; current.plan == plan {
			current.plan = nil
			c.threads[t.id] = current
			shouldRelease = c.pool.exits.IsExited(t.publicID) && c.threadReleasableLocked(current)
		}
		c.mu.Unlock()
		if shouldRelease {
			c.enqueueBackgroundReleases([]string{t.publicID})
		}
	}()
	if ctx.Err() != nil || c.pool.prompts.Blocked(t.publicID, t.cwd) {
		return
	}
	now := time.Now().UTC()
	afterMode := cmp.Or(proto.PlanAfterMode(c.pool.prompts.AfterPlan(t.publicID)), "default")
	ix := proto.Interaction{ID: c.pool.approvals.PlanID(t.publicID, plan.item), SessionID: t.publicID,
		Cwd: t.cwd, SessionTitle: t.title, Kind: proto.IxPlan, Agent: "codex", ToolName: "ExitPlanMode", ToolUseID: plan.item,
		Plan: plan.text, PlanThen: afterMode, CreatedAt: now, ExpiresAt: now.Add(nodeclient.HookTimeout)}
	res, why, _ := c.askRemote(ctx, ix, "", false, false)
	if why != "" || res.Cancel || res.Approve == nil {
		return
	}
	ctx, done := context.WithTimeout(ctx, 20*time.Second)
	defer done()
	err := c.continuePlan(ctx, t, plan, res, afterMode)
	if err == nil || errors.Is(err, ErrPlanSuperseded) || errors.Is(err, context.Canceled) {
		return
	}
	c.pool.logf("codex %s: continue plan: %v", t.publicID, err)
	c.mu.Lock()
	current, loaded := c.threads[t.id]
	if loaded && current.ended == plan.turn && current.turn == "" && !current.startingPersonaTurn &&
		(current.plan == plan || current.plan == nil) {
		current.failure = err.Error()
		current.failureKind = ""
		current.revision++
		c.threads[t.id] = current
	}
	c.mu.Unlock()
	c.pool.Notify()
}

func (c *Remote) continuePlan(ctx context.Context, t Thread, plan *remotePlan, res proto.Resolution, afterMode string) error {
	var next struct{ Prompt string }
	decision := codexPlanDecision{owner: c, plan: plan}
	if *res.Approve {
		decision.afterMode = afterMode
		if _, err := c.verifyPlan(ctx, t, plan); err != nil {
			return fmt.Errorf("verify approved plan: %w", err)
		}
		params := map[string]string{"threadId": t.id, "markdown": plan.text}
		// Fresh-thread prep can reject a plan that is already in this thread's history.
		if err := c.wire.Call(ctx, "thread/prepareApprovedPlan", params, &next); err != nil || strings.TrimSpace(next.Prompt) == "" {
			next.Prompt = "Implement the plan."
		}
	} else if feedback := strings.TrimSpace(res.Feedback); feedback != "" {
		next.Prompt = prompts.RenderRefused(feedback)
	}
	if next.Prompt != "" {
		unlock, err := c.pool.inputs.Take(ctx, t.publicID)
		if err != nil {
			return err
		}
		defer unlock()
		return c.pool.Send(context.WithValue(ctx, codexPlanDecisionKey{}, decision), t.publicID, next.Prompt, nil)
	}
	return nil
}

// The caller holds c.mu.
func (c *Remote) planCurrent(t Thread, plan *remotePlan) bool {
	return c.ready && t.joined && !t.provisional && t.plan == plan && t.ended == plan.turn &&
		t.turn == "" && !t.startingPersonaTurn && (t.status == proto.StatusDone || t.status == proto.StatusIdle)
}

func (c *Remote) verifyPlan(ctx context.Context, t Thread, plan *remotePlan) (threadData, error) {
	owner, _, err := c.pool.Owner(t.publicID)
	if err != nil || owner != c {
		return threadData{}, ErrPlanSuperseded
	}
	c.mu.Lock()
	current := c.planCurrent(c.threads[t.id], plan)
	c.mu.Unlock()
	if !current || ctx.Err() != nil {
		return threadData{}, ErrPlanSuperseded
	}
	var reply struct{ Thread threadData }
	params := readTurnParams{ThreadID: t.id, IncludeTurns: true}
	err = c.wire.Call(ctx, "thread/read", params, &reply)
	if MethodMissing(err) {
		// Paginated history may require reading turns through its own endpoint.
		params.IncludeTurns = false
		err = c.wire.Call(ctx, "thread/read", params, &reply)
	}
	if err != nil {
		return threadData{}, err
	}
	d := reply.Thread
	if d.ID != t.id || d.Status.Type() != "idle" {
		return threadData{}, ErrPlanSuperseded
	}
	var latestID, latestStatus string
	if len(d.Turns) != 0 {
		latest := d.Turns[len(d.Turns)-1]
		latestID, latestStatus = latest.ID(), latest.Status()
	} else if d.HistoryMode == "paginated" {
		if latestID, latestStatus, err = codex.LatestTurn(ctx, c.wire.Call, t.id); err != nil {
			return threadData{}, err
		}
	}
	c.mu.Lock()
	current = c.planCurrent(c.threads[t.id], plan)
	c.mu.Unlock()
	if !current || ctx.Err() != nil || latestID != plan.turn || latestStatus != "completed" {
		return threadData{}, ErrPlanSuperseded
	}
	return d, nil
}

func (c *Remote) sendDecision(id, text string) {
	ctx, stop := context.WithTimeout(c.ctx, 20*time.Second)
	defer stop()
	if err := c.pool.Send(ctx, id, text, nil); err != nil {
		c.pool.logf("codex %s: send decision follow-up: %v", id, err)
	}
}

type Questions interface {
	MachineID() string
	Blocked(string, string) bool
	Enter(context.Context, proto.Interaction) func()
	Origin(string) string
	AfterPlan(string) string
}
