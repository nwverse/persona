package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
)

// pi (docs/integrations/pi.md). A pi in a herdr pane is a herdr session, as a Claude there is: the pane, its space and tab, the
// terminal and the keys are herdr's. Its conversation and its control (send, interrupt, cards, live text) come from
// the Persona extension in that same pi process, a runtime (runtimes.go) that lists the session with the pane it runs
// in; the node joins the two into one row. pi run elsewhere — pi-web, a terminal outside herdr — is only the runtime's.
// A pi session that ran in a terminal and has stopped is resumed in the machine's engine, herdr or Orca (`pi --session`,
// the runtime's resume_argv), never in pi-web.

// piResumeWait is how long a resume in the engine waits for the pi it started to list the session (its extension).
var piResumeWait = 30 * time.Second

// piSession is the session the pi in pane a runs: what herdr's pi integration reported (its session file), else what
// the extension in it said (the pane in its list), else the pane a resume of ours started it in.
func (n *Node) piSession(a host.Agent) string {
	if id := a.SessionID(); id != "" && runtimeowner.ValidID(id) {
		return id
	}
	if id := n.runtimes.SessionInPane(a.PaneID, n.ownPane); id != "" {
		return id
	}
	return n.panes.View().Session(a.PaneID)
}

func (n *Node) mergePiRow(s *proto.Session) {
	r, _, ok := n.runtimes.RowOf(s.SessionID)
	light.MergePiRow(s, r, ok)
}

// resumeInEngine resumes a session its runtime lists offline with a resume_argv (a pi that ran in herdr) in a new tab
// of the engine, waits for the pi it starts to list the session, and sends the phone's message there. Without an engine
// that can start it: refused, nothing sent (it is not handed to pi-web).
func (n *Node) resumeInEngine(ctx context.Context, h *runtimeowner.Conn, id string, argv []string, params json.RawMessage) (any, error) {
	row, _ := h.Row(id)
	return n.resumeInTerminal(ctx, row.Cwd, argv, id, params, func(owner *runtimeowner.Conn) bool { return owner != h })
}

// resumeInTerminal resumes a stopped session in a new tab of the engine, running argv there, waits until a runtime
// other than isNewOwner's owns the session, and sends the phone's message there. The pi family (pi.go, ompdisk.go)
// uses it: a pi from its runtime's resume_argv, an omp from the session file on disk. The default engine's tab: herdr's,
// or Orca's for a pi (#17044), a new terminal in the Orca worktree holding the directory that `cd`s there and runs argv
// (Orca's Run); an omp is not resumed in Orca (resumeOmp).
func (n *Node) resumeInTerminal(ctx context.Context, cwd string, argv []string, id string, params json.RawMessage, isNewOwner func(*runtimeowner.Conn) bool) (any, error) {
	if st, err := os.Stat(cwd); cwd == "" || err != nil || !st.IsDir() {
		return nil, sessionexec.Refusal(termflow.NotRunning, i18n.T(i18n.From(ctx), "rpc-errors.not_running_directory_gone"),
			map[string]any{"reason": termflow.NotRunningDirectoryGone})
	}
	launch, err := hostCap[host.Launcher](n)
	if err != nil {
		return nil, sessionexec.Refusal(engineMissing, i18n.T(i18n.From(ctx), "rpc-errors.engine_resume_unavailable", i18n.Args{"engine": n.defaultEngineName()}),
			map[string]any{"engine": n.defaultKind(), "reason": engineResumeUnavailable})
	}
	ws, err := n.workspaceFor(ctx, launch, cwd)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(n.dir, "tab-start-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "start.json")
	b, _ := json.Marshal(codexstart.StartFile{Argv: nodekit.VisitorArgv(n.bin, id, argv, n.sessionFlags().Visitor)})
	if err := os.WriteFile(file, b, 0o600); err != nil {
		return nil, err
	}
	var created *host.Created
	if ws == "" { // a start's tab, as newTab's (terminal_launch_env.go)
		if created, err = createStartSpaceWithDir(ctx, launch, n.dir, cwd, filepath.Base(cwd)); err == nil && created.SlotID != "" {
			_ = renameSlot(ctx, launch, created.SlotID, scan.TabLabel("", nil))
		}
	} else {
		created, err = createStartSlotWithDir(ctx, launch, n.dir, ws, cwd, scan.TabLabel("", n.tabLabels(ctx, launch, ws)))
	}
	if err != nil {
		return nil, scan.HostFailure(ctx, "terminal_open_failed", err)
	}
	pane := created.Pane.String()
	n.bindings().Forget(pane) // a new tab, as newTab's: no older session's binding of its id stays
	if err := n.settleShell(ctx, pane); err != nil {
		return nil, n.startTabFailed(ctx, launch, created, ws, id, err)
	}
	shells := n.startPaneShells(ctx, launch, created)
	if err := windowsPaneShellError(shells...); err != nil {
		termflow.CloseNewTab(ctx, adoptedPane(ctx) != nil, launch, created, ws)
		return nil, err
	}
	cmd := n.agentStartCommand(localInvocation(n.bin, shellQuote)+" tab-start "+localShellQuote(file), shellQuote, shells...)
	if powerShellPane(shells...) {
		typed, err := n.starter(ctx, launch).Type(ctx, created, ws, "", withToolEnvCommand(cmd, startflow.ToolEnv(ctx), localShellQuote, shells...), true, shells...)
		if err != nil {
			return nil, err
		}
		defer typed.Done()
	} else if err := launch.Run(ctx, created.Pane, cmd); err != nil {
		termflow.CloseNewTab(ctx, adoptedPane(ctx) != nil, launch, created, ws)
		return nil, fmt.Errorf("run %s: %w", argv[0], err)
	}
	n.BindPaneSeen(pane, id, func() time.Time { return time.Time{} }) // the pane is this session's before herdr or the extension says so
	owner, err := light.WaitForExtension(ctx, piResumeWait, func() (*runtimeowner.Conn, bool) {
		r, owner, ok := n.runtimes.RowOf(id)
		return owner, ok && isNewOwner(owner) && r.Status != proto.StatusOffline
	})
	if err != nil {
		return nil, err
	}
	if owner == nil {
		screen, _ := n.readPane(ctx, pane, "recent-unwrapped", 30)
		seconds, tail := int(piResumeWait.Seconds()), lastLines(screen, 12)
		return nil, sessionexec.Refusal(termflow.NotRunning, i18n.T(i18n.From(ctx), "rpc-errors.not_running_resume_timeout", i18n.Args{"seconds": seconds})+"\n"+tail,
			map[string]any{"reason": termflow.NotRunningResumeTimeout, "seconds": seconds, "detail": tail})
	}
	_ = n.refreshHosts(ctx)
	if params == nil {
		return nil, nil
	}
	res, err, _ := n.runtimeHandle(ctx, owner, "session.send", params)
	return res, err
}

// piCLI is pi, and omp with it.
type piCLI struct{ plainCLI }

func (piCLI) live(r *listedPane) liveRow { return piPaneRow{r} }

type piPaneRow struct{ *listedPane }

func (r piPaneRow) merge() { r.n.mergePiRow(&r.s) } // its conversation is the extension's
