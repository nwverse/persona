package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// The stdio session host (noderunner) for what is not a Claude conversation (docs/operations/node-update.md "Session
// host handover"): the Antigravity companion (companion.mjs), a long-lived host entry that serves no single
// conversation and is listed under a snapshot's companions, and external adapters (persona_ext_*), conversations
// that speak Claude's stream-json through an adapter command. Both run in a runner of their own, so they outlive the
// node process; a hot exit hands them to the next one through the same state machine as every runner
// (runner_handover.go), and what the host does not know travels as the entry's adapter state:
//
//   - a companion: its instance id and its runtime.sock registration (agy.CompanionState);
//   - an external adapter: the adapter protocol version, the target id and its revision, around the conversation's
//     handover record (externalAdapterState).
//
// Nothing here waits for a session to be idle and nothing branches on the platform: the runner keeps the process
// alive, and the next node attaches to it again.

// externalRuntimePrefix starts the runtime of a runner-hosted external adapter: external:<adapter id>.
const externalRuntimePrefix = "external:"

// Adapter state schemas; each is frozen like persona.handover/v2: later versions only add optional fields.
const (
	externalAdapterStateSchema = "persona.external-adapter/v1"
)

// runnerRuntimeOf is the runtime adapter for a runner-hosted conversation's runtime (Runner.Runtime,
// sessionhost.Hosted.Runtime): the registered ones, and every external:<adapter id>. nil for a runtime that is not
// handed over.
func runnerRuntimeOf(runtime string) runnerRuntime {
	if rt := runnerRuntimes[runtime]; rt != nil {
		return rt
	}
	if id, ok := strings.CutPrefix(runtime, externalRuntimePrefix); ok && id != "" {
		return externalRunner{}
	}
	return nil
}

// externalRuntime is the runtime of a runner hosting adapter's conversations.
func externalRuntime(adapter string) string { return externalRuntimePrefix + adapter }

