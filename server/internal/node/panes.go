package node

import (
	"cmp"
	"context"
	"errors"
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// Bind the browser to this connection's existing placement and terminal owners.
func (n *Node) browser() scan.Browser {
	return scan.New(n.hosts, &n.panes).Browser(&n.mu, &n.terminals, n.state, n.home, n.refreshHosts)
}

func init() {
	nodeRPC(nodeproto.MethodPanesHome, func(n *Node, ctx context.Context, request nodeproto.PanesHomeRequest) (proto.NewShellResult, error) {
		return n.browser().OpenHomeShell(ctx, request, n.pathGuard(), &n.homeSpaceMu, n.ensureHerdr)
	})
}

// terminalPane is the pane a terminal call is about: the pane named by a "pane:" address when the host has it, else
// the pane of the agent session id.
func (n *Node) terminalPane(ctx context.Context, id string) (string, error) {
	if pane, ok := strings.CutPrefix(id, scan.PanePrefix); ok {
		return n.browser().ShellPane(ctx, pane)
	}
	pane, err := n.terminalRoutes().PaneFor(ctx, id)
	if err != nil {
		if p, ok := n.reclaimer().KeptPane(id); ok { // a stopped agent's terminal: the shell it left (stopped.go, #4754)
			return p.PaneID, nil
		}
	}
	return pane, err
}

func (n *Node) newShell(ctx context.Context, kind, ws, dir string) (proto.NewShellResult, error) {
	start, err := scan.ShellFolder(n.pathGuard(), dir)
	if err != nil {
		return proto.NewShellResult{}, err
	}
	return n.browser().NewShell(ctx, spaceHostKind(kind), ws, start, start != "" && n.isRuntimeWorkspace(ws), n.tabLabels)
}

// spaceHostKind is the kind of host a space action names (git, a shell, a worktree in a workspace): a terminal host's or
// an engine's as it is, any other "" (no kind: the default engine's, or the host that lists the workspace). A space can
// hold the sessions of several apps (folderspace.go): a client that takes the space's kind from one of its sessions
// (claude_desktop, codex_app, a runtime's) still means the terminal workspace the space is.
func spaceHostKind(kind string) string {
	if engine := runtimeowner.IsEngine(kind); engine || slices.Contains(host.Kinds, kind) {
		return kind
	}
	return ""
}

// closePane closes a pane: an agent's goes through the session close (it is asked to quit first), a shell's is closed
// as it is. In a tab with more panes only the pane goes; in a tab with one, the tab (the host's own rule).
func (n *Node) closePane(ctx context.Context, pane string) error {
	p, err := n.browser().ListedPane(ctx, pane)
	if err != nil {
		return err
	}
	if id := n.sessionOfPane(pane); id != "" {
		release := n.execution().Recovery().Take(id)
		defer release()
		unlock := n.execution().Writes().Take(id)
		defer unlock()
		return n.stops().Close(ctx, id, proto.StopUser, nil)
	}
	n.mu.Lock()
	mark := n.terminals.Owner(n.state, n.panes.View(), p)
	n.mu.Unlock()
	if validID(mark) {
		release := n.execution().Recovery().Take(mark)
		defer release()
		if err := n.SaveStopCause(ctx, mark, proto.StopUser); err != nil {
			return err
		}
		defer n.state.Stopped(mark, proto.StopUser)
	}
	org, ref, err := scan.PaneCap[host.Organizer](n.hosts, pane)
	if err != nil {
		return err
	}
	if err := org.Close(ctx, ref, p.WorkspaceID, p.TabID); err != nil {
		return scan.HostFailure(ctx, "pane_close_failed", err)
	}
	_ = n.refreshHosts(ctx)
	return nil
}

// sessionOfPane is the agent session bound to a pane ("" for a plain shell); the same one every time when two claim it.
func (n *Node) sessionOfPane(pane string) string { return sessionInPane(n.panes.View(), pane) }

// paneCallerIn is the agent session running in pane as v has it: the one the host shows there, else the one its hooks
// bound it to.
func paneCallerIn(v panes.View, pane string) string {
	if pane == "" {
		return ""
	}
	return cmp.Or(sessionInPane(v, pane), v.Session(pane))
}

func sessionInPane(v panes.View, pane string) string {
	best := ""
	for id, a := range v.Agents() {
		if a.PaneID == pane && (best == "" || id < best) {
			best = id
		}
	}
	return best
}

// ── run an agent in a plain shell pane ───────────────────

type adoptedPaneKey struct{}

// adopted is the pane a user picked for a start, and the programs in front of it (its shell).
type adopted struct {
	created *host.Created
	shells  []string
}

// withAdoptedPane makes a start use the pane a user picked instead of opening a tab (newTab); shells are the programs
// in front of it.
func withAdoptedPane(ctx context.Context, c *host.Created, shells []string) context.Context {
	return context.WithValue(ctx, adoptedPaneKey{}, adopted{c, shells})
}

// adoptedPane is the pane a start was told to use, nil for a start that opens its own tab.
func adoptedPane(ctx context.Context) *host.Created {
	a, _ := ctx.Value(adoptedPaneKey{}).(adopted)
	return a.created
}

// paneShells are the shells that read what a start types (typedHerdrAgent): the programs in front of the pane the
// user picked, else the shell the host opened, falling back to herdr's shell when the host does not report one.
func paneShells(ctx context.Context, created *host.Created) []string {
	if a, ok := ctx.Value(adoptedPaneKey{}).(adopted); ok {
		return a.shells
	}
	if created.Shell != "" {
		return []string{created.Shell}
	}
	return []string{termherdr.PaneShell()}
}

// startPaneShells resolves the shell for one start. An adopted pane reuses the foreground answer gathered before the
// start (runAgentInPane, the stopped-session and switch checks), which on Windows turns an innermost PowerShell into
// the new pane's handoff (termherdr.AdoptedPaneShells); a new pane goes through the platform resolver (Windows adds one
// foreground request, then config).
func (n *Node) startPaneShells(ctx context.Context, launch host.Launcher, created *host.Created) []string {
	if _, ok := ctx.Value(adoptedPaneKey{}).(adopted); ok {
		return termherdr.AdoptedPaneShells(paneShells(ctx, created))
	}
	return termherdr.FreshPaneShells(ctx, n.home, launch, created)
}

// runAgentInPane starts an agent of a launcher in a plain shell pane, the way "New Agent" does in a new tab: same
// launcher command, same wait for the session, same binding. The pane has to be at its shell prompt: nothing but a
// shell in front, no agent bound to it. A start that fails leaves the pane as it is (it is not closed: it was not made
// for this).
func (n *Node) runAgentInPane(ctx context.Context, pane, launcher string) (*proto.Session, error) {
	launcher = strings.TrimSpace(launcher)
	if launcher == "" {
		return nil, errors.New("launcher is required")
	}
	if _, err := terminalLauncher(launcher, ""); err != nil { // an app's launcher (claudedesktop_new.go)
		return nil, err
	}
	if strings.HasPrefix(launcher, agyProfilePrefix) {
		return nil, errors.New("agy-profile: managed Antigravity profiles run through the companion, not directly in a terminal pane")
	}
	p, err := n.browser().ListedPane(ctx, pane)
	if err != nil {
		return nil, err
	}
	// Serialize the whole start with any other work-agent start or abandoned-start cleanup for this pane. The first
	// listedPane was only a cheap lookup; read it again after the wait before trusting the occupancy checks below.
	unlock := n.execution().Writes().Take(startflow.PaneLockPrefix + p.PaneID)
	defer unlock()
	p, err = n.browser().ListedPane(ctx, pane)
	if err != nil {
		return nil, err
	}
	if p.Agent != "" || n.sessionOfPane(pane) != "" {
		return nil, sessionexec.Refusal("pane_has_agent", i18n.T(i18n.From(ctx), "rpc-errors.pane_has_agent"), nil)
	}
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return nil, err
	}
	launch, err := n.launcherFor(n.defaultKind())
	if err != nil {
		return nil, err
	}
	if launch.(host.Host).Kind() != h.Kind() {
		return nil, termhost.Unsupported(h)
	}
	f, ok := h.(host.ForegroundNamer)
	if !ok {
		return nil, termhost.Unsupported(h)
	}
	// herdr on Windows names only the pane's own shell: what runs inside it comes from this machine's processes, and
	// its PowerShell is a shell at its prompt (panefront.go, #9854).
	read, atPrompt := f.PaneForeground, shellProgram
	if hh, ok := h.(*herdrHost); ok && windowsHerdrFront {
		read = func(ctx context.Context, p host.PaneRef) ([]string, error) { return herdrPaneFront(hh, ctx, p) }
		atPrompt = windowsPromptShell
	}
	names, err := read(ctx, ref)
	if err != nil {
		return nil, host.Mark(sessionexec.Refusal("pane_foreground_unknown", i18n.T(i18n.From(ctx), "rpc-errors.pane_foreground_unreadable", i18n.Args{"detail": err.Error()}),
			map[string]any{"reason": "unreadable", "detail": err.Error()}), err)
	}
	if len(names) == 0 {
		return nil, sessionexec.Refusal("pane_foreground_unknown", i18n.T(i18n.From(ctx), "rpc-errors.pane_foreground_unknown"), nil)
	}
	for _, name := range names {
		if !atPrompt(name) {
			return nil, sessionexec.Refusal("pane_not_at_prompt", i18n.T(i18n.From(ctx), "rpc-errors.pane_not_at_prompt", i18n.Args{"program": name}),
				map[string]any{"program": name})
		}
	}
	cwd := scan.PaneDir(p)
	if cwd == "" {
		return nil, sessionexec.Refusal("pane_directory_unknown", i18n.T(i18n.From(ctx), "rpc-errors.pane_directory_unknown"), nil)
	}
	created := &host.Created{SlotID: p.TabID, SpaceID: p.WorkspaceID, Pane: ref}
	return n.start(withAdoptedPane(ctx, created, names), cwd, launcher, "", "", p.WorkspaceID, "", "", "", "", "")
}

