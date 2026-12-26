package memrecall

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// ActiveRecallMaxBytes caps active decisions_query(query=...) memory.recall output.
	ActiveRecallMaxBytes = UnifiedRecallTurnOpenMaxBytes
	// ActiveRecallMaxItems caps the items returned by one active decisions_query(query=...) call.
	ActiveRecallMaxItems = 3
	// ActiveRecallTimeout relaxes explicit tool-call recall beyond the 250ms first-token cap.
	ActiveRecallTimeout = 2 * time.Second
	// ActiveRecallQueryBytesMost matches the wire protocol query byte ceiling.
	ActiveRecallQueryBytesMost = unifiedRecallQueryBytesMost

	// ActiveRecallOmittedUnsupported reports that no extension supports memory.recall.
	ActiveRecallOmittedUnsupported = "recall_unsupported"
	// ActiveRecallOmittedTimeout reports that the active memory.recall RPC timed out.
	ActiveRecallOmittedTimeout = "recall_timeout"
	// ActiveRecallOmittedError reports that the active memory.recall RPC returned an error.
	ActiveRecallOmittedError = "recall_error"
)

// ActiveRecallInput holds the verified session context and explicit query
// parameters for one decisions_query(query=...) memory.recall call.
type ActiveRecallInput struct {
	sessionID       wire.MemoryBriefSessionID
	query           string
	projects        []string
	ownership       SpaceOwnership
	requestedDomain string
	maxBytes        int
	maxItems        int
	timeout         time.Duration
}

// NewActiveRecallInput constructs an ActiveRecallInput for explicit keyword recall.
func NewActiveRecallInput(sessionID wire.MemoryBriefSessionID, query string, ownership SpaceOwnership) ActiveRecallInput {
	return ActiveRecallInput{
		sessionID: sessionID,
		query:     query,
		ownership: ownership,
	}
}

func (in ActiveRecallInput) WithProjects(v []string) ActiveRecallInput {
	in.projects = slices.Clone(v)
	return in
}
func (in ActiveRecallInput) WithDomain(v string) ActiveRecallInput {
	in.requestedDomain = v
	return in
}
func (in ActiveRecallInput) WithMaxBytes(v int) ActiveRecallInput {
	in.maxBytes = v
	return in
}
func (in ActiveRecallInput) WithMaxItems(v int) ActiveRecallInput {
	in.maxItems = v
	return in
}
func (in ActiveRecallInput) WithTimeout(v time.Duration) ActiveRecallInput {
	in.timeout = v
	return in
}

// ActiveRecallItem is one accepted memory item returned by ExecuteActiveRecall.
type ActiveRecallItem struct {
	id   string
	text string
}

func (it ActiveRecallItem) ID() string   { return it.id }
func (it ActiveRecallItem) Text() string { return it.text }

// ActiveRecallOutcome reports the bounded items and any explicit omission reason
// produced by an active decisions_query(query=...) recall call.
type ActiveRecallOutcome struct {
	items   []ActiveRecallItem
	omitted string
	called  bool
}

func (o ActiveRecallOutcome) Items() []ActiveRecallItem { return slices.Clone(o.items) }
func (o ActiveRecallOutcome) Omitted() string           { return o.omitted }
func (o ActiveRecallOutcome) Called() bool              { return o.called }

// MergeRecallProjects merges session-bound projects with an optional explicit
// project argument, normalizing via NormalizeProject while preserving order and
// removing duplicates.
func MergeRecallProjects(sessionProjects []string, explicitProject string) []string {
	var out []string
	seen := make(map[string]bool, len(sessionProjects)+1)
	add := func(raw string) {
		slug := NormalizeProject(raw)
		if slug == "" || seen[slug] {
			return
		}
		seen[slug] = true
		out = append(out, slug)
	}
	for _, p := range sessionProjects {
		add(p)
	}
	add(explicitProject)
	return out
}

