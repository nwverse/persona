package runtimerelay

import (
	"fmt"
	"strings"
)

// NamespacePrefix prefixes runtime ids that reach the host through a relay but
// cannot prove a signed ticket. It keeps an untrusted extension runtime from
// occupying a built-in family identity.
const NamespacePrefix = "ext:"

// reservedFamilies are the canonical identities only a verified ticket (or a
// direct, lineage-checked built-in runtime) may claim. The set is the closed
// built-in agent family vocabulary the design names.
var reservedFamilies = map[string]bool{
	"claude": true,
	"codex":  true,
	"agy":    true,
	"traex":  true,
}

// IsReservedFamily reports whether runtimeID is one of the built-in canonical
// family identities (case-insensitive, separator-tolerant).
func IsReservedFamily(runtimeID string) bool {
	return reservedFamilies[normalizeFamily(runtimeID)]
}

// normalizeFamily folds case and the separators families vary on.
func normalizeFamily(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	var b strings.Builder
	for _, r := range id {
		switch r {
		case '_', '-', '.', ' ':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NamespacedRuntime returns the safe identity for an unverified relay runtime:
// ext:<extension-id>/<runtime>. The result can never equal a reserved built-in
// family because of the prefix.
func NamespacedRuntime(extID, runtimeID string) string {
	extID = strings.TrimSpace(extID)
	runtimeID = strings.TrimSpace(runtimeID)
	if runtimeID == "" {
		runtimeID = extID
	}
	return NamespacePrefix + extID + "/" + runtimeID
}

// Identity is the resolved hello identity after the ticket policy is applied.
// Its fields are unexported with read accessors; construction goes through
// ResolveIdentity so the namespace policy cannot be bypassed.
type Identity struct {
	runtimeID  string
	extID      string
	authorized bool
}

// RuntimeID is the id the host should register: the declared canonical id for a
// verified ticket, otherwise the ext-namespaced id.
func (i Identity) RuntimeID() string { return i.runtimeID }

// ExtID is the ticket's bound extension, empty for an unverified hello.
func (i Identity) ExtID() string { return i.extID }

// Authorized is true only when a valid ticket matched the active grant.
func (i Identity) Authorized() bool { return i.authorized }

// ResolveIdentity applies the w7-f3 identity rule to one relay hello.
//
//   - A valid ticket allows the declared runtime id to participate as a
//     canonical family.
//   - A ticket that was presented but fails verification (forged, expired or
//     wrong grant) is rejected fail closed rather than silently downgraded.
//   - No ticket at all degrades to the ext namespace. The forced
//     "ext:<ext-id>/<runtime>" prefix means even a declared reserved name such
//     as "claude" can never occupy the built-in identity; it becomes
//     "ext:<ext-id>/claude" and cannot win built-in arbitration.
func ResolveIdentity(extID, declaredRuntime string, ticket Claims, ticketPresent, ticketValid bool) (Identity, error) {
	if ticketPresent && !ticketValid {
		return Identity{}, fmt.Errorf("%w: relay ticket was presented but is invalid", ErrTicket)
	}
	if ticketPresent && ticketValid {
		if declaredRuntime == "" {
			declaredRuntime = ticket.ExtID()
		}
		return Identity{runtimeID: declaredRuntime, extID: ticket.ExtID(), authorized: true}, nil
	}
	if extID == "" {
		return Identity{}, fmt.Errorf("%w: cannot namespace a relay runtime without an extension id", ErrTicket)
	}
	return Identity{runtimeID: NamespacedRuntime(extID, declaredRuntime), extID: extID, authorized: false}, nil
}
