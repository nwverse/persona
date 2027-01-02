package trust

import (
	"context"
	"encoding/json"
	"errors"
	"maps"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machinecards/registry"
	"github.com/nwverse/persona/server/internal/hub/machinecards/trust/truststore"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (a Access) CheckSwitch(id string, lang func() i18n.Lang) error {
	if a.RevokedID(id) {
		return &rpc.Error{Code: "machine_revoked", Message: "machine is revoked"}
	}
	if a.state.Untrusted(id) {
		return &rpc.Error{Code: devicewire.LinkSwitchCodePending, Message: i18n.T(lang(), "hub-machine_trust.pending")}
	}
	return nil
}

type LinkPairs interface {
	RevokeLinkPair(context.Context, string, string) (string, bool, error)
}

// LinkSwitchAudit recovers link switches when their in-memory record is gone.
type LinkSwitchAudit interface {
	LinkSwitchLatest(ctx context.Context, machine string) (*truststore.LinkSwitchRow, error)
	LinkSwitchHistory(ctx context.Context, machine, operation string) ([]truststore.LinkSwitchRow, error)
}

// LinkInUseStore reports whether a machine already holds a live Persona Link credential or open pairing code.
type LinkInUseStore interface {
	MachineLinkInUse(ctx context.Context, machine string) (bool, error)
}

// SwitchAudit adapts raw to LinkSwitchAudit via truststore.Resolve.
func SwitchAudit(raw any) LinkSwitchAudit {
	a, _ := truststore.Resolve[LinkSwitchAudit](raw)
	return a
}

// LinkInUse adapts raw to LinkInUseStore via truststore.Resolve.
func LinkInUse(raw any) LinkInUseStore {
	s, _ := truststore.Resolve[LinkInUseStore](raw)
	return s
}

// RevokeLinkSwitch revokes a specific pair or recovers an unrecorded hash while the entry is still a Link.
func (s Service[M, C]) RevokeLinkSwitch(ctx context.Context, mid, pairHash string, pairs LinkPairs) (int, error) {
	if pairs == nil {
		return 0, errors.New("no database")
	}
	if pairHash != "" {
		id, _, err := pairs.RevokeLinkPair(ctx, pairHash, mid)
		if err != nil || id == "" {
			return 0, err
		}
		s.effects.CloseCredential(id)
		return 1, nil
	}
	if mc := s.reg.KnownEntry(mid); mc == nil || mc.Kind != httpauth.KindLink {
		return 0, nil // not on Persona Link: what it has of one is not this switch's
	}
	if s.creds == nil {
		return 0, errors.New("this store cannot revoke a computer's credentials")
	}
	return s.revokeCredentials(ctx, mid)
}

// RecordSwitch persists an audit step independently of the caller's lifetime.
func (s Service[M, C]) RecordSwitch(ctx context.Context, manager string, mid, op, by, step string, more map[string]any) error {
	detail := map[string]any{"operation": op, "step": step}
	if by != "" {
		detail["by"] = by
	}
	maps.Copy(detail, more)
	b, _ := json.Marshal(detail)
	return s.writeAudit(ctx, mid, "link_switch", "manager:"+manager, b)
}

// EditKept changes keys of a kept machine's entry (the admin page's connector address): got from its keeper,
// changed, put back. false: no manager keeps mid.
func (s Service[M, C]) EditKept(ctx context.Context, mid string, set map[string]any) (bool, error) {
	return s.editKeptIf(ctx, mid, nil, set)
}

// editKeptIf is EditKept when check, given the entry as its keeper has it now, answers nil (nil: always);
// its error otherwise, nothing put (link_switch.go: a compare-and-swap).
func (s Service[M, C]) editKeptIf(ctx context.Context, mid string, check func(json.RawMessage) error, set map[string]any) (bool, error) {
	return s.reg.EditKeptMachine(ctx, mid, func(entry json.RawMessage) (json.RawMessage, error) {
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

// SwapKind compares and updates the keeper or disk entry before publishing the new kind.
func (s Service[M, C]) SwapKind(ctx context.Context, mid, kind string, check func(registry.Entry) error) error {
	decoded := func(raw json.RawMessage) error {
		var mc registry.Entry
		if err := json.Unmarshal(raw, &mc); err != nil {
			return err
		}
		return check(mc)
	}
	if kept, err := s.editKeptIf(ctx, mid, decoded, map[string]any{"kind": kind}); kept {
		if err == nil {
			s.effects.BroadcastMachines() // its manager replaces the machine; its next report shows it so
		}
		return err
	}
	// Serialize the disk edit with adds and renames.
	err := httpauth.EditHubJSON(s.dir, func(o *httpauth.JSONObject) error {
		list, err := httpauth.MachineEntries(o)
		if err != nil {
			return err
		}
		for _, raw := range list {
			if httpauth.MachineEntryID(raw) == mid {
				if err := decoded(raw); err != nil {
					return err
				}
				return httpauth.SetMachineField(o, mid, "kind", kind)
			}
		}
		return ErrNoMachine
	})
	if err != nil {
		return err
	}
	s.reg.EditConfigEntry(mid, func(mc *registry.Entry) { mc.Kind = kind })
	s.effects.DevicesConfigChanged()
	s.effects.BroadcastMachines() // and the mesh record
	return nil
}
