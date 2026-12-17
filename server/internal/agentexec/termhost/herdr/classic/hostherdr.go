package classic

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Host drives the client of the session the id names (hostherdr_sessions.go).
// Fields stay exported only so the node's type alias and its white-box tests
// can construct the host directly; production code uses NewHost.
type Host struct {
	C *herdr.Client // the node's own server: its ids are herdr's as they are
	// Named are the account's other running herdr sessions, driven too; nil: C alone (NewSessions).
	Named *Sessions
	// ListProcs overrides the injected process lister; nil uses Deps.ProcLister.
	ListProcs hostproc.Lister

	deps Deps
}

// NewHost is the classic herdr host on c, with the account's named sessions
// when named is non-nil. deps supplies the platform capabilities.
func NewHost(c *herdr.Client, named *Sessions, deps Deps, opts ...Option) *Host {
	h := &Host{C: c, Named: named, deps: deps}
	for _, o := range opts {
		o(h)
	}
	return h
}

// newHerdrHost is the node-compatible constructor used by the shim and tests.
func newHerdrHost(c *herdr.Client, logf func(format string, args ...any)) *Host {
	return NewHost(c, NewSessions(c, logf), Deps{})
}

// herdrHosts is a registry holding only the herdr host on c.
func herdrHosts(c *herdr.Client) *host.Registry {
	return host.NewRegistry(NewHost(c, nil, Deps{}))
}

var (
	_ host.Host         = (*Host)(nil)
	_ host.Watcher      = (*Host)(nil)
	_ host.Launcher     = (*Host)(nil)
	_ host.Organizer    = (*Host)(nil)
	_ host.SlotCloser   = (*Host)(nil)
	_ host.Splitter     = (*Host)(nil)
	_ host.Streamer     = (*Host)(nil)
	_ host.Controller   = (*Host)(nil)
	_ host.FullClienter = (*Host)(nil)
	_ host.Worktreer    = (*Host)(nil)
	_ host.EnvLauncher  = (*Host)(nil)
	_ restingShell      = (*Host)(nil)
)

func (h *Host) Kind() string    { return host.Herdr }
func (h *Host) PaneEnv() string { return herdrPaneEnv }

func (h *Host) Version(ctx context.Context) string { return h.C.Version(ctx) }

// Agent returns the agent in a usable pane. An undetected agent is marked ErrNoAgent.
func (h *Host) Agent(ctx context.Context, pane host.PaneRef) (*host.Agent, error) {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return nil, err
	}
	a, err := agentInHerdrPane(ctx, t)
	if err != nil {
		return nil, err
	}
	out := fromHerdrAgent(t.Session, *a)
	return &out, nil
}

func agentInHerdrPane(ctx context.Context, t Route) (*herdr.Agent, error) {
	a, err := t.C.AgentGet(ctx, t.ID)
	if err != nil {
		return nil, herdrAgentError(err)
	}
	if a.RestoreError != "" {
		return nil, errTerminalFinished
	}
	if a.Agent == "" && a.AgentSession == nil {
		return a, nil
	}
	p, err := t.C.PaneGet(ctx, t.ID)
	if err != nil {
		return nil, herdrPaneError(err)
	}
	if p.RestoreError != "" {
		return nil, errTerminalFinished
	}
	return a, nil
}

func herdrPaneError(err error) error {
	if herdr.IsErrorCode(err, "pane_not_found") {
		return host.Mark(err, errTerminalFinished)
	}
	return err
}

func herdrAgentError(err error) error {
	if herdr.IsErrorCode(err, "agent_not_found") {
		return host.Mark(err, host.ErrNoAgent)
	}
	return herdrPaneError(err)
}

func herdrBeforeInput(err error) error {
	if errors.Is(err, errTerminalFinished) {
		return host.Mark(err, host.ErrNotDelivered)
	}
	return err
}

func (h *Host) Read(ctx context.Context, pane host.PaneRef, o host.ReadOpts) (string, error) {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return "", err
	}
	if o.ANSI {
		text, err := t.C.PaneReadANSI(ctx, t.ID, o.Source, o.Lines)
		return text, herdrPaneError(err)
	}
	text, err := t.C.PaneRead(ctx, t.ID, o.Source, o.Lines)
	return text, herdrPaneError(err)
}

func (h *Host) SendText(ctx context.Context, pane host.PaneRef, text string) error {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return err
	}
	return herdrBeforeInput(herdrPaneError(t.C.PaneSendText(ctx, t.ID, text)))
}