// launchHostedProcess starts child in a runner of its own under dataDir as conv: the stdio host's launch for a
// process the node does not read as a Claude conversation (no gate socket, no prompt cache). The runner keeps it alive
// across node processes; the returned process reads its output until the child ends or the process is handed off.
func launchHostedProcess(parent context.Context, dataDir, conv, runtime string, child runnerproto.Child) (*nodeassistant.Runner, error) {
	if err := runnerPathsFit(dataDir, conv); err != nil {
		return nil, err
	}
	r := nodeassistant.NewRunner(conv, runtime, nil)
	if err := r.Claim(parent, conv); err != nil {
		return nil, err
	}
	if _, err := noderunner.Reclaim(parent, dataDir, conv); err != nil {
		r.Release()
		return nil, err
	}
	binary, err := os.Executable()
	if err != nil {
		r.Release()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	prepared, err := noderunner.Prepare(ctx, binary, dataDir, filepath.Join(dataDir, "logs"), conv, runnerproto.Resources{})
	if err != nil {
		r.Release()
		return nil, err
	}
	r.Prepared(prepared)
	child.Runtime = runtime
	if err := r.Start(ctx, child); err != nil {
		r.Abort()
		return nil, err
	}
	return r, nil
}

// hostedCompanion is a long-lived runner-hosted process this node process supervises that serves no single
// conversation. state is its adapter state, at a hot exit and in its periodic record; dataDir holds its runner.
type hostedCompanion struct {
	runner  *nodeassistant.Runner
	state   func() ([]byte, error)
	dataDir string
}

// liveCompanions are the companions this process supervises now, by their runner's conversation name.
var liveCompanions sync.Map // string -> *hostedCompanion

// companionRestorers rebuild a companion of a runtime in the node that takes it over, around the stream the handover
// attached it through. It returns an error for a companion it cannot keep; the caller releases it.
var companionRestorers = map[string]func(ctx context.Context, n *Node, entry sessionhost.Hosted, s *runnerHostStream) error{
	agy.CompanionRuntime: restoreAgyCompanion,
}

// companionRuntime says whether a runner's recorded runtime is a companion's: the one place a hosted entry's role
// comes from, for the snapshot a hot exit writes, the stdio host's list a take over verifies against, and the crash
// path's records.
func companionRuntime(runtime string) bool {
	_, ok := companionRestorers[runtime]
	return ok
}

// companionRunners binds the shared runner and durable-record operations.
// Selection of the child to recover or release belongs to the bridge.
type companionRunners struct{ dataDir string }

func (r companionRunners) Launch(ctx context.Context, conv, runtime string, spec runnerproto.Child) (*nodeassistant.Runner, error) {
	return launchHostedProcess(ctx, r.dataDir, conv, runtime, spec)
}

func (companionRunners) Attach(e sessionhost.Hosted, client *noderunner.Client, meta runnerproto.Metadata) (*nodeassistant.Runner, error) {
	return adoptRunner(e, &runnerHostStream{client: client, meta: meta})
}

func (companionRunners) Pending() ([]sessionhost.Hosted, bool) {
	runnerHandover.Lock()
	defer runnerHandover.Unlock()
	if p := runnerHandover.pending; p != nil && runnerHandover.adopting {
		return p.snap.Companions, true
	}
	return nil, runnerHandover.adopting
}

func (companionRunners) Armed() bool             { armed, _, _ := runnerHandoverArmed(); return armed }
func (companionRunners) CanTransfer() bool       { return runnerHandoverPossible() }
func (companionRunners) Active(conv string) bool { _, ok := liveCompanions.Load(conv); return ok }
func (companionRunners) Untrack(r *nodeassistant.Runner) {
	if v, ok := liveCompanions.Load(r.Conv()); ok && v.(*hostedCompanion).runner == r {
		liveCompanions.CompareAndDelete(r.Conv(), v)
	}
}

func (companionRunners) Retire(dataDir, conv string) { retireRunnerRecord(dataDir, conv) }
func (r companionRunners) Track(child *nodeassistant.Runner, state func() ([]byte, error)) {
	hc := &hostedCompanion{runner: child, dataDir: r.dataDir, state: state}
	liveCompanions.Store(child.Conv(), hc)
	r.Refresh(child)
}

func (companionRunners) Refresh(child *nodeassistant.Runner) {
	if !runnerHandoverPossible() {
		return
	}
	if v, ok := liveCompanions.Load(child.Conv()); ok && v.(*hostedCompanion).runner == child {
		if err := recordCompanion(v.(*hostedCompanion)); err != nil {
			log.Printf("node: companion %s: handover record: %v", child.Conv(), err)
		}
	}
}

func (companionRunners) HandOff(r *nodeassistant.Runner) ([]byte, uint64, bool) {
	v, ok := liveCompanions.Load(r.Conv())
	if !ok || v.(*hostedCompanion).runner != r {
		return nil, 0, false
	}
	state, err := v.(*hostedCompanion).state()
	if err != nil {
		return nil, 0, false
	}
	cursor, ok := r.HandOffLive(runnerHandoverWithin)
	if !ok {
		return nil, 0, false
	}
	liveCompanions.CompareAndDelete(r.Conv(), v)
	return state, cursor, true
}

type companionRecord = resident.CompanionRecord

// companionRecordDir keeps the companion records beside the conversations' (runnerHandoverDir), apart from them.
func companionRecordDir(dataDir string) string {
	return filepath.Join(runnerHandoverDir(dataDir), "companions")
}

func companionRecordPath(dataDir, conv string) string {
	return filepath.Join(companionRecordDir(dataDir), conv+".json")
}

// companionRecordKey is a companion record's key in runnerRecords.written.
func companionRecordKey(conv string) string { return "companion:" + conv }

// recordCompanion writes c's record unless it is what was written last, or c was handed off or is no longer
// supervised by this process meanwhile.
func recordCompanion(c *hostedCompanion) error {
	r := c.runner
	if c.dataDir == "" || r == nil || r.HandedOff() {
		return nil
	}
	state, err := c.state()
	if err != nil {
		return err
	}
	data, err := json.Marshal(companionRecord{Conv: r.Conv(), Runtime: r.Runtime(), RunnerPID: r.Meta().PID, RunnerStart: r.Meta().StartTime, ChildPID: r.Meta().ChildPID, ChildStart: r.Meta().ChildStartTime,
		LastSeq: r.AppliedCursor(), State: state})
	if err != nil {
		return err
	}
	key := companionRecordKey(r.Conv())
	still := func() bool {
		v, ok := liveCompanions.Load(r.Conv())
		return ok && v.(*hostedCompanion) == c && !r.HandedOff()
	}
	return runnerRecords.Write(key, companionRecordPath(c.dataDir, r.Conv()), data, still)
}

// recordCompanionsOnce refreshes the record of every companion this process supervises (recordRunners).
func recordCompanionsOnce() bool {
	saved := true
	liveCompanions.Range(func(k, v any) bool {
		if err := recordCompanion(v.(*hostedCompanion)); err != nil {
			log.Printf("node: companion %s: handover record: %v", k, err)
			saved = false
		}
		return true
	})
	return saved
}

func readCompanionRecords(dataDir string, logf func(string, ...any)) map[string]companionRecord {
	return resident.ReadCompanionRecords(companionRecordDir(dataDir), companionRuntime, logf)
}

// handOffCompanions lets go of every companion this process supervises for a hot exit's snapshot, each one at the
// exact cursor its output was read to, in the background beside the conversations' own hand off. The function it
// returns waits for that and makes each one a companion entry, with its adapter state, of the runner it runs in
// (onDisk, the runners as the host lists them). It also returns the companions it could not hand over whose runner
// still exists: the exit reclaims them, or the next node would find a runner its snapshot does not list.
func handOffCompanions() sessionexec.CompanionSnapshot {
	var companions []*hostedCompanion
	liveCompanions.Range(func(_, v any) bool {
		companions = append(companions, v.(*hostedCompanion))
		return true
	})
	type handedOff struct {
		c      *hostedCompanion
		cursor uint64
		ok     bool
	}
	results := make([]handedOff, len(companions))
	var wg sync.WaitGroup
	for i, c := range companions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cursor, ok := c.runner.HandOff(runnerHandoverWithin)
			results[i] = handedOff{c, cursor, ok}
		}()
	}
	return func(onDisk map[sessionhost.ConvID]sessionhost.Hosted) (entries []sessionhost.Hosted, release []string) {
		wg.Wait()
		for _, r := range results {
			conv := r.c.runner.Conv()
			liveCompanions.Delete(conv)
			e, found := onDisk[sessionhost.ConvID(conv)]
			if !r.ok {
				if found {
					release = append(release, conv)
				}
				continue
			}
			state, err := r.c.state()
			if err == nil && !found {
				err = errors.New("its runner is not listed")
			}
			if err != nil {
				log.Printf("node: companion %s: not handed over: %v (it will be reclaimed)", conv, err)
				release = append(release, conv)
				continue
			}
			e.Runtime, e.AdapterBlob = r.c.runner.Runtime(), state
			e.Companion = companionRuntime(e.Runtime) // as the host lists it (runnerSessionHost.List)
			e.OutSeq, e.InSeq = r.cursor, 0
			entries = append(entries, e)
			log.Printf("node: companion %s: handed over at seq %d", conv, r.cursor)
		}
		slices.SortFunc(entries, func(a, b sessionhost.Hosted) int { return strings.Compare(string(a.Conv), string(b.Conv)) })
		return entries, release
	}
}

