package trust

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machinecards/registry"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

type Naming[M, C comparable] struct {
	trust       Service[M, C]
	setName     func(M, string)
	switching   func(context.Context, string) (bool, error)
	keeperError func(error) (int, string)
}

func (s Service[M, C]) Naming(setName func(M, string), switching func(context.Context, string) (bool, error), keeperError func(error) (int, string)) Naming[M, C] {
	return Naming[M, C]{s, setName, switching, keeperError}
}

// ErrNoMachine: neither hub.json nor a manager's own list has that id (a member's computer is renamed on its own hub).
var ErrNoMachine = Refuse(http.StatusNotFound, "not_found", i18n.Err("hub-machine_trust.no_machine"))

// Rename gives computer id the name (trimmed; "" is its id again), in hub.json and in the running hub, and
// says the name it has now. by is who renamed it (the audit's actor), via how (admin | device | link | system).
func (s Naming[M, C]) Rename(ctx context.Context, id, name, by, via string) (string, error) {
	name = strings.TrimSpace(name)
	if err := CheckMachineName(name); err != nil {
		return "", err
	}
	if strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return "", Refuse(http.StatusBadRequest, "invalid_name", i18n.Err("hub-admin_machines.invalid_name"))
	}
	shown := cmp.Or(name, id)
	rename := func() (string, error) {
		was := ""
		if mc := s.trust.reg.KnownEntry(id); mc != nil {
			was = cmp.Or(mc.Name, id)
		}
		// One its manager keeps in its own list (machines_kept.go): renamed there, which keeps its connection as well.
		if kept, err := s.trust.EditKept(ctx, id, map[string]any{"name": shown}); kept {
			if err != nil {
				status, code := s.keeperError(err)
				return "", Refuse(status, code, err)
			}
			return s.renamed(ctx, id, was, shown, by, via), nil
		}
		found := false
		err := httpauth.EditHubJSON(s.trust.dir, func(o *httpauth.JSONObject) error {
			list, err := httpauth.MachineEntries(o)
			if err != nil {
				return err
			}
			for _, raw := range list {
				if httpauth.MachineEntryID(raw) == id {
					var mc registry.Entry
					_ = json.Unmarshal(raw, &mc)
					was, found = cmp.Or(mc.Name, id), true
				}
			}
			switch {
			case !found:
				return ErrNoMachine
			case was == shown:
				return nil
			}
			return httpauth.SetMachineField(o, id, "name", shown)
		})
		if err != nil {
			return "", err
		}
		return s.renamed(ctx, id, was, shown, by, via), nil
	}
	var renamedName string
	var err error
	s.trust.reg.WithRename(func() { renamedName, err = rename() })
	return renamedName, err
}

// renamed takes computer id's new name (from was, as its entry has it now) into the running hub and the audit; shown
// is the name.
func (s Naming[M, C]) renamed(ctx context.Context, id, was, shown, by, via string) string {
	if was == shown {
		return shown
	}
	detail, _ := json.Marshal(map[string]string{"from": was, "to": shown, "via": via})
	s.trust.Audit(ctx, id, "rename", by, detail)
	s.trust.effects.Logf("[%s] renamed by %s (%s)", id, by, via)
	s.renameLive(id, shown)
	return shown
}

// renameLive takes a computer's new name into the running hub: the entry it hands the manager (which keeps the
// machine and its connection: only the name changed) and the machine the apps see. A name is no change waiting for a
// restart (pendingRestart).
func (s Naming[M, C]) renameLive(id, name string) {
	s.trust.reg.EditConfigEntry(id, func(mc *registry.Entry) { mc.Name = name })
	var zero M
	if m := s.trust.reg.MachineByID(id); m != zero {
		s.setName(m, name)
	}
	s.trust.effects.DevicesConfigChanged()
	s.trust.effects.BroadcastMachines() // and the mesh record
}

// NameAfterSystem names a computer that has just paired its Persona Link after what its system calls it, when it has
// no name of its own yet (added without one: its id); a name it was given is kept, and so is the name of one switching
// from ssh (link_switch.go: it is the same computer, as the user knows it).
func (s Naming[M, C]) NameAfterSystem(ctx context.Context, id, system string) {
	if switching, err := s.switching(ctx, id); switching || err != nil {
		return
	}
	system = strings.Join(strings.Fields(system), " ")
	if r := []rune(system); len(r) > MaxMachineName {
		system = string(r[:MaxMachineName])
	}
	mc := s.trust.reg.KnownEntry(id)
	if system == "" || mc == nil || cmp.Or(mc.Name, id) != id {
		return
	}
	if _, err := s.Rename(ctx, id, system, "link:"+id, "system"); err != nil {
		s.trust.effects.Logf("[%s] its system's name: %v", id, err)
	}
}

// RenameFromLink requires the computer's own manager and a trusted, live
// identity. A completed pairing by itself does not grant permission.
func (s Naming[M, C]) RenameFromLink(ctx context.Context, c C, p devicewire.Rename, lang func() i18n.Lang) (devicewire.RenameReply, error) {
	if err := s.trust.reg.OwnsMachine(c, p.MachineID); err != nil {
		return devicewire.RenameReply{}, err
	}
	if s.trust.access.RevokedID(p.MachineID) {
		return devicewire.RenameReply{}, &rpc.Error{Code: "machine_revoked", Message: "machine is revoked"}
	}
	if s.trust.access.state.Untrusted(p.MachineID) {
		return devicewire.RenameReply{}, &rpc.Error{Code: devicewire.RenameCodePending, Message: i18n.T(lang(), "hub-machine_rename.pending")}
	}
	name, err := s.Rename(ctx, p.MachineID, p.Name, "link:"+p.MachineID, "link")
	var e *Refusal
	switch {
	case errors.As(err, &e):
		return devicewire.RenameReply{}, &rpc.Error{Code: e.code, Message: i18n.Localize(e.err, lang())}
	case err != nil:
		return devicewire.RenameReply{}, err
	}
	return devicewire.RenameReply{Name: name}, nil
}
