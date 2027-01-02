package companions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/procinfo"
)

const (
	agyRuntimeID        = "agy"
	agyYieldGrace       = 5 * time.Second
	agyBridgeRestartMin = time.Second
	agyBridgeRestartMax = time.Minute
	agyBridgeSteady     = 5 * time.Minute
)

// The executable and supervisor timings belong to a single host, including
// when multiple resident generations overlap in one process.
type AgySettings struct {
	program             Program
	probe, drain, grace time.Duration
	watch               agy.WatchHooks
}

func NewAgySettings(program Program, probe, drain, grace time.Duration, watch agy.WatchHooks) AgySettings {
	return AgySettings{program, probe, drain, grace, watch}
}

type agyBridge struct {
	lifecycle
	*resources
	Hosting
	run                                Run
	disabled                           atomic.Bool
	pkgDraining                        atomic.Bool
	watchHooks                         agy.WatchHooks
	program                            Program
	probeEvery, drainMax               time.Duration
	bin, childStart, expected, lastErr string
	reconnectBy                        time.Time
	adopted                            chan *agyCompanion
}

func newAgy(r *resources, h Hosting, opts AgySettings) *agyBridge {
	h.transfer.Runtime, h.transfer.Prefix = agy.CompanionRuntime, "agyc-"
	b := &agyBridge{
		resources: r, Hosting: h, program: opts.program, watchHooks: opts.watch,
		probeEvery: cmp.Or(opts.probe, 30*time.Second),
		drainMax:   cmp.Or(opts.drain, 2*time.Minute),
	}
	b.yieldGrace = opts.grace
	if b.program == nil {
		b.program = AgyProgram{r}
	}
	return b
}

type AgyStatus struct {
	instance, bin, failure, childStart, expected string
	pid                                          int
	reconnectBy                                  time.Time
	running, received, draining                  bool
}

func (s AgyStatus) Instance() string      { return s.instance }
func (s AgyStatus) Bin() string           { return s.bin }
func (s AgyStatus) PID() int              { return s.pid }
func (s AgyStatus) Expected() string      { return s.expected }
func (s AgyStatus) PackageDraining() bool { return s.draining }
func (s *Set) AgyStatus() AgyStatus {
	b := s.agy
	b.mu.Lock()
	defer b.mu.Unlock()
	return AgyStatus{
		instance: b.instance, bin: b.bin, pid: b.pid, failure: b.lastErr,
		childStart: b.childStart, expected: b.expected, reconnectBy: b.reconnectBy,
		running: b.cancel != nil, received: b.hello.received, draining: b.pkgDraining.Load(),
	}
}

// Only an inherited process may vouch for descendants before its first hello.
func (s *Set) ReconnectingAgy(line []int) bool {
	at := s.AgyStatus()
	return at.running && !at.received && at.pid > 1 && at.childStart != "" && time.Now().Before(at.reconnectBy) && slices.Contains(line, at.pid) && procinfo.StartMark(at.pid) == at.childStart
}

func (s *Set) AgyFailure() string {
	at := s.AgyStatus()
	builtin, external := s.agy.agyPeers(at.instance)
	if builtin != nil || external {
		return ""
	}
	return at.failure
}

// setLastError records the bridge's latest failure; a nil error clears it.
func (b *agyBridge) setLastError(err error) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		b.lastErr = err.Error()
	} else {
		b.lastErr = ""
	}
}

func (b *agyBridge) enable(on bool) {
	run := b.local.CompanionRun()
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	if on == (b.cancel != nil) {
		b.mu.Unlock()
		return
	}
	if !on {
		b.disabled.Store(b.run.life.Err() == nil)
		b.stopLocked()
		adopted := b.adopted
		b.adopted, b.expected, b.childStart = nil, "", ""
		b.instance, b.pid, b.bin, b.hello = "", 0, "", companionHello{}
		b.mu.Unlock()
		// A late stream has no supervisor. Preserve an armed handover or
		// retire it using the same slot and process policy as the loop.
		select {
		case c := <-adopted:
			if b.run.runners.Armed() {
				c.supervise(b.run.dial)
				return
			}
			if c.slotAdopted {
				go io.Copy(io.Discard, c.runner.Stdout())
				go io.Copy(io.Discard, c.runner.Stderr())
				c.supervise(b.run.dial)
			}
			if !b.releaseSlot(c) {
				c.stop(b.dataDir)
			}
		default:
		}
		return
	}
	b.disabled.Store(false)
	b.run = run
	ctx, done, wake := b.startLocked(run)
	b.adopted = make(chan *agyCompanion, 1)
	b.mu.Unlock()
	var recovery error
	if run.release == nil {
		b.expect()
	} else {
		recovery = b.recoverSlot(ctx)
	}
	go b.loop(ctx, done, wake, recovery)
}

