// airlock_state.go holds the pure, deterministic decision-state kernel for the
// enforced outboundhook airlock route and the per-domain mode-bridge migration
// modeled by spec/formal/outbound-airlock/OutboundAirlockU1.tla.
//
// The kernel is side-effect free: it never reads a clock, performs IO, logs,
// spawns goroutines or consults a model. Production adapters feed it closed
// observations and execute the closed decisions and anonymous FunnelEvent
// specifications it returns. An optional trace observer travels in the context
// (nil in production) and is used by TestOutboundAirlockTraceExport to record
// real production transitions as JSONL traces for the formal model.

package outboundcomposeadapt

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/outboundcompose"
)

// Closed enforced-route mode vocabulary mirrored in OutboundAirlockU1.tla.
const (
	airlockRouteModeOff     = "off"
	airlockRouteModeShadow  = "shadow"
	airlockRouteModeEnforce = "enforce"
)

// Closed route lifecycle stages mirrored in OutboundAirlockU1.tla.
const (
	airlockStageStart    = "start"
	airlockStageDispatch = "dispatch"
	airlockStageScreen   = "screen"
	airlockStageTerminal = "terminal"
)

// Closed provider-dispatch classes mirrored in OutboundAirlockU1.tla.
const (
	airlockDispatchNone          = "none"
	airlockDispatchNoProvider    = "no_provider"
	airlockDispatchTimeout       = "timeout"
	airlockDispatchProviderError = "provider_error"
	airlockDispatchCandidates    = "candidates"
)

// Closed visiblewrite airlock screen states mirrored in OutboundAirlockU1.tla.
const (
	airlockScreenNone     = "none"
	airlockScreenPending  = "pending"
	airlockScreenAdopted  = "adopted"
	airlockScreenRejected = "rejected"
	airlockScreenEmpty    = "empty"
)

// Closed route terminal states mirrored in OutboundAirlockU1.tla.
const (
	airlockTerminalNone           = "none"
	airlockTerminalAdopted        = "adopted"
	airlockTerminalFrozenBaseline = "frozen_baseline"
)

// Closed eligibility states mirrored in OutboundAirlockU1.tla.
const (
	airlockEligibilityPending           = "pending"
	airlockEligibilityEligible          = "eligible"
	airlockEligibilityOwnerAuthored     = "skipped_owner_authored"
	airlockEligibilityBotIdentity       = "skipped_bot_identity"
	airlockEligibilityFastPathStanding  = "skipped_fast_path_standing"
	airlockEligibilityFastPathComposite = "skipped_fast_path_composite"
	airlockEligibilityFastPathDelegated = "skipped_fast_path_delegated"
	airlockEligibilityPrivacyBlocked    = "skipped_privacy_blocked"
	airlockEligibilitySelfChat          = "skipped_self_chat"
	airlockEligibilityEmptyCandidate    = "skipped_empty_candidate"
	airlockEligibilityUnknown           = "skipped_unknown"
)

// Closed mode-bridge domain states mirrored in OutboundAirlockU1.tla.
const (
	airlockBridgeSentinelAbsent  = "absent"
	airlockBridgeSentinelPresent = "present"

	airlockBridgeSlotUnset  = "unset"
	airlockBridgeSlotUser   = "user"
	airlockBridgeSlotSeeded = "seeded"

	airlockBridgeStageIdle       = "idle"
	airlockBridgeStageOffSkipped = "off_skipped"
	airlockBridgeStageFault      = "fault"
	airlockBridgeStageDone       = "done"
)

// airlockRouteModeOf maps the closed outbound compose mode onto the route mode
// vocabulary. Invalid modes normalize to off.
func airlockRouteModeOf(m outboundcompose.Mode) string {
	switch outboundcompose.NormalizeMode(m) {
	case outboundcompose.ModeEnforce:
		return airlockRouteModeEnforce
	case outboundcompose.ModeShadow:
		return airlockRouteModeShadow
	default:
		return airlockRouteModeOff
	}
}

// airlockFunnelModeFor returns the closed funnel mode token for a request mode.
func airlockFunnelModeFor(m outboundcompose.Mode) string {
	return outboundcompose.NormalizeMode(m).String()
}

