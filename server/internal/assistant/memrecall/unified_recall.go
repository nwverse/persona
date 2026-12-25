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
	ownerPersonal bool
	spaceKnown    bool
	guest         bool
	visitor       bool
	background    bool
	outward       bool
	crossSpace    bool
	workScoped    bool
	role          string
	space         string
	domain        string
}

// NewSpaceOwnership builds a conservative SpaceOwnership (all private flags
// default to false).
func NewSpaceOwnership(space, domain string) SpaceOwnership {
	return SpaceOwnership{space: space, domain: domain}
}

func (o SpaceOwnership) WithOwnerPersonal(v bool) SpaceOwnership { o.ownerPersonal = v; return o }
func (o SpaceOwnership) WithSpaceKnown(v bool) SpaceOwnership    { o.spaceKnown = v; return o }
func (o SpaceOwnership) WithGuest(v bool) SpaceOwnership         { o.guest = v; return o }
func (o SpaceOwnership) WithVisitor(v bool) SpaceOwnership       { o.visitor = v; return o }
func (o SpaceOwnership) WithBackground(v bool) SpaceOwnership    { o.background = v; return o }
func (o SpaceOwnership) WithOutward(v bool) SpaceOwnership       { o.outward = v; return o }
func (o SpaceOwnership) WithCrossSpace(v bool) SpaceOwnership    { o.crossSpace = v; return o }
func (o SpaceOwnership) WithWorkScope(v bool) SpaceOwnership     { o.workScoped = v; return o }
func (o SpaceOwnership) WithRole(v string) SpaceOwnership        { o.role = v; return o }

func (o SpaceOwnership) withProjects(projects []string) SpaceOwnership {
	for _, p := range projects {
		if strings.TrimSpace(p) != "" {
			o.workScoped = true
			return o
		}
	}
	return o
}

// IsOwnerPrivateSpace returns true ONLY when the current session is
// affirmatively verified as belonging to the owner's own private personal
// space (the verified main personal session or an explicit life space).
// Shared spaces, named work spaces, project directions, task workers,
// project-bound sessions, unclassified non-main sessions, guest/visitor
// sessions, background runs, outward-facing conversations, cross-space
// requests, health spaces and any unknown ownership ALWAYS return false.
func IsOwnerPrivateSpace(in SpaceOwnership) bool {
	if !in.ownerPersonal || !in.spaceKnown || in.guest || in.visitor || in.background || in.outward || in.crossSpace || in.workScoped {
		return false
	}
	space := strings.ToLower(strings.TrimSpace(in.space))
	domain := strings.ToLower(strings.TrimSpace(in.domain))
	role := strings.ToLower(strings.TrimSpace(in.role))
	if space == "health" || domain == "health" || domain == "work" || domain == "workspace" {
		return false
	}
	if role == "worker" || role == "background" {
		return false
	}
	if role == "leader" && domain != "life" {
		return false
	}
	if domain == "life" || (space == "life" && domain == "") {
		return true
	}
	return space == "" && role == "main"
}

// ResolveRecallDomain resolves the authoritative recall domain for a space,
// failing closed for health or unknown future domains.
func ResolveRecallDomain(space, domain string) (wire.MemoryBriefDomain, bool) {
	return ResolveRecallDomainFor(NewSpaceOwnership(space, domain))
}

// ResolveRecallDomainFor resolves the explicit recall domain from verified
// space, role and project ownership. Workspaces, project directions, task
// workers and project-bound sessions always resolve explicitly to "work"
// because extensions do not infer domain from space names.
func ResolveRecallDomainFor(in SpaceOwnership) (wire.MemoryBriefDomain, bool) {
	space := strings.ToLower(strings.TrimSpace(in.space))
	domain := strings.ToLower(strings.TrimSpace(in.domain))
	role := strings.ToLower(strings.TrimSpace(in.role))
	if space == "health" || domain == "health" {
		return "", false
	}
	if domain == "work" || domain == "workspace" {
		return wire.MemoryBriefDomainWork, true
	}
	if domain == "life" && role != "worker" && !in.workScoped {
		return wire.MemoryBriefDomainLife, true
	}
	if role == "leader" || role == "worker" || in.workScoped {
		return wire.MemoryBriefDomainWork, true
	}
	if space != "" && space != "life" {
		return wire.MemoryBriefDomainWork, true
	}
	if space == "life" && domain == "" {
		return wire.MemoryBriefDomainLife, true
	}
	if domain == "" || domain == "general" {
		return wire.MemoryBriefDomainGeneral, true
	}
	return "", false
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
	enabled   bool
	sessionID wire.MemoryBriefSessionID
	query     string
	taskType  wire.MemoryRecallTaskType
	projects  []string
	ownership SpaceOwnership
	maxBytes  int
	timeout   time.Duration
}

