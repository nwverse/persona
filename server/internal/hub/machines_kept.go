package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machinecards/keptentry"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Machines their manager keeps (docs/assistant/managers.md "Each manager's computers"): a manager that names
// machines.own keeps its own list of computers in its manager.json, and the hub hands it MachinesOwn. The hub then
// edits that list over the bus (devices.machines.*) instead of hub.json, and moves its entries out of hub.json once the
// manager reports them as its own: from then on the hub knows them only as
//   - who keeps each (machinesKeptKey, beside the owners of hub.json's machines: ownership_moves.go), and
//   - what the manager last reported of each (machine_entries.go: the entry without its secrets).
// hub.json stays the staging area for what the hub adds while the manager is away (or for a manager from before): the
// manager is put the entries hub.json gives it that its list lacks when it reports, and they move out then. An edit of
// a machine its manager keeps waits for nothing: with the manager away it is answered 503 assistant_offline.

// machinesKeptKey is the hub's own: machine → the manager that keeps it, for the machines no longer in hub.json.
const machinesKeptKey = "hub.machines_kept"

// machinesLeftKey is the hub's own: machine → the manager whose own list may still have it, though the hub took it away
// (removed from hub.json, or rejected) before that manager could let it go (leaveBehind). Never recorded back (#33353).
const machinesLeftKey = "hub.machines_left"

// tailcatKept stands in for a kept machine's tailcat address, which only its manager has (the hub never dials it):
// the hub shows that the machine has one.
const tailcatKept = "(kept by its manager)"

// ownsList: manager id keeps its own list (its hello named machines.own), as connected now.
func (h *Hub) ownsList(id string) bool {
	for _, p := range h.busRoster() {
		if p.ID == id {
			return slices.Contains(p.Capabilities, assistantwire.CapabilityMachinesOwn)
		}
	}
	return false
}

// keepsList: manager id keeps its own list (ownsList) and its last report said it holds it in its manager.json
// (States.OwnList): edits go to it, and hub.json's machines it reports move out.
func (h *Hub) keepsList(id string) bool {
	return h.reg().OwnListHeld(id) && h.ownsList(id)
}

// errKeepsMachines: a manager that keeps machines in its own list is removed only with them dropped on purpose
// (DELETE /api/v1/managers/{id}?drop_machines=1).
var errKeepsMachines = errors.New("this manager keeps computers in its own list")

// errDefaultMachine: the hub's own default machine (hub.json lists no machines) is in hub.json again at every start,
// so it is not removed (as before); "machines": [] in hub.json removes it.
var errDefaultMachine = i18n.Err("hub-admin_machines.default_machine")

// warnKeeperOld says once that manager id keeps machines in its own list but its build no longer names
// machines.own: they are not connected (nor its list written over) until it is switched forward.
func (h *Hub) warnKeeperOld(id string) {
	said := h.reg().MarkKeeperWarnedOld(id)
	if !said && h.busConnOf(id) != nil {
		h.logf("machines: %s keeps machines in its own list, but its build does not (no %s): they are not connected, "+
			"and its list is handed nothing, until it is switched forward", id, assistantwire.CapabilityMachinesOwn)
	}
}

// keptBy is the manager that keeps machine mid, "" when none does (a hub.json machine, or none at all).
func (h *Hub) keptBy(mid string) string { return h.reg().KeptOwner(mid) }

// knownEntry is machine mid's configured or kept entry as registry resolves it.
func (h *Hub) knownEntry(mid string) *MachineConfig { return h.reg().KnownEntry(mid) }

// knownEntries are hub.json's machines and those their managers keep (by id).
func (h *Hub) knownEntries() []MachineConfig { return h.reg().KnownEntries() }

// errKeeperAway: the manager that keeps the machine is not connected (503 assistant_offline).
var errKeeperAway = errManagerOffline