// airlockEligibilitySkipReason maps a CheckEligibility rejection reason onto the
// closed funnel reason vocabulary.
func airlockEligibilitySkipReason(reason string) string {
	switch strings.TrimSpace(reason) {
	case "empty_draft":
		return FunnelReasonEmptyCandidate
	case "user_edited":
		return FunnelReasonOwnerAuthored
	default:
		return FunnelReasonUnknown
	}
}

// airlockEligibilityState maps a closed funnel skip reason onto the modeled
// eligibility state token.
func airlockEligibilityState(funnelReason string) string {
	switch normalizeFunnelReason(funnelReason) {
	case FunnelReasonOwnerAuthored:
		return airlockEligibilityOwnerAuthored
	case FunnelReasonBotIdentity:
		return airlockEligibilityBotIdentity
	case FunnelReasonFastPathStanding:
		return airlockEligibilityFastPathStanding
	case FunnelReasonFastPathComposite:
		return airlockEligibilityFastPathComposite
	case FunnelReasonFastPathDelegated:
		return airlockEligibilityFastPathDelegated
	case FunnelReasonPrivacyBlocked:
		return airlockEligibilityPrivacyBlocked
	case FunnelReasonSelfChat:
		return airlockEligibilitySelfChat
	case FunnelReasonEmptyCandidate:
		return airlockEligibilityEmptyCandidate
	default:
		return airlockEligibilityUnknown
	}
}

// airlockPreDispatchSkip classifies the closed pre-provider message-send gates.
// Privacy review wins over the bot-identity gate, matching the production order.
func airlockPreDispatchSkip(needsPrivacyReview, shadowPrivacyBlocked, autoSendEligible bool) (reason string, skip bool) {
	if needsPrivacyReview || shadowPrivacyBlocked {
		return FunnelReasonPrivacyBlocked, true
	}
	if autoSendEligible {
		return FunnelReasonBotIdentity, true
	}
	return "", false
}

// airlockFastPathSkipReason maps a committed-send fast-path kind onto its
// closed funnel reason token.
func airlockFastPathSkipReason(kind string) string {
	switch strings.TrimSpace(kind) {
	case "standing_authorization":
		return FunnelReasonFastPathStanding
	case outboundvoice.KindCompositeOneShot:
		return FunnelReasonFastPathComposite
	case "agent_communication":
		return FunnelReasonFastPathDelegated
	default:
		return ""
	}
}

// airlockRejectCodes is the closed visiblewrite diagnostic plus screen fallback
// vocabulary accepted by the model. Any unexpected token normalizes to the
// closed visiblewrite_guard_failed fallback.
var airlockRejectCodes = map[string]struct{}{
	"empty_candidate":                {},
	"unexpected_code_fence":          {},
	"invisible_control_chars":        {},
	"visiblewrite_guard_failed":      {},
	"slot_render_failed":             {},
	"slot_retention_failed":          {},
	"length_budget_exceeded":         {},
	"missing_context":                {},
	"unclear_ask":                    {},
	"unresolved_reference":           {},
	"unauthorized_entity_scope":      {},
	"dangerous_url_scheme":           {},
	"payload_hash_mismatch":          {},
	"unauthorized_slot":              {},
	"unauthorized_free_text_url":     {},
	"unauthorized_free_text_mention": {},
	"raw_native_tag":                 {},
	"ascii_symbol_mutated":           {},
	"ascii_symbol_dropped":           {},
}

func airlockNormalizeRejectCode(code string) string {
	code = strings.TrimSpace(code)
	if _, ok := airlockRejectCodes[code]; ok {
		return code
	}
	return "visiblewrite_guard_failed"
}

// airlockFunnelSpec is one closed anonymous FunnelEvent specification produced
// by a route transition. The adapter supplies the request metadata and records
// the concrete event; the kernel never carries prose, target ids or URLs.
type airlockFunnelSpec struct {
	Checker       string
	Stage         string
	Reason        string
	Mode          string
	FindingsCount int
	FindingsCodes []string
	HasFindings   bool
	WithLatency   bool
}

// airlockTraceSink receives real production transition snapshots when a test
// supplies it through the context. Production contexts carry no sink, so the
// observer costs one nil check per route or bridge run.
type airlockTraceSink func(airlockTraceRecord)

