package node

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"

	"github.com/nwverse/persona/server/internal/host"
	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

// Agents other than Claude Code that Persona starts without Claude's flags: a compatible CLI (on the PATH as traex), and a
// launcher the hub says runs Codex or a compatible CLI (hub.json machines[].launchers, a wrapper the login shell's list does not
// show as one). A Codex launcher the login shell lists starts through codex_start.go instead.

// startOtherAgent opens a new tab in ws (a new space when ""), runs the launcher there (resuming a session when
// resume is set, with the first message as its argument) and waits until the host reports an agent of that kind in
// the tab with a session id that was not running before (or the one resumed).
func (n *Node) startOtherAgent(ctx context.Context, launch host.Launcher, cwd, launcher, kind, prompt, resume, ws, tabName string, options ...modelExecution) (*proto.Session, error) {
	created, err := n.newTab(ctx, launch, cwd, ws, tabName, resume) // retire.go
	if err != nil {
		return nil, err
	}
	pane := created.Pane.String()
	// Exclude existing sessions when the normal scan has to infer a Codex rollout.
	v := n.panes.View()
	existing := make(map[string]bool, v.AgentCount())
	for id := range v.Agents() {
		existing[id] = true
	}
	if err := n.settleShell(ctx, pane); err != nil { // the fresh shell at rest first (shellsettle.go, #2570)
		return nil, n.startTabFailed(ctx, launch, created, ws, resume, err)
	}
	// A Codex wrapper is told to herdr as Codex (hostherdr.go); a compatible CLI is herdr's to detect. The node's
	// directory in front, the assistant's environment left out (agentenv.go).
	shells := n.startPaneShells(ctx, launch, created)
	// The first message keeps its line breaks only in a start file: typed out, the line may meet csh, which runs each
	// line on its own (classic.TypedArg), and Orca does not say which shell it opened.
	argShells := shells
	if !n.startShell(launch).UsesFile(shells...) {
		argShells = nil
	}
	command := n.launcherConfig().LauncherCommand(launcher)
	var model, effort string
	execution := executionOption(options)
	if kind == ompAgent && resume == "" && execution.Model != "" {
		model = execution.Model
		command += " --model " + localShellQuote(model)
	}
	if model != "" || effort != "" {
		if prompt != "" {
			command += " --" // The first message is positional text, even when it begins with a dash.
		}
	}
	cmd := classic.WithHerdrAgent(classic.TypedHerdrAgent(launch, kind, shells...), classic.OtherAgentCommand(command, resume, prompt, argShells...))
	// Not in the agent sandbox (agentsandbox.go).
	secgate.NotePaneStart(n.dir, launcher, &n.managed)
	typed, err := n.starter(ctx, launch).Type(ctx, created, ws, "", withToolEnvCommand(n.agentStartCommand(cmd, localShellQuote, shells...), startflow.ToolEnv(ctx), localShellQuote, shells...), true, shells...) // typedstart.go
	if err != nil {
		return nil, err
	}
	defer typed.Done()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	var grace time.Time // when a family start gives up on the extension reporting the session (pifamily.go)
	for {
		select {
		case <-ctx.Done():
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			shown, _ := n.readPane(cleanupCtx, pane, "recent-unwrapped", 30)
			if strings.TrimSpace(shown) == "" { // A dialog at the top of a tall pane leaves the recent rows blank (#2351).
				shown, _ = n.readPane(cleanupCtx, pane, "visible", 30)
			}
			reclaim := n.canReclaimTimedOutStartPane(cleanupCtx, pane, kind, resume, existing)
			cancel()
			if reclaim {
				n.CloseFailedStartTab(ctx, launch, created, ws, resume)
			}
			return nil, fmt.Errorf("wait for %s session: %w\n%s", kind, ctx.Err(), lastLines(shown, 12))
		case <-ticker.C:
		}
		if err := n.refreshHosts(ctx); err != nil {
			continue
		}
		var id string
		var agent host.Agent
		for candidate, a := range n.panes.View().Agents() {
			if a.PaneID == pane && a.Agent == kind && candidate != "" &&
				((resume == "" && !existing[candidate]) || candidate == resume) {
				id, agent = candidate, a
				break
			}
		}
		if id == "" {
			continue
		}
		if light.IsPiFamily(kind) && id == otherSession(agent) {
			// The host knows the pane but not its session yet: the extension may report it in a moment.
			if grace.IsZero() {
				grace = time.Now().Add(piFamilyIDGrace)
			}
			if time.Now().Before(grace) {
				continue
			}
		}
		id = n.state.StartOtherAgent(id, n.ResolveAlias, startPlaceOf(ctx, launch, pane, id), launcher, cwd, model, effort, resume != "")
		if effort != "" {
			n.noteModes(id, "", effort)
		}
		n.BindPaneSeen(pane, id, time.Now)
		n.reclaimer().NameTab(ctx, pane, id) // the tab was marked before the session was known (personatab.go)
		var session *proto.Session
		panes.WriteCurrent(id, n.ResolveAlias, func(id string) { // this look at the pane may be the scan that names it
			session = n.sessionFor(id, agent)
			session.Agent = kind
			n.holdResume(ctx, launch, pane, id, agentLaunch{Agent: kind, Launcher: launcher, ID: id, Model: model, Effort: effort})
		})
		return session, nil
	}
}

func (n *Node) canReclaimTimedOutStartPane(ctx context.Context, pane, kind, resume string, existing map[string]bool) bool {
	_ = n.refreshHosts(ctx)
	n.mu.Lock()
	defer n.mu.Unlock()
	v := n.panes.View()
	if v.Session(pane) != "" {
		return false
	}
	if n.sessionLaunch.Kept(pane) {
		return false
	}
	for candidate, a := range v.Agents() {
		if a.PaneID == pane && candidate != "" &&
			((resume == "" && !existing[candidate]) || candidate == resume) {
			return false
		}
	}
	return true
}
