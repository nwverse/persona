package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// Persona's report-only hooks and scoped Agent MCP server serve Agents using Antigravity in any terminal engine (#22019, #35774).
// The versioned native plugin owns its files; other global hook groups and MCP configs are left alone.
const (
	agyHooksGroup     = runtimeextras.AgyHooksGroup
	agyPluginManifest = runtimeextras.AgyPluginManifest
)

func agyPluginFile(path, name string) string { return runtimeextras.AgyPluginFile(path, name) }

// agyHookTimeout is agy's limit for a Persona entry (seconds); the hook gives up sooner (nodeclient.RunAgyHook).
const agyHookTimeout = 5

// agyHooksOffFile, in the node's directory, says the person removed the entries and the node must not put them back.
const agyHooksOffFile = "agy-hooks.off"

// agyHooksFile is agy's global hooks file: <agy config>/hooks.json beside the data directory
// (~/.gemini/antigravity-cli and ~/.gemini/config by default; the companion's plugins sit there too).
func (n *Node) agyHooksFile() string {
	return agy.HookFile(n.agyDataRoot())
}

// agyInstalled says agy is on this computer: its data directory or config directory is there, or the program is found.
func (n *Node) agyInstalled() bool {
	return agy.HookInstalled(n.agyDataRoot(), filepath.Dir(n.agyHooksFile()))
}

// agyHookCommand is the command of one entry on this computer.
func agyHookCommand(bin, dir, home, event string) string {
	return agy.HookCommand(runtime.GOOS, bin, dir, home, event)
}

func stableAgyHookBin(bin, home string) string {
	return stableAgyHookBinIn(bin, "", home)
}

func stableAgyHookBinIn(bin, dir, home string) string {
	return runtimeextras.StableAgyHookBin(bin, dir, home, doctor.ExecName(nodeproto.ProgramPersonaNode), !doctor.SplitProgramsDisabled() && doctor.IsDaemonProgram(bin), doctor.IsExecutableFileInfo)
}

func agyHooksWanted(bin, dir, home string) (json.RawMessage, error) {
	bin = stableAgyHookBinIn(bin, dir, home)
	return runtimeextras.AgyHooksWanted(func(ev string) string { return agyHookCommand(bin, dir, home, ev) }, agyHookTimeout)
}

func installAgyHooks(path string, want json.RawMessage) (bool, error) {
	return runtimeextras.InstallAgyHooks(path, want)
}

func uninstallAgyHooks(path string) (bool, error) {
	return runtimeextras.UninstallAgyHooks(path)
}

func agyHooksState(path string, want json.RawMessage) (string, error) {
	return runtimeextras.AgyHooksState(path, want)
}

// agyHookEnsure runs the plan the agy domain decided for the plugin, before the launch of an agy Agent or at start.
func (n *Node) agyHookEnsure(launch bool) {
	dataRoot := n.agyDataRoot()
	plan := agy.PlanEnsure(agy.EnsureFacts{
		SessionScope: n.sessionScope != nil,
		Launch:       launch,
		Dir:          n.dir,
		Bin:          n.bin,
		Home:         n.home,
		OffFile:      agyHooksOffFile,
		DataRoot:     dataRoot,
	})
	if plan.Reconcile {
		n.reconcileAgyPlugin(plan.Path)
	}
	if plan.Sweep {
		runtimeextras.SweepStaleAgyMCPAliasDirsFor(true, dataRoot, n.logf)
	}
}

func (n *Node) reconcileAgyPlugin(path string) {
	want, err := agyHooksWanted(n.bin, n.dir, n.home)
	if err != nil {
		return
	}
	wantMCP, _ := agyAgentMCPWanted(n.bin, n.dir, n.home)
	hc, mc, he, me := runtimeextras.ReconcileAgyPlugin(path, want, wantMCP)
	if he != nil {
		n.logf("agy hooks (%s): %v", path, he)
	} else if hc {
		n.logf("agy hooks installed in %s", path)
	}
	if me != nil {
		n.logf("agy agent mcp (%s): %v", agyPluginFile(path, "mcp_config.json"), me)
	} else if mc {
		n.logf("agy agent mcp installed in %s", agyPluginFile(path, "mcp_config.json"))
	}
}

// ensureAgyHooks puts Persona's entries into agy's hooks file when agy is here and the person has not removed them.
func (n *Node) ensureAgyHooks() {
	n.agyHookEnsure(false)
}

func agyAgentMCPWanted(bin, dir, home string) (json.RawMessage, error) {
	return runtimeextras.AgyAgentMCPWanted(stableAgyHookBinIn(bin, dir, home), dir, identity.DataDir(home))
}