type airlockTraceSinkKey struct{}

// withAirlockTraceSink attaches a trace observer to ctx for in-package tests.
func withAirlockTraceSink(ctx context.Context, sink airlockTraceSink) context.Context {
	if sink == nil {
		return ctx
	}
	return context.WithValue(ctx, airlockTraceSinkKey{}, sink)
}

func airlockTraceSinkFromContext(ctx context.Context) airlockTraceSink {
	if ctx == nil {
		return nil
	}
	sink, _ := ctx.Value(airlockTraceSinkKey{}).(airlockTraceSink)
	return sink
}

// airlockRouteSnapshot is the closed JSON projection of one route state,
// matching the route variables of OutboundAirlockU1.tla.
type airlockRouteSnapshot struct {
	Component       string `json:"component"`
	RouteMode       string `json:"routeMode"`
	DispatcherWired bool   `json:"dispatcherWired"`
	RouteStage      string `json:"routeStage"`
	Eligibility     string `json:"eligibility"`
	DispatchClass   string `json:"dispatchClass"`
	CandidateCount  int    `json:"candidateCount"`
	Airlock         string `json:"airlock"`
	RejectCode      string `json:"rejectCode"`
	Terminal        string `json:"terminal"`
	FrozenBaseline  bool   `json:"frozenBaseline"`
	Adopted         bool   `json:"adopted"`
	LegacyConsulted bool   `json:"legacyConsulted"`
	RawLeak         bool   `json:"rawLeak"`
	LastEvent       string `json:"lastEvent"`
}

// airlockRouteState is the pure decision state of one enforced airlock attempt.
// The zero value is not valid; construct it with newAirlockRouteState.
type airlockRouteState struct {
	routeMode       string
	dispatcherWired bool
	routeStage      string
	eligibility     string
	dispatchClass   string
	candidateCount  int
	airlock         string
	rejectCode      string
	terminal        string
	frozenBaseline  bool
	adopted         bool
	legacyConsulted bool
	rawLeak         bool
	lastEvent       string
}

func newAirlockRouteState(dispatcherWired bool) airlockRouteState {
	return airlockRouteState{
		routeMode:       airlockRouteModeEnforce,
		dispatcherWired: dispatcherWired,
		routeStage:      airlockStageStart,
		eligibility:     airlockEligibilityPending,
		dispatchClass:   airlockDispatchNone,
		airlock:         airlockScreenNone,
		rejectCode:      "none",
		terminal:        airlockTerminalNone,
		lastEvent:       "none",
	}
}

func (s airlockRouteState) snapshot() airlockRouteSnapshot {
	return airlockRouteSnapshot{
		Component:       "route",
		RouteMode:       s.routeMode,
		DispatcherWired: s.dispatcherWired,
		RouteStage:      s.routeStage,
		Eligibility:     s.eligibility,
		DispatchClass:   s.dispatchClass,
		CandidateCount:  s.candidateCount,
		Airlock:         s.airlock,
		RejectCode:      s.rejectCode,
		Terminal:        s.terminal,
		FrozenBaseline:  s.frozenBaseline,
		Adopted:         s.adopted,
		LegacyConsulted: s.legacyConsulted,
		RawLeak:         s.rawLeak,
		LastEvent:       s.lastEvent,
	}
}

func (s airlockRouteState) trace(sink airlockTraceSink, action string) {
	if sink == nil {
		return
	}
	snap := s.snapshot()
	sink(airlockTraceRecord{Route: &snap, Action: action})
}

// traceInitial records the real starting state before the first transition.
func (s airlockRouteState) traceInitial(sink airlockTraceSink) {
	s.trace(sink, "")
}

// nonEnforceSkip models an off or shadow route: no provider is consulted and the
// deterministic baseline is frozen.
func (s airlockRouteState) nonEnforceSkip(mode string, sink airlockTraceSink) (airlockRouteState, []airlockFunnelSpec) {
	action := "RouteOffSkip"
	if mode == airlockRouteModeShadow {
		s.routeMode = airlockRouteModeShadow
		action = "RouteShadowSkip"
	} else {
		s.routeMode = airlockRouteModeOff
	}
	s.routeStage = airlockStageTerminal
	s.terminal = airlockTerminalFrozenBaseline
	s.frozenBaseline = true
	s.adopted = false
	s.lastEvent = "none"
	s.trace(sink, action)
	return s, nil
}