func (b *agyBridge) agyConnected() bool {
	instance, _ := b.current()
	builtin, external := b.agyPeers(instance)
	return builtin != nil || external
}

// A rollback can own the sockets without being able to offer a future
// transfer. After generation adoption settles, check for a completed slot
// transfer even when its original launcher is still draining. Ordinary
// crash records keep their reconnect grace and busy-turn protection (#35545).
func (b *agyBridge) replaceLeftAgy(ctx context.Context, began time.Time) (wait time.Duration) {
	for conv, rec := range resident.ReadCompanionRecords(b.transfer.RecordDir, func(rt string) bool { return rt == b.transfer.Runtime }, b.logger.Printf) {
		if b.records.Active(conv) {
			return b.probeEvery
		}
		if rec.Slot != nil {
			continue
		}
		state, err := agy.DecodeCompanionState(rec.State)
		if err != nil {
			continue
		}
		var pid int
		if _, err := fmt.Sscanf(state.Instance, "builtin-agy-%d-", &pid); err == nil && pid > 0 && osproc.AliveMine(pid) && !rec.Exited() {
			return b.probeEvery
		}
		var again time.Duration
		if left, _ := b.agyPeers(state.Instance); left != nil && left.AgyBusy() {
			again = b.probeEvery // at work: replaced once it is idle
		} else if left == nil {
			again = agyYieldGrace - time.Since(began) // not back yet: it may be in the middle of a turn
		}
		if again > 0 && (wait == 0 || again < wait) {
			wait = again
		}
	}
	// Even without a receipt, reconcile runners and occupied endpoints before launch.
	if wait == 0 && !b.transfer.AwaitRecovery(ctx, b.recoverSlot(ctx), b.recoverSlot) {
		return b.probeEvery
	}
	return wait
}

func (b *agyBridge) loop(ctx context.Context, done chan struct{}, wake <-chan struct{}, recovery error) {
	defer close(done)
	if recovery != nil && !b.transfer.AwaitRecovery(ctx, recovery, b.recoverSlot) {
		return
	}
	wait, began := agyBridgeRestartMin, time.Now()
	loggedMissingJS := false
	for ctx.Err() == nil {
		if c, ok := b.takeAdopted(ctx); ok {
			// The companion the node process before this one handed over: supervised as if launched here.
			yielded, err := b.superviseAgyCompanion(ctx, c, wake)
			if ctx.Err() != nil {
				return
			}
			if err != nil && !yielded {
				b.logger.Printf("agy runtime: the companion taken over ended: %v", err)
			}
			wait = agyBridgeRestartMin
			continue
		}
		// Cancellation while waiting for a generation ends this supervisor.
		// The stopping side handles a child delivered after the wait.
		if ctx.Err() != nil {
			return
		}
		if again := b.replaceLeftAgy(ctx, began); again > 0 {
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-time.After(again):
			}
			continue
		}
		if ctx.Err() != nil || len(b.adopted) != 0 {
			continue // consume the recovered companion before considering a launch
		}
		agyBin := b.program.Executable()
		if agyBin == "" || b.agyConnected() {
			if b.agyConnected() {
				b.setLastError(nil)
			}
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-time.After(b.probeEvery):
			}
			continue
		}
		started := time.Now()
		yielded, err := b.runAgyBridge(ctx, agyBin, wake)
		if ctx.Err() != nil {
			return
		}
		if yielded {
			b.setLastError(nil)
			wait = agyBridgeRestartMin
			continue
		}
		if time.Since(started) > agyBridgeSteady {
			wait = agyBridgeRestartMin
		}
		if err != nil {
			b.setLastError(err)
			if strings.Contains(err.Error(), "Node.js") {
				if !loggedMissingJS {
					loggedMissingJS = true
					b.logger.Printf("agy runtime: %v", err)
				}
			} else {
				b.logger.Printf("agy runtime: %v (again in %s)", err, wait)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, agyBridgeRestartMax)
	}
}