// keeperCall calls a devices.machines.* method on manager o: errKeeperAway when it is not connected.
func keeperCall[P, R any](ctx context.Context, h *Hub, o string, method buswire.Method[P, R], params P) (R, error) {
	if h.busConnOf(o) == nil {
		var zero R
		return zero, errKeeperAway
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return buswire.Call(cctx, h.managerCaller(o), method, params)
}

// keptEntryFull is machine mid's entry as its keeper has it, secrets included (a move hands it on).
func (h *Hub) keptEntryFull(ctx context.Context, o, mid string) (json.RawMessage, error) {
	out, err := keeperCall(ctx, h, o, devicewire.MachinesGetMethod, devicewire.MachineRef{MachineID: mid})
	if err != nil {
		return nil, err
	}
	if len(out.Entry) == 0 || httpauth.MachineEntryID(out.Entry) != mid {
		return nil, fmt.Errorf("%s gave no entry for %q", o, mid)
	}
	return out.Entry, nil
}

// editKeptMachine changes keys of a kept machine's entry (the admin page's connector address): got from its keeper,
// changed, put back. false: no manager keeps mid.
func (h *Hub) editKeptMachine(ctx context.Context, mid string, set map[string]any) (bool, error) {
	return h.editKeptMachineIf(ctx, mid, nil, set)
}

// editKeptMachineIf is editKeptMachine when check, given the entry as its keeper has it now, answers nil (nil: always);
// its error otherwise, nothing put (link_switch.go: a compare-and-swap).
func (h *Hub) editKeptMachineIf(ctx context.Context, mid string, check func(json.RawMessage) error, set map[string]any) (bool, error) {
	return h.reg().EditKeptMachine(ctx, mid, func(entry json.RawMessage) (json.RawMessage, error) {
		if check != nil {
			if err := check(entry); err != nil {
				return nil, err
			}
		}
		obj, err := managerconf.ParseObject(entry)
		if err != nil {
			return nil, err
		}
		for k, v := range set {
			if err := obj.Set(k, v); err != nil {
				return nil, err
			}
		}
		return obj.Marshal(), nil
	})
}

// machineGone takes a machine the hub no longer has out of what it shows (its manager's next report would too).
func (h *Hub) machineGone(mid string) {
	m := h.reg().MachineByID(mid)
	if m == nil || m.cfg.ID != mid {
		return
	}
	h.reg().RemoveMachine(mid, m)
	h.connectionEnded(m, "removed")
	h.broadcastMachines()
	h.featuresChanged() // an offline owner withheld its features from all while it had this machine (archiveManagers)
	h.peerComponent().MeshTouch()
}

// hubJSONEntry is machine mid's entry in hub.json as the file has it (keys the hub does not read too); nil: none.
// listed: the file has a machines list at all (without one, the hub's machines are its default one).
func hubJSONEntry(dir, mid string) (raw json.RawMessage, listed bool, err error) {
	b, err := os.ReadFile(filepath.Join(dir, "hub.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	o, err := managerconf.ParseObject(b)
	if err != nil {
		return nil, false, err
	}
	if _, listed = o.Get("machines"); !listed {
		return nil, false, nil
	}
	list, err := httpauth.MachineEntries(o)
	if err != nil {
		return nil, true, err
	}
	for _, raw := range list {
		if httpauth.MachineEntryID(raw) == mid {
			return raw, true, nil
		}
	}
	return nil, true, nil
}

// keeperErr is how an edit relayed to a keeper is answered: away is 503 assistant_offline, a refusal 409.
func keeperErr(err error) (int, string) {
	var re *rpc.Error
	switch {
	case errors.Is(err, errDefaultMachine):
		return 409, "default_machine"
	case errors.Is(err, errKeeperAway):
		return 503, "assistant_offline"
	case errors.As(err, &re) && re.Code == devicewire.CodeNotOwnList:
		return 409, devicewire.CodeNotOwnList
	}
	return 502, "manager_failed"
}

func (h *Hub) KeepsList(owner string) bool { return h.keepsList(owner) }
func (h *Hub) KeptEntryFull(ctx context.Context, owner, mid string) (json.RawMessage, error) {
	return h.keptEntryFull(ctx, owner, mid)
}

func (h *Hub) MachineGone(mid string)                           { h.machineGone(mid) }
func (h *Hub) DropPending(ctx context.Context, mid, why string) { h.dropPending(ctx, mid, why) }
func (h *Hub) MachineAudit(ctx context.Context, mid, action, actor string, detail json.RawMessage) {
	h.machineAudit(ctx, mid, action, actor, detail)
}

func (h *Hub) ConfigAvailable() bool { return h.cfg != nil && h.cfg.dir != "" }
func (h *Hub) HubJSONEntry(mid string) (json.RawMessage, bool, error) {
	return hubJSONEntry(h.cfg.dir, mid)
}

func (h *Hub) MarshalEntry(mc MachineConfig) (json.RawMessage, error) {
	return managerconf.MarshalNoEscape(mc)
}
func (h *Hub) KeeperGet(ctx context.Context, owner, mid string) (json.RawMessage, error) {
	got, err := keeperCall(ctx, h, owner, devicewire.MachinesGetMethod, devicewire.MachineRef{MachineID: mid})
	return got.Entry, err
}

func (h *Hub) KeeperPut(ctx context.Context, owner, mid string, entry json.RawMessage) error {
	_, err := keeperCall(ctx, h, owner, devicewire.MachinesPutMethod, devicewire.MachinePut{Entry: entry})
	return err
}

func (h *Hub) KeeperRemove(ctx context.Context, owner, mid string) error {
	_, err := keeperCall(ctx, h, owner, devicewire.MachinesRemoveMethod, devicewire.MachineRef{MachineID: mid})
	return err
}

func (h *Hub) KeeperAway(err error) bool { return errors.Is(err, errKeeperAway) }
func (h *Hub) IsNoDevice(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == devicewire.CodeNoDevice
}

func (h *Hub) SameKeptEntry(a, b json.RawMessage) bool       { return keptentry.Same(a, b) }
func (h *Hub) CanonicalKeptEntry(raw json.RawMessage) string { return keptentry.Canonical(raw) }
func (h *Hub) DefaultMachineError() error                    { return errDefaultMachine }

func (h *Hub) MoveEntriesOutOfHubJSON(ids []string) ([]json.RawMessage, error) {
	var moved []json.RawMessage
	err := httpauth.EditHubJSON(h.cfg.dir, func(obj *httpauth.JSONObject) error {
		list, err := httpauth.MachineEntries(obj)
		if err != nil {
			return err
		}
		kept := make([]json.RawMessage, 0, len(list))
		for _, raw := range list {
			if containsID(ids, httpauth.MachineEntryID(raw)) {
				moved = append(moved, raw)
				continue
			}
			kept = append(kept, raw)
		}
		if len(moved) == 0 {
			return nil
		}
		if err := keptentry.WriteMovedCopy(h.cfg.dir, moved); err != nil {
			return err
		}
		return obj.Set("machines", kept)
	})
	return moved, err
}

func (h *Hub) AppendEntryToHubJSON(entry json.RawMessage) error {
	return httpauth.EditHubJSON(h.cfg.dir, func(o *httpauth.JSONObject) error {
		list, err := httpauth.MachineEntries(o)
		if err != nil {
			return err
		}
		for _, raw := range list {
			if httpauth.MachineEntryID(raw) == httpauth.MachineEntryID(entry) {
				return nil
			}
		}
		return o.Set("machines", append(list, entry))
	})
}

func containsID(ids []string, id string) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

func (h *Hub) EntryID(raw json.RawMessage) string { return httpauth.MachineEntryID(raw) }
