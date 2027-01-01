package tools

import (
	"context"
	"net"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodecmd/localrpc"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/procinfo"
)

type SessionThreads interface {
	ThreadSessions(thread string) []string
	SessionThread(id string) string
	ThreadHomes() (legacy string, homes []string)
}

type ProcessThreads interface {
	ClaudeThread(pid int, parent func(int) (int, error)) (session, thread string, found bool)
	CodexThread(thread string, line []int, parent func(int) (int, error)) (string, bool)
	DesktopPIDs() []int
}

// RuntimeKind is a single hello observation. The desktop exception is only
// available to external desktop hosts, never to a daemon.
type RuntimeKind struct{ agy, desktop bool }

func NewRuntimeKind(runtime, agent string, daemon bool) RuntimeKind {
	desktop := runtime == runtimeextras.AgyDesktopRuntimeID || agent == runtimeextras.AgyDesktopRuntimeID
	return RuntimeKind{agy: runtime == "agy" || agent == "agy" || desktop, desktop: desktop && !daemon}
}

type RuntimeProcesses[H any] interface {
	GuestLocation(string, bool) (string, bool, bool)
	LocalProcess(line, desktopPIDs []int) (host *H, position int, pinned string, kind RuntimeKind)
	LiveOwner(*H, string) bool
	SessionWithSuffix(*H, string, bool) string
}

type AssistantIndex interface{ IsAssistantSession(string) bool }

type Agents[H any] struct {
	workers    Assistants[H]
	terminals  Terminals
	codices    SessionThreads
	threads    ProcessThreads
	local      RuntimeProcesses[H]
	assistants AssistantIndex
	env        func(int) map[string]string
}

func NewAgents[H any](assistants Assistants[H], terminals Terminals, codices SessionThreads, threads ProcessThreads, local RuntimeProcesses[H], index AssistantIndex, env func(int) map[string]string) Agents[H] {
	return Agents[H]{assistants, terminals, codices, threads, local, index, env}
}

// A2ACaller binds a shell or MCP process to a local execution session. The
// requested session alone is never sufficient to read another agent's mailbox.
func (n Agents[H]) A2ACaller(ctx context.Context, c net.Conn, req nodeclient.Request, claimed string) (string, bool) {
	if id, ok := n.workers.AssistantCaller(c); ok {
		p := n.workers.processes.Session(id)
		round := p != nil && p.StartedWith().ToolSet == nodeassistant.W123RoundToolSet
		if round && req.Name != assistantwire.ExpandEventTool {
			return "", false
		}
		return id, true
	}
	pid, err := localrpc.PeerPID(c)
	if err != nil {
		return "", false
	}
	return n.A2AAgentCaller(ctx, pid, procinfo.Parent, req, claimed), false
}

// A2AAgentCallerOf resolves a non-assistant Agent caller from its peer process lineage and environment.
// It never grants assistant authority and never trusts a caller-supplied session_id on its own.
func (n Agents[H]) A2AAgentCallerOf(pid int, parent func(int) (int, error), req nodeclient.Request, claimed string) string {
	return n.A2AAgentCaller(context.Background(), pid, parent, req, claimed)
}

