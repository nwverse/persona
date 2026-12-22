package memorybridge

import (
	"errors"
	"strings"
)

var (
	// ErrSpaceDenied is the single refusal for unknown, cross-space, guest,
	// non-owner and health-space requests. Callers map it to the same not-found
	// answer as a missing conversation so the check does not reveal space state.
	ErrSpaceDenied = errors.New("memory bridge: space access denied")
	// ErrInvalidFork means the request has no usable current question.
	ErrInvalidFork = errors.New("memory bridge: current fork is too short")
	// ErrInvalidDecision means a conclusion lacks an authoritative identity or text.
	ErrInvalidDecision = errors.New("memory bridge: invalid discussion conclusion")
	// ErrInvalidTrigger means a caller asked for a trigger outside the delayed set.
	ErrInvalidTrigger = errors.New("memory bridge: unsupported feedback trigger")
	// ErrOwnerQuoteRequired keeps hub_verified provenance tied to an owner quote.
	ErrOwnerQuoteRequired = errors.New("memory bridge: verified owner feedback needs the owner's resolution text")
	// ErrAuditUnavailable means the durable receipt journal could not be read.
	ErrAuditUnavailable = errors.New("memory bridge: feedback receipt journal unavailable")
)

// SpaceGrant is an opaque authorization for one logical conversation in one
// track space. Only AuthorizeRead or AuthorizeSystemSpace constructs one, and
// Service rejects the zero value. Its fields never cross the package boundary.
type SpaceGrant struct {
	space          string
	conversationID string
	ownerPrivate   bool
	valid          bool
}

// AuthorizeRead checks an interactive owner read. requestedSpace is the
// caller's optional space binding: nil when the caller leaves it out, and a
// pointer to the exact slug otherwise. authoritativeSpace comes from the
// resolved logical conversation, never from the request body.
func AuthorizeRead(requestedSpace *string, authoritativeSpace, conversationID string, known, ownerDevice, guest bool) (SpaceGrant, error) {
	if !known || !ownerDevice || guest || strings.TrimSpace(conversationID) == "" {
		return SpaceGrant{}, ErrSpaceDenied
	}
	if blockedSpace(authoritativeSpace) {
		return SpaceGrant{}, ErrSpaceDenied
	}
	if requestedSpace != nil && strings.TrimSpace(*requestedSpace) != authoritativeSpace {
		return SpaceGrant{}, ErrSpaceDenied
	}
	return SpaceGrant{
		space:          authoritativeSpace,
		conversationID: strings.TrimSpace(conversationID),
		ownerPrivate:   true, // An own full device in a non-guest conversation is the owner's private context.
		valid:          true,
	}, nil
}

// AuthorizeSystemSpace checks a delayed platform trigger such as topic close or
// pre-compaction. There is no interactive device to authenticate, so guest and
// background conversations stay out; the caller must have resolved the
// conversation and its authoritative space first.
func AuthorizeSystemSpace(authoritativeSpace, conversationID string, known, guest, background bool) (SpaceGrant, error) {
	if !known || guest || background || strings.TrimSpace(conversationID) == "" || blockedSpace(authoritativeSpace) {
		return SpaceGrant{}, ErrSpaceDenied
	}
	return SpaceGrant{
		space:          authoritativeSpace,
		conversationID: strings.TrimSpace(conversationID),
		ownerPrivate:   true,
		valid:          true,
	}, nil
}

func blockedSpace(space string) bool {
	return strings.EqualFold(strings.TrimSpace(space), "health")
}

func lifeSpace(space string) bool {
	return strings.EqualFold(strings.TrimSpace(space), "life")
}
