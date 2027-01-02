package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// startSpec is what an async start was asked for: startContinue starts it again under the same id with the same
// arguments, in the tab it stopped in (terminal_answers.go).
type startSpec struct {
	node                                                            *Node
	id                                                              string
	kind, cwd, launcher, prompt, workspaceID, mode, effort, tabName string
	execution                                                       modelswitch.Execution
	echo                                                            *transcriptindex.EchoRecord
	space                                                           *startflow.Space
}

// startAsyncIn prepares a terminal job. State reserves its ID before it can be shown or run.
func (n *Node) startAsyncIn(kind, id, cwd, launcher, prompt, workspaceID, mode, effort, tabName string, execution modelswitch.Execution, echo *transcriptindex.EchoRecord, space *startflow.Space) (*proto.Session, error) {
	if proto.IsExternalLauncher(launcher) {
		return nil, nodeassistant.ExternalRefusal(context.Background(), "adapter_purpose_unsupported")
	}

	if err := execution.Check(launcher); err != nil {
		return nil, err
	}
	if kind == "" && n.defaultKind() == "" { // no host enabled: refused before a starting row shows up on the phone
		return nil, termflow.NoEngineRefusal()
	}
	if id == "" {
		id = newUUID()
	} else if !nodeclient.ValidSessionID(id) {
		return nil, fmt.Errorf("invalid session id %q", id)
	}
	if n.sessionLaunch.Known(id) {
		return nil, fmt.Errorf("session %s is already starting", id)
	}
	cwd, launcher, err := n.checkAsyncStart(cwd, launcher, mode, effort)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	spec := &startSpec{node: n, id: id, kind: kind, cwd: cwd, launcher: launcher, prompt: prompt, workspaceID: workspaceID, mode: mode,
		effort: effort, tabName: tabName, execution: execution, echo: echo, space: space}
	return n.sessionLaunch.Start(id, spec, switchConnection{n}, now)
}

func (spec *startSpec) Reserve(now time.Time) {
	n := spec.node
	// Known from now on: its chat loads empty while it starts (StartingSession) and its watch waits for the transcript.
	// Record the requested model before process creation: decorateState publishes it as requested_model, and an empty
	// string there would tell clients that this explicit start follows the launcher default.
	// Reserve the policy with the row: AgentExposure.ForStart treats a nil policy on a resumed old Persona row as legacy
	// inherit, and the asynchronous start's reserved id must not look like one. Profile discovery (needed only for an
	// allowlist) happens on the start path, not before the starting response.
	policy := mcpcatalog.NewAgentExposure(n.dir, n.home, n.logf).ForNew(spec.launcher, spec.cwd, spec.execution.Visitor)
	taskHost := ""
	if cmp.Or(spec.kind, n.defaultKind()) == host.Orca {
		taskHost = host.Orca
	}
	reserved := recordwire.Reservation{Launcher: spec.launcher, Cwd: spec.cwd, Model: spec.execution.Model, Visitor: spec.execution.Visitor}
	if ts := spec.space; ts != nil {
		reserved.TaskID, reserved.WorkspaceHost, reserved.WorkspaceID, reserved.WorkspaceLabel = ts.TaskID(), taskHost, recordwire.WorkspaceID(ts.ID()), ts.Label()
	}
	n.state.ReserveStart(spec.id, reserved, now, policy)
	n.noteModes(spec.id, spec.mode, spec.effort)
}

func (spec *startSpec) Row(at time.Time) proto.Session {
	return proto.Session{
		SessionID: spec.id, Cwd: spec.cwd, Launcher: spec.launcher, Agent: "claude", Status: proto.StatusIdle, Starting: true,
		StartedByPersona: true, PermissionMode: spec.mode, Effort: spec.effort, UpdatedAt: at, WorkspaceID: spec.workspaceID}
}

func (spec *startSpec) Context() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(startflow.WithHost(context.Background(), spec.kind), spec.node.startWait())
	return spec.space.Context(ctx), cancel
}

func (spec *startSpec) Run(ctx context.Context, pane string) error {
	execution := spec.execution
	if pane != "" {
		execution.InPane = pane
	}
	m := modelExecution{Execution: execution, startEcho: spec.echo, taskSpace: spec.space}
	_, err := spec.node.start(ctx, spec.cwd, spec.launcher, spec.prompt, "", spec.workspaceID, spec.mode, spec.effort, spec.tabName, spec.id, "", m)
	if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		spec.node.logf("start %s: %v", spec.id, err)
	}
	return err
}

func (spec *startSpec) Secret() bool { return spec.execution.SecretTicket != "" }

func (n *Node) checkAsyncStart(cwd, launcher, mode, effort string) (string, string, error) {
	cwd, launcher, err := n.checkStart(cwd, launcher, "", mode, effort, "")
	if err != nil {
		return "", "", err
	}
	return cwd, launcher, n.codexCommands().CheckAsync(context.Background(), launcher)
}
