package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// spareRules is what the CLI of a warm process asks of the start it is kept for.
type spareRules interface {
	// keepsSpare: a process started now can wait for a conversation to come.
	keepsSpare(execution modelExecution) bool
	// spareProfile is the profile that conversation will run in, when none is asked for.
	spareProfile(ctx context.Context, launcher, asked string) (string, error)
}

func (plainCLI) keepsSpare(modelExecution) bool { return true }
func (plainCLI) spareProfile(_ context.Context, _, asked string) (string, error) {
	if asked != "" {
		return "", errors.New(assistantwire.ConfigDirClaudeOnly)
	}
	return "", nil
}

// An interactive Claude Code needs the mode: it would start before its mode is known, and one in print mode would be
// adopted by a conversation that asked for interactive.
func (claudeCLI) keepsSpare(execution modelExecution) bool { return !execution.Interactive }
func (c claudeCLI) spareProfile(ctx context.Context, launcher, asked string) (string, error) {
	return c.n.selectProfile(ctx, "", launcher, asked, false)
}

// TRAE requires the origin at startup.
func (traexCLI) keepsSpare(modelExecution) bool { return false }

// adoptSpareFor supplies the observed catalog and records the boundary of the
// process the seat actually adopted. Only a resolved Claude profile can match.
func (n *Node) adoptSpareFor(cwd, launcher, mode string, selected *string, options ...modelExecution) *nodeassistant.Process {
	execution := executionOption(options)
	writePolicy := n.writes().LaunchPolicy(context.Background(), execution.Execution)
	p := n.processes.Spare()
	if p == nil || mode == proto.ModeBypass && !p.TakesModeEachTurn() {
		return nil
	}
	stale, _ := n.staleCatalog(context.Background(), p, nil)
	with := p.StartedWith()
	need := n.processes.SpareNeed(p, n.dir, selected, agentexec.SpareNeed{
		Cwd: cmp.Or(cwd, with.Cwd), Launcher: cmp.Or(launcher, with.Launcher), Fingerprint: n.executionFingerprint(with.Launcher, execution),
		WritePolicy: writePolicy, Categories: n.preparations.Categories(with.Cwd),
	})
	adopted := n.seat().AdoptSpare(p, stale, need, execution.Execution)
	if adopted != nil {
		n.recordWriteBoundaryStart(adopted.ID(), execution.IsMain, execution.Origin == originInbox, with.WritePolicy)
	}
	return adopted
}

// assistantWarm makes sure a fresh spare process is waiting for the next new conversation.
func (n *Node) assistantWarm(cwd, launcher string, options ...modelExecution) error {
	if executionOption(options).Visitor {
		return nodekit.ErrVisitorWarm
	}
	if proto.IsExternalLauncher(launcher) {
		return nodeassistant.ExternalRefusal(context.Background(), "adapter_purpose_unsupported")
	}
	if n.assistantRuntime(launcher) != nil { // a runtime is running already: nothing to start ahead
		if executionOption(options).ConfigDir != "" {
			return errors.New(assistantwire.ConfigDirClaudeOnly)
		}
		return nil
	}
	execution := executionOption(options)
	if err := execution.checkModel(); err != nil {
		return err
	}
	if launcher == "" || !shellcmd.NameRe.MatchString(launcher) {
		return fmt.Errorf("invalid launcher %q", launcher)
	}
	if err := n.validAssistantModes(context.Background(), launcher, "", execution.Effort); err != nil {
		return err
	}
	if err := n.managed.Ensure(context.Background(), launcher, n); err != nil {
		return err
	}
	// The main chat's spare starts with its window as the main conversation's start carries it (admitAssistant, #7314).
	execution.MainCompactWindow = n.mainWindowOn(launcher, execution.MainCompactWindow)
	agent, err := n.assistantAgent(context.Background(), launcher)
	if err != nil {
		return err
	}
	cli := n.cli(agent)
	if !cli.keepsSpare(execution) {
		old := n.processes.TakeSpare()
		if old != nil {
			old.Stop()
		}
		return nil
	}
	if execution.ConfigDir, err = cli.spareProfile(context.Background(), launcher, execution.ConfigDir); err != nil {
		return err
	}
	if execution.FixedInstructions == "" {
		execution.FixedInstructions, _ = nodeassistant.ReadPreparedInstructions(cwd, !cli.readsClaudeFile())
	}
	writePolicy := n.writes().LaunchPolicy(context.Background(), execution.Execution)
	if old := n.processes.Spare(); old != nil {
		with := old.StartedWith()
		need := n.processes.SpareNeed(old, n.dir, &execution.ConfigDir, agentexec.SpareNeed{
			Cwd: cwd, Launcher: launcher, Fingerprint: n.executionFingerprint(with.Launcher, execution),
			WritePolicy: writePolicy, Categories: n.preparations.Categories(with.Cwd),
		})
		if !n.processes.RefreshSpare(old, need) {
			return nil
		}
	}
	p, err := n.spawnAssistant("", cwd, launcher, false, true, execution)
	if err != nil {
		return err
	}
	if !n.processes.KeepSpare(p) { // a concurrent warm won, or it exited already
		p.Stop()
	}
	return nil
}
