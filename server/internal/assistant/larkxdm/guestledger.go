// The larkx private-DM visitor's guest-ledger registration and lookup, sunk from the assistant root so the root
// package does not grow larkx-specific state. The root wires the one meeting-session ledger behind GuestLedger.
//
//persona:layer application
package larkxdm

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/meetingsessionwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// GuestLedger is the narrow guest-record surface the DM component needs; the assistant root adapts its
// meetingsession service to it.
type GuestLedger interface {
	PutGuest(ctx context.Context, session string, rec meetingsessionwire.GuestRecord) error
	GuestTargetOf(ctx context.Context, machine, session string, kind meetingsessionwire.GuestKind) (string, bool, error)
	GuestRecord(ctx context.Context, session string) (meetingsessionwire.GuestRecord, bool, error)
}

// RegisterGuest records an isolated private-DM visitor before the node discovers its tools. An empty tool list gets
// the single reply tool; it returns the normalized tools so the caller starts the runtime with the same list.
func RegisterGuest(ctx context.Context, ledger GuestLedger, machine, id, key string, tools []string) ([]string, error) {
	if len(tools) == 0 {
		tools = []string{ReplyTool}
	}
	err := ledger.PutGuest(ctx, id, meetingsessionwire.GuestRecord{
		MachineID: wireids.MachineID(machine),
		Tools:     slices.Clone(tools),
		Kind:      meetingsessionwire.GuestKindLarkXDM,
		LarkxDM:   key,
	})
	return tools, err
}

// GuestKey returns the visitor sender/chat key for a session recorded as a larkx DM guest.
func GuestKey(ctx context.Context, ledger GuestLedger, machine, session string) (string, bool, error) {
	return ledger.GuestTargetOf(ctx, machine, session, meetingsessionwire.GuestKindLarkXDM)
}

// KeyFor is the Service-bound lookup root call sites reach through s.guests.dm without a new import.
func (s *Service) KeyFor(ctx context.Context, ledger GuestLedger, machine, session string) (string, bool, error) {
	return GuestKey(ctx, ledger, machine, session)
}

// KnowsSession reports whether session is the DM session the request belongs to, including a placeholder that an
// isolated runtime adopted. The ledger read is the only root-side state this needs.
func KnowsSession(ctx context.Context, ledger GuestLedger, key, requestSession, session string) bool {
	if session == requestSession {
		return true
	}
	rec, ok, err := ledger.GuestRecord(ctx, requestSession)
	if err != nil || !ok {
		return false
	}
	return SessionMatches(key, requestSession, session, string(rec.Kind), rec.LarkxDM, rec.RuntimeSession)
}
