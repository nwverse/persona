package companions

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/noderunner"
)

// agyCompanion is the Antigravity companion a RuntimeHost supervises, launched by it or taken over from the node
// process before it.
type agyCompanion struct {
	Hosting

	slotAdopted   bool
	pipeDiscovery bool
	socket        string
	runner        *nodeassistant.Runner
	instance      string
	mu            sync.Mutex
	bin           agy.Binary
	pkgHash       string // the package the runner actually launched
}

func (c *agyCompanion) binPath() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bin.Path
}

func (c *agyCompanion) currentSocket() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.socket
}

func (c *agyCompanion) recordIfChanged(changed bool) {
	if changed && c.runner != nil {
		c.records.Refresh(c.runner)
	}
}

func (c *agyCompanion) updateBin(bin agy.Binary) {
	c.mu.Lock()
	changed := c.bin.Path != bin.Path
	c.bin = bin
	c.mu.Unlock()
	c.recordIfChanged(changed)
}

func (c *agyCompanion) updateSocket(socket string) {
	c.mu.Lock()
	changed := c.socket != socket
	c.socket = socket
	c.mu.Unlock()
	c.recordIfChanged(changed)
}

// pid is the companion process itself (the one that dials runtime.sock), not its runner.
func (c *agyCompanion) pid() int { return c.runner.Meta().ChildPID }

// handedOff: a hot exit gave it to the next node process, which keeps it running.
func (c *agyCompanion) handedOff() bool { return c.runner.HandedOff() }

// stop releases the companion: the only way it ends (sessionhost.Host.Release). A term first, a kill after
// three seconds, and the runner's names are reclaimed if it does not end either way. Its record goes last.
func (c *agyCompanion) stop(dataDir string) {

	c.records.Untrack(c.runner)
	if c.handedOff() {
		return
	}
	defer c.records.Retire(dataDir, c.runner.Conv()) // a node ending mid-stop leaves it to the next (replaceLeftAgy)
	_ = c.runner.Signal(false)
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-c.runner.Done():
		return
	case <-timer.C:
	}
	_ = c.runner.Signal(true)
	timer.Reset(3 * time.Second)
	select {
	case <-c.runner.Done():
		return
	case <-timer.C:
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.reclaimWait)
	defer cancel()
	if r, err := noderunner.Reclaim(ctx, dataDir, c.runner.Conv()); err != nil {
		log.Printf("node: companion %s: reclaim: %v (%s)", c.runner.Conv(), err, r)
	}
}

// supervise registers c, whose runner is under dataDir, as a companion a hot exit hands over, with its adapter state,
// and records it at once for a node killed before its first periodic record (recordRunners).
func (c *agyCompanion) supervise(socket string) {
	c.records.Track(c.runner, func() ([]byte, error) {
		sock := c.currentSocket()
		if sock == "" {
			sock = socket
		}
		return agy.CompanionState{Instance: c.instance, Socket: sock, AgyBin: c.binPath(), PackageHash: c.pkgHash, PipeDiscovery: c.pipeDiscovery}.Encode()
	})
}

func (b *agyBridge) launch(ctx context.Context, agyBin, instance string) (*agyCompanion, error) {
	cmd, err := b.program.Command(ctx, b.run, agyBin, instance)
	if err != nil {
		return nil, err
	}
	spec := noderunner.CommandSpec(cmd)
	spec.LocalTransfer = b.run.release != nil
	r, err := b.run.runners.Launch(ctx, b.transfer.Prefix+randHex(4), b.transfer.Runtime, spec)
	if err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}
	return &agyCompanion{Hosting: b.Hosting, runner: r, instance: instance, socket: b.run.dial, pipeDiscovery: b.run.discovery, bin: agy.StatBinary(agyBin), pkgHash: PackageHash()}, nil
}
