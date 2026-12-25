package extmgr

import (
	"context"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/proto"
)

// The rows of Agents → Bots (#41188). The manager keeps each bot as its computer's roster last had it, for the bots it
// found and those an endpoint in manager.json registers by hand, and their sources make their rows from that
// (heldOrcaBot): a list asks no computer. The apps are told of a bot when something its row shows changed, and only of
// that one. A computer is read every orcaBotsEvery, and at once when it connects or its node says its bots changed.

// orcaBotRef is one bot on one computer.
type orcaBotRef struct {
	machine string
	bot     proto.OrcaRef
}

// orcaBotHeld is a bot as last read. away: its computer is offline or its Orca stopped since, or Orca no longer has it.
type orcaBotHeld struct {
	bot  proto.OrcaBot
	away bool
}

// boundOrcaBots are the bots endpoints in manager.json register by hand, by their source's name.
func (h *Manager) boundOrcaBots() map[string]orcaBotRef {
	bound := map[string]orcaBotRef{}
	for _, e := range h.cfg.Bots.Endpoints {
		if e.BotID != "" {
			bound["bot_"+e.ID] = orcaBotRef{e.MachineID, proto.OrcaRef(e.BotID)}
		}
	}
	return bound
}

// readsOrcaBots: m's bots are read: it is there, its node can say them, and somebody wants them (with discovery off, only
// an endpoint registered by hand does).
func (h *Manager) readsOrcaBots(m *Machine) bool {
	if h.agents == nil || !m.isOnline() || !m.orcaBotsCapable() {
		return false
	}
	if h.orcaBotsOn() {
		return true
	}
	for _, ref := range h.boundOrcaBots() {
		if ref.machine == m.cfg.ID {
			return true
		}
	}
	return false
}

// orcaBotsConnected reads the bots of a computer that has just connected. Their rows may have said unavailable since the
// last read, so the apps are told of each, whether or not it changed meanwhile.
func (h *Manager) orcaBotsConnected(machine string) {
	d := &h.orcaBots
	d.mu.Lock()
	for ref, held := range d.held {
		if ref.machine == machine {
			held.away = true
			d.held[ref] = held
		}
	}
	d.mu.Unlock()
	h.orcaBotsChanged(machine)
}

// orcaBotsChanged reads machine's bots now, off the caller's goroutine.
func (h *Manager) orcaBotsChanged(machine string) {
	m := h.machineByID(machine)
	if m == nil || !h.readsOrcaBots(m) {
		return
	}
	ctx := h.ctx
	if ctx == nil {
		ctx = context.Background() // a manager that does not run (tests)
	}
	go func() {
		defer h.containPanic()
		h.readOrcaBots(ctx, m)
	}()
}

// readOrcaBots reads m's bots and brings their sources and rows in step; one that does not answer keeps its bots as they
// were. A computer is read once at a time: what is told of it meanwhile may be newer than that read, so it is read once
// more then.
func (h *Manager) readOrcaBots(ctx context.Context, m *Machine) {
	d, id := &h.orcaBots, m.cfg.ID
	for ok := d.beginRead(id); ok; ok = d.readAgain(id, ctx.Err() == nil) {
		if roster, err := h.orcaRoster(ctx, m); err == nil {
			h.keepOrcaBots(id, roster)
		}
	}
}

// beginRead takes machine's read; false while one is under way, which then reads once more.
func (d *orcaBotDiscovery) beginRead(machine string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, busy := d.reading[machine]; busy {
		d.reading[machine] = true
		return false
	}
	if d.reading == nil {
		d.reading = map[string]bool{}
	}
	d.reading[machine] = false
	return true
}

// readAgain ends machine's read; true when another was asked for meanwhile (and the manager still runs): it goes on.
func (d *orcaBotDiscovery) readAgain(machine string, running bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.reading[machine] && running {
		d.reading[machine] = false
		return true
	}
	delete(d.reading, machine)
	return false
}

// holdOrcaBots keeps bots as machine's last read and tells the apps of those whose rows changed; only bots that have a
// source are kept. complete: they are all it has now, so any other kept of it is away. A reply that only says there is
// nothing to say leaves the words before it in place.
func (h *Manager) holdOrcaBots(machine string, bots []proto.OrcaBot, complete bool) {
	d := &h.orcaBots
	d.mu.Lock()
	sources := map[orcaBotRef][]string{} // machine's bots that have one, by hand or found
	for name, ref := range h.boundOrcaBots() {
		if ref.machine == machine {
			sources[ref] = append(sources[ref], name)
		}
	}
	for name, reg := range d.found {
		if reg.MachineID == machine {
			ref := orcaBotRef{machine, proto.OrcaRef(reg.BotID)}
			sources[ref] = append(sources[ref], name)
		}
	}
	if d.held == nil {
		d.held = map[orcaBotRef]orcaBotHeld{}
	}
	var changed []string
	for ref, names := range sources {
		old, known := d.held[ref]
		now := old
		if i := slices.IndexFunc(bots, func(b proto.OrcaBot) bool { return b.BotID == ref.bot }); i >= 0 {
			now = orcaBotHeld{bot: bots[i]}
			if known && agents.SilentReply(now.bot.LastSaid) && now.bot.HomeSessionID == old.bot.HomeSessionID {
				now.bot.LastSaid = old.bot.LastSaid
			}
		} else if !known {
			continue // registered by hand and never read: its source asks the computer, as before
		} else if complete {
			now.away = true
		}
		if d.held[ref] = now; !known || now != old {
			changed = append(changed, names...) // one found just now has no source yet: adding it tells the apps
		}
	}
	maps.DeleteFunc(d.held, func(ref orcaBotRef, _ orcaBotHeld) bool { return ref.machine == machine && sources[ref] == nil })
	d.mu.Unlock()
	slices.Sort(changed)
	for _, name := range changed {
		h.agents.Updated(name, []string{agents.BotSessionKey})
	}
}

// heldOrcaBot is the bot as last read, for its source's row (agents.BotLookup).
func (h *Manager) heldOrcaBot(machineID, botID string) (bot proto.OrcaBot, machineName string, reachable, ok bool) {
	d := &h.orcaBots
	d.mu.Lock()
	held, ok := d.held[orcaBotRef{machineID, proto.OrcaRef(botID)}]
	d.mu.Unlock()
	if !ok {
		return proto.OrcaBot{}, "", false, false
	}
	m := h.localMachine(machineID)
	if m == nil {
		return held.bot, "", false, true
	}
	return held.bot, m.name(), !held.away && m.isOnline(), true
}