// restoreCompanion takes over one companion entry a handover attached: its runtime rebuilds it, and one that exited,
// or that no runtime of this image can keep, is released.
func (n *Node) restoreCompanion(ctx context.Context, host sessionhost.Host, e sessionhost.Hosted, s sessionhost.Stream) bool {
	conv := string(e.Conv)
	err := fmt.Errorf("no companion runtime %q", e.Runtime)
	rs, ok := s.(*runnerHostStream)
	if !ok {
		err = errors.New("not a runner stream")
	} else if restore := companionRestorers[e.Runtime]; restore != nil {
		if health, perr := host.Probe(ctx, e.Ref()); perr == nil && health.Exited {
			err = errors.New("it exited")
		} else {
			err = restore(ctx, n, e, rs)
		}
	}
	if err != nil {
		_ = s.Close()
		n.logf("companion %s: take over failed (%v): released", conv, err)
		retireRunnerRecord(n.dir, conv)
		if rerr := host.Release(ctx, e.Ref(), "take over failed"); rerr != nil {
			n.logf("companion %s: release after a failed take over: %v", conv, rerr)
		}
		return false
	}
	n.logf("companion %s: taken over at seq %d", conv, e.OutSeq)
	return true
}

// adoptRunner rebuilds the runner process of an attached entry for this node process, reading its output after the
// entry's cursor. It owns the runner's name until the runner ends here or is handed off again.
func adoptRunner(e sessionhost.Hosted, s *runnerHostStream) (*nodeassistant.Runner, error) {
	conv := string(e.Conv)
	r := nodeassistant.NewRunner(conv, e.Runtime, nil)
	if err := r.Claim(context.Background(), conv); err != nil {
		return nil, err
	}
	r.Attach(s.client, s.meta, e.OutSeq)
	return r, nil
}

