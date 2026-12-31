package relay

import (
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/db"
)

const (
	memoryVersion = 1
	memoryKeep    = 24 * time.Hour
	memoryMost    = 1024 // entries of each kind
	memoryEach    = 64   // times of one pair, tries of one conversation
)

// handoverMem is what a hub gives the next one of what it only remembers.
type handoverMem struct {
	db.DeliveryTries  // its fields are the payload's own
	Sent, A2A         map[string][]time.Time
	Woke, Quoted, Rnd map[string]time.Time
	Owner             map[string]handoverTurn
	Announced         []string
}

type handoverTurn struct {
	Msg                      string
	At                       time.Time
	Working, SinceInput, Agy bool
}

// ExportMemory is what is remembered beside the saved state, for the hub that takes over.
func (b *Ledger) ExportMemory() (version int, raw []byte, err error) {
	cut := time.Now().Add(-memoryKeep)
	b.mu.Lock()
	d := handoverMem{
		Sent: writerlease.PackPairTimes(b.sent, cut, memoryMost, memoryEach), A2A: writerlease.PackPairTimes(b.a2aSent, cut, memoryMost, memoryEach),
		Woke: writerlease.PruneTimeMap(b.woke, cut, memoryMost), Quoted: writerlease.PruneTimeMap(b.quoted, cut, memoryMost), Rnd: writerlease.PruneTimeMap(b.roundsFrom, cut, memoryMost),
		DeliveryTries: b.tries.Snapshot(cut, memoryMost, memoryEach), Owner: map[string]handoverTurn{},
	}
	for id, turn := range b.ownerTurns {
		if !turn.at.Before(cut) {
			d.Owner[id] = handoverTurn{turn.clientMsgID, turn.at.UTC(), turn.working, turn.workingSinceInput, turn.agyStatusUnknown}
		}
	}
	if len(b.announced) > 0 {
		keys := slices.Sorted(maps.Keys(b.announced))
		d.Announced = keys[:min(len(keys), memoryMost)]
	}
	b.mu.Unlock()
	d.Owner = writerlease.CapMap(d.Owner, memoryMost)
	raw, err = writerlease.MarshalHandoverJSON(d)
	return memoryVersion, raw, err
}

// ImportMemory adds what the hub before this one remembered.
func (b *Ledger) ImportMemory(version int, raw []byte) error {
	var d handoverMem
	if err := writerlease.UnmarshalHandoverJSON(version, memoryVersion, raw, &d); err != nil {
		return err
	}
	cut := time.Now().Add(-memoryKeep)
	b.mu.Lock()
	defer b.mu.Unlock()
	writerlease.UnpackPairTimes(&b.sent, d.Sent, cut)
	writerlease.UnpackPairTimes(&b.a2aSent, d.A2A, cut)
	writerlease.CopyMapInto(&b.woke, writerlease.PruneTimeMap(d.Woke, cut, memoryMost))
	writerlease.CopyMapInto(&b.quoted, writerlease.PruneTimeMap(d.Quoted, cut, memoryMost))
	writerlease.CopyMapInto(&b.roundsFrom, writerlease.PruneTimeMap(d.Rnd, cut, memoryMost))
	b.tries.Restore(d.DeliveryTries, cut, memoryMost, memoryEach)
	for id, turn := range d.Owner {
		if !turn.At.Before(cut) {
			writerlease.SetMapEntry(&b.ownerTurns, id, ownerTurn{turn.Msg, turn.At, turn.Working, turn.SinceInput, turn.Agy})
		}
	}
	for _, key := range d.Announced {
		writerlease.SetMapEntry(&b.announced, key, struct{}{})
	}
	return nil
}