// agyPaneLive reads the live host row for a pane without taking the node lock.
func (n *Node) agyPaneLive(ctx context.Context, pane string) (*host.Agent, bool) {
	if n.hosts == nil {
		return nil, false
	}
	h, ref, err := n.paneHost(pane)
	if err != nil || h == nil {
		return nil, false
	}
	var a *host.Agent
	if hh, ok := h.(*herdrHost); ok {
		a, err = hh.Pane(ctx, ref)
	} else {
		a, err = h.Agent(ctx, ref)
	}
	if err != nil || a == nil {
		return nil, false
	}
	return a, true
}

// agyHookClearedSource adapts the pane book and the subagent rules to the agy cleared-conversation review.
type agyHookClearedSource struct {
	panes *panes.PaneBook
	env   panebind.Env
}

func (s agyHookClearedSource) ClearedSet(pane string) map[string]bool {
	return s.panes.View().AgyClearedSet(pane)
}

func (s agyHookClearedSource) SubagentOfCleared(conversation string, unchecked map[string]bool) bool {
	return s.env.IsSubagentOfCleared(conversation, unchecked)
}

func (n *Node) isPersonaOwnedAgyPane(ctx context.Context, pane string) bool {
	if n == nil || pane == "" {
		return false
	}
	if n.agyStarting.Has(pane) {
		return true
	}
	switch agy.DecidePane(n.agyPaneFacts(pane)) {
	case agy.PaneAllow:
		return true
	case agy.PaneDeny:
		return false
	}
	return n.probePersonaOwnedAgyPane(ctx, pane)
}

func (n *Node) probePersonaOwnedAgyPane(ctx context.Context, pane string) bool {
	return runtimeextras.ProbeOwnedAgyPane(ctx, 0, func(pctx context.Context) bool {
		a, found := n.agyPaneLive(pctx, pane)
		if !found || a == nil {
			return agy.LiveOwned(agy.LiveFacts{Found: false})
		}
		return agy.LiveOwned(agy.LiveFacts{
			Found:         true,
			RestoreFailed: a.RestoreFailed,
			TabToken:      a.Tokens[reclaim.TabToken],
			Agent:         a.Agent,
		})
	})
}

func (n *Node) authorizeAgyAgentMCP(ctx context.Context, c net.Conn, peerLine []int, req sockRequest, isDesktop bool) bool {
	if n == nil {
		return false
	}
	inRuntime := n.runtimes != nil && func() bool { h, i := n.runtimes.LocalIn(peerLine); return h != nil && i > 0 }()
	isAsst := c != nil && func() bool { _, ok := n.assistantCallers().AssistantCaller(c); return ok }()
	return runtimeextras.AuthorizeAgyAgentMCP(
		runtimeextras.NewAgyAgentAuth(req.Pane, isDesktop, req.Assistant, req.Guest, inRuntime, isAsst).
			WithLineage(peerLine, paneEnvOfPID, n.enginePaneRefs).
			WithOwnedPane(func(p string) bool { return n.isPersonaOwnedAgyPane(ctx, p) }),
	)
}

// ensureAgyHooksForLaunch ensures Persona's entries are in agy's plugin before Persona starts or resumes an agy Agent (#13950, #35774).
func (n *Node) ensureAgyHooksForLaunch() {
	n.agyHookEnsure(true)
}

// AgyHooksCommand is `personad node agy-hooks [status|install|uninstall]`: the entries in agy's hooks file. uninstall
// removes them and keeps the node from putting them back (agyHooksOffFile); install undoes that.
func AgyHooksCommand(args []string, out interface{ Write([]byte) (int, error) }) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := identity.DataDir(home)
	_, bin, err := selfProgram(home, dir)
	if err != nil {
		return err
	}
	sub, err := agy.ParseCLI(args)
	if err != nil {
		return err
	}
	path := agy.HookFile(agyDataRootIn(home))
	if sub == "uninstall" {
		if err := os.WriteFile(filepath.Join(dir, agyHooksOffFile), nil, 0o600); err != nil {
			return err
		}
		changed, err := runtimeextras.UninstallAgyHooks(path)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, agy.UninstallMessage(path, changed))
		return nil
	}
	if sub == "install" {
		_ = os.Remove(filepath.Join(dir, agyHooksOffFile))
	}
	bin = doctor.ResolveNodeProgram(context.Background(), nodeclient.SocketPath(), home, dir, bin)
	want, err := agyHooksWanted(bin, dir, home)
	if err != nil {
		return err
	}
	wantMCP, _ := agyAgentMCPWanted(bin, dir, home)
	if sub == "install" {
		if _, _, he, me := runtimeextras.ReconcileAgyPlugin(path, want, wantMCP); he != nil {
			return he
		} else if me != nil {
			return me
		}
		fmt.Fprintln(out, agy.InstallMessage(path))
		return nil
	}
	state, err := runtimeextras.AgyPluginState(path, want, wantMCP)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, agy.StatusMessage(state, path))
	return nil
}

// agyReportBytes bounds one report's input; the fields are a few hundred bytes.
const agyReportBytes = 8 << 10

func pathUnder(dir, path string) bool { return runtimeextras.PathUnder(dir, path) }

