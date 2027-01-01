package codexterminal

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask/codexdialog"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// GoalWait bounds how long the rollout has to show the goal after /goal went in; tests shorten it.
var GoalWait = 15 * time.Second

// GoalMinVersion is the first Codex whose TUI has /goal on by default (goals stable).
var GoalMinVersion = [3]int{0, 169, 0}

// AfterStart sets the goal of the new Codex thread id in pane in the background.
func (n Goals) AfterStart(id, pane, goal string) {
	if goal == "" || id == "" || pane == "" {
		return
	}
	submit := n.Reserve(id, pane, goal)
	parent := n.Parent
	if parent == nil {
		parent = context.Background()
	}
	n.Tasks.Add(1)
	go func() {
		defer n.Tasks.Done()
		ctx, cancel := context.WithTimeout(parent, 2*(GoalWait+codexdialog.Confirm)+30*time.Second)
		defer cancel()
		out := submit(ctx)
		if out.Set() || !out.Fallback() {
			return
		}
		n.codexTextGoal(ctx, id, pane, goal, out)
	}()
}

// codexGoalPrompt delivers a start-goal string to a Codex pane. On Windows (ConPTY) or when a plain-text goal targets
// an active-turn composer advertising "tab to queue message" on a text-typeable host, it pastes first and submits once
// the box shows the complete paste; otherwise it falls back to n.Ops.Prompt.
func (n Goals) codexGoalPrompt(ctx context.Context, pane, text string, allowTab, tabToQueue bool) (string, error) {
	if (n.Input.Waits() || (allowTab && tabToQueue)) && host.ParsePane(pane).Kind != host.Botmux && n.IO.CanTypeText(pane) {
		key := codexhome.GoalActionSubmitEnter
		err := n.PasteSubmitKey(ctx, pane, text, func(s screen.CodexScreen) string {
			key = codexhome.StartGoalSubmitKey(allowTab, text, s)
			return key
		})
		return key, err
	}
	return codexhome.GoalActionSubmitEnter, n.Ops.Prompt(ctx, pane, text)
}

// Reserve takes the input turn before the launcher returns. The submission runs
// in the background and releases the turn as soon as typing is confirmed.
func (n Goals) Reserve(id, pane, goal string) func(context.Context) codexhome.StartOutcome {
	unlock := n.Exec.Writes().Take(id)
	return func(ctx context.Context) codexhome.StartOutcome {
		return codexhome.StartGoal(ctx, id, pane, goal, unlock, codexhome.NewStartPorts(
			n.IO.Logf,
			n.Identity.Path,
			RolloutVersion,
			GoalMinVersion,
			func(ctx context.Context, pane string) error { return n.Facts.Check(ctx, pane) },
			n.Screen,
			func(ctx context.Context, pane, cmd string) error {
				_, err := n.codexGoalPrompt(ctx, pane, cmd, false, false)
				return err
			},
			n.DeliveryRefusal,
			n.codexGoalSubmitted,
			n.codexGoalRecorded,
			func(pane, cmd string) { n.Exec.Input().Typed(pane, cmd) },
			n.logGoalSet,
			GoalWait,
			n.Poll,
		))
	}
}

func (n Goals) codexGoalSubmitted(ctx context.Context, pane, path, cmd string, typedAt time.Time, preEmpty bool) (bool, *proto.GoalInfo, bool, error) {
	return codexhome.ConfirmSubmitted(ctx, pane, path, cmd, typedAt, preEmpty, codexhome.NewConfirmPorts(
		n.codexGoalRecorded,
		n.Screen,
		n.IO.SendKeys,
		func(err error) bool { return errors.Is(err, host.ErrTerminalFinished) },
		n.IO.RefreshFinishedHerdrPane,
		sessionexec.Uncertain,
		codexdialog.Confirm,
		codexdialog.Step,
	))
}

func (n Goals) codexGoalRecorded(path string, typedAt time.Time) *proto.GoalInfo {
	g := n.Facts.RecordedGoal(path)
	if g == nil || g.UpdatedAt.Before(typedAt.Add(-time.Second)) {
		return nil
	}
	return g
}

func (n Goals) logGoalSet(id, goal string, g *proto.GoalInfo) {
	n.IO.Logf("start %s: goal %s", id, codexhome.GoalLogState(goal, g))
}

func (n Goals) codexTextGoal(ctx context.Context, id, pane, goal string, native codexhome.StartOutcome) {
	codexhome.TextGoal(ctx, id, pane, goal, native, codexhome.NewTextPorts(
		n.IO.Logf,
		n.Exec.Writes().Take,
		n.Facts.SessionOfPane,
		func(ctx context.Context, pane string) error { return n.Facts.Check(ctx, pane) },
		n.Screen,
		func(ctx context.Context, pane, text string, tabToQueue bool) (string, error) {
			return n.codexGoalPrompt(ctx, pane, text, true, tabToQueue)
		},
		n.IO.SendKeys,
		func(err error) bool { return errors.Is(err, host.ErrTerminalFinished) },
		n.IO.RefreshFinishedHerdrPane,
		sessionexec.Uncertain,
		func(pane, goal string) { n.Exec.Input().Typed(pane, goal) },
		codexdialog.Confirm,
		codexdialog.Step,
		GoalWait,
		n.Poll,
	))
}

type GoalFacts interface {
	Check(context.Context, string) error
	RecordedGoal(string) *proto.GoalInfo
	SessionOfPane(string) string
}

type goals struct {
	codexdialog.Composer
	Identity Identity
	Exec     *sessionexec.Directory
	Parent   context.Context
	Tasks    *sync.WaitGroup
	Poll     time.Duration
	Facts    GoalFacts
	Ops      TerminalOps
}

type Goals = goals