// restoreAgyCompanion takes over the Antigravity companion for n's runtime host: its bridge supervises it from then on
// under the same instance. A node without a bridge to hand it to releases it.
func restoreAgyCompanion(_ context.Context, n *Node, e sessionhost.Hosted, s *runnerHostStream) error {
	state, err := agy.DecodeCompanionState(e.AdapterBlob)
	if err != nil {
		return err
	}
	rh := n.runtimeHost
	if rh == nil || !rh.autoCompanions {
		return errors.New("no Antigravity bridge on this node")
	}
	return rh.companions.Adopt(e, state, s.client, s.meta)
}

// externalAdapterState is a runner-hosted external adapter conversation's adapter state: the adapter protocol it
// speaks, the target it runs and that target's revision when it started, and the conversation's handover record
// (nodeassistant.RunnerRecord, as for Claude: the adapter speaks Claude's stream-json).
type externalAdapterState struct {
	Schema   string          `json:"schema"`
	Protocol int             `json:"protocol"`
	Adapter  string          `json:"adapter_id"`
	Target   string          `json:"target_id"`
	Revision string          `json:"revision"`
	Record   json.RawMessage `json:"record"`
}

// externalAdapterTarget is what an external adapter conversation was started on (externalAdapterState without the
// record).
type externalAdapterTarget struct {
	protocol                  int
	adapter, target, revision string
}

// externalTargets are the external adapter conversations this process runs in runners, by conversation.
var externalTargets sync.Map // string -> externalAdapterTarget

func encodeExternalAdapterState(t externalAdapterTarget, record []byte) ([]byte, error) {
	return json.Marshal(externalAdapterState{Schema: externalAdapterStateSchema, Protocol: t.protocol, Adapter: t.adapter,
		Target: t.target, Revision: t.revision, Record: record})
}

// decodeExternalAdapterState reads the state of an external adapter conversation and checks that this image can speak
// to it: the same adapter protocol, and a record bound to the launcher identity its adapter and target reserve.
func decodeExternalAdapterState(blob []byte) (externalAdapterTarget, []byte, error) {
	var s externalAdapterState
	if err := json.Unmarshal(blob, &s); err != nil {
		return externalAdapterTarget{}, nil, fmt.Errorf("external adapter state: %w", err)
	}
	if s.Schema != externalAdapterStateSchema {
		return externalAdapterTarget{}, nil, fmt.Errorf("external adapter state schema %q", s.Schema)
	}
	if s.Protocol != proto.ExternalAdapterProtocol {
		return externalAdapterTarget{}, nil, fmt.Errorf("external adapter protocol %d, this node speaks %d", s.Protocol, proto.ExternalAdapterProtocol)
	}
	if s.Adapter == "" || s.Target == "" {
		return externalAdapterTarget{}, nil, errors.New("external adapter state names no target")
	}
	var rec nodeassistant.RunnerRecord
	if err := json.Unmarshal(s.Record, &rec); err != nil {
		return externalAdapterTarget{}, nil, fmt.Errorf("external adapter record: %w", err)
	}
	if rec.Launcher != proto.ExternalLauncherName(s.Adapter, s.Target) {
		return externalAdapterTarget{}, nil, errors.New("external adapter record names another launcher")
	}
	return externalAdapterTarget{protocol: s.Protocol, adapter: s.Adapter, target: s.Target, revision: s.Revision}, s.Record, nil
}

// externalRunner hands an external adapter conversation over: as a Claude conversation (claudeRunner), its record
// wrapped in the adapter's protocol version, target and revision.
type externalRunner struct{}

func (externalRunner) handOff(dataDir string, p *nodeassistant.Process, cursor uint64) ([]byte, error) {
	v, ok := externalTargets.Load(p.ID())
	if !ok {
		return nil, errors.New("no external adapter target recorded")
	}
	record, err := claudeRunner{}.handOff(dataDir, p, cursor)
	if err != nil {
		return nil, err
	}
	return encodeExternalAdapterState(v.(externalAdapterTarget), record)
}

func (externalRunner) restore(ctx context.Context, n *Node, entry sessionhost.Hosted, s *runnerHostStream) (*nodeassistant.Process, error) {
	target, record, err := decodeExternalAdapterState(entry.AdapterBlob)
	if err != nil {
		return nil, err
	}
	if entry.Runtime != externalRuntime(target.adapter) {
		return nil, errors.New("external adapter state names another adapter")
	}
	inner := entry
	inner.AdapterBlob = record
	p, err := claudeRunner{}.restore(ctx, n, inner, s)
	if err != nil {
		return nil, err
	}
	externalTargets.Store(p.ID(), target)
	return p, nil
}