// SendKeys presses the keys in order: by name, but home, end, page up and page down, which herdr 0.9 has no name for
// (send-keys answers invalid_key), go as the bytes an xterm sends for them (orcaKeyBytes) through pane.send_text,
// which writes them as they are (ctrl+End brings a scrolled-up Claude Code back to its end, #4537).
func (h *Host) SendKeys(ctx context.Context, pane host.PaneRef, keys ...string) error {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return err
	}
	var named []string
	flush := func() error {
		if len(named) == 0 {
			return nil
		}
		err := herdrPaneError(t.C.PaneSendKeys(ctx, t.ID, named...))
		named = nil
		return err
	}
	for _, k := range keys {
		b, ok := herdrUnnamedKey(k)
		if !ok {
			named = append(named, k)
			continue
		}
		if err := flush(); err != nil {
			return err
		}
		if err := t.C.PaneSendText(ctx, t.ID, b); err != nil {
			return herdrPaneError(err)
		}
	}
	return flush()
}

// herdrUnnamedKey is the bytes of a key herdr has no name for (home, end, pageup, pagedown, with any modifiers);
// false for the others, which go by name.
func herdrUnnamedKey(k string) (string, bool) {
	name := strings.ToLower(strings.TrimSpace(k))
	switch name[strings.LastIndex(name, "+")+1:] {
	case "home", "end", "pageup", "pagedown":
		return KeyBytes(name)
	}
	return "", false
}

// Prompt submits through agent.prompt, or through separate paste and submit on Windows.
func (h *Host) Prompt(ctx context.Context, pane host.PaneRef, text string) error {
	return h.prompt(ctx, pane, text, runtime.GOOS == "windows")
}

// On Windows, do not delegate multiline input to agent.prompt: the terminal's
// input path may interpret each newline as Enter. Keep the paste and submit
// separate, including for a fresh Claude or a compatible runtime.
func (h *Host) prompt(ctx context.Context, pane host.PaneRef, text string, windows bool) error {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return err
	}
	if windows {
		before, err := agentInHerdrPane(ctx, t)
		if err != nil {
			return herdrBeforeInput(err)
		}
		if before == nil || before.Agent == "" {
			return host.ErrNoAgent
		}
		if before.AgentStatus == "blocked" {
			return host.Mark(host.Mark(host.ErrAgentBlocked, host.ErrNotDelivered), host.ErrDialogOpen)
		}
		if err := t.C.PaneSendText(ctx, t.ID, pasteStart+inertControls(text)+pasteEnd); err != nil {
			return herdrBeforeInput(herdrPaneError(err))
		}
		select {
		case <-ctx.Done():
			return ctx.Err() // pasted, but not submitted: delivery is unknown
		case <-time.After(orcaPasteGap(text)):
		}
		after, err := agentInHerdrPane(ctx, t)
		if err != nil {
			unverified := errors.New(i18n.T(i18n.Default, "node-terminal-input.unverified_after_paste", i18n.Args{"reason": err.Error()}))
			if errors.Is(err, errTerminalFinished) {
				return host.Mark(unverified, errTerminalFinished)
			}
			return unverified
		}
		if after == nil || after.Agent != before.Agent || after.SessionID() != before.SessionID() || after.AgentStatus == "blocked" {
			return errors.New(i18n.T(i18n.Default, "node-terminal-input.changed_after_paste"))
		}
		return herdrPaneError(t.C.PaneSendKeys(ctx, t.ID, "enter"))
	}
	err = t.C.AgentPrompt(ctx, t.ID, text)
	var he *herdr.Error
	if errors.As(err, &he) && he.Code == "agent_not_ready" {
		// herdr 0.9.5 uses the same pre-input refusal for an unknown label and a
		// pending managed launch. Only the reported compatible CLI may take a paste.
		if he.Message == "agent "+t.ID+" is not an active named agent" {
			a, getErr := t.C.AgentGet(ctx, t.ID)
			if getErr == nil && normalizeHerdrAgent(a.Agent) == traexAgent && !a.LaunchPending && a.AgentStatus != "blocked" {
				err = host.Mark(err, host.ErrNoAgent)
			}
		}
		return host.Mark(err, host.ErrNotDelivered)
	}
	if herdr.IsBlocked(err) {
		return host.Mark(host.Mark(host.Mark(err, host.ErrAgentBlocked), host.ErrNotDelivered), host.ErrDialogOpen)
	}
	return herdrBeforeInput(herdrAgentError(err))
}

func (h *Host) PaneProcesses(ctx context.Context, pane host.PaneRef) ([]int, error) {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return nil, err
	}
	pids, err := t.C.PaneProcesses(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	return h.deps.translatePIDs(t.C, pids), nil
}

// PaneForegroundProcesses returns the raw foreground process entries reported by herdr along with
// how herdr's PID namespace relates to this node's (PIDNSSame, PIDNSForeign with ns, or PIDNSUnknown).
func (h *Host) PaneForegroundProcesses(ctx context.Context, pane host.PaneRef) ([]herdr.Process, PIDNSState, string, error) {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return nil, PIDNSUnknown, "", err
	}
	procs, err := t.C.PaneForeground(ctx, t.ID)
	if err != nil {
		return nil, PIDNSUnknown, "", herdrPaneError(err)
	}
	state, ns := h.deps.classifyPIDNS(t.C.PeerPID())
	return procs, state, ns, nil
}