// dispatcherMissing models a missing hook dispatcher: no legacy model is
// consulted and the deterministic baseline is frozen.
func (s airlockRouteState) dispatcherMissing(sink airlockTraceSink) (airlockRouteState, []airlockFunnelSpec) {
	s.routeStage = airlockStageTerminal
	s.terminal = airlockTerminalFrozenBaseline
	s.frozenBaseline = true
	s.adopted = false
	s.legacyConsulted = false
	s.lastEvent = "compose/skipped/no_provider"
	s.trace(sink, "DispatcherMissing")
	return s, []airlockFunnelSpec{{
		Checker: FunnelCheckerCompose,
		Stage:   FunnelStageSkipped,
		Reason:  FunnelReasonNoProvider,
	}}
}

// eligibilitySkip models a pre-provider eligibility rejection. The skip reason
// is always a closed funnel token and the baseline is frozen.
func (s airlockRouteState) eligibilitySkip(funnelReason, modeToken string, sink airlockTraceSink) (airlockRouteState, []airlockFunnelSpec) {
	reason := normalizeFunnelReason(funnelReason)
	if reason == "" {
		reason = FunnelReasonUnknown
	}
	s.eligibility = airlockEligibilityState(reason)
	s.routeStage = airlockStageTerminal
	s.terminal = airlockTerminalFrozenBaseline
	s.frozenBaseline = true
	s.adopted = false
	s.lastEvent = "compose/skipped/" + reason
	s.trace(sink, "EligibilitySkip")
	return s, []airlockFunnelSpec{{
		Checker: FunnelCheckerCompose,
		Stage:   FunnelStageSkipped,
		Reason:  reason,
		Mode:    modeToken,
	}}
}

// eligibilityPass models the eligible transition to provider dispatch.
func (s airlockRouteState) eligibilityPass(sink airlockTraceSink) airlockRouteState {
	s.eligibility = airlockEligibilityEligible
	s.routeStage = airlockStageDispatch
	s.trace(sink, "EligibilityPass")
	return s
}

// dispatchNoProvider models a wired dispatcher with zero live providers.
func (s airlockRouteState) dispatchNoProvider(sink airlockTraceSink) (airlockRouteState, []airlockFunnelSpec) {
	s.dispatchClass = airlockDispatchNoProvider
	s.routeStage = airlockStageTerminal
	s.terminal = airlockTerminalFrozenBaseline
	s.frozenBaseline = true
	s.adopted = false
	s.lastEvent = "compose/skipped/no_provider"
	s.trace(sink, "DispatchNoProvider")
	return s, []airlockFunnelSpec{
		{Checker: FunnelCheckerOutboundHook, Stage: FunnelStageSkipped, Reason: FunnelReasonNoProvider},
		{Checker: FunnelCheckerCompose, Stage: FunnelStageSkipped, Reason: FunnelReasonNoProvider},
	}
}

// dispatchTimeout models a provider fan-out whose every candidate timed out.
func (s airlockRouteState) dispatchTimeout(sink airlockTraceSink) (airlockRouteState, []airlockFunnelSpec) {
	s.dispatchClass = airlockDispatchTimeout
	s.routeStage = airlockStageTerminal
	s.terminal = airlockTerminalFrozenBaseline
	s.frozenBaseline = true
	s.adopted = false
	s.lastEvent = "compose/failed/timeout"
	s.trace(sink, "DispatchTimeout")
	return s, []airlockFunnelSpec{
		{Checker: FunnelCheckerOutboundHook, Stage: FunnelStageInvoked, WithLatency: true},
		{Checker: FunnelCheckerOutboundHook, Stage: FunnelStageFailed, Reason: FunnelReasonTimeout, WithLatency: true},
		{Checker: FunnelCheckerCompose, Stage: FunnelStageInvoked, WithLatency: true},
		{Checker: FunnelCheckerCompose, Stage: FunnelStageFailed, Reason: FunnelReasonTimeout, WithLatency: true},
	}
}

