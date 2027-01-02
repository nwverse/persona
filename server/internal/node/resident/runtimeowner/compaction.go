package runtimeowner

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// Compaction exposes the request values and the result of one send. Only
// the directory may consume its settlement proof or change the active run.
type Compaction interface {
	Done() <-chan struct{}
	Checkpoint() <-chan struct{}
	Silent() bool
	Generation() string
	Wait() error
	Request(nodeassistant.RuntimeScope, string, bool, string, map[string]string) agentexec.SendRequest
}

// Keep the concrete run inaccessible even to callers using type assertions.
type compactionView struct{ Compaction }

func (b *Directory) Compacting(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.compactions.Active(id) != nil
}

func (b *Directory) ActiveCompaction(id string) Compaction {
	if b == nil || id == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	current := b.compactions.Active(id)
	if current == nil {
		return nil
	}
	return compactionView{current}
}

// BeginCompaction gives only the initiating send its one-shot completion
// callback. A successful send starts waiting for proof, never supplies it.
func (b *Directory) BeginCompaction(ctx context.Context, host *Conn, id string, silent, onlyRunning bool, publish func()) (Compaction, func(error), error) {
	var generation string
	if onlyRunning {
		generation = randHex(16)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	// An unlisted running-only request still goes through the assistant's
	// not-running check with an empty row. It cannot start a send.
	if host == nil && !onlyRunning {
		return nil, nil, b.awayErr("")
	}
	if host != nil && !b.readyMemberLocked(host) {
		return nil, nil, b.awayErr(host.Label())
	}
	row, _ := host.Row(id)
	c, err := b.compactions.Begin(ctx, host, id, row, host != nil && b.owner[id] == host, silent, generation)
	if err != nil {
		return nil, nil, err
	}
	lang := i18n.From(ctx)
	finish := func(failure error) {
		b.mu.Lock()
		var last proto.Session
		var found bool
		if c.Silent() {
			last, found = host.Row(id)
		}
		_, known := b.known[id]
		b.compactions.Finish(id, c, last, found, known, failure)
		b.mu.Unlock()
		publish()
	}
	var once sync.Once
	sent := func(err error) {
		once.Do(func() {
			if err != nil {
				finish(err)
				return
			}
			go func() {
				var disconnected <-chan struct{}
				if host.peer != nil {
					disconnected = host.peer.Done()
				}
				finish(c.AwaitSettlement(disconnected, lang))
			}()
		})
	}
	return compactionView{c}, sent, nil
}

// CompactionCheckpoint lets waiting input reach the runtime queue even if the compact prompt stays open.
func (b *Directory) CompactionCheckpoint(h *Conn, id, generation string) bool {
	if b == nil || h == nil || id == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.readyMemberLocked(h) && b.compactions.Checkpoint(h, id, generation)
}

func (b *Directory) SettleGeneration(h *Conn, id, failure, generation string, checkpoint bool) bool {
	if b == nil || h == nil || id == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.readyMemberLocked(h) && b.compactions.Notify(h, id, failure, generation, checkpoint)
}
