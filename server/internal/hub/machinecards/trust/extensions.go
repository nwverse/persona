package trust

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ExtensionPairing issues codes only after the extension grant has been
// checked and enrollment has resolved an entry in the caller's scope.
type ExtensionPairing interface {
	IsMember() bool
	StoreAvailable() bool
	LinkPairable() bool
	NewMachineCode(context.Context, string) (string, time.Time, error)
	NotifyExtensionCode(actor, extension, id string)
	ComputerInstall(pairURL string) map[string]string
}

var otherManager = rpc.Error{Code: "other_manager", Message: "this extension's manager does not own it"}

// PairLink handles extwire.HubMachinesPairLink from an extension granted machines.pair (#12798).
// It reuses the device pairing-code flow (fromDevice = true): newly added computers are always pending until the
// owner confirms "This is my computer", and already-confirmed computers are never given a new code.
func (s Enrollment[M, C]) PairLink(ctx context.Context, pairing ExtensionPairing, from, extID string, raw json.RawMessage) (wire.MachinesPairLinkResult, error) {
	var p wire.MachinesPairLinkParams
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			return wire.MachinesPairLinkResult{}, &rpc.Error{Code: "invalid_params", Message: err.Error()}
		}
	}
	if pairing.IsMember() {
		return wire.MachinesPairLinkResult{}, &rpc.Error{Code: "mesh_member", Message: "pairing computers through a member hub is not supported"}
	}
	if !pairing.StoreAvailable() {
		return wire.MachinesPairLinkResult{}, &rpc.Error{Code: "unavailable", Message: "no database"}
	}
	if !pairing.LinkPairable() {
		return wire.MachinesPairLinkResult{}, &rpc.Error{Code: "tls_required", Message: "hub TLS or https public_url is required for Persona Link pairing"}
	}
	machineID := strings.TrimSpace(p.MachineID)
	name := strings.TrimSpace(p.Name)
	caller := from
	if caller == "" {
		caller = s.targets.CarrierManager()
	}
	if err := s.addTarget(ctx, from); err != nil {
		return wire.MachinesPairLinkResult{}, mapAddMachineRPCError(err)
	}
	actor := "extension:" + extID
	var add *httpauth.MachineAddRequest
	var existingMachine string
	var id string
	var err error
	s.trust.reg.WithAddOrReuse(func() {
		if machineID != "" && s.trust.reg.KnownEntry(machineID) != nil && name == "" && p.OS == "" && p.Icon == "" {
			existingMachine = machineID
		} else {
			addName := name
			if addName == "" && machineID != "" && httpauth.AdminMachineID.MatchString(machineID) {
				addName = machineID
			}
			add = &httpauth.MachineAddRequest{
				ID:      machineID,
				Name:    addName,
				OS:      p.OS,
				Icon:    p.Icon,
				Manager: from,
			}
		}
		id, _, err = s.computerFor(ctx, existingMachine, add, true, actor, caller)
	})
	if err != nil {
		return wire.MachinesPairLinkResult{}, mapAddMachineRPCError(err)
	}
	link, expires, err := pairing.NewMachineCode(ctx, id)
	if err != nil {
		return wire.MachinesPairLinkResult{}, err
	}
	pairing.NotifyExtensionCode(actor, extID, id)
	displayName := id
	if mc := s.trust.reg.KnownEntry(id); mc != nil && mc.Name != "" {
		displayName = mc.Name
	}
	installLinux := ""
	if inst := pairing.ComputerInstall(link); inst != nil {
		installLinux = inst["linux"]
	}
	return wire.MachinesPairLinkResult{
		MachineID:    id,
		Name:         displayName,
		Link:         link,
		ExpiresAt:    expires.UTC(),
		Pending:      s.trust.access.state.Pending(id),
		InstallLinux: installLinux,
	}, nil
}

// Status handles extwire.HubMachinesStatus from an extension granted machines.read or machines.pair (#12798).
func (s Enrollment[M, C]) Status(from string, raw json.RawMessage) (wire.MachinesStatusResult, error) {
	var p wire.MachinesStatusParams
	if len(bytes.TrimSpace(raw)) == 0 {
		return wire.MachinesStatusResult{}, &rpc.Error{Code: "invalid_params", Message: "machine_id is required"}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return wire.MachinesStatusResult{}, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	id := strings.TrimSpace(p.MachineID)
	if id == "" {
		return wire.MachinesStatusResult{}, &rpc.Error{Code: "invalid_params", Message: "machine_id is required"}
	}
	caller := from
	if caller == "" {
		caller = s.targets.CarrierManager()
	}
	mc := s.trust.reg.KnownEntry(id)
	if mc != nil && s.trust.reg.EntryOwner(id) != caller {
		return wire.MachinesStatusResult{}, &rpc.Error{Code: otherManager.Code, Message: otherManager.Message}
	}
	res := wire.MachinesStatusResult{
		MachineID: id,
		Pending:   s.trust.access.state.Pending(id),
	}
	if mc != nil {
		res.Exists = true
		res.Name = mc.Name
		if res.Name == "" {
			res.Name = mc.ID
		}
	}
	for _, m := range s.trust.reg.MachineList() {
		if m.ID != id {
			continue
		}
		if s.trust.reg.EntryOwner(m.ID) != caller {
			continue
		}
		res.Exists = true
		if m.Name != "" {
			res.Name = m.Name
		}
		res.Online = m.Online || m.Link != nil
		res.NodeOnline = m.Online
		res.Error = m.Error
		if !m.LastSeen.IsZero() {
			res.LastSeen = m.LastSeen.UTC()
		}
		break
	}
	return res, nil
}

func mapAddMachineRPCError(err error) error {
	var ae *Refusal
	if errors.As(err, &ae) && ae.code != "" {
		return &rpc.Error{Code: ae.code, Message: ae.err.Error()}
	}
	return err
}