func narrowActiveRecallDomain(ownership SpaceOwnership, requestedDomain string) (wire.MemoryBriefDomain, bool, bool) {
	if !ownership.ownerPersonal || ownership.guest || ownership.visitor || ownership.outward {
		return "", false, false
	}
	baseDomain, ok := ResolveRecallDomainFor(ownership)
	if !ok {
		return "", false, false
	}
	isPrivate := IsOwnerPrivateSpace(ownership)
	req := strings.ToLower(strings.TrimSpace(requestedDomain))
	switch req {
	case "":
		return baseDomain, isPrivate, true
	case "health":
		return "", false, false
	case "life":
		if !isPrivate {
			return "", false, false
		}
		return wire.MemoryBriefDomainLife, true, true
	case "work":
		if baseDomain == wire.MemoryBriefDomainLife {
			return "", false, false
		}
		return wire.MemoryBriefDomainWork, false, true
	case "general":
		return wire.MemoryBriefDomainGeneral, false, true
	default:
		return "", false, false
	}
}

func recallItemAllowedForDomain(it wire.MemoryRecallItem, isOwnerPrivate bool, requestedDomain string) bool {
	if !recallItemAllowed(it, isOwnerPrivate) {
		return false
	}
	req := strings.ToLower(strings.TrimSpace(requestedDomain))
	if req == "" {
		return true
	}
	dom := strings.ToLower(strings.TrimSpace(string(it.Domain)))
	if dom == "" || dom == "general" {
		return true
	}
	switch req {
	case "general":
		return false
	case "work":
		return dom == "work"
	case "life":
		return isLifeOrPersonalTag(dom)
	default:
		return false
	}
}

// ExecuteActiveRecall invokes read-only memory.recall(trigger="turn_open") for
// explicit decisions_query(query=...) calls with a relaxed tool-call timeout,
// strict visibility narrowing, bidirectional TurnRecallLedger deduplication,
// and explicit failure reason codes (never falling back to legacy entries).
func ExecuteActiveRecall(
	ctx context.Context,
	caller RecallCaller,
	ledger *TurnRecallLedger,
	in ActiveRecallInput,
	isUnsupported func(error) bool,
	norm func(string) string,
) ActiveRecallOutcome {
	query := TruncateUTF8Bytes(strings.TrimSpace(in.query), ActiveRecallQueryBytesMost)
	if query == "" {
		return ActiveRecallOutcome{}
	}
	projects := MergeRecallProjects(in.projects, "")
	ownership := in.ownership.withProjects(projects)
	domain, isPrivate, allowed := narrowActiveRecallDomain(ownership, in.requestedDomain)
	if !allowed {
		return ActiveRecallOutcome{}
	}
	if caller == nil {
		return ActiveRecallOutcome{omitted: ActiveRecallOmittedUnsupported}
	}

	maxBytes := ActiveRecallMaxBytes
	if in.maxBytes > 0 && in.maxBytes < maxBytes {
		maxBytes = in.maxBytes
	}
	maxItems := ActiveRecallMaxItems
	if in.maxItems > 0 && in.maxItems < maxItems {
		maxItems = in.maxItems
	}
	timeout := ActiveRecallTimeout
	if in.timeout > 0 {
		timeout = in.timeout
	}
	budgetMS := int(timeout / time.Millisecond)
	if budgetMS < 1 {
		budgetMS = 1
	}

	session := strings.TrimSpace(string(in.sessionID))
	excludeIDs := ledger.ActiveRecallExcludeIDs(session)

	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	params := wire.MemoryRecallParams{
		SessionID:           in.sessionID,
		Trigger:             wire.MemoryRecallTriggerTurnOpen,
		Domain:              domain,
		Space:               strings.TrimSpace(in.ownership.space),
		IsOwnerPrivateSpace: isPrivate,
		Projects:            projects,
		Query:               query,
		ExcludeIds:          excludeIDs,
		MaxBytes:            maxBytes,
		BudgetMs:            budgetMS,
	}

	res, err := caller.MemoryRecall(callCtx, "", params)
	if err != nil {
		switch {
		case isUnsupported != nil && isUnsupported(err):
			return ActiveRecallOutcome{omitted: ActiveRecallOmittedUnsupported, called: true}
		case errors.Is(err, context.DeadlineExceeded) || errors.Is(callCtx.Err(), context.DeadlineExceeded):
			return ActiveRecallOutcome{omitted: ActiveRecallOmittedTimeout, called: true}
		default:
			return ActiveRecallOutcome{omitted: ActiveRecallOmittedError, called: true}
		}
	}

	items := ledger.SelectAndCommitActiveRecall(session, res.Items, isPrivate, in.requestedDomain, maxItems, maxBytes, norm)
	return ActiveRecallOutcome{items: items, called: true}
}
