package companions

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

func (b *agyBridge) releaseSlot(c *agyCompanion) bool {
	if b.run.release == nil || b.disabled.Load() || b.run.life.Err() == nil || c.pkgHash == "" || !b.run.runners.CanTransfer() || !b.run.release() {
		return false
	}
	state, cursor, ok := b.records.HandOff(c.runner)
	if !ok {
		return false
	}
	return b.transfer.Publish(c.runner.Meta(), state, cursor, c.bin.Info, b.reclaimWait)
}

func (b *agyBridge) recoverSlot(ctx context.Context) error {
	return b.transfer.Recover(ctx, b.run.runners.CanTransfer(), b.records.Retire, func(e sessionhost.Hosted, rec resident.CompanionRecord, client *noderunner.Client, meta runnerproto.Metadata) error {
		state, err := agy.DecodeCompanionState(rec.State)
		if err != nil {
			return err
		}
		if !agy.CompanionSocketCompatible(state, b.run.dial, b.run.discovery) || state.AgyBin == "" || state.PackageHash == "" {
			return errors.New("incompatible companion state")
		}
		return b.adopt(e, state, rec.Slot, client, meta)
	})
}

func (b *agyBridge) expect() {
	entries, adopting := b.run.runners.Pending()
	if !adopting {
		return
	}
	for _, e := range entries {
		if e.Runtime != b.transfer.Runtime {
			continue
		}
		state, err := agy.DecodeCompanionState(e.AdapterBlob)
		if err != nil {
			continue
		}
		b.mu.Lock()
		b.expectLocked(e, state)
		b.mu.Unlock()
		return
	}
}

// takeAdopted waits for the inherited child while a handover
// generation is being taken over: whether or not it lists a companion, one the bridge launched meanwhile would be a
// runner the generation does not list, which fails its verification. false when there is none: no companion was
// handed over, or the take over did not keep it (its expectation is dropped, and the bridge starts its own).
func (b *agyBridge) takeAdopted(ctx context.Context) (*agyCompanion, bool) {
	b.mu.Lock()
	adopted := b.adopted
	b.mu.Unlock()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case c := <-adopted:
			return c, true
		default:
		}
		b.mu.Lock()
		expected := b.expected
		b.mu.Unlock()
		_, adopting := b.run.runners.Pending()
		if !adopting {
			select {
			case c := <-adopted:
				return c, true
			default:
			}
			if expected != "" {
				b.mu.Lock()
				if b.expected == expected {
					b.expected, b.instance, b.pid, b.bin, b.childStart = "", "", 0, "", ""
				}
				b.mu.Unlock()
			}
			return nil, false
		}
		select {
		case c := <-adopted:
			return c, true
		case <-ctx.Done():
			return nil, false
		case <-tick.C:
		}
	}
}

func (b *agyBridge) expectLocked(e sessionhost.Hosted, state agy.CompanionState) {
	b.expected = string(e.Conv)
	b.instance, b.pid, b.bin = state.Instance, e.ChildPID, state.AgyBin
	b.hello = companionHello{}
	b.childStart, b.reconnectBy = e.ChildStart, time.Now().Add(companionHelloGrace)
}

// Adopt accepts a stream from generation handover. Slot recovery enters
// through the same guarded attachment after validating its receipt.
func (s *Set) Adopt(e sessionhost.Hosted, state agy.CompanionState, client *noderunner.Client, meta runnerproto.Metadata) error {
	return s.agy.adopt(e, state, nil, client, meta)
}

func (b *agyBridge) adopt(e sessionhost.Hosted, state agy.CompanionState, slot *resident.SlotReceipt, client *noderunner.Client, meta runnerproto.Metadata) error {
	bin := agy.StatBinary(state.AgyBin)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.adopted == nil {
		return errors.New("the Antigravity bridge is not running")
	}
	if len(b.adopted) > 0 {
		return errors.New("a companion was taken over already")
	}
	r, err := b.run.runners.Attach(e, client, meta)
	if err != nil {
		return err
	}
	if slot != nil {
		b.expectLocked(e, state)
		if slot.Binary != resident.BinaryStamp(bin.Info) {
			bin.Info = nil
		}
	}
	b.adopted <- &agyCompanion{Hosting: b.Hosting, runner: r, instance: state.Instance, socket: state.Socket, pipeDiscovery: state.PipeDiscovery, bin: bin, pkgHash: state.PackageHash, slotAdopted: slot != nil}
	return nil
}
