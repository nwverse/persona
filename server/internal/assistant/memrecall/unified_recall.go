package memrecall

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols"
)

// EnvMemoryRecall enables platform-side memory.recall passthrough on turn_open,
// phase_shift and local tool_error paths. Default is off so operators can run
// before/after comparisons and disable immediately if manager CPU or live heap
// regresses.
const EnvMemoryRecall = "PERSONA_MEMORY_RECALL"

const (
	// UnifiedRecallTurnOpenMaxBytes caps turn_open dynamic recall output.
	UnifiedRecallTurnOpenMaxBytes = 1400
	// UnifiedRecallPhaseShiftMaxBytes caps incremental phase_shift recall output.
	UnifiedRecallPhaseShiftMaxBytes = 600
	// UnifiedRecallTurnOpenTimeout keeps turn_open strictly non-blocking for TTFT.
	UnifiedRecallTurnOpenTimeout = 250 * time.Millisecond
	// UnifiedRecallPhaseShiftTimeout keeps phase_shift strictly non-blocking.
	UnifiedRecallPhaseShiftTimeout = 200 * time.Millisecond
	// unifiedRecallQueryBytesMost matches the wire protocol query ceiling.
	unifiedRecallQueryBytesMost = 1024
	// unifiedRecallEntryIDPrefix mirrors memoryapp.ExtensionEntryIDPrefix so
	// standing and recall deduplication keys align without a package cycle.
	unifiedRecallEntryIDPrefix = "memory-extension:"
)

// Canonical coarse task types passed through verbatim to memory.recall. The
// platform applies no allowlist: every classified or caller-supplied task type
// is forwarded untouched and the extension decides whether and what to recall.
const (
	TaskTypeIncidentDebug    wire.MemoryRecallTaskType = "incident_debug"
	TaskTypeSolutionDesign   wire.MemoryRecallTaskType = "solution_design"
	TaskTypeBuildAndShip     wire.MemoryRecallTaskType = "build_and_ship"
	TaskTypeProblemDiscovery wire.MemoryRecallTaskType = "problem_discovery"
	TaskTypeCrossPartyCoord  wire.MemoryRecallTaskType = "cross_party_coord"
	TaskTypeOpenDeliberation wire.MemoryRecallTaskType = "open_deliberation"
	TaskTypeReviewAndRetro   wire.MemoryRecallTaskType = "review_and_retro"
	TaskTypePersonalAffair   wire.MemoryRecallTaskType = "personal_affair"
)

// RecallCaller is the minimal read-only RPC surface satisfied by extmgr.Manager.
type RecallCaller interface {
	MemoryRecall(ctx context.Context, provider string, params wire.MemoryRecallParams) (wire.MemoryRecallResult, error)
}

// MemoryRecallEnabled reports whether getenv(EnvMemoryRecall) enables unified
// memory.recall passthrough. Unset or unrecognized values are off (zero calls).
func MemoryRecallEnabled(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	return memorycontrols.RecallSwitchOn(getenv(EnvMemoryRecall))
}

// SpaceOwnership captures the verified authorization and space provenance facts
// used to compute is_owner_private_space truthfully.
type SpaceOwnership struct {
	OwnerPersonal bool
	SpaceKnown    bool
	Guest         bool
	Visitor       bool
	Background    bool
	Outward       bool
	CrossSpace    bool
	Space         string
	Domain        string
}

// IsOwnerPrivateSpace returns true ONLY when the current session is
// affirmatively verified as belonging to the owner's own private personal
// space. Shared spaces, named work spaces, guest/visitor sessions, background
// runs, outward-facing conversations, cross-space requests, health spaces and
// any unknown ownership ALWAYS return false.
func IsOwnerPrivateSpace(in SpaceOwnership) bool {
	if !in.OwnerPersonal || !in.SpaceKnown || in.Guest || in.Visitor || in.Background || in.Outward || in.CrossSpace {
		return false
	}
	space := strings.ToLower(strings.TrimSpace(in.Space))
	domain := strings.ToLower(strings.TrimSpace(in.Domain))
	if space == "health" || domain == "health" || domain == "work" {
		return false
	}
	return space == "" || domain == "life"
}

// ResolveRecallDomain resolves the authoritative recall domain for a space,
// failing closed for health or unknown future domains.
func ResolveRecallDomain(space, domain string) (wire.MemoryBriefDomain, bool) {
	space = strings.ToLower(strings.TrimSpace(space))
	domain = strings.ToLower(strings.TrimSpace(domain))
	if space == "health" || domain == "health" {
		return "", false
	}
	if domain == "" {
		switch space {
		case "":
			return wire.MemoryBriefDomainGeneral, true
		case "life":
			return wire.MemoryBriefDomainLife, true
		default:
			return wire.MemoryBriefDomainWork, true
		}
	}
	switch wire.MemoryBriefDomain(domain) {
	case wire.MemoryBriefDomainGeneral, wire.MemoryBriefDomainWork, wire.MemoryBriefDomainLife:
		return wire.MemoryBriefDomain(domain), true
	default:
		return "", false
	}
}