// NewUnifiedRecallInput constructs a UnifiedRecallInput for turn_open or
// phase_shift recall.
func NewUnifiedRecallInput(enabled bool, sessionID wire.MemoryBriefSessionID, query string, ownership SpaceOwnership) UnifiedRecallInput {
	return UnifiedRecallInput{
		enabled:   enabled,
		sessionID: sessionID,
		query:     query,
		ownership: ownership,
	}
}

func (in UnifiedRecallInput) WithTaskType(v wire.MemoryRecallTaskType) UnifiedRecallInput {
	in.taskType = v
	return in
}
func (in UnifiedRecallInput) WithProjects(v []string) UnifiedRecallInput { in.projects = v; return in }
func (in UnifiedRecallInput) WithMaxBytes(v int) UnifiedRecallInput      { in.maxBytes = v; return in }
func (in UnifiedRecallInput) WithTimeout(v time.Duration) UnifiedRecallInput {
	in.timeout = v
	return in
}

// UnifiedRecallOutcome reports the bounded rendered lines and whether the
// caller should fall back to legacy memory.entries assembly.
type UnifiedRecallOutcome struct {
	lines          []string
	itemIDs        []wire.MemoryRecallItemID
	trigger        wire.MemoryRecallTrigger
	taskType       wire.MemoryRecallTaskType
	called         bool
	fallbackLegacy bool
	degraded       bool
}

func (o UnifiedRecallOutcome) Lines() []string                     { return o.lines }
func (o UnifiedRecallOutcome) ItemIDs() []wire.MemoryRecallItemID  { return o.itemIDs }
func (o UnifiedRecallOutcome) Trigger() wire.MemoryRecallTrigger   { return o.trigger }
func (o UnifiedRecallOutcome) TaskType() wire.MemoryRecallTaskType { return o.taskType }
func (o UnifiedRecallOutcome) Called() bool                        { return o.called }
func (o UnifiedRecallOutcome) FallbackLegacy() bool                { return o.fallbackLegacy }
func (o UnifiedRecallOutcome) Degraded() bool                      { return o.degraded }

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
	if !in.enabled || caller == nil {
		return UnifiedRecallOutcome{fallbackLegacy: true}
	}
	query := strings.TrimSpace(in.query)
	if query == "" {
		return UnifiedRecallOutcome{}
	}
	ownership := in.ownership.withProjects(in.projects)
	domain, ok := ResolveRecallDomainFor(ownership)
	if !ok {
		return UnifiedRecallOutcome{}
	}
	taskType := wire.MemoryRecallTaskType(strings.TrimSpace(string(in.taskType)))
	if taskType == "" {
		taskType = ClassifyTaskType(query, string(domain), ownership.space)
	}
	session := strings.TrimSpace(string(in.sessionID))
	trigger, excludeIDs, shouldCall := ledger.PlanUnifiedRecall(session, taskType)
	if !shouldCall {
		return UnifiedRecallOutcome{taskType: taskType}
	}

	maxBytes := UnifiedRecallTurnOpenMaxBytes
	timeout := UnifiedRecallTurnOpenTimeout
	if trigger == wire.MemoryRecallTriggerPhaseShift {
		maxBytes = UnifiedRecallPhaseShiftMaxBytes
		timeout = UnifiedRecallPhaseShiftTimeout
	}
	if in.maxBytes > 0 && in.maxBytes < maxBytes {
		maxBytes = in.maxBytes
	}
	if in.timeout > 0 {
		timeout = in.timeout
	}
	isPrivate := IsOwnerPrivateSpace(ownership)

	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	params := wire.MemoryRecallParams{
		SessionID:           in.sessionID,
		Trigger:             trigger,
		Domain:              domain,
		Space:               strings.TrimSpace(in.ownership.space),
		IsOwnerPrivateSpace: isPrivate,
		Projects:            slices.Clone(in.projects),
		Query:               TruncateUTF8Bytes(query, unifiedRecallQueryBytesMost),
		TaskType:            taskType,
		ExcludeIds:          excludeIDs,
		MaxBytes:            maxBytes,
		BudgetMs:            int(timeout / time.Millisecond),
	}

	res, err := caller.MemoryRecall(callCtx, "", params)
	if err != nil {
		if isUnsupported != nil && isUnsupported(err) {
			return UnifiedRecallOutcome{trigger: trigger, taskType: taskType, called: true, fallbackLegacy: true}
		}
		return UnifiedRecallOutcome{trigger: trigger, taskType: taskType, called: true, degraded: true}
	}

	lines, acceptedIDs := selectUnifiedRecallLines(res.Items, isPrivate, maxBytes, dedup, norm)
	ledger.CommitUnifiedRecall(session, taskType, acceptedIDs)
	return UnifiedRecallOutcome{
		lines:    lines,
		itemIDs:  acceptedIDs,
		trigger:  trigger,
		taskType: taskType,
		called:   true,
		degraded: res.Degraded,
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
