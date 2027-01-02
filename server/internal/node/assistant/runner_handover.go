package assistant

import (
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// RunnerRecord is what one node process leaves the next about one runner-hosted conversation. It holds no message
// text except the answer being generated (partial, sent to the hub again on adoption) and no credentials: gate leases
// are keys of local proxy addresses the CLI already holds in its environment.
type RunnerRecord struct {
	// Optional in periodic records only. The sealed v2 entry still carries
	// exactly the existing app-server adapter format.
	AppServer   json.RawMessage `json:"app_server,omitempty"`
	Conv        string          `json:"conv"`
	RunnerPID   int             `json:"runner_pid"`
	RunnerStart string          `json:"runner_start"`
	// LastSeq is the last runner sequence the recording process applied; the next one replays from after it.
	LastSeq         uint64                        `json:"last_seq"`
	Launcher        string                        `json:"launcher"`
	Cwd             string                        `json:"cwd"`
	Born            time.Time                     `json:"born"`
	LastActive      time.Time                     `json:"last_active"`
	ParentTextAt    time.Time                     `json:"parent_text_at,omitzero"`
	Mode            string                        `json:"mode,omitempty"`
	Effort          string                        `json:"effort,omitempty"`
	Model           modelswitch.Execution         `json:"model"`
	Fingerprint     string                        `json:"fingerprint,omitempty"`
	ProcKey         string                        `json:"proc_key,omitempty"`
	SupervisionRole assistantwire.SupervisionRole `json:"supervision_role,omitempty"`
	Instructions    string                        `json:"instructions,omitempty"`
	CatalogDigest   string                        `json:"catalog_digest,omitempty"`
	CanBypass       bool                          `json:"can_bypass,omitempty"`
	Busy            bool                          `json:"busy,omitempty"`
	FinalMessage    bool                          `json:"final_message,omitempty"`
	Context         int                           `json:"context,omitempty"`
	CompactIdleAt   int                           `json:"compact_idle_at,omitempty"`
	DeclaredWindow  int                           `json:"declared_window,omitempty"`
	Tasks           []string                      `json:"tasks,omitempty"`
	TasksObserved   bool                          `json:"tasks_observed,omitempty"`
	CodexRoutine    string                        `json:"codex_routine,omitempty"`
	WritePolicy     proto.AssistantWriteBoundary  `json:"write_policy,omitzero"`
	Categories      string                        `json:"categories,omitempty"`
	CategoriesSet   bool                          `json:"categories_known,omitempty"`
	CategoriesFile  string                        `json:"categories_file,omitempty"`
	CategoriesLive  bool                          `json:"categories_live,omitempty"`
	Guest           bool                          `json:"guest,omitempty"`
	Visitor         bool                          `json:"visitor,omitempty"`
	Origin          string                        `json:"origin,omitempty"`
	Endpoint        string                        `json:"endpoint,omitempty"`
	ClaudeVersion   string                        `json:"claude_version,omitempty"`
	ReplyModel      string                        `json:"reply_model,omitempty"`
	Partial         string                        `json:"partial,omitempty"`
	InitSeen        bool                          `json:"init_seen,omitempty"`
	Lifecycle       bool                          `json:"lifecycle,omitempty"`
	TUI             bool                          `json:"tui,omitempty"`
	InputJournal    string                        `json:"input_journal,omitempty"`
	InputLaunch     string                        `json:"input_launch,omitempty"`
	CacheBase       string                        `json:"cache_base,omitempty"`
	Gate            bool                          `json:"gate,omitempty"`
	Leases          []larkgate.Lease              `json:"leases,omitempty"`
}

// HostedLauncher binds an external adapter record to the launcher that produced it.
func (rec RunnerRecord) HostedLauncher() string { return rec.Launcher }

// RunnerRecord is p's record now, with cursor as its applied sequence.
func (p *Process) RunnerRecord(cursor uint64, proxy *larkgate.Proxy) RunnerRecord {
	runner := p.RunnerProc()
	s, r, execution := p.Stands()
	execution.StartupContext = nil
	rec := RunnerRecord{Conv: string(s.ID), RunnerPID: runner.Meta().PID, RunnerStart: runner.Meta().StartTime, LastSeq: cursor, Launcher: s.Launcher, Cwd: s.Cwd,
		Born: s.Born.UTC(), LastActive: s.LastActive.UTC(), ParentTextAt: r.ParentTextAt.UTC(), Mode: s.Mode, Effort: s.Effort, Model: execution,
		Fingerprint: s.Fingerprint, ProcKey: s.ProcKey, SupervisionRole: execution.SupervisionRole, CatalogDigest: s.CatalogDigest,
		CanBypass: s.CanBypass, Busy: r.Busy, FinalMessage: r.FinalMessage, Context: r.Context, CompactIdleAt: s.CompactIdleAt, DeclaredWindow: s.DeclaredWindow,
		Tasks: r.Tasks, TasksObserved: r.TasksObserved, CodexRoutine: s.CodexRoutine, WritePolicy: s.WritePolicy,
		Categories: s.Categories, CategoriesSet: s.CategoriesKnown, CategoriesFile: s.CategoriesFile, CategoriesLive: r.CategoriesLive,
		Guest: s.Guest, Visitor: s.Visitor, Origin: s.Origin, Endpoint: s.Endpoint, ClaudeVersion: r.ClaudeVersion, ReplyModel: r.ReplyModel,
		Partial: r.Partial, InitSeen: r.InitSeen, Lifecycle: r.Lifecycle, TUI: s.TUI, InputJournal: s.InputJournal, InputLaunch: s.InputLaunch,
		CacheBase: runner.Endpoints().CacheBase, Gate: runner.Endpoints().GateBase != ""}
	if rec.Gate && proxy != nil {
		rec.Leases = proxy.LeasesOf(rec.Conv)
	}
	return rec
}

// Endpoints is what the recorded runner serves. The gate's forwarder lives in the runner: only "has a gate" matters here.
func (rec RunnerRecord) Endpoints() runnerproto.Endpoints {
	ends := runnerproto.Endpoints{CacheBase: rec.CacheBase}
	if rec.Gate {
		ends.GateBase = "adopted"
	}
	return ends
}

// Each runtime supplies visitor status on restore because it determines which approvals are allowed.
func (rec RunnerRecord) Start(agent string, visitor bool, cmd *exec.Cmd, stdin io.WriteCloser, pidStart string) agentexec.ProcessStart {
	born := rec.Born
	if born.IsZero() {
		born = time.Now()
	}
	return agentexec.ProcessStart{ID: agentexec.SessionID(rec.Conv), Agent: agent, Launcher: rec.Launcher, Cwd: rec.Cwd, Cmd: cmd, Stdin: stdin, PIDStart: pidStart,
		Born: born, LastActive: rec.LastActive, Mode: rec.Mode, Effort: rec.Effort, CanBypass: rec.CanBypass,
		Fingerprint: rec.Fingerprint, ProcKey: rec.ProcKey, CatalogDigest: rec.CatalogDigest,
		CodexRoutine: rec.CodexRoutine, WritePolicy: rec.WritePolicy, Categories: rec.Categories, CategoriesKnown: rec.CategoriesSet, InputJournal: rec.InputJournal, InputLaunch: rec.InputLaunch,
		Origin: rec.Origin, Guest: rec.Guest, Visitor: visitor, CompactIdleAt: rec.CompactIdleAt, DeclaredWindow: rec.DeclaredWindow, Endpoint: rec.Endpoint}
}

// Run is where the recorded process stood, as far as every runtime's record says it.
func (rec RunnerRecord) Run() agentexec.ProcessRun {
	return agentexec.ProcessRun{Busy: rec.Busy, FinalMessage: rec.FinalMessage, Context: rec.Context, ParentTextAt: rec.ParentTextAt,
		Partial: rec.Partial, Tasks: rec.Tasks, TasksObserved: rec.TasksObserved}
}

// RunnerEncoder is the runtime-specific snapshot at the last applied cursor.
type RunnerEncoder func(string, *Process, uint64) ([]byte, error)

// HandoverEncoder applies the same eligibility rule to periodic records, the
// reported inventory and the actual exit.
func (p *Process) HandoverEncoder(encoder func(string) RunnerEncoder) RunnerEncoder {
	if !p.StillHosted() {
		return nil
	}
	return encoder(p.runner.Runtime())
}

// RunnerExit records which of the resident processes actually detached.
// A failed handoff leaves its process in the shutdown set.
type RunnerExit struct {
	processes []*Process
	handed    []bool
}

// TrackRunnerExit returns the tracked runners and the initial outcome of
// each conversation. The host records the final outcomes during handoff.
func TrackRunnerExit(dataDir string, host *sessionexec.ExitHost, procs []*Process, within time.Duration, encoder func(string) RunnerEncoder) (*RunnerExit, map[string]string) {
	exit := &RunnerExit{processes: procs, handed: make([]bool, len(procs))}
	outcomes := make(map[string]string)
	for i, p := range procs {
		r := p.RunnerProc()
		if r == nil {
			continue
		}
		if r.ChildFinished() {
			outcomes[p.ID()] = "finished"
			continue
		}
		outcomes[p.ID()] = "stopped"
		encode := p.HandoverEncoder(encoder)
		if encode == nil {
			continue
		}
		host.Track(p.ID(), sessionhost.ConvID(r.Conv()), r.Runtime(), func() (uint64, bool) {
			cursor, ok := r.HandOff(within)
			if ok {
				exit.handed[i] = true
				p.Gone()
			}
			return cursor, ok
		}, func(cursor uint64) ([]byte, error) { return encode(dataDir, p, cursor) })
	}
	return exit, outcomes
}

func (e *RunnerExit) Remaining() []*Process {
	var rest []*Process
	for i, p := range e.processes {
		if !e.handed[i] {
			rest = append(rest, p)
		}
	}
	return rest
}

// ReleaseUnrestored closes the sole attached reader before removing its
// record and yielding the host session. No second reader can take it over.
func ReleaseUnrestored(ctx context.Context, host sessionhost.Host, e sessionhost.Hosted, stream sessionhost.Stream, retire func()) error {
	_ = stream.Close()
	retire()
	return host.Release(ctx, e.Ref(), "take over failed")
}