// dispatchProviderError models a provider fan-out whose every candidate errored
// or panicked without a timeout.
func (s airlockRouteState) dispatchProviderError(sink airlockTraceSink) (airlockRouteState, []airlockFunnelSpec) {
	s.dispatchClass = airlockDispatchProviderError
	s.routeStage = airlockStageTerminal
	s.terminal = airlockTerminalFrozenBaseline
	s.frozenBaseline = true
	s.adopted = false
	s.lastEvent = "compose/failed/provider_error"
	s.trace(sink, "DispatchProviderError")
	return s, []airlockFunnelSpec{
		{Checker: FunnelCheckerOutboundHook, Stage: FunnelStageInvoked, WithLatency: true},
		{Checker: FunnelCheckerOutboundHook, Stage: FunnelStageFailed, Reason: FunnelReasonProviderError, WithLatency: true},
		{Checker: FunnelCheckerCompose, Stage: FunnelStageInvoked, WithLatency: true},
		{Checker: FunnelCheckerCompose, Stage: FunnelStageFailed, Reason: FunnelReasonProviderError, WithLatency: true},
	}
}

// dispatchCandidates models a provider fan-out that returned at least one
// result; nonEmpty is the bounded count of non-whitespace candidates entering
// the airlock screen.
func (s airlockRouteState) dispatchCandidates(nonEmpty int, sink airlockTraceSink) (airlockRouteState, []airlockFunnelSpec) {
	if nonEmpty < 0 {
		nonEmpty = 0
	}
	if nonEmpty > 2 {
		nonEmpty = 2
	}
	s.dispatchClass = airlockDispatchCandidates
	s.candidateCount = nonEmpty
	s.routeStage = airlockStageScreen
	s.airlock = airlockScreenPending
	s.lastEvent = "compose/invoked"
	s.trace(sink, "DispatchCandidates")
	return s, []airlockFunnelSpec{
		{Checker: FunnelCheckerOutboundHook, Stage: FunnelStageInvoked, WithLatency: true},
		{Checker: FunnelCheckerCompose, Stage: FunnelStageInvoked, WithLatency: true},
	}
}

// screenAdopt models a candidate that passed every visiblewrite airlock stage.
func (s airlockRouteState) screenAdopt(sink airlockTraceSink) (airlockRouteState, []airlockFunnelSpec) {
	s.airlock = airlockScreenAdopted
	s.rejectCode = "none"
	s.routeStage = airlockStageTerminal
	s.terminal = airlockTerminalAdopted
	s.adopted = true
	s.frozenBaseline = false
	s.lastEvent = "compose/applied"
	s.trace(sink, "ScreenAdopt")
	return s, []airlockFunnelSpec{
		{Checker: FunnelCheckerOutboundHook, Stage: FunnelStageApplied, WithLatency: true},
		{Checker: FunnelCheckerCompose, Stage: FunnelStageApplied, WithLatency: true},
	}
}

// screenReject models every non-empty candidate failing the airlock: the
// closed reject code is recorded and the deterministic baseline is frozen.
func (s airlockRouteState) screenReject(rejectCode string, findingsCount int, findingsCodes []string, sink airlockTraceSink) (airlockRouteState, []airlockFunnelSpec) {
	code := airlockNormalizeRejectCode(rejectCode)
	s.airlock = airlockScreenRejected
	s.rejectCode = code
	s.routeStage = airlockStageTerminal
	s.terminal = airlockTerminalFrozenBaseline
	s.frozenBaseline = true
	s.adopted = false
	s.lastEvent = "compose/failed/airlock_rejected"
	s.trace(sink, "ScreenReject")
	return s, []airlockFunnelSpec{{
		Checker:       FunnelCheckerCompose,
		Stage:         FunnelStageFailed,
		Reason:        FunnelReasonAirlockRejected,
		FindingsCount: findingsCount,
		FindingsCodes: findingsCodes,
		HasFindings:   true,
		WithLatency:   true,
	}}
}

