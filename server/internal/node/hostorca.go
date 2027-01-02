package node

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

type orcaHost struct {
	*orcahost.Host
	c                 *orcahost.Runtime
	scan              func() (map[string][]orca.Proc, error)
	inspectCloseShell func(context.Context, orca.TerminalOwner, int) (orca.Shell, bool)
	termSize          func(context.Context, int) (int, int, error)
	mu                sync.Mutex
	agentTabs         reclaim.OrcaTerminals
	procsCache        orcahost.ProcessCache
	procsAt           time.Time
}

type orcaProcessProbe struct{ *orcaHost }
type orcaLocal struct{ *orcaHost }

func newOrcaEngineHost(logf func(string, ...any)) host.Host {
	return newOrcaHost(orcahost.Client(logf))
}

func newOrcaHost(client *orcahost.Runtime) *orcaHost {
	h := &orcaHost{c: client, scan: orcaScan, inspectCloseShell: orcaCloseInspector().Inspect}
	h.Host = orcahost.New(client, orcaProcessProbe{h}, orcaLocal{h})
	return h
}

func probeOrcaEngine(_ *Node, ctx context.Context) proto.Engine {
	return currentOrca(ctx)
}

func orcaEngine(ctx context.Context, client *orcahost.Runtime) proto.Engine {
	return orcahost.Probe(ctx, client, orcaInstalled)
}

// orcaClient is the Orca runtime node.info asks; tests point it at a fake one.
var orcaClient = orcahost.NewRuntime

// orcaInstalled says whether Orca is on this machine though it may not run, and the version its install says
// (orcahost.Installed); tests point it elsewhere.
var orcaInstalled = orcahost.Installed

// orcaScan is how a new Orca host lists agent processes (tests swap in a fake process table).
var orcaScan = scanOrcaProcs

// Orca's pane variables in the processes of its terminals: the pane key, and the alias Claude Code does not scrub.
const (
	orcaPaneEnv       = nodeclient.OrcaPaneEnv
	orcaLegacyPaneEnv = nodeclient.OrcaLegacyPaneEnv
)

const orcaProcsMaxAge = orcahost.ProcessesMaxAge

var (
	_                 scan.ShellOpener = (*orcaHost)(nil)
	_                 boxProbeHost     = (*orcaHost)(nil)
	errNoOrcaTerminal                  = orcahost.ErrNoTerminal
	errBoxUnfenced                     = orcahost.ErrBoxUnfenced
)

func (orcaProcessProbe) Foreground(pid int) bool { return termhost.OrcaCloseForeground(pid) }
func (orcaProcessProbe) ProcessCwd(ctx context.Context, pid int) string {
	return termhost.OrcaCloseCwd(ctx, pid)
}
func (orcaLocal) PasteGap(text string) time.Duration { return orcaPasteGap(text) }
func (orcaLocal) Missing(err error) error            { return orcaMissing(err) }

func (h *orcaHost) agentWorktreeAt(ctx context.Context, path string) *orcahost.Worktree {
	w, _ := h.AgentWorktreeAt(ctx, path) // status is best effort, removal checks the error
	return w
}
func (h *orcaHost) orcaProjectRootAt(ctx context.Context, worktree *orcahost.Worktree) string {
	return h.ProjectRootAt(ctx, worktree)
}
func (n *Node) orcaAgentWorktreeRemove(ctx context.Context, h *orcaHost, tree *orcahost.Worktree, deleteBranch, force bool) (proto.WorktreeRemoved, bool, error) {
	return h.RemoveAgentWorktree(ctx, tree, deleteBranch, force, func() { _ = n.refreshHosts(ctx, h) })
}

// Processes is a scan of the agent processes no older than maxAge.
func (h *orcaHost) Processes(maxAge time.Duration) (map[string][]orcahost.Process, error) {
	return h.ProcessesIf(maxAge, nil)
}