// herdrProcessName names a foreground process by argv0, else argv[0] (herdr 0.9.5+), else its process name.
func herdrProcessName(p herdr.Process) string {
	if p.Argv0 != "" {
		return p.Argv0
	}
	if len(p.Argv) > 0 && p.Argv[0] != "" {
		return p.Argv[0]
	}
	return p.Name
}

// PaneForeground names each foreground program by what it was started as (argv0 / argv[0]), else its process name.
func (h *Host) PaneForeground(ctx context.Context, pane host.PaneRef) ([]string, error) {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return nil, err
	}
	procs, err := t.C.PaneForeground(ctx, t.ID)
	if err != nil {
		return nil, herdrPaneError(err)
	}
	names := make([]string, 0, len(procs))
	for _, p := range procs {
		names = append(names, herdrProcessName(p))
	}
	return names, nil
}

// PaneForegroundArgv reports each foreground process's full argument vector when herdr provides it (0.9.5+), else a
// one-word vector built from argv0/name. Exit detection uses it to recognise Persona's own start wrapper (#21297).
func (h *Host) PaneForegroundArgv(ctx context.Context, pane host.PaneRef) ([][]string, error) {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return nil, err
	}
	procs, err := t.C.PaneForeground(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	argvs := make([][]string, 0, len(procs))
	for _, p := range procs {
		if len(p.Argv) > 0 {
			argvs = append(argvs, p.Argv)
			continue
		}
		name := p.Argv0
		if name == "" {
			name = p.Name
		}
		argvs = append(argvs, []string{name})
	}
	return argvs, nil
}

// PaneShellAtRest reports whether pane holds only an interactive shell at rest: every foreground process is a shell
// not running a script or -c command, and when herdr reports a live shell PID on this machine it has no background or
// stopped child processes.
func (h *Host) PaneShellAtRest(ctx context.Context, pane host.PaneRef) (bool, error) {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return false, err
	}
	shellPID, foreground, err := t.C.PaneShellProcesses(ctx, t.ID)
	if err != nil {
		return false, herdrPaneError(err)
	}
	if len(foreground) == 0 {
		return false, nil
	}
	for _, p := range foreground {
		if !shellProgram(herdrProcessName(p)) {
			return false, nil
		}
		if len(p.Argv) > 1 && hostproc.ShellRunsCommand(p.Argv) {
			return false, nil
		}
	}
	if shellPID > 1 {
		translated, ok := h.deps.translatePID(t.C, shellPID)
		if !ok {
			return false, nil
		}
		shellPID = translated
		readProcs := h.ListProcs
		if readProcs == nil {
			readProcs = h.deps.ProcLister
		}
		if readProcs == nil {
			readProcs = func(context.Context) (map[int]hostproc.Proc, error) {
				return map[int]hostproc.Proc{}, nil
			}
		}
		procs, err := readProcs(ctx)
		if err != nil {
			return false, err
		}
		if _, shellAlive := procs[shellPID]; shellAlive {
			for pid, pr := range procs {
				if pid != shellPID && pr.PPID() == shellPID && !shellPromptHelper(pr.Cmd()) {
					return false, nil
				}
			}
		}
	}
	return true, nil
}

func (h *Host) ReportMetadata(ctx context.Context, pane host.PaneRef, source string, tokens map[string]*string) error {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return err
	}
	return t.C.PaneReportMetadata(ctx, t.ID, source, tokens)
}

// PaneReportResume is herdr.Client.PaneReportResume on the pane's session (herdrresume.go).
func (h *Host) PaneReportResume(ctx context.Context, pane host.PaneRef, source, agent, sessionID string, argv []string) error {
	t, err := h.target(ctx, pane.ID)
	if err != nil {
		return err
	}
	return t.C.PaneReportResume(ctx, t.ID, source, agent, sessionID, argv)
}

// serverID is herdr.Client.ServerID of the server the pane is in; "" when it cannot tell.
func (h *Host) serverID(ctx context.Context, pane host.PaneRef) string {
	t, err := h.target(ctx, pane.ID)
	if err != nil || t.C == nil {
		return ""
	}
	return t.C.ServerID()
}

// serverVersion is herdr.Client.ServerVersion of the server the pane is in; "" when it cannot tell.
func (h *Host) serverVersion(ctx context.Context, pane host.PaneRef) string {
	t, err := h.target(ctx, pane.ID)
	if err != nil || t.C == nil {
		return ""
	}
	return t.C.ServerVersion(ctx)
}

// has runs `herdr <args> --help` once per herdr binary path: whether this herdr knows the command.
func (h *Host) has(cache *SupportCache, args ...string) bool {
	return cache.getOrProbe(h.C.Bin, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, h.C.Bin, append(args, "--help")...).Run() == nil
	})
}
