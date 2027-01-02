package trust

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machinecards"
	"github.com/nwverse/persona/server/internal/hub/machinecards/registry"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// Targets supplies the manager roster and the disk view including config
// defaults. The registry remains authoritative for live entries and owners.
type Targets interface {
	CarrierManager() string
	ManagerStatus(context.Context, string) (exists, installing bool, err error)
	DiskMachines() []registry.Entry
	KeeperAway(error) bool
}

type Enrollment[M, C comparable] struct {
	trust   Service[M, C]
	targets Targets
}

func (s Service[M, C]) Enrollment(targets Targets) Enrollment[M, C] {
	return Enrollment[M, C]{s, targets}
}

// MaxPendingComputers is how many computers may wait to be confirmed at once: a device adds no more until the user
// confirms or rejects one, or one expires.
const MaxPendingComputers = 3

// Add publishes an administrator's computer without creating a pending row.
func (s Enrollment[M, C]) Add(mc *registry.Entry, by string) (err error) {
	s.trust.reg.WithAddOrReuse(func() { err = s.addMachine(mc, by) })
	return err
}

func (s Enrollment[M, C]) addMachine(mc *registry.Entry, by string) error {
	if s.trust.access.RevokedID(mc.ID) {
		return revokedError()
	}
	err := s.trust.reg.AddMachine(mc, by, s)
	if errors.Is(err, registry.ErrOwnershipReserved) {
		return Refuse(http.StatusConflict, "ownership_reserved", err)
	}
	return err
}