// screenEmptyCandidate models provider results that were all whitespace-only.
func (s airlockRouteState) screenEmptyCandidate(sink airlockTraceSink) (airlockRouteState, []airlockFunnelSpec) {
	s.airlock = airlockScreenEmpty
	s.rejectCode = "empty_candidate"
	s.routeStage = airlockStageTerminal
	s.terminal = airlockTerminalFrozenBaseline
	s.frozenBaseline = true
	s.adopted = false
	s.lastEvent = "compose/failed/empty_candidate"
	s.trace(sink, "ScreenEmptyCandidate")
	return s, []airlockFunnelSpec{{
		Checker:     FunnelCheckerCompose,
		Stage:       FunnelStageFailed,
		Reason:      FunnelReasonEmptyCandidate,
		WithLatency: true,
	}}
}

// airlockDocDispatchClass classifies the document-brief hook dispatch outcome
// without inspecting candidate text.
func airlockDocDispatchClass(dispatcherWired bool, providerCount, resultCount, nonEmptyCount int) string {
	switch {
	case !dispatcherWired:
		return "dispatcher_missing"
	case resultCount == 0 && providerCount == 0:
		return "no_provider"
	case resultCount == 0:
		return "provider_unavailable"
	case nonEmptyCount == 0:
		return "empty_candidate"
	default:
		return "candidates"
	}
}

// airlockDocLogCode returns the closed anonymous log classification for a
// document-brief dispatch, or "" when nothing is logged.
func airlockDocLogCode(dispatcherWired bool, providerCount, resultCount, nonEmptyCount int) string {
	switch airlockDocDispatchClass(dispatcherWired, providerCount, resultCount, nonEmptyCount) {
	case "no_provider":
		return "no_provider"
	case "provider_unavailable":
		return "provider_unavailable"
	case "empty_candidate":
		return "empty_candidate"
	default:
		return ""
	}
}

// airlockDocScreenLogCode returns the closed log code for an enforce document
// candidate rejected by the Core doc airlock, or "" when no rejection log is due.
func airlockDocScreenLogCode(mode outboundcompose.Mode, inserted bool, guardCodes []string) string {
	if inserted || mode != outboundcompose.ModeEnforce {
		return ""
	}
	return firstDocGuardCode(guardCodes)
}

// airlockBridgePlan returns the ordered conditional writes for one domain
// snapshot. A present sentinel, an empty target key or an inactive (off or
// invalid) domain yields zero operations.
func airlockBridgePlan(s modeBridgeDomainSnapshot) []modeBridgeOp {
	if s.Sentinel || s.TargetKey == "" || !modeBridgeActive(s.Mode) {
		return nil
	}
	var ops []modeBridgeOp
	if legacyHasExplicitBinding(s.LegacyRaw) && !s.TargetExists {
		ops = append(ops, modeBridgeOp{Key: s.TargetKey, Value: json.RawMessage(s.LegacyRaw)})
	}
	ops = append(ops, modeBridgeOp{Key: s.SentinelKey, Value: true})
	return ops
}

// airlockBridgeModeActive reports whether a resolved mode participates in the
// migration; off and invalid modes never migrate or mark.
func airlockBridgeModeActive(mode string) bool {
	return modeBridgeActive(mode)
}

// airlockBridgeSentinelStep classifies the durable per-domain sentinel read.
// A read fault never marks completion; a present sentinel completes without IO.
func airlockBridgeSentinelStep(found, sentinel bool, err error) (markCompleted, proceed bool, logCode string) {
	if err != nil {
		return false, false, "sentinel_read_failed"
	}
	if found && sentinel {
		return true, false, ""
	}
	return false, true, ""
}

// airlockBridgeLegacyStep classifies the legacy model record read.
func airlockBridgeLegacyStep(found bool, raw json.RawMessage, err error) (legacyRaw json.RawMessage, proceed bool, logCode string) {
	if err != nil {
		return nil, false, "legacy_model_read_failed"
	}
	if found {
		return raw, true, ""
	}
	return nil, true, ""
}

// airlockBridgeTargetStep classifies the extension model slot read.
func airlockBridgeTargetStep(found bool, raw json.RawMessage, err error) (exists, proceed bool, logCode string) {
	if err != nil {
		return false, false, "target_slot_read_failed"
	}
	return found && len(raw) > 0, true, ""
}

