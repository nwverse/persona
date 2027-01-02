package memorybridge

import (
	"errors"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

var (
	// ErrSpaceDenied is the single refusal for unknown, cross-space, guest,
	// background, non-owner and health-space requests. Callers map it to the
	// same not-found answer as a missing conversation so the check does not
	// reveal space state.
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

// Caller is the verified conversation role and optional project/tier bounds
// supplied by the assistant. Role is one of main, leader, worker, background
// or side; it never comes from request or model JSON. Its fields stay private
// to the memorybridge application boundary.
type Caller struct {
	role            string
	projects        []string
	authorizedTiers []string
}

// NewCaller builds an authoritative caller snapshot. The role and bounds must
// come from verified session/task state, never from request or model input.
func NewCaller(role string, projects, authorizedTiers []string) Caller {
	return Caller{role: role, projects: append([]string(nil), projects...), authorizedTiers: append([]string(nil), authorizedTiers...)}
}

// SpaceGrant is an opaque authorization for one logical conversation in one
// track space. Only AuthorizeRead or AuthorizeSystemSpace constructs one, and
// Service rejects the zero value. Its fields never cross the package boundary.
type SpaceGrant struct {
	space           string
	domain          string
	conversationID  string
	ownerPrivate    bool
	callerScene     wire.MemoryCallerScene
	projects        []string
	authorizedTiers []string
	valid           bool
}

// AuthorizeRead checks an interactive owner read. requestedSpace is the
// caller's optional space binding: nil when the caller leaves it out, and a
// pointer to the exact slug otherwise. space and domain come from the resolved
// logical conversation and its space profile, never from the request body.
func AuthorizeRead(requestedSpace *string, space, domain, conversationID string, known, ownerDevice, guest, background, outward bool, callers ...Caller) (SpaceGrant, error) {
	if !known || !ownerDevice || guest || background || strings.TrimSpace(conversationID) == "" {
		return SpaceGrant{}, ErrSpaceDenied
	}
	domain, ok := effectiveDomain(space, domain)
	if !ok {
		return SpaceGrant{}, ErrSpaceDenied
	}
	if requestedSpace != nil && strings.TrimSpace(*requestedSpace) != space {
		return SpaceGrant{}, ErrSpaceDenied
	}
	caller, explicit := selectedCaller(callers)
	scene := callerSceneFor(space, domain, outward)
	private := privateSpace(space, domain, guest, background, outward)
	if explicit {
		scene = callerSceneForRole(space, domain, outward, caller.role)
		private = scene == wire.MemoryCallerSceneOwnerMain || scene == wire.MemoryCallerSceneOwnerLeader || scene == wire.MemoryCallerSceneOwnerPrivateSpace
	}
	return SpaceGrant{
		space:           space,
		domain:          domain,
		conversationID:  strings.TrimSpace(conversationID),
		ownerPrivate:    private,
		callerScene:     scene,
		projects:        append([]string(nil), caller.projects...),
		authorizedTiers: normalizeAuthorizedTiers(scene, caller.authorizedTiers),
		valid:           true,
	}, nil
}

// AuthorizeSystemSpace checks a delayed platform trigger such as topic close or
// pre-compaction. There is no interactive device to authenticate, so guest and
// background conversations stay out; the caller must have resolved the
// conversation, its space profile and its outward-sharing state first.
func AuthorizeSystemSpace(space, domain, conversationID string, known, guest, background, outward bool, callers ...Caller) (SpaceGrant, error) {
	if !known || guest || background || strings.TrimSpace(conversationID) == "" {
		return SpaceGrant{}, ErrSpaceDenied
	}
	domain, ok := effectiveDomain(space, domain)
	if !ok {
		return SpaceGrant{}, ErrSpaceDenied
	}
	caller, explicit := selectedCaller(callers)
	scene := callerSceneFor(space, domain, outward)
	private := privateSpace(space, domain, guest, background, outward)
	if explicit {
		scene = callerSceneForRole(space, domain, outward, caller.role)
		private = scene == wire.MemoryCallerSceneOwnerMain || scene == wire.MemoryCallerSceneOwnerLeader || scene == wire.MemoryCallerSceneOwnerPrivateSpace
	}
	return SpaceGrant{
		space:           space,
		domain:          domain,
		conversationID:  strings.TrimSpace(conversationID),
		ownerPrivate:    private,
		callerScene:     scene,
		projects:        append([]string(nil), caller.projects...),
		authorizedTiers: normalizeAuthorizedTiers(scene, caller.authorizedTiers),
		valid:           true,
	}, nil
}

func normalizeAuthorizedTiers(scene wire.MemoryCallerScene, tiers []string) []string {
	if scene != wire.MemoryCallerSceneThirdPartyExt || len(tiers) == 0 {
		return nil
	}
	var out []string
	for _, raw := range tiers {
		t := strings.ToLower(strings.TrimSpace(raw))
		if t != "life" && t != "health" {
			continue
		}
		dup := false
		for _, prev := range out {
			if prev == t {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, t)
		}
	}
	return out
}

// selectedCaller accepts exactly one authoritative caller. No caller preserves
// the legacy test/read mapping; conflicting duplicates fail closed as an
// unspaced background caller instead of restoring the owner-main default.
func selectedCaller(callers []Caller) (Caller, bool) {
	if len(callers) == 0 {
		return Caller{}, false
	}
	if len(callers) != 1 {
		return Caller{role: "background"}, true
	}
	return callers[0], true
}

// callerSceneForRole separates direction leaders from task workers. A worker
// in the unspaced main conversation never inherits owner_main, and an ordinary
// unspaced side conversation fails closed to work_space.
func callerSceneForRole(space, domain string, outward bool, role string) wire.MemoryCallerScene {
	if outward {
		return wire.MemoryCallerSceneOutward
	}
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "worker":
		return wire.MemoryCallerSceneDevAgentHandoff
	case "background":
		return wire.MemoryCallerSceneWorkSpace
	}
	if space == "" {
		switch strings.ToLower(strings.TrimSpace(role)) {
		case "main":
			return wire.MemoryCallerSceneOwnerMain
		case "leader":
			return wire.MemoryCallerSceneOwnerLeader
		default:
			return wire.MemoryCallerSceneWorkSpace
		}
	}
	return callerSceneFor(space, domain, false)
}

// effectiveDomain mirrors spaceprofileadapt.Context's defaults and applies the
// health double gate: the slug and the authoritative configured domain must
// both be non-health. An unset named space stays unscoped (""), never defaults
// to work. Unknown future domains fail closed.
func effectiveDomain(space, domain string) (string, bool) {
	if blockedSpace(space) {
		return "", false
	}
	domain = strings.ToLower(strings.TrimSpace(domain))
	if domain == "" {
		switch spaceNorm := strings.ToLower(strings.TrimSpace(space)); spaceNorm {
		case "":
			domain = "general"
		case "health":
			domain = spaceNorm
		}
	}
	if blockedSpace(domain) {
		return "", false
	}
	switch domain {
	case "", "general", "work", "life":
		return domain, true
	default:
		return "", false
	}
}

// privateSpace limits life-domain recall to the owner's own main/life context.
// Named work spaces and outward-shared conversations never set the flag, even
// when the caller owns the device.
func privateSpace(space, domain string, guest, background, outward bool) bool {
	if guest || background || outward {
		return false
	}
	return space == "" || domain == "life"
}

func callerSceneFor(space, domain string, outward bool) wire.MemoryCallerScene {
	if outward {
		return wire.MemoryCallerSceneOutward
	}
	if space == "" {
		return wire.MemoryCallerSceneOwnerMain
	}
	if domain == "life" {
		return wire.MemoryCallerSceneOwnerPrivateSpace
	}
	return wire.MemoryCallerSceneWorkSpace
}

func blockedSpace(value string) bool {
	return strings.EqualFold(strings.TrimSpace(value), "health")
}