func (n Agents[H]) A2AAgentCaller(ctx context.Context, pid int, parent func(int) (int, error), req nodeclient.Request, claimed string) string {
	line := Lineage(pid, parent)
	// A process inside a connected local runtime's tree (such as Antigravity's companion -> agy acp ->
	// mcp-proxy.mjs / run_command, or Antigravity Desktop's language_server -> run_command / mcp)
	// stays scoped to that runtime so it cannot pivot into another runtime, Codex thread, or ancestor pane.
	if id, inRuntime := n.RuntimeAgentCaller(line, req, claimed); inRuntime {
		return id
	}
	envThread := n.OutermostCodexThread(line)
	if req.CodexThreadID != "" || envThread != "" {
		if req.CodexThreadID != "" && envThread != "" && envThread != req.CodexThreadID {
			return ""
		}
		thread := envThread
		if thread == "" {
			// Request named a Codex thread whose env could not be read from the peer/ancestors
			// (for example, a restricted macOS binary). Accept only when a verified pane in the
			// caller's lineage runs this exact Codex thread — never trust the request alone and
			// never fall back to a stale pane belonging to another session.
			return n.verifiedCodexPaneCaller(ctx, line, req.Pane, req.CodexThreadID, claimed)
		}
		if id, inT3 := n.threads.CodexThread(thread, line, parent); inT3 {
			if id != "" && (claimed == "" || claimed == id || n.CodexSessionMatchesThread(claimed, thread)) {
				return id
			}
			return ""
		}
		if id := n.TaskCodexCaller(thread); id != "" {
			if (claimed == "" || claimed == id) && !n.assistants.IsAssistantSession(id) {
				return id
			}
			return ""
		}
		if id := n.verifiedCodexPaneCaller(ctx, line, req.Pane, thread, claimed); id != "" {
			return id
		}
		if id := n.liveCodexAgentForThread(thread); id != "" && (claimed == "" || claimed == id) && !n.assistants.IsAssistantSession(id) {
			return id
		}
		return ""
	}
	// Prefer a verified live Claude process in the caller's lineage over a pane
	// binding: a pane can be stale after /clear or host a nested Claude process,
	// and sourcePermission attributes permissions to the nearest live Claude PID.
	for _, ancestor := range line {
		if raw, thread, ok := n.threads.ClaudeThread(ancestor, parent); ok {
			if id, ok := n.claudeCallerSession(raw, thread); ok && (claimed == "" || claimed == id || claimed == raw) {
				return id
			}
			return ""
		}
	}
	for _, ancestor := range line {
		if id := n.verifiedPaneAncestor(ancestor, req.Pane, claimed); id != "" {
			return id
		}
		if id := nodeclient.ReadClaudeSessionID(n.terminals.dirs.SessionFile(ancestor)); id != "" && (claimed == "" || claimed == id) && !n.assistants.IsAssistantSession(id) {
			return id
		}
	}
	if req.Pane != "" {
		if id := n.terminals.bindings.PaneSession(req.Pane); id != "" && (claimed == "" || claimed == id) && !n.assistants.IsAssistantSession(id) && n.PaneMatchesHostProcesses(ctx, req.Pane, line) {
			return id
		}
	}
	return ""
}

// claudeCallerSession is the session live claude c calls as: its T3 Code thread (t3codeThreadOf), which Persona lists
// and whose A2A tasks, to-dos and cards these are, else its own Claude session. Nothing the caller says picks it. ok is
// false for an assistant conversation either way: its authority comes only from assistantCaller.
func (n Agents[H]) claudeCallerSession(raw, thread string) (string, bool) {
	if n.assistants.IsAssistantSession(raw) {
		return "", false
	}
	if thread != "" {
		return thread, !n.assistants.IsAssistantSession(thread) && !n.workers.sessions.Carries(thread)
	}
	return raw, true
}

// RuntimeClaudeCaller resolves the nearest live Claude ancestor in line: its T3 Code thread, or when allowOutside
// is true (only report_to_supervisor with no claimed session/Codex thread), its verified outside Claude session.
func (n Agents[H]) RuntimeClaudeCaller(line []int, allowOutside bool) string {
	for _, pid := range line {
		if raw, thread, ok := n.threads.ClaudeThread(pid, procinfo.Parent); ok {
			if id, ok := n.claudeCallerSession(raw, thread); ok && (allowOutside || id != raw) {
				return id
			}
			return ""
		}
	}
	return ""
}

// OutermostCodexThread returns the CODEX_THREAD_ID carried by the ancestor closest to the root in line.
func (n Agents[H]) OutermostCodexThread(line []int) string {
	return runtimeextras.OutermostEnv(line, "CODEX_THREAD_ID", n.env)
}

func (n Agents[H]) T3CodeCodexCaller(line []int, parent func(int) (int, error), req nodeclient.Request) (string, bool) {
	envThread := n.OutermostCodexThread(line)
	if envThread == "" && req.CodexThreadID == "" {
		return "", false
	}
	if envThread == "" || (req.CodexThreadID != "" && envThread != req.CodexThreadID) {
		_, inT3 := n.threads.CodexThread("", line, parent)
		return "", inT3
	}
	return n.threads.CodexThread(envThread, line, parent)
}

func PeerLineage(c net.Conn) []int {
	if c != nil {
		if pid, err := localrpc.PeerPID(c); err == nil {
			return Lineage(pid, procinfo.Parent)
		}
	}
	return nil
}

