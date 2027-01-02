package terminal

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
)

// A start's goal (session.start's goal, nodeproto.StartGoal; docs/integrations/agent-goal.md "A goal set at the
// start"): Claude Code's `/goal <condition>`, typed into a new Claude after its first message, so that the agent checks
// the condition each time it would stop. /goal is a local command that answers at once and then starts a turn toward
// its condition; typed before the task it would set the agent to work from the condition alone, and typed in the same
// message as the task it would take the task for its condition. So it goes on its own, after the first message is in
// the transcript (firstPrompt), while the agent works: Claude Code runs it at once even mid-turn. A goal never fails a
// start: Claude is up, and the work goes on either way. A new Codex takes Codex's own /goal (codex_start_goal.go).

const GoalVerdictPoll = 200 * time.Millisecond

// goalAfterFirst sets the goal of a start whose first message the transcript has just shown, with a bound of its
// own (the first message's check may have spent most of its own); nothing when goal is empty. The caller holds the
// session's typing lock while the command is typed, so no other message goes in between; unlock gives the lock back
// as soon as the command is typed, and the answer is read without it, so the user's next message never waits on it.
func (n First) GoalAfterFirst(parent context.Context, id, pane, goal string, unlock func()) {
	if goal == "" {
		unlock()
		return
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, n.goalWait+15*time.Second)
	defer cancel()
	if n.startGoalUnlocking(ctx, id, pane, goal, unlock) {
		// Not seen to go in: it may still be in the box, where the next message's own check finds it as a draft and
		// refuses rather than sending the two together.
		n.input.pane.view.Logf("start %s: the /goal command may still be in the input box", id)
	}
}

// startGoal types /goal <goal> into the Claude in pane and reads the answer off the screen, holding no lock of its
// own (tests and callers that hold none). See startGoalUnlocking.
func (n First) StartGoal(ctx context.Context, id, pane, goal string) (unsure bool) {
	return n.startGoalUnlocking(ctx, id, pane, goal, func() {})
}

// startGoalUnlocking types /goal <goal> into the Claude in pane (after its first message is in), calls unlock once
// the command is typed (or nothing was), and then reads the answer off the screen. It is the best it can do; what it
// saw is logged. unsure: the command went to the terminal and is not known to have gone in, so it may still sit in the
// input box.
func (n First) startGoalUnlocking(ctx context.Context, id, pane, goal string, unlock func()) (unsure bool) {
	var once sync.Once
	release := func() { once.Do(unlock) }
	defer release()
	// The same look the ultracode switch takes first: never type into a dialog (Enter would answer it) or onto a
	// draft in the box (the two would go as one message).
	if err := n.input.Check(ctx, pane, n.claude, inputwire.SendOptions{}); err != nil {
		n.input.pane.view.Logf("start %s: goal not set: the terminal is not ready for it: %v", id, err)
		return false
	}
	before, err := n.input.pane.view.ReadPane(ctx, pane, "visible", 60)
	if err != nil { // its answer could not be read: better no goal than a command whose fate is unknown
		n.input.pane.view.Logf("start %s: goal not set: the screen cannot be read: %v", id, err)
		return false
	}
	cmd := "/goal " + goal
	if err := n.input.Prompt(ctx, pane, cmd); err != nil {
		n.input.pane.view.Logf("start %s: goal not typed: %v", id, err)
		return n.input.botmux.Refusal(err) == nil // a refusal typed nothing; any other error may have typed it
	}
	n.input.directory.Input().Typed(pane, cmd)
	release() // typed: another message may follow now, behind the command in Claude Code's own order
	for deadline := time.Now().Add(n.goalWait); time.Now().Before(deadline); {
		select {
		case <-ctx.Done():
			n.input.pane.view.Logf("start %s: no answer to /goal on the screen: %v", id, ctx.Err())
			return true
		case <-time.After(GoalVerdictPoll):
		}
		shown, err := n.input.pane.view.ReadPane(ctx, pane, "visible", 60)
		if err != nil || shown == before {
			continue
		}
		if set, note := n.goalOutcome(before, shown); set {
			n.input.pane.view.Logf("start %s: goal set", id)
			return false
		} else if note != "" {
			n.input.pane.view.Logf("start %s: goal not set: %s", id, note)
			return false
		}
	}
	n.input.pane.view.Logf("start %s: no answer to /goal on the screen", id)
	return true
}
