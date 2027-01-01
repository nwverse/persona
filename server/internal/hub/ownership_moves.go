package hub

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/machinecards/assignment"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ---- moving a machine or a source to another manager ----

// A source import did not answer, so the new manager may already have it.
var errSourceInDoubt = errors.New("the new manager did not say whether it took the source")

// ownerRoster adapts the hub's configuration entries and manager roster to
// assignment.Book's Roster port. Both calls run outside the book lock.
type ownerRoster struct {
	h *Hub
}

func (r ownerRoster) Configured(mid string) bool {
	return r.h.cfgEntry(mid) != nil
}

func (r ownerRoster) Has(ctx context.Context, id string) (has, sure bool) {
	return r.h.rosterHas(ctx, id)
}

// removingManager runs remove (a manager's removal) once no move to or from a manager is under way, and keeps new
// ones waiting until it is done.
func (h *Hub) removingManager(remove func() error) error {
	return h.reg().WithManagerRemoval(remove)
}

// carryEngine puts machine mid's engine choice, as from keeps it, in to before the move (#3611): each manager keeps its
// machines' choices in its own settings, and a machine its new manager has none for would go back to herdr. A from that
// can't say (offline, removed, older) leaves to as it is, logged: a move away from a broken manager still goes; so does
// a to too old to keep one. A choice to fails to take stops the move, so a change of owner never changes the engine.
func (h *Hub) carryEngine(ctx context.Context, mid, from, to string) error {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	got, err := buswire.Call(cctx, h.managerCaller(from), devicewire.EngineGetMethod, devicewire.MachineRef{MachineID: mid})
	if err != nil {
		h.logf("managers: [%s] engine choice not carried from %s: %v", mid, from, err)
		return nil
	}
	if got.Choice == nil {
		return nil
	}
	_, err = buswire.Call(cctx, h.managerCaller(to), devicewire.EnginePutMethod, devicewire.MachineEngine{MachineID: mid, Choice: got.Choice})
	if re := (*rpc.Error)(nil); errors.As(err, &re) && re.Code == bus.CodeUnknownMethod {
		h.logf("managers: [%s] %s is too old to keep its engine choice: moved without it", mid, to)
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s could not take machine %s's engine choice: %w", to, mid, err)
	}
	return nil
}

// machineHandedOver makes machine mid manager to's in what the hub shows and routes, offline until it reports it,
// withdraws the other managers' cards on it, cuts the relays another manager has for it (Persona Link comes back to
// to), tells the managers their mutes, and hands every manager its machines again.
func (h *Hub) machineHandedOver(mid, to string) {
	h.agentChanges.handedOver(mid, to) // the extensions' agent.changed still waiting for another manager's (agent_changed.go)
	h.withdrawCardsOn(mid, to)
	h.cutRelays("", mid)
	defer h.mutesChanged()
	defer h.pinsChanged()
	defer h.deletedSessionsChanged()
	if m := h.reg().MachineByID(mid); m != nil {
		defer h.reported.told.Drop(toldHost{h}, m.cfg.ID)()
		why := i18n.Localize(errAssistantOffline, h.userLang())
		m.mu.Lock()
		m.owner = to
		mux := m.offlineLocked(why)
		m.mu.Unlock()
		if mux != nil {
			mux.CloseAll()
		}
		h.connectionEnded(m, why)
		h.broadcastMachines()
		h.sessionsChanged(m)
	}
	h.devicesConfigChanged()
	h.featuresChanged() // its new manager counts for the features every manager must have (archiveManagers)
	h.fleetClientsRefresh()
}

// withdrawCardsOn drops the pending cards on machine mid of another manager than to (mid moved to it: its sessions
// and the questions about them are to's now), those naming one of its sessions without the machine too; the apps
// are told they are over. A card naming no session of mid's stays its manager's.
func (h *Hub) withdrawCardsOn(mid, to string) {
	on := map[string]bool{}
	if m := h.reg().MachineByID(mid); m != nil {
		for _, s := range m.sessionList() {
			on[s.SessionID] = true
		}
	}
	gone := h.reported.cards.MoveMachine(mid, to, on)
	for _, ix := range gone {
		h.broadcastInteractionResolved(ix, proto.NewInteractionResolvedEvent(ix))
	}
}

func (h *Hub) OwnerRoster() (assignment.Roster, bool) {
	return ownerRoster{h}, h.cfg != nil && h.cfg.DevicesOwner != ""
}

func (h *Hub) KnownManager(ctx context.Context, id string) bool { return h.knownManager(ctx, id) }
func (h *Hub) OwnerStore() assignment.Store                     { return h.managerStore() }
func (h *Hub) HoldLinkSwitch(ctx context.Context, ids ...string) (func(), error) {
	return h.holdLinkSwitch(ctx, ids...)
}

func (h *Hub) CarryEngine(ctx context.Context, mid, from, to string) error {
	return h.carryEngine(ctx, mid, from, to)
}

func (h *Hub) RetireShareMachine(ctx context.Context, id string) error {
	return h.retireShareMachine(ctx, id)
}

func (h *Hub) MachineHandedOver(mid, to string) { h.machineHandedOver(mid, to) }
func (h *Hub) RemoveFromKeeper(ctx context.Context, from, mid string) {
	if _, err := keeperCall(ctx, h, from, devicewire.MachinesRemoveMethod, devicewire.MachineRef{MachineID: mid}); err != nil {
		h.logf("managers: [%s] moved away from %s, which could not take it out of its own list: %v", mid, from, err)
	}
}

func (h *Hub) MachineIDTaken(id string) bool { return h.machineIDTaken(id) }