// CodexSessionMatchesThread reports whether public session id represents raw Codex thread.
func (n Agents[H]) CodexSessionMatchesThread(id, thread string) bool {
	if id == "" || !nodeclient.ValidSessionID(thread) {
		return false
	}
	if id == thread {
		return true
	}
	if n.codices.SessionThread(id) == thread {
		return true
	}
	if strings.HasPrefix(id, "c0de-") {
		legacy, homes := n.codices.ThreadHomes()
		for _, home := range homes {
			if codexhome.SourceID(home, thread, legacy) == id {
				return true
			}
		}
	}
	return false
}

// verifiedPaneAncestor checks whether ancestor belongs to a known Agent pane (matching reqPane when
// provided, or any verified pane on ancestor when the child's environment stripped the pane variable).
func (n Agents[H]) verifiedPaneAncestor(ancestor int, reqPane, claimed string) string {
	match := func(pane string) string {
		if id := n.terminals.bindings.PaneSession(pane); id != "" && (claimed == "" || claimed == id) && !n.assistants.IsAssistantSession(id) {
			return id
		}
		return ""
	}
	if id := runtimeextras.FirstMatchingPaneSession(n.terminals.sources.PanesForPID(ancestor), reqPane, match); id != "" {
		return id
	}
	return runtimeextras.FirstMatchingPaneSession(n.PanesForKnownPID(ancestor), reqPane, match)
}

// verifiedCodexPaneCaller checks whether a verified pane in line runs the exact Codex thread.
// Unlike verifiedPaneAncestor, it refuses any pane whose session does not match thread so a
// shared Codex daemon's stale inherited pane can never be attributed to another thread.
func (n Agents[H]) verifiedCodexPaneCaller(ctx context.Context, line []int, reqPane, thread, claimed string) string {
	if !nodeclient.ValidSessionID(thread) {
		return ""
	}
	matchPane := func(pane string) string {
		if id := n.terminals.bindings.PaneSession(pane); id != "" && n.CodexSessionMatchesThread(id, thread) && (claimed == "" || claimed == id) && !n.assistants.IsAssistantSession(id) {
			return id
		}
		return ""
	}
	for _, ancestor := range line {
		if id := runtimeextras.FirstMatchingPaneSession(n.terminals.sources.PanesForPID(ancestor), reqPane, matchPane); id != "" {
			return id
		}
	}
	for _, ancestor := range line {
		if id := runtimeextras.FirstMatchingPaneSession(n.PanesForKnownPID(ancestor), reqPane, matchPane); id != "" {
			return id
		}
	}
	if reqPane != "" {
		if id := matchPane(reqPane); id != "" && n.PaneMatchesHostProcesses(ctx, reqPane, line) {
			return id
		}
	}
	// HiShell denies other processes' environ. Classic herdr may report only
	// the shell PID (tty_nr is zero), even with Codex running in the pane.
	if osproc.IsHarmonyOS() && n.terminals.hasHosts {
		lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return n.HarmonyCodexCaller(reqPane, thread, claimed, func(pane string) bool {
			return n.terminals.bindings.ShellLineage(lookup, pane, line, n.terminals.nodeLineage())
		})
	}
	return ""
}

// Restrict the fallback to a live Codex binding, never a cached pane, and
// check again after the herdr RPC in case the pane changed hands.
func (n Agents[H]) HarmonyCodexCaller(reqPane, thread, claimed string, verify func(string) bool) string {
	for _, pane := range n.terminals.bindings.LiveTerminals() {
		if reqPane != "" && pane != reqPane {
			continue
		}
		id := n.terminals.bindings.SessionOfPane(pane)
		if id == "" || (claimed != "" && claimed != id) || !n.CodexSessionMatchesThread(id, thread) || n.assistants.IsAssistantSession(id) {
			continue
		}
		codex := n.terminals.panes.View().Agent(id).Agent == "codex"
		if codex && verify(pane) && n.terminals.bindings.SessionOfPane(pane) == id {
			return id
		}
	}
	return ""
}

// liveCodexAgentForThread resolves a live Codex agent entry directly when the Codex rollout index
// has not yet registered thread in n.codices.threads.
func (n Agents[H]) liveCodexAgentForThread(thread string) string {
	if !nodeclient.ValidSessionID(thread) {
		return ""
	}
	if a, ok := n.terminals.panes.View().AgentOK(thread); ok && a.Agent == "codex" {
		return thread
	}
	return ""
}

