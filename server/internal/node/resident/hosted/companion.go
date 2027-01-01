package hosted

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// A companion serves many sessions. Its runner outlives the node process and
// hands off the applied cursor and adapter state beside conversation records.
// The bridge owns the companion lifecycle (docs/operations/node-update.md).

// Companion is a long-lived runner-hosted process this node process supervises that serves no single
// conversation. state is its adapter state, at a hot exit and in its periodic record; dataDir holds its runner.
type Companion struct {
	runner  *nodeassistant.Runner
	state   func() ([]byte, error)
	dataDir string
}

// liveCompanions are the companions this process supervises now, by their runner's conversation name.
var liveCompanions sync.Map // string -> *Companion

// CompanionRuntime says whether a runner's recorded runtime is a companion's: the one place a hosted entry's role
// comes from, for the snapshot a hot exit writes, the stdio host's list a take over verifies against, and the crash
// path's records.
func CompanionRuntime(runtime string) bool { return runtime == agy.CompanionRuntime }

func Live(id string) (*Companion, bool) {
	v, ok := liveCompanions.Load(id)
	if !ok {
		return nil, false
	}
	return v.(*Companion), true
}
func Range(f func(string, *Companion) bool) {
	liveCompanions.Range(func(k, v any) bool { return f(k.(string), v.(*Companion)) })
}
func (c *Companion) Runner() *nodeassistant.Runner { return c.runner }
func (c *Companion) DataDir() string               { return c.dataDir }
func (c *Companion) State() ([]byte, error)        { return c.state() }

// Runners owns the live process records shared by the companion bridges.
// The process handover gate is read at each refresh, including after adoption.
type Runners struct {
	dataDir     string
	canTransfer func() bool
}

func NewRunners(dataDir string, canTransfer func() bool) Runners {
	return Runners{dataDir, canTransfer}
}

func (r Runners) CanTransfer() bool { return r.canTransfer() }

func (r Runners) Launch(ctx context.Context, conv, runtime string, spec runnerproto.Child) (*nodeassistant.Runner, error) {
	return LaunchHostedProcess(ctx, r.dataDir, conv, runtime, spec)
}

func (Runners) Attach(e sessionhost.Hosted, client *noderunner.Client, meta runnerproto.Metadata) (*nodeassistant.Runner, error) {
	return AdoptRunner(e, NewStream(client, meta))
}

func (Runners) Active(conv string) bool { _, ok := liveCompanions.Load(conv); return ok }
func (Runners) Untrack(r *nodeassistant.Runner) {
	if v, ok := liveCompanions.Load(r.Conv()); ok && v.(*Companion).runner == r {
		liveCompanions.CompareAndDelete(r.Conv(), v)
	}
}

func (Runners) Retire(dataDir, conv string) { RetireRunnerRecord(dataDir, conv) }
func (r Runners) Track(child *nodeassistant.Runner, state func() ([]byte, error)) {
	hc := &Companion{runner: child, dataDir: r.dataDir, state: state}
	liveCompanions.Store(child.Conv(), hc)
	r.Refresh(child)
}

func (r Runners) Refresh(child *nodeassistant.Runner) {
	if !r.CanTransfer() {
		return
	}
	if v, ok := liveCompanions.Load(child.Conv()); ok && v.(*Companion).runner == child {
		if err := recordCompanion(v.(*Companion)); err != nil {
			log.Printf("node: companion %s: handover record: %v", child.Conv(), err)
		}
	}
}

func (Runners) HandOff(r *nodeassistant.Runner) ([]byte, uint64, bool) {
	v, ok := liveCompanions.Load(r.Conv())
	if !ok || v.(*Companion).runner != r {
		return nil, 0, false
	}
	state, err := v.(*Companion).state()
	if err != nil {
		return nil, 0, false
	}
	cursor, ok := r.HandOffLive(RunnerHandoverWithin)
	if !ok {
		return nil, 0, false
	}
	liveCompanions.CompareAndDelete(r.Conv(), v)
	return state, cursor, true
}

// CompanionRecordDir keeps the companion records beside the conversations' (RunnerHandoverDir), apart from them.
func CompanionRecordDir(dataDir string) string {
	return filepath.Join(RunnerHandoverDir(dataDir), "companions")
}

func CompanionRecordPath(dataDir, conv string) string {
	return filepath.Join(CompanionRecordDir(dataDir), conv+".json")
}

// companionRecordKey is a companion record's key in RunnerRecords.written.
func companionRecordKey(conv string) string { return "companion:" + conv }

