package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// The adapter is the only part of the handover that sees a conversation
// process. The coordinator works with runner identities, streams and cursors.
type runnerLeases interface {
	leasesOf(string) []runnerGateLease
}

func (k *assistantKeeper) runnerLeases() runnerLeases {
	if k == nil {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.gp == nil {
		return nil
	}
	return k.gp
}

// handoverCapable: a runner-hosted conversation of a runtime with a handover adapter (runnerRuntimes), whose CLI still
// runs and whose runner this process still reads. Only these are handed over; every other process (direct spawning, a
// CLI that ended) keeps the existing behavior.
func (p *assistantProc) handoverCapable() bool {
	r := p.runner
	if r == nil || runnerRuntimeOf(r.runtime) == nil || r.client == nil || r.handedOff.Load() || r.childFinished() || p.stopped.Load() || !p.attributable() {
		return false
	}
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

// registered: p is a conversation of its owner or of the resident's keeper, not a warm spare or a retired attempt.
func (p *assistantProc) registered() bool {
	o := p.owner.Load()
	if o == nil {
		return false
	}
	o.mu.Lock()
	in := o.processes.BySession[p.id] == p
	o.mu.Unlock()
	if in || o.keeper == nil {
		return in
	}
	o.keeper.mu.Lock()
	defer o.keeper.mu.Unlock()
	return o.keeper.procs[p.id] == p
}

// snapshot is p's record now, with cursor as its applied sequence.
func (p *assistantProc) snapshot(cursor uint64, gp runnerLeases) runnerRecord {
	r := p.runner
	rec := runnerRecord{Conv: p.id, RunnerPID: r.meta.PID, RunnerStart: r.meta.StartTime, LastSeq: cursor, Launcher: p.launcher, Cwd: p.cwd,
		Born: p.born.UTC(), PersonaMCPOnly: p.personaMCPOnly, Categories: p.categories.value, CategoriesSet: p.categories.known, Guest: p.guest,
		WritePolicy: p.writeLaunchPolicy, Origin: p.origin, Endpoint: p.endpoint, TUI: p.tui, CacheBase: r.ends.CacheBase, Gate: r.ends.GateBase != ""}
	p.mu.Lock()
	rec.LastActive = p.lastActive.UTC()
	rec.CatalogDigest = p.catalogDigest
	rec.Mode, rec.Effort, rec.Model, rec.Fingerprint, rec.ProcKey = p.mode, p.effort, p.model, p.fingerprint, p.procKey
	rec.SupervisionRole = p.model.SupervisionRole
	rec.Instructions, rec.CanBypass, rec.Busy, rec.FinalMessage = p.instructions, p.canBypass, p.busy, p.finalMessage
	rec.Context, rec.CompactIdleAt, rec.DeclaredWindow = p.context, p.compactIdleAt, p.declaredWindow
	rec.Tasks, rec.TasksObserved = slices.Clone(p.tasks), p.tasksObserved
	rec.ClaudeVersion, rec.ReplyModel, rec.Partial = p.claudeVersion, p.replyModel, p.partial.String()
	rec.InitSeen, rec.Lifecycle = p.initSeen, p.lifecycle
	p.mu.Unlock()
	rec.Model.StartupContext = nil
	if gp != nil && rec.Gate {
		rec.Leases = gp.leasesOf(p.id)
	}
	return rec
}

// recordRunners keeps the handover records of this process's runner-hosted conversations current until ctx ends. The
// resident runs it beside its connections (AttachWithTransport); when the exit handover gate is closed the periodic
// records are not written (the startup sweep reclaims the runners instead).
func recordRunners(ctx context.Context, keeper *assistantKeeper) {
	tick := time.NewTicker(runnerRecordEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		runnerHandover.Lock()
		frozen := runnerHandover.frozen
		runnerHandover.Unlock()
		if runnerHandoverPossible() && !frozen {
			recordRunnersOnce(keeper)
			recordCompanionsOnce() // sessionhost_external.go
		}
	}
}

func recordRunnersOnce(keeper *assistantKeeper) {
	liveAssistants.Range(func(k, _ any) bool {
		p := k.(*assistantProc)
		if !p.handoverCapable() || !p.registered() {
			return true
		}
		o := p.owner.Load()
		gp := keeper.runnerLeases()
		rec := p.snapshot(p.runner.appliedCursor(), gp)
		// Handed over or ended meanwhile: the final word is not this one's.
		if err := writeRunnerRecord(o.dir, rec, p.handoverCapable); err != nil {
			o.logf("runner conv=%s: handover record: %v", short(p.id), err)
		}
		return true
	})
}

// handoverInventory is every registered, handover-capable conversation this process runs now, sorted.
func handoverInventory() []string {
	var out []string
	liveAssistants.Range(func(k, _ any) bool {
		if p := k.(*assistantProc); p.handoverCapable() && p.registered() {
			out = append(out, p.id)
		}
		return true
	})
	slices.Sort(out)
	return slices.Compact(out)
}

// handOffRunners hands every handover-capable conversation of procs to the next node process through the handover
// state machine (handover.Coordinator.Run) and returns the others, for the caller to stop as before. It runs at a hot
// exit only (stopAll), after the last connection ended. The snapshot stage lets go of each runner at its exact applied
// cursor and writes generation N+1; the spawn stage is the exit itself: the keeper returns once the state machine is
// there, and the process is replaced. Whatever the outcome, the update transaction records what became of each
// conversation.
func (k *assistantKeeper) handOffRunners(procs []*assistantProc) []*assistantProc {
	armed, updateID, dataDir := runnerHandoverArmed()
	if !armed {
		return procs
	}
	for _, p := range procs {
		if o := p.owner.Load(); o != nil && o.dir != "" {
			dataDir = o.dir
			break
		}
	}
	if dataDir == "" {
		return procs
	}
	leases := k.runnerLeases()
	outcomes := map[string]string{}
	var runners []sessionexec.Runner
	handed := make([]bool, len(procs))
	for i, p := range procs {
		if p.runner == nil {
			continue
		}
		if p.runner.childFinished() {
			outcomes[p.id] = "finished"
			continue
		}
		outcomes[p.id] = "stopped"
		if !p.handoverCapable() {
			continue
		}
		r := p.runner
		runners = append(runners, sessionexec.Runner{
			Session: p.id, Conv: sessionhost.ConvID(r.conv), Runtime: r.runtime,
			Detach: func() (uint64, bool) {
				cursor, ok := r.handOff(runnerHandoverWithin)
				if ok {
					handed[i] = true
					liveAssistants.Delete(p)
				}
				return cursor, ok
			},
			Encode: func(cursor uint64) ([]byte, error) {
				return runnerRuntimeOf(r.runtime).handOff(dataDir, p, cursor, leases)
			},
		})
	}
	host := runnerExit(dataDir, runners)
	runRunnerExit(dataDir, updateID, host, handoverWriteHosts(host, exitHerdr(procs)), outcomes)
	var rest []*assistantProc
	for i, p := range procs {
		if !handed[i] {
			rest = append(rest, p)
		}
	}
	return rest
}

// runnerRuntime is what a runtime adds to the stdio host's handover: its protocol state at the handed-off cursor
// (the snapshot entry's adapter blob) and rebuilding its conversation in the node that takes the session over. A
// conversation is handed over only when its runtime has one (handoverCapable).
type runnerRuntime interface {
	// handOff is p's adapter state at cursor, for the snapshot of a hot exit writing to dataDir.
	handOff(dataDir string, p *assistantProc, cursor uint64, gp runnerLeases) ([]byte, error)
	// restore rebuilds entry's conversation in n around the stream the handover attached it through.
	restore(ctx context.Context, n *Node, entry sessionhost.Hosted, s *runnerHostStream) (*assistantProc, error)
}

// runnerRuntimeClaude names a headless Claude conversation hosted in a runner (runnerProcess.runtime).
const runnerRuntimeClaude = "claude"

// runnerRuntimes are the runtimes whose runner-hosted conversations are handed over, by runnerProcess.runtime.
var runnerRuntimes = map[string]runnerRuntime{runnerRuntimeClaude: claudeRunner{}}

// claudeRunner hands a headless Claude conversation over. Its adapter state is its handover record (runnerRecord),
// which a hot exit also leaves as the record file the crash path and an image that predates v2 snapshots read.
type claudeRunner struct{}

func (claudeRunner) handOff(dataDir string, p *assistantProc, cursor uint64, gp runnerLeases) ([]byte, error) {
	rec := p.snapshot(cursor, gp)
	data, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	runnerRecords.Lock()
	delete(runnerRecords.written, rec.Conv) // the final word, written whatever was written before
	runnerRecords.Unlock()
	if err := writeRunnerRecord(dataDir, rec, nil); err != nil {
		log.Printf("node: runner conv=%s: handover record: %v", short(p.id), err)
	}
	return data, nil
}

// restore listens on the conversation's gate socket again at the same path, restores its gate addresses, and
// rebuilds its process around the attached runner from the record.
func (claudeRunner) restore(ctx context.Context, n *Node, entry sessionhost.Hosted, s *runnerHostStream) (*assistantProc, error) {
	var rec runnerRecord
	if err := json.Unmarshal(entry.AdapterBlob, &rec); err != nil {
		return nil, fmt.Errorf("adapter state: %w", err)
	}
	id := string(entry.Conv)
	if rec.Conv != id {
		return nil, errors.New("adapter state names another conversation")
	}
	dataDir := n.dir
	runner := &runnerProcess{conv: id, runtime: entry.Runtime, ends: runnerproto.Endpoints{CacheBase: rec.CacheBase}}
	if err := runnerSlots.acquireRunnerSlot(ctx, id, runner); err != nil {
		return nil, err
	}
	release := func() { runnerSlots.release(runner) }
	cleanup := release
	releaseGates := func() {}
	if rec.Gate {
		if err := noderunner.ReleaseGate(ctx, n.dir, id); err != nil {
			release()
			return nil, fmt.Errorf("gate socket: %w", err)
		}
		_, closeGate, err := n.runnerGateSocket(id)
		if err != nil {
			release()
			return nil, fmt.Errorf("gate socket: %w", err)
		}
		cleanup = func() { closeGate(); release() }
		if len(rec.Leases) > 0 {
			if releaseGates, err = n.gates().restoreLeases(id, rec.Leases); err != nil {
				cleanup()
				return nil, fmt.Errorf("gate addresses: %w", err)
			}
		}
	}
	client, meta := s.client, s.meta
	// Inputs go on numbered above what the runner already wrote to the CLI, whichever node wrote them.
	runnerInputs.Restore(entry.Conv, max(entry.InSeq, client.InSeq()))
	runner.cleanup = cleanup
	runner.retire = func() { retireRunnerRecord(dataDir, id) }
	if rec.Gate {
		runner.ends.GateBase = "adopted" // the forwarder lives in the runner; only "has a gate" matters here
	}
	runner.attach(client, meta, entry.OutSeq)
	cmd := &exec.Cmd{Dir: rec.Cwd}
	if meta.ChildPID > 1 && (meta.ChildStartTime != "" || procStartMark(os.Getpid()) == "") {
		cmd.Process, _ = os.FindProcess(meta.ChildPID)
	}
	var cacheProxy assistantCacheProxy
	if rec.CacheBase != "" {
		cacheProxy = &runnerCache{process: runner, base: rec.CacheBase}
	}
	rec.Model.SupervisionRole = rec.SupervisionRole
	p := &assistantProc{runner: runner, cacheProxy: cacheProxy, id: id, agent: "claude", launcher: rec.Launcher, cwd: rec.Cwd, cmd: cmd, stdin: runner,
		exited: make(chan struct{}), exitDone: make(chan struct{}), ready: make(chan struct{}), stderrDone: make(chan struct{}), born: rec.Born, lastActive: rec.LastActive,
		mode: rec.Mode, effort: rec.Effort, canBypass: rec.CanBypass, model: rec.Model, fingerprint: rec.Fingerprint, procKey: rec.ProcKey,
		instructions: rec.Instructions, catalogDigest: rec.CatalogDigest, personaMCPOnly: rec.PersonaMCPOnly, categories: sessionCategoriesState{value: rec.Categories, known: rec.CategoriesSet},
		writeLaunchPolicy: rec.WritePolicy,
		guest:             rec.Guest, origin: rec.Origin, compactIdleAt: rec.CompactIdleAt, declaredWindow: rec.DeclaredWindow, endpoint: rec.Endpoint, tui: rec.TUI,
		busy: rec.Busy, finalMessage: rec.FinalMessage, context: rec.Context, tasks: slices.Clone(rec.Tasks), tasksObserved: rec.TasksObserved,
		claudeVersion: rec.ClaudeVersion, replyModel: rec.ReplyModel, initSeen: rec.InitSeen, lifecycle: rec.Lifecycle,
		pidStart: meta.ChildStartTime}
	if p.born.IsZero() {
		p.born = time.Now()
	}
	p.partial.WriteString(rec.Partial)
	p.started() // its CLI started long ago, in the earlier process
	p.owner.Bind(n)
	liveAssistants.Store(p, struct{}{})
	if cacheProxy != nil {
		n.cacheWarmPool().put(id, cacheProxy, rec.Launcher, rec.Model, n.executionFingerprint(rec.Launcher, modelExecution{}))
	}
	go watchAssistantStderr(log.New(io.Discard, "", 0), p, runner.stderr)
	go n.readAssistant(p, runner.stdout)
	go n.watchClaudeExit(p, cmd, cacheProxy, func() {}, func() {}, releaseGates)
	return p, nil
}

// restoreRunner rebuilds one attached session through its runtime and puts it in the keeper. A session no runtime
// can rebuild is released: nothing else would ever read it.
func (n *Node) restoreRunner(ctx context.Context, host sessionhost.Host, e sessionhost.Hosted, s sessionhost.Stream) bool {
	if e.Companion {
		return n.restoreCompanion(ctx, host, e, s) // sessionhost_external.go
	}
	conv := string(e.Conv)
	var p *assistantProc
	err := fmt.Errorf("no runtime %q", e.Runtime)
	rs, ok := s.(*runnerHostStream)
	if !ok {
		err = errors.New("not a runner stream")
	} else if rt := runnerRuntimeOf(e.Runtime); rt != nil {
		p, err = rt.restore(ctx, n, e, rs)
	}
	if err != nil {
		_ = s.Close()
		n.logf("runner conv=%s: take over failed (%v): released", short(conv), err)
		retireRunnerRecord(n.dir, conv)
		if rerr := host.Release(ctx, e.Ref(), "take over failed"); rerr != nil {
			n.logf("runner conv=%s: release after a failed take over: %v", short(conv), rerr)
		}
		return false
	}
	n.keeper.mu.Lock()
	n.keeper.procs[p.id] = p
	n.keeper.mu.Unlock()
	n.logf("runner conv=%s: taken over at seq %d", short(p.id), e.OutSeq)
	return true
}

// handoverReport is node.info's handover: the report of the handover this image took its sessions over from (nil:
// none, or a node that does not announce session_host_v1, which the hub then never asks for one).
func (n *Node) handoverReport() *sessionhost.Report {
	if !n.announcesHotUpdate() {
		return nil
	}
	runnerHandover.Lock()
	defer runnerHandover.Unlock()
	if r := runnerHandover.report; r != nil {
		c := *r
		c.Missing, c.Unexpected = slices.Clone(r.Missing), slices.Clone(r.Unexpected)
		return &c
	}
	return nil
}

// runnerInventory is node.info's runners: every runner-hosted conversation this resident process reads (nil for a
// node serving one connection, which keeps no resident keeper).
func (n *Node) runnerInventory() []proto.NodeRunner {
	if n.keeper == nil {
		return nil
	}
	out := []proto.NodeRunner{}
	liveAssistants.Range(func(k, _ any) bool {
		p := k.(*assistantProc)
		if p.handoverCapable() && p.registered() {
			out = append(out, proto.NodeRunner{Session: p.id, RunnerVersion: p.runner.meta.BinaryVersion, Protocol: 1, Since: p.born.UTC()})
		}
		return true
	})
	slices.SortFunc(out, func(a, b proto.NodeRunner) int { return strings.Compare(a.Session, b.Session) })
	return out
}

// runnerCounts is node.info's runners_before and runners_reattached for the hot update this image adopted under:
// both nil without one (or without the capability), explicit zeroes for an empty inventory.
func (n *Node) runnerCounts() (before, reattached *int) {
	if !n.announcesHotUpdate() {
		return nil, nil
	}
	runnerHandover.Lock()
	defer runnerHandover.Unlock()
	tx := runnerHandover.tx
	if tx == nil {
		return nil, nil
	}
	b, r := tx.counts()
	return &b, &r
}

// announcesHotUpdate reports whether this resident node runs the verified session-host deployment flow: it keeps a
// keeper (sessions outlive a connection), can take updates, and hands its hosted sessions over at the update's exit
// (runnerHandoverPossible). Such a node announces only session_host_v1, with node.info.handover for the hub's strict
// verification (devices/deploy_rpc.go). The legacy node_runner_v1 and node_hot_update_v1 capability names are wire
// identifiers retained for older nodes and the Hub's legacy deployment path (removed with deploy_legacy.go);
// the current node no longer announces them. On Windows the gate stays closed while its supervisor's Job Object forbids
// runner breakaway (fail-closed).
func (n *Node) announcesHotUpdate() bool {
	if n.keeper == nil || !runnerHandoverPossible() || n.updater == nil {
		return false
	}
	ok, _ := n.updater.Capability()
	return ok
}

func (n *Node) installRunnerAdoptions() {
	herdr := n.handoverHerdr()
	handoverHerdr.Store(herdr)
	adoption := runnerAdoption{dir: n.dir, version: n.Version, logf: n.logf,
		restore: n.restoreRunner, hosts: func(h sessionhost.Host, snap sessionhost.Snapshot) []sessionhost.Host {
			return handoverReadHosts(h, snap, herdr)
		}}
	adoption.install()
}