// agyPaneFacts copies the ownership rows for pane from one pane view while the
// node lock is held, so the agy decision never reads a view that changed mid-call.
func (n *Node) agyPaneFacts(pane string) agy.PaneFacts {
	var f agy.PaneFacts
	n.mu.Lock()
	defer n.mu.Unlock()
	v := n.panes.View()
	if f.CallerID = paneCallerIn(v, pane); f.CallerID != "" {
		f.CallerOwnsLaunch = n.state != nil && n.state.OwnsLaunch(f.CallerID)
		a, ok := v.AgentOK(f.CallerID)
		f.CallerFound, f.CallerAgent = ok, a.Agent
	}
	f.AgentTerms = n.terminals.OpenedFor(pane)
	_, f.PendingID = n.terminals.Pending(pane)
	collect := func(seq iter.Seq[host.Agent]) []agy.PaneRow {
		var out []agy.PaneRow
		for p := range seq {
			if p.PaneID != pane {
				continue
			}
			out = append(out, agy.PaneRow{
				Agent:         p.Agent,
				RestoreFailed: p.RestoreFailed,
				Owned:         n.terminals.Owner(n.state, v, p) != "",
			})
		}
		return out
	}
	f.HostRows = collect(v.HostAgents())
	f.LayoutRows = collect(v.AllLayoutPanes())
	return f
}