// recordCompanion writes c's record unless it is what was written last, or c was handed off or is no longer
// supervised by this process meanwhile.
func recordCompanion(c *Companion) error {
	r := c.runner
	if c.dataDir == "" || r == nil || r.HandedOff() {
		return nil
	}
	state, err := c.state()
	if err != nil {
		return err
	}
	data, err := json.Marshal(resident.CompanionRecord{Conv: r.Conv(), Runtime: r.Runtime(), RunnerPID: r.Meta().PID, RunnerStart: r.Meta().StartTime, ChildPID: r.Meta().ChildPID, ChildStart: r.Meta().ChildStartTime,
		LastSeq: r.AppliedCursor(), State: state})
	if err != nil {
		return err
	}
	key := companionRecordKey(r.Conv())
	still := func() bool {
		v, ok := liveCompanions.Load(r.Conv())
		return ok && v.(*Companion) == c && !r.HandedOff()
	}
	return RunnerRecords.Write(key, CompanionRecordPath(c.dataDir, r.Conv()), data, still)
}

// RecordCompanionsOnce refreshes the record of every companion this process supervises (recordRunners).
func RecordCompanionsOnce() bool {
	saved := true
	liveCompanions.Range(func(k, v any) bool {
		if err := recordCompanion(v.(*Companion)); err != nil {
			log.Printf("node: companion %s: handover record: %v", k, err)
			saved = false
		}
		return true
	})
	return saved
}

func ReadCompanionRecords(dataDir string, logf func(string, ...any)) map[string]resident.CompanionRecord {
	return resident.ReadCompanionRecords(CompanionRecordDir(dataDir), CompanionRuntime, logf)
}

// HandOffCompanions lets go of every companion this process supervises for a hot exit's snapshot, each one at the
// exact cursor its output was read to, in the background beside the conversations' own hand off. The function it
// returns waits for that and makes each one a companion entry, with its adapter state, of the runner it runs in
// (onDisk, the runners as the host lists them). It also returns the companions it could not hand over whose runner
// still exists: the exit reclaims them, or the next node would find a runner its snapshot does not list.
func HandOffCompanions() sessionexec.CompanionSnapshot {
	var companions []*Companion
	liveCompanions.Range(func(_, v any) bool {
		companions = append(companions, v.(*Companion))
		return true
	})
	type handedOff struct {
		c      *Companion
		cursor uint64
		ok     bool
	}
	results := make([]handedOff, len(companions))
	var wg sync.WaitGroup
	for i, c := range companions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cursor, ok := c.runner.HandOff(RunnerHandoverWithin)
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
			e.Companion = CompanionRuntime(e.Runtime) // as the host lists it (runnerSessionHost.List)
			e.OutSeq, e.InSeq = r.cursor, 0
			entries = append(entries, e)
			log.Printf("node: companion %s: handed over at seq %d", conv, r.cursor)
		}
		slices.SortFunc(entries, func(a, b sessionhost.Hosted) int { return strings.Compare(string(a.Conv), string(b.Conv)) })
		return entries, release
	}
}

type Bridge interface {
	RestoreAgyCompanion(context.Context, sessionhost.Hosted, *Stream) error
}

// restoreCompanion takes over one companion entry a handover attached: its runtime rebuilds it, and one that exited,
// or that no runtime of this image can keep, is released.
func RestoreCompanion(ctx context.Context, bridge Bridge, dir string, logf func(string, ...any), host sessionhost.Host, e sessionhost.Hosted, s sessionhost.Stream) bool {
	conv := string(e.Conv)
	err := fmt.Errorf("no companion runtime %q", e.Runtime)
	rs, ok := s.(*Stream)
	if !ok {
		err = errors.New("not a runner stream")
	} else if CompanionRuntime(e.Runtime) {
		if health, perr := host.Probe(ctx, e.Ref()); perr == nil && health.Exited {
			err = errors.New("it exited")
		} else {
			err = bridge.RestoreAgyCompanion(ctx, e, rs)
		}
	}
	if err != nil {
		_ = s.Close()
		logf("companion %s: take over failed (%v): released", conv, err)
		RetireRunnerRecord(dir, conv)
		if rerr := host.Release(ctx, e.Ref(), "take over failed"); rerr != nil {
			logf("companion %s: release after a failed take over: %v", conv, rerr)
		}
		return false
	}
	logf("companion %s: taken over at seq %d", conv, e.OutSeq)
	return true
}