// airlockBridgeApplyStep classifies the conditional-write apply result. A store
// fault never marks the domain complete so a later run retries.
func airlockBridgeApplyStep(err error) (markCompleted bool, logCode string) {
	if err != nil {
		return false, "apply_failed"
	}
	return true, ""
}

// airlockBridgeSnapshot is the closed JSON projection of the mode-bridge state,
// matching the bridge variables of OutboundAirlockU1.tla.
type airlockBridgeSnapshot struct {
	Component        string `json:"component"`
	ComposeMode      string `json:"composeMode"`
	DocMode          string `json:"docMode"`
	ComposeSentinel  string `json:"composeSentinel"`
	DocSentinel      string `json:"docSentinel"`
	ComposeSlot      string `json:"composeSlot"`
	DocSlot          string `json:"docSlot"`
	ComposeUserSlot  bool   `json:"composeUserSlot"`
	DocUserSlot      bool   `json:"docUserSlot"`
	ComposeStage     string `json:"composeStage"`
	DocStage         string `json:"docStage"`
	ComposeCompleted bool   `json:"composeCompleted"`
	DocCompleted     bool   `json:"docCompleted"`
	LegacyPin        bool   `json:"legacyPin"`
}

type airlockBridgeDomainState struct {
	mode      string
	sentinel  string
	slot      string
	userSlot  bool
	stage     string
	completed bool
}

// airlockBridgeTracker records the real per-domain observations during one
// mode-bridge run when a trace sink is present. It is nil in production.
type airlockBridgeTracker struct {
	sink      airlockTraceSink
	modes     map[string]outboundcompose.Mode
	states    map[string]airlockBridgeDomainState
	legacyPin bool
}

func newAirlockBridgeTracker(sink airlockTraceSink, modes map[string]outboundcompose.Mode) *airlockBridgeTracker {
	t := &airlockBridgeTracker{
		sink:   sink,
		modes:  map[string]outboundcompose.Mode{},
		states: map[string]airlockBridgeDomainState{},
	}
	for _, domain := range []string{ModeBridgeDomainCompose, ModeBridgeDomainDoc} {
		mode := outboundcompose.ModeOff
		if m, ok := modes[domain]; ok {
			mode = m
			t.modes[domain] = m
		}
		t.states[domain] = airlockBridgeDomainState{
			mode:     airlockRouteModeOf(mode),
			sentinel: airlockBridgeSentinelAbsent,
			slot:     airlockBridgeSlotUnset,
			stage:    airlockBridgeStageIdle,
		}
	}
	return t
}

func (t *airlockBridgeTracker) setMode(domain string, mode outboundcompose.Mode) {
	if t == nil {
		return
	}
	st := t.states[domain]
	st.mode = airlockRouteModeOf(mode)
	t.states[domain] = st
	t.modes[domain] = mode
}

func (t *airlockBridgeTracker) update(domain string, fn func(*airlockBridgeDomainState)) {
	if t == nil {
		return
	}
	st := t.states[domain]
	fn(&st)
	t.states[domain] = st
}

func (t *airlockBridgeTracker) emit(action string) {
	if t == nil || t.sink == nil {
		return
	}
	compose := t.states[ModeBridgeDomainCompose]
	doc := t.states[ModeBridgeDomainDoc]
	snap := airlockBridgeSnapshot{
		Component:        "bridge",
		ComposeMode:      compose.mode,
		DocMode:          doc.mode,
		ComposeSentinel:  compose.sentinel,
		DocSentinel:      doc.sentinel,
		ComposeSlot:      compose.slot,
		DocSlot:          doc.slot,
		ComposeUserSlot:  compose.userSlot,
		DocUserSlot:      doc.userSlot,
		ComposeStage:     compose.stage,
		DocStage:         doc.stage,
		ComposeCompleted: compose.completed,
		DocCompleted:     doc.completed,
		LegacyPin:        t.legacyPin,
	}
	t.sink(airlockTraceRecord{Bridge: &snap, Action: action})
}

// airlockTraceRecord is one real production transition snapshot. Exactly one of
// Route or Bridge is populated.
type airlockTraceRecord struct {
	Route  *airlockRouteSnapshot
	Bridge *airlockBridgeSnapshot
	Action string
}
