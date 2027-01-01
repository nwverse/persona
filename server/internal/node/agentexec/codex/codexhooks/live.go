package codexhooks

import (
	"cmp"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

func (hook Observation) Active() bool {
	return NewHookState(hook.Status, hook.Event, hook.Subagent, hook.At, hook.ParentPID).
		Active(time.Now(), FreshWorking, osproc.AliveMine)
}

var HomeProbes = codexhome.NewHomeIndex(0, 0, 0)

func (n Driver) EnsureCodexHooks(homes []string) {
	if n.Scoped || n.Dir == "" || n.Binary == "" {
		return
	}
	if !Binary(n.Binary) {
		return
	}
	command, err := StableCommand(n.Home, n.Dir, n.Binary)
	if err != nil {
		n.Host.Logf("codex hook launcher: %v", err)
		return
	}
	if command == "" {
		return
	}
	install := func(home string) []string {
		path := filepath.Join(home, "hooks.json")
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
		err := os.MkdirAll(filepath.Dir(path), 0o700)
		if err == nil {
			_, err = InstallHooks(path, command)
		}
		if err != nil {
			n.Host.Logf("codex hooks (%s): %v", path, err)
		}
		return nil
	}
	for _, home := range homes {
		if n.Registry.DirBlocked(home, nil) || n.Registry.TemporaryHome(home) {
			continue
		}
		HomeProbes.Probe(home, time.Now().Add(codexhome.DefaultScanWait), func() []string { return install(home) })
	}
}

type observation struct {
	Report
	Pane, Status string
	Subagent     bool
}

type Observation = observation

func (n Driver) Handle(pane string, input json.RawMessage) bool {
	var report Report
	if n.Registry == nil || len(input) > 16<<10 || json.Unmarshal(input, &report) != nil || n.Host.PaneBlocked(pane) {
		return false
	}
	event := report.Event
	if !slices.Contains(Events[:], event) || !codexrewrite.IsUUID(report.SessionID) ||
		(event == EventPreTool || event == EventPostTool) && report.Tool != EventQuestion {
		return false
	}
	now := time.Now()
	if report.At.IsZero() || report.At.After(now) {
		report.At = now
	}
	path, thread := localpath.StripWinExtendedPath(report.TranscriptPath), report.SessionID
	if child := report.AgentID; codexrewrite.IsUUID(child) && child != thread {
		thread = child
		path = localpath.StripWinExtendedPath(cmp.Or(report.AgentTranscriptPath, path))
	}
	report.Cwd = localpath.StripWinExtendedPath(report.Cwd)
	home := codexhome.CanonicalHome(cmp.Or(report.Home, codexmodel.HomeOf(path), n.DefaultHome), n.Home, realPath)
	if home == "" || !filepath.IsAbs(path) || !strings.HasPrefix(filepath.Base(path), "rollout-") || !strings.EqualFold(codexrewrite.RolloutID(path), thread) ||
		!codexdesktop.PathWithin(realPath(path), filepath.Join(home, "sessions")) {
		path = ""
	} else if st, err := os.Stat(path); err == nil && !st.Mode().IsRegular() {
		path = ""
	}
	if !filepath.IsAbs(report.Cwd) {
		report.Cwd = ""
	}
	if identity.IsAssistantDir(report.Cwd) || !n.Host.Allows(report.Cwd) {
		return false
	}
	origin := codexdesktop.ReadOriginNow(path)
	if origin.Guardian() || origin.Exec() {
		return false
	}
	subagent := report.AgentID != "" || event == EventSubagentStart || event == EventSubagentStop || origin.Sub()
	id := n.Registry.RegisterCanonical(home, thread, path)
	if id == "" {
		return false
	}
	report.TranscriptPath = path
	subagent = n.Record(id, pane, report, subagent, origin.Sub())
	if !subagent && pane != "" {
		n.Host.Signal(host.ParsePane(pane).Kind)
	}
	n.Registry.Notify()
	return true
}

func (n *Book) Get(id string) Observation {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.latest[id]
}

func (n *Book) PruneCodexHooks(now time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for id, o := range n.latest {
		if now.Sub(o.At) > 10*time.Minute && !o.Active() {
			delete(n.latest, id)
		}
	}
	for pane, id := range n.byPane {
		if n.latest[id].Pane != pane {
			delete(n.byPane, pane)
		}
	}
}

func (n *Book) Pane(a host.Agent) string {
	n.mu.Lock()
	id := n.byPane[a.PaneID]
	o := n.latest[id]
	n.mu.Unlock()
	if o.Pane != a.PaneID || !o.Fresh() || a.AgentStatus == proto.StatusOffline {
		return ""
	}
	// A shared daemon can inherit the environment from the pane that launched it. When the host has a
	// foreground PID, require that process or independent confirmation of the thread from the host.
	if a.ForegroundPID > 0 && a.ForegroundPID != o.ParentPID && a.ForegroundPID != o.ShellParentPID && a.SessionID() != o.SessionID {
		return ""
	}
	return id
}

func (o Observation) Fresh() bool { return time.Since(o.At) < FreshWorking }

func (o Observation) Apply(s *proto.Session, activity time.Time, closed string) {
	if s.Cwd == "" {
		s.Cwd = o.Cwd
	}
	if !o.Fresh() || o.Status == "" || activity.After(o.At) ||
		o.Status == proto.StatusIdle && (s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked) ||
		o.TurnID != "" && closed == o.TurnID && o.Status != proto.StatusDone {
		return
	}
	s.Status = o.Status
	if s.Status != proto.StatusBlocked {
		s.AttentionReason = ""
	}
	if s.UpdatedAt.Before(o.At) {
		s.UpdatedAt = o.At.UTC()
	}
}

const FreshWorking = 45 * time.Second

type Registry interface {
	DirBlocked(string, func(string) string) bool
	TemporaryHome(string) bool
	RegisterCanonical(string, string, string) string
	Notify()
}

type Host interface {
	Logf(string, ...any)
	PaneBlocked(string) bool
	Allows(string) bool
	Signal(string)
}

type driver struct {
	*Book
	Registry                       Registry
	Host                           Host
	Home, Dir, Binary, DefaultHome string
	Scoped                         bool
}

type Driver = driver

type Book struct {
	mu     sync.Mutex
	latest map[string]Observation
	byPane map[string]string
}

func (n *Book) Snapshot() map[string]Observation {
	n.mu.Lock()
	defer n.mu.Unlock()
	return maps.Clone(n.latest)
}

func (n *Book) Bindings() map[string]string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return maps.Clone(n.byPane)
}