func (b *agyBridge) runAgyBridge(ctx context.Context, agyBin string, wake <-chan struct{}) (bool, error) {
	instance := fmt.Sprintf("builtin-agy-%d-%d-%s", os.Getpid(), b.seq.Add(1), randHex(8))
	b.mu.Lock()
	b.instance, b.pid, b.bin = instance, 0, agyBin
	b.hello = companionHello{}
	b.mu.Unlock()
	c, err := b.launch(ctx, agyBin, instance)
	if err != nil {
		b.clearAgyCompanion(instance)
		return false, err
	}
	return b.superviseAgyCompanion(ctx, c, wake)
}

// clearAgyCompanion forgets instance as the node's own companion once it is no longer supervised.
func (b *agyBridge) clearAgyCompanion(instance string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.instance == instance {
		b.instance, b.pid, b.bin, b.childStart = "", 0, "", ""
		b.hello = companionHello{}
	}
}

// superviseAgyCompanion supervises the companion c, launched by this node or taken over from the node process before
// it, until it ends, is replaced, or the bridge stops. It never stops the companion for the node's sake: when the
// bridge stops because the node process ends and a hot exit handed the companion over, it keeps running in its runner
// for the next node process, and its agy turns go on. It is released (agyCompanion.stop) only to be replaced (an
// external agy runtime, a new agy, a new proxy, or a companion package this node no longer carries) or when the
// bridge stops without a successor.
func (b *agyBridge) superviseAgyCompanion(ctx context.Context, c *agyCompanion, wake <-chan struct{}) (bool, error) {
	instance, dataDir := c.instance, b.dataDir
	b.mu.Lock()
	if b.instance != instance {
		b.hello = companionHello{}
	}
	b.instance, b.pid, b.bin, b.expected = instance, c.pid(), c.binPath(), ""
	stopHelloWait := b.hello.watch(ctx, b.run, &b.checks, c.runner.Done())
	b.mu.Unlock()
	defer b.clearAgyCompanion(instance)
	defer b.pkgDraining.Store(false)
	defer stopHelloWait()
	c.supervise(b.run.dial)
	stale := agy.NewSocketWatch(c.currentSocket(), b.run.dial, c.pipeDiscovery, b.run.discovery)
	defer stale.Stop()
	proxySig := b.proxySignature(ctx)
	bin := c.bin // the file the companion runs; a different one later restarts it once idle (agyChange)
	b.logger.Printf("agy runtime: running (pid %d, agy %s)", c.pid(), bin.Path)
	logged := make(chan struct{})
	go func() {
		defer close(logged)
		var wg sync.WaitGroup
		for _, out := range []io.Reader{c.runner.Stdout(), c.runner.Stderr()} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				light.LogLines(out, func(line string) { b.logger.Printf("agy runtime: %s", line) })
			}()
		}
		wg.Wait()
	}()
	exited := make(chan error, 1)
	go func() {
		<-c.runner.Done()
		stopHelloWait()
		if c.handedOff() {
			return // the next node process supervises it; nothing of it ends here
		}
		<-logged
		exited <- c.runner.Wait()
	}()
	stopChild := func() {
		stopHelloWait()
		c.stop(dataDir)
	}
	probe := time.NewTicker(b.probeEvery)
	defer probe.Stop()
	watch := agy.NewSupervisorWatch(b.watchHooks)
	// idleRestart restarts the companion once no turn is at work on it and no call waits on it: admissions are
	// suspended while it checks again, so no turn racing in is cut.
	samePeer := func(peer *runtimeowner.Conn) bool {
		if !c.slotAdopted {
			return true
		}
		current, _ := b.agyPeers(instance)
		return current == peer && peer.ListedSessions()
	}
	idleRestart := func(builtin *runtimeowner.Conn) bool {
		if builtin == nil {
			return true
		}
		if builtin.AgyBusy() {
			return false
		}
		builtin.Peer().SuspendCalls()
		if !samePeer(builtin) || builtin.AgyBusy() {
			builtin.Peer().ResumeCalls()
			return false
		}
		return true
	}
	for {
		if builtin, external := b.agyPeers(instance); external {
			b.logger.Printf("agy runtime: yielding to external agy runtime")
			stopChild()
			return true, nil
		} else if builtin != nil && builtin.Quarantined() {
			b.logger.Printf("agy runtime: liveness quarantined (pid %d); restarting companion", c.pid())
			stopChild()
			return false, errors.New("agy companion liveness quarantined")
		} else if (builtin != nil || b.connected(instance)) && stale.Connected() {
			c.updateSocket(b.run.dial)
		}
		select {
		case err := <-exited:
			b.records.Untrack(c.runner)
			b.records.Retire(dataDir, c.runner.Conv()) // it ended here: nothing left for a next node to take over
			return false, err
		case <-wake:
			if watch.PackageDraining() {
				builtin, external := b.agyPeers(instance)
				if !external && (builtin == nil || !builtin.Quarantined()) && (!c.slotAdopted || builtin.ListedSessions()) {
					restart, draining := watch.EvaluatePackage(b.logger, c.pkgHash, PackageHash(), b.drainMax, func() bool { return samePeer(builtin) }, func() bool { return idleRestart(builtin) }, builtin.SuspendCalls)
					b.pkgDraining.Store(draining)
					if restart {
						stopChild()
						return true, nil
					}
				}
			}
		case <-stale.Timer():
			if builtin, _ := b.agyPeers(instance); builtin != nil || b.connected(instance) {
				if stale.Connected() {
					c.updateSocket(b.run.dial)
				}
				continue
			}
			b.logger.Printf("agy runtime: companion bound to %s did not connect to %s within %s; restarting", stale.Recorded(), b.run.dial, stale.Grace())
			stopChild()
			return true, nil
		case <-probe.C:
			watch.NoteProbe()
			builtin, _ := b.agyPeers(instance)
			if c.slotAdopted && !builtin.ListedSessions() {
				continue
			}
			liveCutover := func(now agy.Binary) bool {
				if builtin == nil || !builtin.AgyBusy() || now.Path == "" || !builtin.SupportsBinaryUpdate() {
					return false
				}
				cutCtx, cutCancel := context.WithTimeout(ctx, 5*time.Second)
				err := builtin.Peer().Call(cutCtx, "runtime.binary_update", map[string]any{"path": now.Path}, nil)
				cutCancel()
				if err != nil {
					b.logger.Printf("agy runtime: live binary cutover failed (%v); restarting once idle", err)
					return false
				}
				b.logger.Printf("agy runtime: %s; switched companion live to new binary while active sessions finish", watch.BinaryDescribe(bin))
				bin = now
				c.updateBin(now)
				b.mu.Lock()
				if b.instance == instance {
					b.bin = now.Path
				}
				b.mu.Unlock()
				return true
			}
			restart, draining := watch.Probe(b.logger, bin, agy.StatBinary(b.program.Executable()), proxySig, b.proxySignature(ctx), c.pkgHash, PackageHash(), b.drainMax, func() bool { return samePeer(builtin) }, func() bool { return idleRestart(builtin) }, liveCutover, builtin.SuspendCalls)
			b.pkgDraining.Store(draining)
			if restart {
				stopChild()
				return true, nil
			}
		case <-ctx.Done():
			if b.run.runners.Armed() || c.handedOff() || b.releaseSlot(c) {
				// A hot exit: the keeper hands it to the next node process with the runners (handOffCompanions), and
				// it runs on in its runner meanwhile.
				b.logger.Printf("agy runtime: left running for the next node process (pid %d)", c.pid())
			} else {
				stopChild()
			}
			return false, ctx.Err()
		}
	}
}

func (b *agyBridge) proxySignature(ctx context.Context) string {
	return signature(b.env.SystemProxy(ctx, nil))
}

func signature(env []string) string {
	sort.Strings(env)
	return strings.Join(env, "\n")
}

func (s *Set) WakePackageDrain(h *runtimeowner.Conn) {
	if s.agy.wakesDrain(h, s.agy.pkgDraining.Load()) {
		s.agy.wake()
	}
}

func (b *agyBridge) wakesDrain(h *runtimeowner.Conn, draining bool) bool {
	if !draining || h == nil || h.IsDaemon() {
		return false
	}
	instance, _ := b.current()
	if instance == "" {
		return false
	}
	builtin, _ := b.agyPeers(instance)
	return h == builtin && !h.AgyWorking()
}
