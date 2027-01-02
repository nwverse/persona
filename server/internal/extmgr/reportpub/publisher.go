// Package reportpub serializes building and publishing extension manager reports to the hub.
//
//persona:layer library
package reportpub

import (
	"encoding/json"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/extwire"
)

// Publisher serializes report snapshots and hub delivery so concurrent callers (startup, BusUp, Hello,
// extension install/enable, sandbox retry) cannot let an older snapshot overtake a newer one or cache a
// report the hub never received.
type Publisher struct {
	sendMu        sync.Mutex
	mu            sync.Mutex
	sending       bool
	sent          []byte
	botIdentities []extwire.BotIdentity
}

// Send snapshots the current report via build and delivers it through notify when it changed (or when force is true).
// A nil notify updates the local cache without sending. A notify error clears the cached payload so the next Send retries.
func (p *Publisher) Send(force bool, build func() extwire.Report, notify func(json.RawMessage) error) {
	p.sendMu.Lock()
	defer p.sendMu.Unlock()
	p.mu.Lock()
	p.sending = true
	if force {
		p.sent = nil
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.sending = false
		p.mu.Unlock()
	}()
	r := build()
	raw, err := json.Marshal(r)
	if err != nil {
		return
	}
	p.mu.Lock()
	same := string(raw) == string(p.sent)
	p.mu.Unlock()
	if same {
		return
	}
	if notify != nil {
		if err := notify(json.RawMessage(raw)); err != nil {
			p.mu.Lock()
			p.sent = nil
			p.botIdentities = nil
			p.mu.Unlock()
			return
		}
	}
	p.mu.Lock()
	p.sent = raw
	p.botIdentities = slices.Clone(r.BotIdentities)
	p.mu.Unlock()
}

// BotIDMatches reports whether the hub is known to hold id for kind with no report currently in flight.
// Returning false while a delivery is in flight or unconfirmed ensures callers serialize through Send
// instead of skipping an update based on a stale cache.
func (p *Publisher) BotIDMatches(kind, id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sending || p.sent == nil {
		return false
	}
	for _, bot := range p.botIdentities {
		if bot.Kind == kind {
			return bot.ID == id
		}
	}
	return id == ""
}