// ClassifyTaskType infers a coarse task_type from the turn query and resolved
// domain without applying any platform-side allowlist.
func ClassifyTaskType(query, domain, space string) wire.MemoryRecallTaskType {
	q := strings.ToLower(strings.TrimSpace(query))
	dom := strings.ToLower(strings.TrimSpace(domain))
	sp := strings.ToLower(strings.TrimSpace(space))

	if hasAnySignal(q, "panic", "crash", "stack trace", "outage", "incident", "debug", "root cause",
		"failing", "failure", "broken", "regression", "timeout", "500 ", "502 ", "503 ", "error", "bug", "fix ") {
		return TaskTypeIncidentDebug
	}
	if hasAnySignal(q, "architecture", "design", "rfc", "proposal", "trade-off", "tradeoff",
		"schema", "contract", "protocol", "interface", "blueprint", "spec ") {
		return TaskTypeSolutionDesign
	}
	if hasAnySignal(q, "postmortem", "retrospective", "retro ", "lessons learned", "debrief", "code review", "pr review", "audit report") {
		return TaskTypeReviewAndRetro
	}
	if hasAnySignal(q, "coordinate", "cross-team", "stakeholder", "handoff", "align with", "sync with",
		"notify team", "schedule meeting", "follow up with", "escalate") {
		return TaskTypeCrossPartyCoord
	}
	if hasAnySignal(q, "implement", "build ", "deploy", "release", "rollout", "roll out", "publish",
		"open a pr", "merge ", "ship ", "refactor", "migrate") {
		return TaskTypeBuildAndShip
	}
	if hasAnySignal(q, "investigate", "profile ", "benchmark", "measure ", "analyze", "audit ",
		"inspect ", "why does", "root-cause", "find out") {
		return TaskTypeProblemDiscovery
	}
	if dom == "life" || sp == "life" || hasAnySignal(q, "flight", "hotel", "itinerary", "vacation",
		"errand", "grocery", "appointment", "dinner", "birthday", "family trip", "personal trip") {
		return TaskTypePersonalAffair
	}
	return TaskTypeOpenDeliberation
}

func hasAnySignal(text string, signals ...string) bool {
	if text == "" {
		return false
	}
	padded := " " + text + " "
	for _, sig := range signals {
		if strings.Contains(padded, sig) {
			return true
		}
	}
	return false
}

// UnifiedRecallInput holds the platform-resolved request context for one
// turn_open or phase_shift recall attempt.
type UnifiedRecallInput struct {
	Enabled   bool
	SessionID wire.MemoryBriefSessionID
	Query     string
	TaskType  wire.MemoryRecallTaskType
	Projects  []string
	Ownership SpaceOwnership
	MaxBytes  int
	Timeout   time.Duration
}

// UnifiedRecallOutcome reports the bounded rendered lines and whether the
// caller should fall back to legacy memory.entries assembly.
type UnifiedRecallOutcome struct {
	Lines          []string
	ItemIDs        []wire.MemoryRecallItemID
	Trigger        wire.MemoryRecallTrigger
	TaskType       wire.MemoryRecallTaskType
	Called         bool
	FallbackLegacy bool
	Degraded       bool
}