// agyHookKind handles an agy.hook request: it records which conversation the pane is in. A report without a pane or a
// conversation id, or whose transcript is outside agy's data directory, is dropped.
func (n *Node) agyHookKind(req sockRequest) map[string]any {
	var rep nodeclient.AgyReport
	if len(req.Input) > agyReportBytes || json.Unmarshal(req.Input, &rep) != nil || req.Pane == "" {
		return map[string]any{"ok": false}
	}
	identity, ok := nodeclient.ParseAgyReport(rep.Event, agyReportInput(rep))
	if !ok || !n.agyValidTranscriptPath(req.Pane, identity.TranscriptPath) {
		return map[string]any{"ok": false}
	}
	source := agyHookClearedSource{panes: &n.panes, env: n.agyBindEnv(n.agyRootKnownFor)}
	checked := map[string]bool{}
	if agy.Cleared(source, req.Pane, identity.Conversation, "", checked) {
		return map[string]any{"ok": true}
	}
	v := n.panes.View()
	prevAtProbe, boundAtProbe := v.AgyReport(req.Pane).Conversation(), v.AgyBound(req.Pane).Conversation()
	probe := source.env.InspectHookSubagent(identity.Conversation, boundAtProbe, prevAtProbe)
	report := panes.NewAgyReport(identity.Conversation, identity.TranscriptPath, identity.Event, time.Now()).
		WithTurn(rep.PromptDigest, rep.InvocationSteps, rep.Settled).
		WithProcess(nodeclient.AgyLoopbackAddr(rep.LoopbackAddr), rep.PID)
	for poke, done := false, false; !done; {
		if agy.Cleared(source, req.Pane, identity.Conversation, probe.Parent(), checked) {
			break
		}
		seen := n.panes.View().AgyReport(req.Pane).Conversation()
		judged := panes.NewAgyJudged(seen, checked)
		switch act, parent := panebind.DecideSubagentHook(probe, identity.Conversation, seen, prevAtProbe); act {
		case panebind.HookDrop:
			done = true
		case panebind.HookSeedParent:
			done = n.panes.SeedAgyParent(req.Pane, judged, parent, report)
			poke = done
		default:
			poke, done = n.panes.NoteAgyReport(req.Pane, judged, report)
		}
		if poke {
			if sig, ok := n.watcherSignal(host.ParsePane(req.Pane).Kind); ok {
				sig.Poke(false)
			}
		}
	}
	return map[string]any{"ok": true}
}

// agyReportInput is a report in the shape of agy's own hook input, so the node parses it with the hook's parser.
func agyReportInput(rep nodeclient.AgyReport) []byte {
	b, _ := json.Marshal(map[string]string{"conversationId": rep.Conversation, "transcriptPath": rep.TranscriptPath})
	return b
}

const agyHooksCheck = "agy-hooks"

// checkAgyHooks is the doctor's line for Persona's entries in agy's hooks file: installed, missing, or stale (they run a
// program that is not this one). Missing is a warning, not a failure: agy panes then show chat history only through
// herdr's own integration. A node that was told to leave them out (agyHooksOffFile) is fine.
func checkAgyHooks(opts doctor.Options) doctor.Check {
	home, _ := os.UserHomeDir()
	want, wantErr := agyHooksWanted(opts.Bin, opts.Dir, home)
	if wantErr != nil {
		return doctor.Check{Name: agyHooksCheck, Status: doctor.DoctorWarn, Detail: wantErr.Error()}
	}
	wantMCP, _ := agyAgentMCPWanted(opts.Bin, opts.Dir, home)
	state, stateErr := runtimeextras.AgyPluginState(opts.AgyHooksFile, want, wantMCP)
	c := agy.Doctor(agy.DoctorFacts{
		Lang:     opts.Lang,
		Dir:      opts.Dir,
		OffFile:  agyHooksOffFile,
		State:    state,
		StateErr: stateErr,
		Shorten:  doctor.Shorten,
	})
	return doctor.Check{Name: c.Name, Items: c.Items, Status: c.Status, Detail: c.Detail, Hint: c.Hint}
}

// fixAgyHooks is --fix for the check above: writes the entries again when they are missing or stale, unless the person
// removed them or the check is running inside the node RPC (read-only). True when the file changed.
func fixAgyHooks(opts doctor.Options) bool {
	if !agy.FixAllowed(opts.AgyHooksFile, opts.InsideNode, agy.HookOptedOut(opts.Dir, agyHooksOffFile)) {
		return false
	}
	home, _ := os.UserHomeDir()
	want, err := agyHooksWanted(opts.Bin, opts.Dir, home)
	if err != nil {
		return false
	}
	wantMCP, _ := agyAgentMCPWanted(opts.Bin, opts.Dir, home)
	hc, mc, _, _ := runtimeextras.ReconcileAgyPlugin(opts.AgyHooksFile, want, wantMCP)
	return hc || mc
}