// ompFallbackPanes are the live omp panes known only by their fallback ids.
func (n *Node) ompFallbackPanes() []light.LivePane {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.listPolicy.FallbackPanes(n.panes.View())
}

// settleAgy settles one agy look under the node lock, the lock a clear ends the binding and its alias under, and
// records the shown conversation in the agy owner when the pane took the binding: neither comes back alone.
func (n *Node) settleAgy(id, pane string, look panes.AgyLook, next panes.AgyBinding) panes.AgySettled {
	n.mu.Lock()
	defer n.mu.Unlock()
	settled := n.panes.SettleAgy(id, pane, look, next)
	if settled == panes.AgyTaken && next.Conversation() != "" {
		n.agyLocal.MarkShown(id, next.Conversation(), time.Now())
	}
	return settled
}

// rememberAgyPanes keeps, as of now, the conversation each pane row in shown shows, and answers the remembered rows
// absent from this pass, most recent first. The cleared conversations and the memory are read and written under one
// node lock: a clear ends both, and a pass that began before it must not bring the alias back.
func (n *Node) rememberAgyPanes(shown map[string]string, now time.Time) map[string][]string {
	n.mu.Lock()
	defer n.mu.Unlock()
	v := n.panes.View()
	cleared := map[string]bool{}
	for id, conversation := range shown {
		for pane := range v.AgyClearedIn(conversation) {
			if otherSession(host.Agent{Agent: agyAgent, PaneID: pane}) == id {
				cleared[id] = true
			}
		}
	}
	return n.agyLocal.RememberShown(shown, cleared, now)
}