func (h *orcaHost) ProcessesIf(maxAge time.Duration, commitGuard func(func())) (map[string][]orcahost.Process, error) {
	return h.procsCache.Read(&h.mu, maxAge, &h.procsAt, func() (map[string][]orcahost.Process, error) {
		scan, err := h.scan()
		procs := make(map[string][]orcahost.Process, len(scan))
		for key, list := range scan {
			rows := make([]orcahost.Process, len(list))
			for i, p := range list {
				rows[i] = orcahost.NewProcess(p.Pid(), p.Agent(), p.Cwd(), p.Start(), p.Birth())
			}
			procs[key] = rows
		}
		return procs, err
	}, commitGuard)
}

// ShellName names a terminal's shell from its process (Orca's evidence fence): its argv[0], "-zsh" for a login
// shell, else the user's shell, which Orca opens by default (as a start into a fresh Orca terminal assumes,
// freshPaneShells); "" when neither is known.
func (orcaProcessProbe) ShellName(pid int) string {
	if pid > 0 {
		if argv, err := processArgv(pid); err == nil && len(argv) > 0 && argv[0] != "" {
			return argv[0]
		}
	}
	return termherdr.PaneShell()
}

// Bracketed paste markers, and what an ESC inside the text becomes (Orca's own sanitizeAgentPromptText): an ESC in the
// text could end the paste early and turn the rest into keys.
const (
	pasteStart = "\x1b[200~"
	pasteEnd   = "\x1b[201~"
)

// orcaPasteGap is how long the agent gets to take a paste before the enter that submits it: a base, a little more per
// line, capped.
func orcaPasteGap(text string) time.Duration {
	return min(orcaSubmitGap+time.Duration(strings.Count(text, "\n"))*10*time.Millisecond, time.Second)
}

// orcaSubmitGap is the base of orcaPasteGap.
var orcaSubmitGap = 150 * time.Millisecond

func currentOrca(ctx context.Context) proto.Engine { return orcaEngine(ctx, orcaClient()) }

// orcaMissing is the refusal of a start Orca could not take, err being why (orcaUnreachable): engine_missing naming
// Orca and what to do on the computer (open it, install it, update it), not herdr's words (#17037). The message is
// the default language's; the hub words it in the reader's by its data (engine, reason: apierr's engine_missing).
// Orca's own error is the detail. Nothing was started or typed.
func orcaMissing(err error) error {
	found, _ := orcaInstalled()
	return orca.EngineMissingError(err, orca.EngineMissingReason(err, found))
}

// orcaBotCall answers a call about the computer's bots or whose chats are theirs, and refuses one about a chat of a bot in a blocked folder, whoever has it.
func (n *Node) orcaBotCall(ctx context.Context, method string, raw json.RawMessage) (_ any, _ error, done bool) {
	dirs := n.claudeDirsOwner()
	if !strings.HasPrefix(method, "agentbot.") {
		return orca.AboutChats(ctx, method, raw, orca.NewChats(orcaBookPath, n.codexPool.Inventory, codexhome.SourceID), n.runtimeHost.OrcaBotHomes(), n.sessionFolder, dirs)
	}
	answer, err := n.runtimeHost.OrcaBotCall(ctx, method, raw, orcaClient, orca.KeptBotQuestions(orcaBookPath()), n.inventory.Probe, n.notifySessionsSoon,
		orcahost.BlocksChats(n.Blocked, n.sessionCwd, dirs.BlocksAgents))
	return answer, err, true
}

// orcaDispatchedRow reports a row whose agent was dispatched by Orca by its first prompt: a Claude or Codex transcript
// the node read (orcaWorkerHeads), or an Antigravity conversation its runtime lists is_subagent (the runtime reads the
// preamble; agyRuntime maps an agy pane's session to its runtime row's id).
func (n *Node) orcaDispatchedRow(s *proto.Session, agyRuntime map[string]string) (string, bool) {
	if coordinator, ok := n.orcaHeads.Of(s.SessionID); ok {
		return coordinator, true
	}
	if s.Agent != agyAgent {
		return "", false
	}
	if s.IsSubagent && (s.SourceInstanceID == agyRuntimeID || localAgyCompactionRuntime(n.runtimes.OwnerOf(s.SessionID))) {
		return "", true
	}
	if id := agyRuntime[s.SessionID]; id != "" {
		if row, _, ok := n.runtimes.AgyPaneRuntimeRow(id); ok && row.IsSubagent {
			return "", true
		}
	}
	return "", false
}