// ExecuteUnifiedRecall invokes read-only memory.recall for turn_open or
// phase_shift turns with strict timeout fail-open, truthful ownership flags,
// full task_type passthrough, standing-memory deduplication and dynamic byte
// capping.
func ExecuteUnifiedRecall(
	ctx context.Context,
	caller RecallCaller,
	ledger *TurnRecallLedger,
	dedup *TurnDedup,
	in UnifiedRecallInput,
	isUnsupported func(error) bool,
	norm func(string) string,
) UnifiedRecallOutcome {
	if !in.Enabled || caller == nil {
		return UnifiedRecallOutcome{FallbackLegacy: true}
	}
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return UnifiedRecallOutcome{}
	}
	domain, ok := ResolveRecallDomain(in.Ownership.Space, in.Ownership.Domain)
	if !ok {
		return UnifiedRecallOutcome{}
	}
	taskType := wire.MemoryRecallTaskType(strings.TrimSpace(string(in.TaskType)))
	if taskType == "" {
		taskType = ClassifyTaskType(query, string(domain), in.Ownership.Space)
	}
	session := strings.TrimSpace(string(in.SessionID))
	trigger, excludeIDs, shouldCall := ledger.PlanUnifiedRecall(session, taskType)
	if !shouldCall {
		return UnifiedRecallOutcome{TaskType: taskType}
	}

	maxBytes := UnifiedRecallTurnOpenMaxBytes
	timeout := UnifiedRecallTurnOpenTimeout
	if trigger == wire.MemoryRecallTriggerPhaseShift {
		maxBytes = UnifiedRecallPhaseShiftMaxBytes
		timeout = UnifiedRecallPhaseShiftTimeout
	}
	if in.MaxBytes > 0 && in.MaxBytes < maxBytes {
		maxBytes = in.MaxBytes
	}
	if in.Timeout > 0 {
		timeout = in.Timeout
	}
	isPrivate := IsOwnerPrivateSpace(in.Ownership)

	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	params := wire.MemoryRecallParams{
		SessionID:           in.SessionID,
		Trigger:             trigger,
		Domain:              domain,
		Space:               strings.TrimSpace(in.Ownership.Space),
		IsOwnerPrivateSpace: isPrivate,
		Projects:            slices.Clone(in.Projects),
		Query:               TruncateUTF8Bytes(query, unifiedRecallQueryBytesMost),
		TaskType:            taskType,
		ExcludeIds:          excludeIDs,
		MaxBytes:            maxBytes,
		BudgetMs:            int(timeout / time.Millisecond),
	}

	res, err := caller.MemoryRecall(callCtx, "", params)
	if err != nil {
		if isUnsupported != nil && isUnsupported(err) {
			return UnifiedRecallOutcome{Trigger: trigger, TaskType: taskType, Called: true, FallbackLegacy: true}
		}
		return UnifiedRecallOutcome{Trigger: trigger, TaskType: taskType, Called: true, Degraded: true}
	}

	lines, acceptedIDs := selectUnifiedRecallLines(res.Items, isPrivate, maxBytes, dedup, norm)
	ledger.CommitUnifiedRecall(session, taskType, acceptedIDs)
	return UnifiedRecallOutcome{
		Lines:    lines,
		ItemIDs:  acceptedIDs,
		Trigger:  trigger,
		TaskType: taskType,
		Called:   true,
		Degraded: res.Degraded,
	}
}

func selectUnifiedRecallLines(
	items []wire.MemoryRecallItem,
	isOwnerPrivate bool,
	maxBytes int,
	dedup *TurnDedup,
	norm func(string) string,
) ([]string, []wire.MemoryRecallItemID) {
	if len(items) == 0 || maxBytes <= 0 {
		return nil, nil
	}
	if norm == nil {
		norm = func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
	}
	var lines []string
	var ids []wire.MemoryRecallItemID
	remaining := maxBytes
	seenLine := make(map[string]bool, len(items))
	for _, it := range items {
		if !recallItemAllowed(it, isOwnerPrivate) {
			continue
		}
		line := formatRecallItemLine(it)
		if line == "" {
			continue
		}
		key := norm(line)
		rawID := strings.TrimSpace(string(it.ID))
		prefixedID := unifiedRecallEntryIDPrefix + rawID
		if key == "" || seenLine[key] || dedup.Has(rawID, key) || dedup.Has(prefixedID, key) {
			continue
		}
		if len(line) > remaining {
			continue
		}
		seenLine[key] = true
		remaining -= len(line)
		dedup.Add(rawID, key)
		dedup.Add(prefixedID, key)
		lines = append(lines, line)
		if it.ID != "" {
			ids = append(ids, it.ID)
		}
	}
	return lines, ids
}

func recallItemAllowed(it wire.MemoryRecallItem, isOwnerPrivate bool) bool {
	if it.Status != wire.MemoryRecallItemStatusActive || it.Standing {
		return false
	}
	dom := strings.ToLower(strings.TrimSpace(string(it.Domain)))
	origin := strings.ToLower(strings.TrimSpace(it.OriginSpace))
	if dom == "health" || origin == "health" {
		return false
	}
	if !isOwnerPrivate {
		if dom == "life" || origin == "life" {
			return false
		}
		if strings.Contains(strings.ToLower(string(it.SubKind)), "private") {
			return false
		}
	}
	return true
}

func formatRecallItemLine(it wire.MemoryRecallItem) string {
	text := collapseSingleLine(it.Text)
	if text == "" {
		text = collapseSingleLine(it.DoInstead)
	}
	return text
}

func collapseSingleLine(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

// TruncateUTF8Bytes trims s to at most maxBytes UTF-8 bytes without splitting a
// multi-byte rune.
func TruncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.TrimSpace(s[:n])
}