// RuntimeAgentCaller binds a connected local runtime's non-assistant Agent process (e.g., Antigravity's
// mcp-proxy.mjs / personad mcp or run_command shell calling personad tool, or Antigravity Desktop's
// language_server -> run_command / direct MCP child) to the session owned by that runtime.
// It walks strictly below the runtime/host process outermost-first so a shell's runtime-injected
// conversation binding cannot be overridden by deeper child processes.
func (n Agents[H]) RuntimeAgentCaller(line []int, req nodeclient.Request, claimed string) (string, bool) {
	h, runtimeIdx, pinned, kind := n.local.LocalProcess(line, nil)
	if h == nil || runtimeIdx <= 0 {
		if hosts := n.threads.DesktopPIDs(); len(hosts) > 0 {
			h, runtimeIdx, pinned, kind = n.local.LocalProcess(line, hosts)
		}
	}
	if h == nil || runtimeIdx <= 0 {
		return "", false
	}
	id := pinned
	if id == "" {
		for i := runtimeIdx - 1; i >= 0; i-- {
			env := n.env(line[i])
			if len(env) == 0 {
				continue
			}
			if raw := env["ANTIGRAVITY_CONVERSATION_ID"]; raw != "" && kind.agy {
				id = n.runtimeAgySession(h, kind.desktop, raw)
				break
			}
			if sid := claude.RuntimeEnvSessionID(env, claude.PersonaSessionEnvNames()); sid != "" {
				id = sid
				break
			}
		}
	}
	// A shared MCP stdio server spawned directly by a verified desktop host process (runtimeIdx == 1,
	// no intermediate user shell) may supply a per-call conversation ID from MCP tools/call _meta.
	if req.MCPConversationID != "" {
		if !kind.agy || runtimeIdx != 1 {
			if id == "" {
				return "", true
			}
			if metaID := n.runtimeAgySession(h, kind.desktop, req.MCPConversationID); metaID != id {
				return "", true
			}
		} else if id == "" {
			id = n.runtimeAgySession(h, kind.desktop, req.MCPConversationID)
		} else if metaID := n.runtimeAgySession(h, kind.desktop, req.MCPConversationID); metaID != id {
			return "", true
		}
	}
	owned := false
	if id != "" {
		if kind.desktop || req.Name == "secret_store" { // a closed or historical session never gets a secret_store caller
			owned = n.local.LiveOwner(h, id)
		} else {
			owned = n.workers.owns(h, id)
		}
	}
	if !owned {
		return "", true
	}
	if n.assistants.IsAssistantSession(id) || n.workers.sessions.Carries(id) {
		return "", true
	}
	if claimed != "" && claimed != id {
		return "", true
	}
	return id, true
}

func (n Agents[H]) runtimeAgySession(h *H, desktop bool, raw string) string {
	if !sessionassistant.UUIDPattern.MatchString(raw) {
		return ""
	}
	if desktop {
		desktopID := runtimeextras.AgyDesktopPrefix + strings.ToLower(raw)
		if n.local.LiveOwner(h, desktopID) {
			return desktopID
		}
		return n.local.SessionWithSuffix(h, "-"+strings.ToLower(raw), true)
	}
	standard := "agy-" + raw
	if n.workers.owns(h, standard) {
		return standard
	}
	return n.local.SessionWithSuffix(h, "-"+raw, false)
}

// CLIAgentCaller is the Agent session a command line's call of an Agent's own tool comes from: the one its Codex
// thread names when it names one, else the one in its pane (paneCaller); "" when none is known. The request's own
// session and assistant fields are never read: the node, not the caller, says whose call it is.
func (n Agents[H]) CLIAgentCaller(req nodeclient.Request) string {
	if req.CodexThreadID != "" {
		return n.TaskCodexCaller(req.CodexThreadID)
	}
	return n.terminals.bindings.PaneSession(req.Pane)
}

// Codex's shared daemon can inherit a different pane's environment. A tool's per-turn thread id takes precedence;
// resolve it to exactly one public session, including non-default Codex homes, and never fall back to a stale pane.
func (n Agents[H]) TaskCodexCaller(thread string) string {
	if !nodeclient.ValidSessionID(thread) {
		return ""
	}
	ids := n.codices.ThreadSessions(thread)
	// Identical thread IDs in different Codex homes are ambiguous.
	if len(ids) != 1 {
		return ""
	}
	return ids[0]
}