// PrepareMachineAdd normalizes the entry and revokes a previous credential
// before the registry publishes a new machine with the same ID.
func (s Enrollment[M, C]) PrepareMachineAdd(mc *registry.Entry) error {
	if mc.Name == "" {
		mc.Name = mc.ID
	}
	if err := CheckMachineName(mc.Name); err != nil {
		return err
	}
	switch mc.Icon {
	case "server", "laptop", "desktop":
	default:
		mc.Icon = "laptop"
	}
	taken := s.MachineIDTaken(mc.ID)
	if mc.Kind == httpauth.KindSSH && taken {
		return Refuse(http.StatusConflict, "exists", i18n.Err("hub-admin_machines.exists"))
	}
	if !taken {
		// A credential of a computer this id named before would connect as this one. Bounded: d.moving is held.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, err := s.trust.RevokeComputer(ctx, mc.ID)
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

// StageMachine writes the hub.json fallback when no online keeper accepts the entry.
func (s Enrollment[M, C]) StageMachine(mc *registry.Entry, by string, exists bool) error {
	err := httpauth.EditHubJSON(s.trust.dir, func(o *httpauth.JSONObject) error {
		list, err := httpauth.MachineEntries(o)
		if err != nil {
			return err
		}
		for _, raw := range list {
			if httpauth.MachineEntryID(raw) == mc.ID {
				exists = true
			}
		}
		if exists {
			return nil
		}
		entry, err := managerconf.MarshalNoEscape(*mc)
		if err != nil {
			return err
		}
		return o.Set("machines", append(list, entry))
	})
	if err != nil {
		return err
	}
	if exists {
		return Refuse(http.StatusConflict, "exists", i18n.Err("hub-admin_machines.exists"))
	}
	s.trust.effects.Logf("%s: machine %q (%s) added to hub.json", by, mc.ID, mc.Kind)
	return nil
}

// MaxMachineName is how long a computer's name may be, in characters (link.MaxMachineName says the same).
const MaxMachineName = 40

// CheckMachineName refuses a computer's name that is too long or has line breaks or tabs.
func CheckMachineName(name string) error {
	if len([]rune(name)) > MaxMachineName || strings.ContainsAny(name, "\n\r\t") {
		return Refuse(http.StatusBadRequest, "invalid_name", i18n.Err("hub-admin_machines.invalid_name"))
	}
	return nil
}

// addTarget checks the manager a computer is added to (add.manager): "" is the carrier, as before the field was
// there. One the roster lacks is 404 no_manager, one still being installed 409 installing; an offline one is fine,
// as for a move (POST /api/v1/managers/{id}/machines): the computer waits in hub.json until it connects.
func (s Enrollment[M, C]) addTarget(ctx context.Context, id string) error {
	if id == "" || id == s.targets.CarrierManager() {
		return nil
	}
	exists, installing, err := s.targets.ManagerStatus(ctx, id)
	switch {
	case !exists && err == nil:
		return Refuse(http.StatusNotFound, "no_manager", i18n.Err("hub-pairing.no_assistant"))
	case err != nil:
		return Refuse(http.StatusServiceUnavailable, "", err)
	case installing:
		return Refuse(http.StatusConflict, "installing", i18n.Err("hub-pairing.assistant_installing"))
	}
	return nil
}

// toManagerErr is how adding a computer to a manager, or moving the one used again there, is refused, with the
// codes of the move route (POST /api/v1/managers/{id}/machines).
func (s Enrollment[M, C]) toManagerErr(err error) error {
	var refused *Refusal
	switch {
	case err == nil:
		return nil
	case errors.Is(err, registry.ErrUnknownManager): // removed since addTarget
		return Refuse(http.StatusNotFound, "no_manager", i18n.Err("hub-pairing.no_assistant"))
	case errors.As(err, &refused):
		return err
	case errors.Is(err, registry.ErrOwnersUnknown):
		return Refuse(http.StatusServiceUnavailable, "owners_unknown", err)
	case s.targets.KeeperAway(err): // the manager whose own list has it now
		return Refuse(http.StatusServiceUnavailable, "assistant_offline", i18n.Err("hub-pairing.assistant_away"))
	}
	return err
}

// MachineIDTaken: something answers to id already (an entry the hub has or hub.json has, a computer the manager
// reports, the local one).
func (s Enrollment[M, C]) MachineIDTaken(id string) bool {
	var zero M
	if s.trust.reg.KnownEntry(id) != nil || s.trust.reg.MachineByID(id) != zero {
		return true
	}
	for _, m := range s.trust.reg.MachineList() {
		if m.ID == id {
			return true
		}
	}
	for _, m := range s.targets.DiskMachines() {
		if m.ID == id {
			return true
		}
	}
	return false
}

// neverConnected: the manager reports no connection the computer ever had.
func (s Enrollment[M, C]) neverConnected(id string) bool {
	for _, m := range s.trust.reg.MachineList() {
		if m.ID == id {
			return !m.Online && m.LastSeen.IsZero() && m.Link == nil
		}
	}
	return true
}

// ComputerFor holds the same transaction across looking up an existing
// computer and allocating, marking and publishing a new one. Extensions
// supply a manager scope separately and always use the device rules.
func (s Enrollment[M, C]) ComputerFor(ctx context.Context, machine string, add *httpauth.MachineAddRequest, fromDevice bool, actor string) (id string, added bool, err error) {
	if add != nil {
		if err = s.addTarget(ctx, strings.TrimSpace(add.Manager)); err != nil {
			return "", false, err
		}
	}
	s.trust.reg.WithAddOrReuse(func() { id, added, err = s.computerFor(ctx, machine, add, fromDevice, actor, "") })
	return
}

// computerFor is the link computer a code is made for: the one in machine, or the one add describes (added now,
// unless one of that id or name can be used again). fromDevice: a signed-in device asked, so a computer it adds is
// pending, and it makes codes only for pending ones (one already confirmed gets its keys: a code a device hands out
// for it must not let another computer be it). added: it was added now. With add.manager (addTarget checked it), the
// computer is that manager's: added to it, or the one used again moved to it.
func (s Enrollment[M, C]) computerFor(ctx context.Context, machine string, add *httpauth.MachineAddRequest, fromDevice bool, actor, ownerScope string) (id string, added bool, err error) {
	if add == nil {
		if s.trust.access.RevokedID(machine) {
			return "", false, revokedError()
		}
		mc := s.trust.reg.KnownEntry(machine)
		if mc != nil && ownerScope != "" && s.trust.reg.EntryOwner(machine) != ownerScope {
			return "", false, Refuse(http.StatusForbidden, otherManager.Code, &otherManager)
		}
		if mc == nil || mc.Kind != httpauth.KindLink {
			if fromDevice {
				return "", false, Refuse(http.StatusNotFound, "not_found", i18n.Err("hub-pairing.no_computer"))
			}
			return "", false, Refuse(http.StatusBadRequest, "unknown_machine", i18n.Err("hub-pairing.unknown_machine", i18n.Args{"id": machine}))
		}
		if fromDevice {
			if !s.trust.access.state.Pending(machine) {
				return "", false, Refuse(http.StatusConflict, "not_pending", i18n.Err("hub-pairing.confirmed_computer"))
			}
			// Its code asked again: the earlier one did not reach the right computer (or was forwarded), and whatever
			// traded it must not stay in and become the confirmed computer along with the one that trades the new code.
			if _, err := s.trust.RevokeComputer(ctx, machine); err != nil {
				return "", false, err
			}
		}
		return machine, false, nil
	}
	name := strings.TrimSpace(add.Name)
	osName := strings.TrimSpace(add.OS)
	switch osName {
	case "", "mac", "linux", "windows":
	default:
		return "", false, Refuse(http.StatusBadRequest, "invalid_os", i18n.Err("hub-pairing.invalid_os"))
	}
	if name != "" {
		if err := CheckMachineName(name); err != nil {
			return "", false, err
		}
	}
	reusable := func(mc *registry.Entry) bool {
		return mc != nil && mc.Kind == httpauth.KindLink && (!fromDevice || (s.trust.access.state.Pending(mc.ID) && s.neverConnected(mc.ID)))
	}
	target := strings.TrimSpace(add.Manager)
	// reuse is the code for a computer there is already: a device's revokes what an earlier code of it gave. Asked
	// for another manager's, it moves there first.
	reuse := func(id string) (string, bool, error) {
		if s.trust.access.RevokedID(id) {
			return "", false, revokedError()
		}
		if ownerScope != "" && s.trust.reg.EntryOwner(id) != ownerScope {
			return "", false, Refuse(http.StatusForbidden, otherManager.Code, &otherManager)
		}
		if target != "" && s.trust.reg.EntryOwner(id) != target {
			if _, err := s.trust.reg.MoveMachine(ctx, id, target); err != nil {
				return "", false, s.toManagerErr(err)
			}
		}
		if fromDevice {
			if _, err := s.trust.RevokeComputer(ctx, id); err != nil {
				return "", false, err
			}
		}
		return id, false, nil
	}
	if id = strings.TrimSpace(add.ID); id != "" {
		if s.trust.access.RevokedID(id) {
			return "", false, revokedError()
		}
		if !httpauth.AdminMachineID.MatchString(id) {
			return "", false, Refuse(http.StatusBadRequest, "invalid_id", i18n.Err("hub-admin_machines.invalid_id"))
		}
		if mc := s.trust.reg.KnownEntry(id); mc != nil {
			if ownerScope != "" && s.trust.reg.EntryOwner(id) != ownerScope {
				return "", false, Refuse(http.StatusForbidden, otherManager.Code, &otherManager)
			}
			if reusable(mc) {
				return reuse(id)
			}
		}
		if s.MachineIDTaken(id) {
			return "", false, Refuse(http.StatusConflict, "exists", i18n.Err("hub-admin_machines.exists"))
		}
	} else {
		if name == "" {
			return "", false, Refuse(http.StatusBadRequest, "invalid_name", i18n.Err("hub-pairing.name_required"))
		}
		base := machinecards.Slug(name, osName)
		for n := 1; ; n++ {
			id = base
			if n > 1 {
				id = base + "-" + strconv.Itoa(n)
			}
			// The one this name made before and that never connected: its code again, not a second computer.
			if mc := s.trust.reg.KnownEntry(id); mc != nil && mc.Name == name && reusable(mc) {
				if ownerScope == "" || s.trust.reg.EntryOwner(id) == ownerScope {
					return reuse(id)
				}
			}
			if !s.MachineIDTaken(id) {
				break
			}
		}
	}
	if s.trust.access.RevokedID(id) {
		return "", false, revokedError()
	}
	mc := registry.Entry{ID: id, Name: name, Kind: httpauth.KindLink, Icon: add.Icon}
	if !fromDevice {
		return id, true, s.addComputer(ctx, &mc, target, actor)
	}
	if len(s.trust.access.state.PendingIDs()) >= MaxPendingComputers {
		return "", false, Refuse(http.StatusTooManyRequests, "too_many_pending",
			i18n.Err("hub-pairing.too_many_pending", i18n.Args{"count": MaxPendingComputers}))
	}
	if s.trust.store == nil {
		return "", false, Refuse(http.StatusServiceUnavailable, "internal", errors.New("no database"))
	}
	err = s.trust.registerAndPublish(ctx, id, actor, func() error { return s.addComputer(ctx, &mc, target, "device "+actor) })
	if err != nil {
		return "", false, err
	}
	return id, true, nil
}

// addComputer adds mc for the carrier (owner "" or the carrier: addMachine, as before add.manager), else as owner's
// from the start (addMachineTo).
func (s Enrollment[M, C]) addComputer(ctx context.Context, mc *registry.Entry, owner, by string) error {
	if owner == "" || owner == s.targets.CarrierManager() {
		return s.addMachine(mc, by)
	}
	return s.toManagerErr(ownedAddError(s.trust.reg.AddMachineTo(ctx, mc, owner, by, s)))
}

// AddOwnedLocal adds a dedicated local machine: only ever owner's, never the carrier's (OwnerRequired). It is
// exposed only through the authenticated admin machine endpoint.
func (s Enrollment[M, C]) AddOwnedLocal(ctx context.Context, mc *registry.Entry, owner string) error {
	if mc.Kind != "local" || owner == "" || owner == s.targets.CarrierManager() {
		return Refuse(http.StatusBadRequest, "invalid_manager", errors.New("a local machine requires an explicit non-carrier manager"))
	}
	var err error
	s.trust.reg.WithAddOrReuse(func() { err = ownedAddError(s.trust.reg.AddMachineTo(ctx, mc, owner, "admin", s)) })
	return err
}

func ownedAddError(err error) error {
	switch {
	case errors.Is(err, registry.ErrUnknownManager):
		return Refuse(http.StatusBadRequest, "no_manager", err)
	case errors.Is(err, registry.ErrOwnerStoreUnavailable):
		return Refuse(http.StatusServiceUnavailable, "ownership_unavailable", err)
	case errors.Is(err, registry.ErrMachineExists):
		return Refuse(http.StatusConflict, "exists", err)
	default:
		return err
	}
}
