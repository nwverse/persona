package node

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Startup-question classification, choice policy and the shell-settle polling loop moved to
// node/agentexec/termhost (shellsettle.go). This file keeps the Node timing overrides, the kept-tab registry,
// and the RPC refusal formatting (#2570, #10365).

const (
	shellSettleWait   = termhost.ShellSettleWait
	shellQuietFor     = termhost.ShellQuietFor
	shellQuestionWait = termhost.ShellQuestionWait
	shellSettlePoll   = termhost.ShellSettlePoll
	keptQuestionWait  = termhost.KeptQuestionWait
	keptStartWait     = startflow.KeptStartWait
)

// shellWaits is how long this node's starts wait for a new tab's shell: at most, its screen unchanged, a question.
func (n *Node) shellWaits() (settle, quiet, ask time.Duration) {
	settle, quiet, ask = shellSettleWait, shellQuietFor, shellQuestionWait
	if n.shellSettle > 0 {
		settle = n.shellSettle
	}
	if n.shellQuiet > 0 {
		quiet = n.shellQuiet
	}
	if n.shellAsk > 0 {
		ask = n.shellAsk
	}
	return settle, quiet, ask
}

func lastLine(screen string) string { return nodekit.LastLine(screen) }

type settleShellDeps struct{ n *Node }

var _ termhost.SettleShellDeps = settleShellDeps{}

func (d settleShellDeps) ReadPane(ctx context.Context, pane, source string, lines int) (string, error) {
	return d.n.readPane(ctx, pane, source, lines)
}
func (settleShellDeps) IsNoScreen(err error) bool { return orcahost.NoScreen(err) }
func (d settleShellDeps) ShellBackOrUnknown(ctx context.Context, pane string) bool {
	return d.n.shellBackOrUnknown(ctx, pane)
}

// settleShell waits until the shell of the tab a start made, pane, is at rest before the start types into it.
func (n *Node) settleShell(ctx context.Context, pane string) error {
	if n.shellSettled || termherdr.CoreProgramFromContext(ctx) != nil {
		return nil
	}
	settle, quiet, ask := n.shellWaits()
	if c := startflow.ClaimOf(ctx); c != nil && c.AwaitingAnswer(pane) && !startflow.Answered(ctx) && ask > keptQuestionWait {
		ask = keptQuestionWait
	}
	q, full, waiting, err := termhost.SettleShell(ctx, settleShellDeps{n: n}, pane, settle, quiet, ask, shellSettlePoll)
	if err != nil {
		return err
	}
	if waiting {
		return shellWaiting(q, full, ask)
	}
	return nil
}

// shellWaiting is the refusal of a start whose new tab's shell stayed on question for wait: nothing was typed.
func shellWaiting(question, screen string, wait time.Duration) error {
	data := map[string]any{"line": question, "screen": lastLines(screen, 12)}
	for k, v := range termhost.QuestionChoices(question).Args() {
		data[k] = v
	}
	return sessionexec.Refusal(proto.CodeShellWaiting, "the new tab's shell is waiting for an answer: "+question+
		" (on screen for "+wait.String()+"; nothing was typed, and the tab is kept open)\n"+lastLines(screen, 12), data)
}

// withKeptTab is err, a start's refusal, saying where its tab is kept and until when (pane, kept_until), for whoever
// looks at or answers it. Any other error is returned as it is.
func withKeptTab(err error, pane string, until time.Time) error {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return err
	}
	data := map[string]any{}
	if len(re.Data) > 0 {
		_ = json.Unmarshal(re.Data, &data)
	}
	data["pane"] = pane
	data["kept_until"] = until.UTC().Format(time.RFC3339)
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: re.Code, Message: re.Message, Data: b}
}