func (n *Book) Prune(before map[string]string, left []string, restarted map[string]string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	codexhome.PruneStaleHooks(n.byPane, before, left, restarted)
}

func (n *Book) record(id string, o Observation) {
	if n.latest == nil {
		n.latest = make(map[string]Observation)
		n.byPane = make(map[string]string)
	}
	n.latest[id] = o
	if pane := o.Pane; pane != "" && !o.At.Before(n.latest[n.byPane[pane]].At) {
		n.byPane[pane] = id
	}
}

func (n *Book) Record(id, pane string, report Report, subagent, externalChild bool) bool {
	thread, event := report.AgentID, report.Event
	if !codexrewrite.IsUUID(thread) {
		thread = report.SessionID
	}
	n.mu.Lock()
	prior := n.latest[id]
	subagent = subagent || prior.Subagent

	if subagent && (thread != report.SessionID || externalChild || prior.Subagent) && !report.At.Before(prior.At) {
		// Codex can put the parent in session_id and the child in agent_id. Record the child without a pane.
		n.record(id, Observation{Report: report, Subagent: true})
	} else if !subagent && !report.At.Before(prior.At) {
		next := Observation{Report: report, Pane: pane, Status: prior.Status}
		if next.Cwd == "" {
			next.Cwd = prior.Cwd
		}
		switch event {
		case EventStart:
			if next.Status == "" {
				next.Status = proto.StatusIdle
			}
		case EventStop:
			// A user Stop hook can continue the turn.
		case EventInterrupt:
			next.Status = proto.StatusDone
		case EventPrompt, EventPostTool:
			next.Status = proto.StatusWorking
		case EventPreTool:
			next.Status = proto.StatusBlocked
		}
		sameTurn := report.TurnID != "" && prior.TurnID == report.TurnID
		lateTool := sameTurn && event == EventPreTool && report.ToolUseID != "" &&
			prior.Event == EventPostTool && prior.ToolUseID == report.ToolUseID
		latePrompt := sameTurn && event == EventPrompt &&
			(prior.Event == EventPreTool || prior.Event == EventPostTool)
		if !lateTool && !latePrompt && !(sameTurn && prior.Status == proto.StatusDone && next.Status != proto.StatusDone) {
			n.record(id, next)
		}
	}

	n.mu.Unlock()
	return subagent
}

// HookState is one Codex hook report's activity-relevant fields.
type HookState struct {
	status    string
	event     string
	subagent  bool
	at        time.Time
	parentPID int
}

// NewHookState builds a hook snapshot.
func NewHookState(status, event string, subagent bool, at time.Time, parentPID int) HookState {
	return HookState{status: status, event: event, subagent: subagent, at: at, parentPID: parentPID}
}

// HookActive reports whether a hook-backed turn is still active. Long-running
// tools can be quiet for minutes; elapsed time alone never proves their turn
// ended, so a non-stop hook stays active while its parent process is alive.
func (h HookState) Active(now time.Time, freshFor time.Duration, alive func(int) bool) bool {
	active := h.status == proto.StatusWorking || h.status == proto.StatusBlocked || h.subagent &&
		(h.event == EventSubagentStart || h.event == EventPrompt ||
			h.event == EventPreTool || h.event == EventPostTool)
	elapsed := now.Sub(h.at)
	fresh := elapsed >= 0 && elapsed < freshFor
	return active && (fresh || h.event != EventStop && (h.parentPID == 0 || alive == nil || alive(h.parentPID)))
}
