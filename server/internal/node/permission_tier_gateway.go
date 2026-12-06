/*
================================================================================
MODULE CHARTER: Unified Permission & Interruption Tiered Gateway
================================================================================
1. Responsibilities & Boundaries:
   - Implements a two-pass Bash/tool permission-tiering policy engine inside
     package node:
     Pass 1 (full-tree non-short-circuiting AST + lexical collection) followed
     by Pass 2 (strict monotonic highest-priority adjudication):
       P1 hardDenyCredential    (4 credential hard redlines, non-overridable)
       > P2 ruleDeny            (explicit deny rules & inbox/outbound bans, non-overridable)
       > P3 compoundGateWriteDeny (any gated write inside compound/pipe/loop/subshell/script)
       > P4 tier2OwnerApproval  (standalone writes without explicit allow rule,
                                 interactive plan/feedback tools, explicit plan or
                                 manual-downgrade sessions, and any command not
                                 statically proven read-only)
       > P5 tier1Reversible     (explicitly rule-allowed standalone local gated calls
                                 with zero Pass 1 violations, plus future local
                                 workspace reversible helper)
       > P6 tier0ReadOnly       (zero Pass 1 violations AND strict per-argument
                                 read-only allowlist proof across every segment)
   - Current production wiring (honest scope): this module is currently wired
     ONLY into larkgate.go through an opt-in Legacy Adapter controlled by
     Node.SetRelaxCompoundReadOnlyGate(bool) (default false), which is currently
     a programmatic switch for testing and gradual rollout (product-level
     configuration wiring is deferred to a subsequent integration step). The
     local workspace helper (evaluateReversibleWorkspace), cross-runtime
     permission mode sync, and supervision-folding integration remain staged
     extension points for follow-up migrations rather than active global hooks.
   - Explicit non-responsibilities: does not route tasks across sessions, does
     not execute external write operations, and never stores or surfaces
     plaintext credentials or raw request payloads in structured reasons.

2. Extension Points:
   - classifierPlugin: pluggable interface for future CLI/domain Pass 1
     inspectors and Pass 2 read-only segment provers that cannot weaken Pass 2
     monotonic precedence.
   - policyProfile: declarative per-space / per-origin profile enforcing
     monotonic hardening (high-sensitivity spaces only tighten, never relax).
   - structuredReason: canonical 5-field redacted explanation payload
     (reasonCode, humanReason, triggerSegment, targetResource, rollbackHint)
     designed for structured approval cards and future localization templates.

3. Legacy Compatibility & Progressive Migration:
   - Wraps larkgate.go (larkCheckOutcome) behind Node.SetRelaxCompoundReadOnlyGate
     (default false). When disabled, legacy single-statement gateUsagePipeline
     and card behavior remain 100% unchanged.
   - When enabled, the adapter enforces a single non-contradictory contract:
       * tierDeny always returns an immediate non-overridable deny (0 cards),
         superseding any configured allow rule;
       * tier0ReadOnly silently allows proven single/compound read-only commands
         only in local non-space, non-remote, non-guest, non-inbox bypass mode;
       * tier1Reversible (GATE_EXPLICIT_RULE_ALLOW) honors an explicitly
         configured standalone user allow rule only in local non-space,
         non-remote, non-guest, non-inbox, non-plan, non-downgrade sessions
         with zero Pass 1 violations;
       * tier2OwnerApproval is strictly enforced by larkgate.go: it NEVER
         falls through to a silent allow and always asks via confirmLark with
         a redacted 5-field structured header.

4. Cross-Module Contracts:
   - Current caller (larkgate.go): passes session context, permission mode,
     raw command, and AssistantLark config; consumes a validated gatewayVerdict.
   - Planned follow-up callers: hooks.go PermissionRequest, runtime permission
     mode persistence (honoring plan, manual downgrade to default, ExitPlanMode,
     and RequestFeedback), and supervision folding.

5. Core Invariants & Security Red Lines:
   - Fail-Closed Two-Pass Invariant: Pass 1 never short-circuits on a Tier 2
     finding and always scans embedded shell scripts (including attached `-c`
     forms such as `bash -c'...'`, `-lc'...'`, `-xc'...'`, `-ec'...'`, `env -S`)
     plus raw lexical fallbacks when syntax parsing fails.
   - Zero `/tmp` redirect exemption; zero input redirect (`<`), here-doc
     (`<<`/`<<-`), or here-string (`<<<`) exemption; zero variable/environment
     assignment, function definition, parameter expansion (`$VAR`), command or
     process substitution, subshell (including static `(...)`), control-flow, or
     non-allowlisted pipe stage exemption for Tier 0.
   - Pure Stdin Filter Rule for Tier 0: cat, head, tail, grep, wc, and jq are
     admitted to Tier 0 ONLY as piped stdin filters with zero file operands
     (never reading arbitrary files such as `.env`, running `grep -r`, or
     using jq `-n`/module `import`/`include`). For directory and process
     inspection (`find` / `ps`), the current read-only policy permits bounded
     metadata listing and process overview while forbidding `-exec`/`-execdir`/
     `-ok`/`-delete`/`-fprint*`/`-fls` and `ps e` environment dumps; metadata
     visibility is an explicit policy boundary rather than an OS sandbox.
   - Redacted Structured Explanations: triggerSegment, targetResource,
     humanReason, and formatTier2CardSummary never copy raw arguments, JSON
     payloads, or secret/credential values; every verdict carries 5 non-empty
     redacted structured fields and Overridable=false for all denies.
   - Architecture Guard Compliance: package-internal types avoid adding exported
     record structs or named primitive types to package node.
================================================================================
*/

package node

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

// permissionTier is an immutable value object representing the monotonic risk
// and interruption tier assigned by permissionTierGateway.
type permissionTier struct {
	rank  int
	label string
}

var (
	// tier0ReadOnly permits silent execution for statically proven read-only commands.
	tier0ReadOnly = permissionTier{rank: 0, label: "tier0_read_only"}
	// tier1Reversible permits autonomous execution for explicitly rule-allowed standalone
	// local calls or non-gated local reversible workspace operations.
	tier1Reversible = permissionTier{rank: 1, label: "tier1_reversible"}
	// tier2OwnerApproval requires explicit owner confirmation with redacted 5-field reasons.
	tier2OwnerApproval = permissionTier{rank: 2, label: "tier2_owner_approval"}
	// tierDeny refuses execution unconditionally without offering an approvable card.
	tierDeny = permissionTier{rank: 3, label: "tier_deny"}
)

// String returns the canonical wire name for permissionTier.
func (t permissionTier) String() string {
	if t.label == "" {
		return "unknown"
	}
	return t.label
}

// denyClass is an immutable value object classifying non-overridable tierDeny outcomes.
type denyClass struct {
	code string
}

var (
	denyClassNone         = denyClass{code: ""}
	hardDenyCredential    = denyClass{code: "hard_deny_credential"}
	ruleDeny              = denyClass{code: "rule_deny"}
	compoundGateWriteDeny = denyClass{code: "compound_gate_write_deny"}
)

// String returns the canonical code for denyClass.
func (c denyClass) String() string {
	return c.code
}

// Structured rollback-hint constants required on every gatewayVerdict.
const (
	rollbackHintDeniedNotExecuted        = "N/A_DENIED_NOT_EXECUTED"
	rollbackHintIrreversibleManualComp   = "IRREVERSIBLE_REQUIRES_MANUAL_COMPENSATION"
	rollbackHintUnprovenReadOnlySplit    = "N/A_UNPROVEN_READONLY_SPLIT_COMMAND"
	rollbackHintReadOnlyNoMutation       = "N/A_READ_ONLY_NO_MUTATION"
	rollbackHintReversibleWorkspaceLocal = "REVERSIBLE_LOCAL_WORKSPACE"
	rollbackHintExplicitRuleAllow        = "EXPLICIT_ALLOW_RULE_CONFIGURED"
	rollbackHintInteractiveConfirmation  = "N/A_INTERACTIVE_CONFIRMATION"
)

// Canonical reason codes emitted by permissionTierGateway.
const (
	reasonCodeHardDenySecret          = "GATE_HARD_DENY_SECRET"
	reasonCodeHardDenyProcEnviron     = "GATE_HARD_DENY_PROC_ENVIRON"
	reasonCodeHardDenyCLIConfig       = "GATE_HARD_DENY_CLI_CONFIG"
	reasonCodeHardDenyDirectAPI       = "GATE_HARD_DENY_DIRECT_API"
	reasonCodeHardDenyCurlLeakFlag    = "GATE_HARD_DENY_CURL_LEAK_FLAG"
	reasonCodeHardDenyOpSecret        = "GATE_HARD_DENY_OP_SECRET"
	reasonCodeRuleDenyConfig          = "GATE_RULE_DENY_CONFIG"
	reasonCodeRuleDenyInboxOutbound   = "GATE_RULE_DENY_INBOX_OUTBOUND"
	reasonCodeRuleDenySpacePolicy     = "GATE_RULE_DENY_SPACE_POLICY"
	reasonCodeRuleDenyCLIAdmin        = "GATE_RULE_DENY_CLI_ADMIN"
	reasonCodeCompoundWriteDeny       = "GATE_COMPOUND_WRITE_DENY"
	reasonCodeASTUnparsed             = "GATE_AST_UNPARSED"
	reasonCodeCmdOrProcSubst          = "GATE_CMD_OR_PROC_SUBST"
	reasonCodeRedirectOrHeredoc       = "GATE_REDIRECT_OR_HEREDOC"
	reasonCodeAssignFuncOrExpansion   = "GATE_ASSIGN_FUNC_OR_EXPANSION"
	reasonCodeSubshellOrControlFlow   = "GATE_SUBSHELL_OR_CONTROL_FLOW"
	reasonCodeNonReadOnlyPipeStage    = "GATE_NON_READONLY_PIPE_STAGE"
	reasonCodeUnknownSubcommand       = "GATE_UNKNOWN_SUBCOMMAND"
	reasonCodeUnallowlistedCmdOrArg   = "GATE_UNALLOWLISTED_COMMAND_OR_ARG"
	reasonCodeStandaloneWriteApproval = "GATE_STANDALONE_WRITE_APPROVAL"
	reasonCodeConfirmRuleApproval     = "GATE_CONFIRM_RULE_APPROVAL"
	reasonCodePlanOrDowngradeApproval = "GATE_PLAN_OR_DOWNGRADE_APPROVAL"
	reasonCodeInteractiveToolApproval = "GATE_INTERACTIVE_TOOL_APPROVAL"
	reasonCodeExplicitRuleAllow       = "GATE_EXPLICIT_RULE_ALLOW"
	reasonCodeTier1ReversibleLocal    = "GATE_TIER1_REVERSIBLE_LOCAL"
	reasonCodeTier0ProvenReadOnly     = "GATE_TIER0_PROVEN_READONLY"
)

// structuredReason holds the 5 mandatory redacted explanation fields surfaced on
// approval cards, denial responses, and audit logs.
type structuredReason struct {
	reasonCode     string
	humanReason    string
	triggerSegment string
	targetResource string
	rollbackHint   string
}

// gatewayVerdict is the immutable adjudication outcome produced by permissionTierGateway.
type gatewayVerdict struct {
	decision    string
	overridable bool
	tier        permissionTier
	denyClass   denyClass
	structuredReason
	ruleID string
}

// validate enforces that every gatewayVerdict satisfies mandatory non-empty
// structured-field and non-overridable deny invariants.
func (v gatewayVerdict) validate() error {
	switch v.decision {
	case "allow", "ask", "deny":
	default:
		return fmt.Errorf("invalid verdict decision %q", v.decision)
	}
	if strings.TrimSpace(v.reasonCode) == "" {
		return errors.New("verdict missing required reason_code")
	}
	if strings.TrimSpace(v.humanReason) == "" {
		return errors.New("verdict missing required human_reason")
	}
	if strings.TrimSpace(v.triggerSegment) == "" {
		return errors.New("verdict missing required trigger_segment")
	}
	if strings.TrimSpace(v.targetResource) == "" {
		return errors.New("verdict missing required target_resource")
	}
	if strings.TrimSpace(v.rollbackHint) == "" {
		return errors.New("verdict missing required rollback_hint")
	}
	if v.tier == tierDeny {
		if v.decision != "deny" || v.overridable || v.denyClass == denyClassNone {
			return fmt.Errorf("deny tier must have decision=deny, overridable=false, and non-empty deny_class (got decision=%q overridable=%v class=%q)", v.decision, v.overridable, v.denyClass)
		}
	}
	if v.decision == "deny" && v.overridable {
		return errors.New("deny decision must not be overridable")
	}
	return nil
}

// policyProfile defines declarative, monotonic policy settings for a gateway instance.
type policyProfile struct {
	name                              string
	relaxCompoundReadOnlyGate         bool
	strictOutboundConfirm             bool
	denyOutbound                      bool
	requireApprovalForWrites          bool
	honorExplicitStandaloneAllowRules bool
	enforceOpGate                     bool
}

// defaultPolicyProfile returns the strict fail-closed baseline profile.
func defaultPolicyProfile() policyProfile {
	return policyProfile{
		name:                              "default",
		relaxCompoundReadOnlyGate:         false,
		strictOutboundConfirm:             false,
		denyOutbound:                      false,
		requireApprovalForWrites:          true,
		honorExplicitStandaloneAllowRules: false,
		enforceOpGate:                     true,
	}
}

// gatewayFinding records one Pass 1 or Pass 2 finding inside a priority bucket.
type gatewayFinding struct {
	reasonCode     string
	humanReason    string
	triggerSegment string
	targetResource string
	rollbackHint   string
}

// gatewayBuckets holds the 4 independent Pass 1 collection buckets.
// Pass 1 populates all buckets across the entire tree without short-circuiting.
type gatewayBuckets struct {
	hardDenies          []gatewayFinding
	ruleDenies          []gatewayFinding
	compoundWriteDenies []gatewayFinding
	tier2Reasons        []gatewayFinding
}

// classifierPlugin is an extension point for future CLI/domain classifiers.
// Plugins may append findings to Pass 1 buckets or prove additional read-only
// commands during Pass 2 Stage B, but can never override Pass 2 precedence.
type classifierPlugin interface {
	name() string
	inspectRaw(req gatewayRequest, buckets *gatewayBuckets)
	allowReadOnlyCommand(words []string, req gatewayRequest) (matched bool, allowed bool, reason string)
}

// gatewayRequest captures all inputs required to evaluate a tool or Bash command.
type gatewayRequest struct {
	command           string
	toolName          string
	permissionMode    string
	manualDowngrade   bool
	inSpace           bool
	remote            bool
	guest             bool
	origin            string
	cwd               string
	config            proto.AssistantLark
	risk              larkRisk
	enforceOpGate     bool
	hasManagedWrapper func(gate proto.CommandGate) bool
}

// permissionTierGateway implements the two-pass AST + lexical permission gateway.
// It is immutable after construction and safe for concurrent use across goroutines.
type permissionTierGateway struct {
	profile policyProfile
	plugins []classifierPlugin
}

// newPermissionTierGateway creates a gateway bound to profile and optional plugins.
func newPermissionTierGateway(profile policyProfile, plugins ...classifierPlugin) *permissionTierGateway {
	if profile.name == "" {
		profile.name = "default"
	}
	copied := make([]classifierPlugin, 0, len(plugins))
	for _, p := range plugins {
		if p != nil {
			copied = append(copied, p)
		}
	}
	return &permissionTierGateway{
		profile: profile,
		plugins: copied,
	}
}

// evaluate runs Pass 1 (full-tree non-short-circuiting collection) followed by
// Pass 2 (strict monotonic adjudication and per-argument read-only proof).
func (g *permissionTierGateway) evaluate(req gatewayRequest) gatewayVerdict {
	// Interactive plan/feedback tools are never bypassed regardless of permission mode.
	if req.toolName == "ExitPlanMode" || req.toolName == "RequestFeedback" {
		return finalizeVerdict(gatewayVerdict{
			decision:    "ask",
			overridable: true,
			tier:        tier2OwnerApproval,
			structuredReason: structuredReason{
				reasonCode:     reasonCodeInteractiveToolApproval,
				humanReason:    fmt.Sprintf("%s always requires explicit owner confirmation and cannot be bypassed.", req.toolName),
				triggerSegment: req.toolName,
				targetResource: "session:" + req.toolName,
				rollbackHint:   rollbackHintInteractiveConfirmation,
			},
			ruleID: "interactive_tool_immutable",
		})
	}

	enforceOp := g.profile.enforceOpGate || req.enforceOpGate
	buckets := &gatewayBuckets{}

	// Pass 1: Parse AST and traverse every node without short-circuiting.
	trimmed := strings.TrimSpace(req.command)
	if trimmed == "" {
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeASTUnparsed,
			humanReason:    "Empty command cannot be statically proven read-only.",
			triggerSegment: "empty_command",
			targetResource: "bash:command",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
	}

	var (
		tree                    *syntax.File
		parseErr                error
		astParsed               bool
		isCompound              bool
		calls                   []*syntax.CallExpr
		pipedStages             = make(map[*syntax.CallExpr]bool)
		standaloneWrite         *gatewayFinding
		standaloneExplicitAllow *gatewayFinding
	)

	if trimmed != "" {
		tree, parseErr = syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(req.command), "")
		astParsed = parseErr == nil && tree != nil && len(tree.Stmts) > 0
		if !astParsed {
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeASTUnparsed,
				humanReason:    "Shell syntax could not be cleanly parsed; failing closed to owner approval.",
				triggerSegment: "unparsed_shell_command [redacted]",
				targetResource: "bash:ast",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})
		}
	}

	// Pass 1A: Always scan credential-literal redlines (gate secret names, /proc/*/environ,
	// ~/.lark-cli, LARKSUITE_CLI_PROFILE). Run raw command-invocation lexical scans only when
	// syntax parsing failed so quoted payload text cannot produce false hard denials.
	g.scanRawHardDenies(req, enforceOp, astParsed, buckets)
	for _, plugin := range g.plugins {
		plugin.inspectRaw(req, buckets)
	}

	if trimmed != "" {
		if astParsed {
			isCompound = astIsCompound(tree)
			g.collectASTPass1(tree, req, enforceOp, isCompound, 0, buckets, &calls, pipedStages, &standaloneWrite, &standaloneExplicitAllow)
		} else {
			// Fail-closed raw compound-write fallback when syntax parsing fails.
			g.scanRawCompoundGateWrites(req, buckets)
		}
	}

	// Pass 2: Strict monotonic highest-priority adjudication.
	// P1: Hard Deny (4 credential redlines, non-overridable).
	if len(buckets.hardDenies) > 0 {
		return denyVerdict(hardDenyCredential, buckets.hardDenies[0], "p1_hard_deny")
	}
	// P2: Rule Deny (explicit deny rules & inbox/outbound bans, non-overridable).
	if len(buckets.ruleDenies) > 0 {
		return denyVerdict(ruleDeny, buckets.ruleDenies[0], "p2_rule_deny")
	}
	// P3: Compound Gate Write Deny (gated write inside compound/pipe/loop/subshell/script).
	if len(buckets.compoundWriteDenies) > 0 {
		return denyVerdict(compoundGateWriteDeny, buckets.compoundWriteDenies[0], "p3_compound_gate_write_deny")
	}
	// P4: Tier 2 (Pass 1 unproven structure, standalone gated write, or plan/manual-downgrade).
	if len(buckets.tier2Reasons) > 0 {
		return tier2Verdict(selectPrimaryTier2Finding(buckets.tier2Reasons), "p4_tier2_pass1")
	}
	if standaloneWrite != nil {
		return tier2Verdict(*standaloneWrite, "p4_tier2_standalone_write")
	}
	if req.permissionMode == proto.ModePlan || req.manualDowngrade {
		modeLabel := req.permissionMode
		if req.manualDowngrade {
			modeLabel = "manual_downgrade:" + modeLabel
		}
		return tier2Verdict(gatewayFinding{
			reasonCode:     reasonCodePlanOrDowngradeApproval,
			humanReason:    "Session is in plan mode or manually downgraded; command execution requires owner confirmation.",
			triggerSegment: redactCallListSummary(calls, req.config.Gates),
			targetResource: "session:" + modeLabel,
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}, "p4_tier2_plan_or_downgrade")
	}

	// P5 (explicitly configured standalone allow rule): only when Pass 1 has zero
	// violations, the command is a single standalone gated call, and the profile
	// opts in to honoring explicit user allow rules without contradiction.
	if standaloneExplicitAllow != nil && !isCompound && len(calls) == 1 {
		return finalizeVerdict(gatewayVerdict{
			decision:    "allow",
			overridable: true,
			tier:        tier1Reversible,
			structuredReason: structuredReason{
				reasonCode:     standaloneExplicitAllow.reasonCode,
				humanReason:    standaloneExplicitAllow.humanReason,
				triggerSegment: standaloneExplicitAllow.triggerSegment,
				targetResource: standaloneExplicitAllow.targetResource,
				rollbackHint:   rollbackHintExplicitRuleAllow,
			},
			ruleID: "p5_tier1_explicit_standalone_allow",
		})
	}

	// Pass 2 Stage B: Per-argument strict read-only allowlist proof (all Pass 1 buckets are empty).
	if len(calls) == 0 {
		return tier2Verdict(gatewayFinding{
			reasonCode:     reasonCodeASTUnparsed,
			humanReason:    "Command contains no statically verifiable executable segment.",
			triggerSegment: "empty_command",
			targetResource: "bash:command",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}, "p4_tier2_empty_calls")
	}
	for _, call := range calls {
		if finding := g.proveReadOnlySegment(call, pipedStages[call], req, enforceOp); finding != nil {
			return tier2Verdict(*finding, "p4_tier2_arg_allowlist")
		}
	}

	// P6: Every segment passed Pass 1 zero-violation collection and Pass 2 strict allowlist proof.
	return finalizeVerdict(gatewayVerdict{
		decision:    "allow",
		overridable: true,
		tier:        tier0ReadOnly,
		structuredReason: structuredReason{
			reasonCode:     reasonCodeTier0ProvenReadOnly,
			humanReason:    "All command segments passed two-pass AST inspection and strict read-only argument allowlist proof.",
			triggerSegment: redactCallListSummary(calls, req.config.Gates),
			targetResource: "bash:readonly",
			rollbackHint:   rollbackHintReadOnlyNoMutation,
		},
		ruleID: "p6_tier0_proven_readonly",
	})
}

// evaluateReversibleWorkspace is a staged helper (not yet wired globally into
// hooks.go) for classifying non-gated local isolated-workspace operations into
// tier1Reversible while preserving all Pass 1 Denies and Tier 2 boundaries.
func (g *permissionTierGateway) evaluateReversibleWorkspace(req gatewayRequest) gatewayVerdict {
	v := g.evaluate(req)
	if v.tier == tierDeny || v.tier == tier0ReadOnly {
		return v
	}
	if req.toolName == "ExitPlanMode" || req.toolName == "RequestFeedback" {
		return v
	}
	if req.permissionMode != proto.ModeBypass || req.manualDowngrade || req.inSpace || req.remote || req.guest || req.origin == originInbox {
		return v
	}
	if textMentionsGateOrCLI(req.config.Gates, req.command) {
		return v
	}
	return finalizeVerdict(gatewayVerdict{
		decision:    "allow",
		overridable: true,
		tier:        tier1Reversible,
		structuredReason: structuredReason{
			reasonCode:     reasonCodeTier1ReversibleLocal,
			humanReason:    "Non-gated reversible local workspace operation permitted autonomously under active bypass mode.",
			triggerSegment: redactRawSummary(req.command),
			targetResource: "workspace:local",
			rollbackHint:   rollbackHintReversibleWorkspaceLocal,
		},
		ruleID: "p5_tier1_reversible_local",
	})
}

// ---- Pass 1: Raw lexical & full-tree AST non-short-circuiting collectors ----

var (
	gwRawDirectHTTPRe = lazyre.New(`(?i)(?:^|[;&|(\x60\n])\s*(?:timeout\s+[0-9.]+[smh]?\s+)?(?:\S*/)?(curl|wget|http|xh)(?:\s|$)`)
	gwRawOpInvokeRe   = lazyre.New(`(?:^|[;&|(\x60\n])\s*(?:timeout\s+[0-9.]+[smh]?\s+)?(?:\S*/)?op(?:\s+([^\s;&|)\x60]+))?(?:[\s;&|)\x60]|$)`)
	gwRawLarkCLIRe    = lazyre.New(`(?:^|[\s;&|(\x60])(?:\S*/)?lark-cli\s+([^\n;&|)]+)`)
	gwRawAttachedCRe  = lazyre.New(`(?:^|[;&|(\x60\n])\s*(?:\S*/)?(?:ba|z|da|k|a|mk)?sh\s+-[a-zA-Z]*c([^\s].*)`)
	gwCmdNameRe       = lazyre.New(`^[A-Za-z0-9._-]+$`)
	gwDigitsRe        = lazyre.New(`^[0-9]+$`)
	gwPsColsRe        = lazyre.New(`^[A-Za-z0-9_,=%:-]+$`)
	gwPsPIDsRe        = lazyre.New(`^[0-9]+(?:,[0-9]+)*$`)
	gwSafeIdentRe     = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*$`)
	gwDirectHTTPBins  = map[string]bool{"curl": true, "wget": true, "http": true, "xh": true}
	gwShellBins       = map[string]bool{
		"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "ash": true, "mksh": true,
	}
	gwForbiddenCurl = map[string]bool{
		"-v": true, "--verbose": true,
		"--trace": true, "--trace-ascii": true, "--trace-time": true,
		"-K": true, "--config": true, "--libcurl": true,
		"-w": true, "--write-out": true,
		"-D": true, "--dump-header": true,
	}
	gwReadOnlyPipeStages = map[string]bool{
		"head": true, "tail": true, "jq": true, "grep": true, "wc": true, "cat": true,
	}
	gwScrubBearerRe   = lazyre.New(`(?i)\b(bearer|basic|token)\s+[A-Za-z0-9._~+/=-]{4,}`)
	gwScrubKeyValRe   = lazyre.New(`(?i)\b([A-Za-z0-9_.-]*(?:pass(?:word)?|secret|token|api[_-]?key|auth(?:orization)?|credential)[A-Za-z0-9_.-]*)\s*[:=]\s*[^\s,;\]})'"]+`)
	gwScrubJSONObjRe  = lazyre.New(`\{[^{}]+\}`)
	gwScrubQuotedRe   = lazyre.New(`'[^']+'|"[^"]+"`)
	gwRawWriteMethodW = lazyre.New(`(?i)\b(POST|PUT|PATCH|DELETE)\b`)
	// Closed allowlist of fixed static API route segments safe to display in redacted reasons.
	// Any segment outside this closed set is unconditionally replaced with "[segment]".
	gwSafeStaticRouteSegments = map[string]bool{
		"v1": true, "v2": true, "v3": true, "v4": true,
		"api": true, "open-apis": true,
		"me": true, "messages": true, "message": true,
		"chats": true, "chat": true, "feeds": true, "feed": true,
		"users": true, "user": true, "docs": true, "doc": true, "docx": true,
		"wiki": true, "sheets": true, "bitable": true,
		"calendar": true, "events": true, "tasks": true, "minutes": true,
		"drive": true, "files": true, "search": true,
		"health": true, "status": true, "version": true, "help": true,
		"reply": true, "replies": true, "reactions": true, "members": true,
		"items": true, "conversations": true, "threads": true, "im": true,
		"auth": true,
		"list": true, "get": true, "create": true, "update": true, "delete": true, "send": true,
	}
)

func (g *permissionTierGateway) scanRawHardDenies(req gatewayRequest, enforceOp bool, astParsed bool, buckets *gatewayBuckets) {
	raw := req.command
	dequoted := stripShellQuotesAndEscapes(raw)
	candidates := []string{raw}
	if dequoted != raw {
		candidates = append(candidates, dequoted)
	}

	// Hard Redline 1a: configured gate secret names.
	for _, gate := range req.config.Gates {
		for _, secret := range gate.Secret {
			if secret == "" {
				continue
			}
			for _, text := range candidates {
				if strings.Contains(text, secret) {
					buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
						reasonCode:     reasonCodeHardDenySecret,
						humanReason:    "Command references a protected gate credential variable; direct credential access is forbidden.",
						triggerSegment: "secret_var_ref [redacted]",
						targetResource: "secret:gate_credential",
						rollbackHint:   rollbackHintDeniedNotExecuted,
					})
					break
				}
			}
		}
	}

	// Hard Redline 1b: /proc/*/environ process environment exposure (including globs).
	for _, text := range candidates {
		if strings.Contains(text, "/proc/") && strings.Contains(text, "environ") {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyProcEnviron,
				humanReason:    "Reading /proc/*/environ exposes process credentials and is strictly denied.",
				triggerSegment: "path:/proc/*/environ",
				targetResource: "path:/proc/*/environ",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			break
		}
	}

	// Hard Redline 1c: ~/.lark-cli credential/config directory or LARKSUITE_CLI_PROFILE tampering.
	for _, text := range candidates {
		if larkMentionsConfigPath(text) {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyCLIConfig,
				humanReason:    "Accessing or modifying ~/.lark-cli configuration or credentials is strictly denied.",
				triggerSegment: "path:~/.lark-cli",
				targetResource: "path:~/.lark-cli",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			break
		}
	}
	if larkProfileEnv.MatchString(larkProfileRead.ReplaceAllString(raw, "")) && larkCLIRe.MatchString(raw) {
		buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
			reasonCode:     reasonCodeHardDenyCLIConfig,
			humanReason:    "Overriding or clearing LARKSUITE_CLI_PROFILE is strictly denied.",
			triggerSegment: "env:" + larkProfileEnvName,
			targetResource: "env:" + larkProfileEnvName,
			rollbackHint:   rollbackHintDeniedNotExecuted,
		})
	}

	// Check simple literal variable concatenations that assemble ~/.lark-cli (for denial only, never allow).
	if rawVarConcatMentionsCLIConfig(raw) {
		buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
			reasonCode:     reasonCodeHardDenyCLIConfig,
			humanReason:    "Variable-constructed path targets ~/.lark-cli credentials and is strictly denied.",
			triggerSegment: "path:~/.lark-cli",
			targetResource: "path:~/.lark-cli",
			rollbackHint:   rollbackHintDeniedNotExecuted,
		})
	}

	// When AST parsing succeeded, command-invocation redlines (direct HTTP clients,
	// forbidden curl flags, `op` invocations, and embedded `-c` scripts) are enforced
	// authoritatively over parsed AST call nodes so literal text inside quoted
	// payloads cannot trigger false P1 hard denials.
	if astParsed {
		return
	}

	// Hard Redline 2 (unparsed fallback): curl/wget/http/xh directly targeting a gated API host or path prefix.
	for _, text := range candidates {
		if gwRawDirectHTTPRe.MatchString(text) {
			if gate, ok := gateAimed(req.config.Gates, text); ok {
				buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
					reasonCode:     reasonCodeHardDenyDirectAPI,
					humanReason:    fmt.Sprintf("Direct HTTP client access to gated API %q is denied; use the %q command gate instead.", gate.Title, gate.Command),
					triggerSegment: "direct_http_client [args redacted]",
					targetResource: "gate_api:" + gate.Command,
					rollbackHint:   rollbackHintDeniedNotExecuted,
				})
				break
			}
		}
	}

	// Hard Redline 3 (unparsed fallback): forbidden curl leak flags on any segment invoking a gated command.
	for _, seg := range splitRawCommandSegments(raw) {
		segTokens := strings.Fields(stripShellQuotesAndEscapes(seg))
		if len(segTokens) == 0 {
			continue
		}
		idx := 0
		for idx < len(segTokens) && isAssignment(segTokens[idx]) {
			idx++
		}
		if idx+2 < len(segTokens) && segTokens[idx] == "timeout" && timeoutArg.MatchString(segTokens[idx+1]) {
			idx += 2
		}
		if idx >= len(segTokens) {
			continue
		}
		gateIdx := gatewayGateIndex(req.config.Gates, segTokens[idx])
		if gateIdx < 0 {
			continue
		}
		gate := req.config.Gates[gateIdx]
		for _, tok := range segTokens[idx+1:] {
			if badFlag, ok := forbiddenCurlFlag(tok); ok {
				buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
					reasonCode:     reasonCodeHardDenyCurlLeakFlag,
					humanReason:    fmt.Sprintf("Forbidden curl flag %q on gated command %q can leak auth headers or alter the request.", badFlag, gate.Command),
					triggerSegment: fmt.Sprintf("%s %s [args redacted]", gate.Command, badFlag),
					targetResource: "gate:" + gate.Command,
					rollbackHint:   rollbackHintDeniedNotExecuted,
				})
				break
			}
		}
	}

	// Hard Redline 4 (unparsed fallback): non-metadata 1Password CLI (`op`) calls when op gate is enforced.
	if enforceOp {
		for _, text := range candidates {
			matches := gwRawOpInvokeRe.FindAllStringSubmatch(text, -1)
			for _, m := range matches {
				sub := ""
				if len(m) > 1 {
					sub = strings.TrimSpace(m[1])
				}
				if !isAllowedOpSubcommand(sub) {
					buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
						reasonCode:     reasonCodeHardDenyOpSecret,
						humanReason:    "Direct 1Password CLI secret access is denied; only read-only metadata commands (--version, -v, version, whoami) are permitted.",
						triggerSegment: "op [args redacted]",
						targetResource: "cli:op",
						rollbackHint:   rollbackHintDeniedNotExecuted,
					})
					break
				}
			}
		}
	}

	// Raw attached `-c'...'` fallback for unparsed shell commands so nested P1/P3 are never dropped.
	if m := gwRawAttachedCRe.FindStringSubmatch(raw); len(m) > 1 {
		inner := strings.TrimSpace(stripShellQuotesAndEscapes(m[1]))
		if inner != "" && inner != raw {
			subReq := req
			subReq.command = inner
			// Only recurse once on attached raw text to avoid loops.
			if !gwRawAttachedCRe.MatchString(inner) {
				g.scanRawHardDenies(subReq, enforceOp, false, buckets)
			}
		}
	}
}

func (g *permissionTierGateway) scanRawCompoundGateWrites(req gatewayRequest, buckets *gatewayBuckets) {
	if gate, write := gateWrite(req.config.Gates, req.command); write {
		buckets.compoundWriteDenies = append(buckets.compoundWriteDenies, gatewayFinding{
			reasonCode:     reasonCodeCompoundWriteDeny,
			humanReason:    fmt.Sprintf("Gated write through %q is forbidden inside a compound, piped, or unparsed command; split it into a standalone command for approval.", gate.Command),
			triggerSegment: fmt.Sprintf("%s [write redacted]", gate.Command),
			targetResource: "gate:" + gate.Command,
			rollbackHint:   rollbackHintDeniedNotExecuted,
		})
	}
	// Check path/quote-obfuscated gated writes in raw segments (e.g., `/usr/bin/ol POST /messages`, `\ol POST /messages`, `'o'l POST /messages`, `ol -s POST /messages`).
	for _, seg := range splitRawCommandSegments(req.command) {
		tokens := strings.Fields(stripShellQuotesAndEscapes(seg))
		if len(tokens) < 2 {
			continue
		}
		idx := 0
		for idx < len(tokens) && isAssignment(tokens[idx]) {
			idx++
		}
		if idx+2 < len(tokens) && tokens[idx] == "timeout" && timeoutArg.MatchString(tokens[idx+1]) {
			idx += 2
		}
		if idx >= len(tokens) {
			continue
		}
		if gateIdx := gatewayGateIndex(req.config.Gates, tokens[idx]); gateIdx >= 0 {
			gate := req.config.Gates[gateIdx]
			if gwRawWriteMethodW.MatchString(strings.Join(tokens[idx+1:], " ")) {
				buckets.compoundWriteDenies = append(buckets.compoundWriteDenies, gatewayFinding{
					reasonCode:     reasonCodeCompoundWriteDeny,
					humanReason:    fmt.Sprintf("Gated write through %q is forbidden inside a compound, piped, or unparsed command; split it into a standalone command for approval.", gate.Command),
					triggerSegment: fmt.Sprintf("%s [write redacted]", gate.Command),
					targetResource: "gate:" + gate.Command,
					rollbackHint:   rollbackHintDeniedNotExecuted,
				})
			}
		}
	}
	// Also scan raw text for compound lark-cli non-read invocations.
	for _, m := range gwRawLarkCLIRe.FindAllStringSubmatch(req.command, -1) {
		if len(m) < 2 {
			continue
		}
		fields := strings.Fields(m[1])
		if len(fields) == 0 {
			continue
		}
		c, deny, ok := parseLarkCLIWithOpts(fields, req.risk, larkDownloadOpts{remote: req.remote})
		if deny != "" {
			buckets.ruleDenies = append(buckets.ruleDenies, gatewayFinding{
				reasonCode:     reasonCodeRuleDenyCLIAdmin,
				humanReason:    "Administrative lark-cli profile, auth, or config mutation is denied.",
				triggerSegment: "lark-cli [admin args redacted]",
				targetResource: "cli:lark-cli",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			continue
		}
		if !ok || !c.cliRead() || larkKnownWrite(c) {
			buckets.compoundWriteDenies = append(buckets.compoundWriteDenies, gatewayFinding{
				reasonCode:     reasonCodeCompoundWriteDeny,
				humanReason:    "Non-read lark-cli operation is forbidden inside a compound, piped, or unparsed command; split it into a standalone command.",
				triggerSegment: redactLarkCLISubcommand(fields),
				targetResource: "cli:lark-cli",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
	}
}

func (g *permissionTierGateway) collectASTPass1(
	tree *syntax.File,
	req gatewayRequest,
	enforceOp bool,
	isCompound bool,
	depth int,
	buckets *gatewayBuckets,
	calls *[]*syntax.CallExpr,
	pipedStages map[*syntax.CallExpr]bool,
	standaloneWrite **gatewayFinding,
	standaloneExplicitAllow **gatewayFinding,
) {
	if tree == nil || depth > 8 {
		if depth > 8 {
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeASTUnparsed,
				humanReason:    "Nested command evaluation exceeded depth limit.",
				triggerSegment: "nested_script [redacted]",
				targetResource: "bash:ast",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})
		}
		return
	}

	syntax.Walk(tree, func(node syntax.Node) bool {
		if node == nil {
			return true
		}
		switch x := node.(type) {
		case *syntax.Stmt:
			if x.Background || x.Coprocess || x.Negated {
				buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
					reasonCode:     reasonCodeSubshellOrControlFlow,
					humanReason:    "Background jobs, coprocesses, and negated statements are not proven read-only.",
					triggerSegment: redactNodeTrigger(x, req.config.Gates),
					targetResource: "bash:statement",
					rollbackHint:   rollbackHintUnprovenReadOnlySplit,
				})
			}
			stmtRunsShell := stmtMayExecuteShell(x, req.config.Gates)
			for _, r := range x.Redirs {
				g.inspectRedirectPass1(r, stmtRunsShell, req, enforceOp, depth, buckets)
			}

		case *syntax.BinaryCmd:
			if x.Op == syntax.Pipe || x.Op == syntax.PipeAll {
				markPipedStage(x.Y, pipedStages)
				if stmtMayExecuteShell(x.Y, req.config.Gates) {
					g.inspectPipedShellSourcePass1(x.X, req, enforceOp, depth+1, buckets)
				}
			} else if x.Op != syntax.AndStmt && x.Op != syntax.OrStmt {
				buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
					reasonCode:     reasonCodeSubshellOrControlFlow,
					humanReason:    "Unsupported compound operator is not proven read-only.",
					triggerSegment: redactNodeTrigger(x, req.config.Gates),
					targetResource: "bash:operator",
					rollbackHint:   rollbackHintUnprovenReadOnlySplit,
				})
			}

		case *syntax.CmdSubst, *syntax.ProcSubst:
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeCmdOrProcSubst,
				humanReason:    "Command substitution and process substitution can execute arbitrary side effects.",
				triggerSegment: redactNodeTrigger(node, req.config.Gates),
				targetResource: "bash:substitution",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})

		case *syntax.ParamExp, *syntax.ArithmExp, *syntax.ExtGlob, *syntax.BraceExp:
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeAssignFuncOrExpansion,
				humanReason:    "Dynamic parameter, arithmetic, glob, or brace expansion cannot be statically proven read-only.",
				triggerSegment: redactNodeTrigger(node, req.config.Gates),
				targetResource: "bash:expansion",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})

		case *syntax.Assign:
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeAssignFuncOrExpansion,
				humanReason:    "Variable and environment assignments (including PATH/env overrides) are not allowed in Tier 0.",
				triggerSegment: redactNodeTrigger(x, req.config.Gates),
				targetResource: "bash:assignment",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})

		case *syntax.DeclClause:
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeAssignFuncOrExpansion,
				humanReason:    "Shell variable declarations (export/declare/local/typeset) are not allowed in Tier 0.",
				triggerSegment: redactNodeTrigger(x, req.config.Gates),
				targetResource: "bash:declaration",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})

		case *syntax.FuncDecl:
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeAssignFuncOrExpansion,
				humanReason:    "Shell function definitions can shadow commands and are not allowed in Tier 0.",
				triggerSegment: redactNodeTrigger(x, req.config.Gates),
				targetResource: "bash:function",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})

		case *syntax.Subshell, *syntax.Block, *syntax.ForClause, *syntax.WhileClause,
			*syntax.IfClause, *syntax.CaseClause, *syntax.CoprocClause,
			*syntax.TestClause, *syntax.ArithmCmd, *syntax.TimeClause, *syntax.LetClause:
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeSubshellOrControlFlow,
				humanReason:    "Subshells and shell control-flow constructs are not allowed in Tier 0.",
				triggerSegment: redactNodeTrigger(node, req.config.Gates),
				targetResource: "bash:control_flow",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})

		case *syntax.SglQuoted:
			if x.Dollar {
				buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
					reasonCode:     reasonCodeAssignFuncOrExpansion,
					humanReason:    "ANSI-C quoted strings ($'...') are not allowed in Tier 0.",
					triggerSegment: "ansi_c_quote [redacted]",
					targetResource: "bash:quoting",
					rollbackHint:   rollbackHintUnprovenReadOnlySplit,
				})
			}

		case *syntax.DblQuoted:
			if x.Dollar {
				buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
					reasonCode:     reasonCodeAssignFuncOrExpansion,
					humanReason:    "Localized double-quoted strings ($\"...\") are not allowed in Tier 0.",
					triggerSegment: "localized_quote [redacted]",
					targetResource: "bash:quoting",
					rollbackHint:   rollbackHintUnprovenReadOnlySplit,
				})
			}

		case *syntax.CallExpr:
			if depth == 0 {
				*calls = append(*calls, x)
			}
			g.inspectCallPass1(x, req, enforceOp, isCompound, depth, pipedStages[x], buckets, standaloneWrite, standaloneExplicitAllow)
		}
		// Never short-circuit: always return true so trailing Hard/Rule/Compound denies are collected.
		return true
	})
}

func (g *permissionTierGateway) inspectPipedShellSourcePass1(src *syntax.Stmt, req gatewayRequest, enforceOp bool, depth int, buckets *gatewayBuckets) {
	if src == nil || depth > 8 {
		return
	}
	syntax.Walk(src, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		for _, arg := range call.Args[1:] {
			val, _ := executionWord(arg)
			if strings.TrimSpace(val) != "" {
				g.inspectEmbeddedScriptPass1(val, req, enforceOp, depth, buckets)
			}
		}
		return true
	})
}

func stmtMayExecuteShell(stmt *syntax.Stmt, gates []proto.CommandGate) bool {
	if stmt == nil || stmt.Cmd == nil {
		return false
	}
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 {
		return false
	}
	words := make([]string, len(call.Args))
	for i, arg := range call.Args {
		v, dyn := executionWord(arg)
		if i == 0 && dyn {
			return true
		}
		words[i] = v
	}
	eff, _, lookupOnly := unwrapCommandWrappers(words, gates)
	if lookupOnly || len(eff) == 0 {
		return false
	}
	base := filepath.Base(strings.TrimPrefix(eff[0], "="))
	return gwShellBins[base] || base == "eval"
}

func (g *permissionTierGateway) inspectRedirectPass1(r *syntax.Redirect, stmtRunsShell bool, req gatewayRequest, enforceOp bool, depth int, buckets *gatewayBuckets) {
	if r == nil {
		return
	}
	redactedTrigger := redactNodeTrigger(r, req.config.Gates)
	if r.Word != nil {
		val, _ := executionWord(r.Word)
		if larkMentionsConfigPath(val) {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyCLIConfig,
				humanReason:    "Redirection targeting ~/.lark-cli is strictly denied.",
				triggerSegment: redactedTrigger,
				targetResource: "path:~/.lark-cli",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
		if strings.Contains(val, "/proc/") && strings.Contains(val, "environ") {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyProcEnviron,
				humanReason:    "Redirection reading /proc/*/environ is strictly denied.",
				triggerSegment: redactedTrigger,
				targetResource: "path:/proc/*/environ",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
	}
	if r.Hdoc != nil || r.Op == syntax.WordHdoc {
		doc := r.Hdoc
		if doc == nil {
			doc = r.Word
		}
		docText := rawPrintNode(doc)
		docReq := req
		docReq.command = docText
		g.scanRawHardDenies(docReq, enforceOp, true, buckets)
		if stmtRunsShell {
			g.inspectEmbeddedScriptPass1(docText, req, enforceOp, depth+1, buckets)
		}
	}
	if !gatewayReadOnlyRedirAllowed(r) {
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeRedirectOrHeredoc,
			humanReason:    "File output/append redirection (including /tmp), input redirection, and here-documents are not allowed in Tier 0.",
			triggerSegment: redactedTrigger,
			targetResource: "bash:redirect",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
	}
}

func (g *permissionTierGateway) inspectCallPass1(
	call *syntax.CallExpr,
	req gatewayRequest,
	enforceOp bool,
	isCompound bool,
	depth int,
	isPipedStage bool,
	buckets *gatewayBuckets,
	standaloneWrite **gatewayFinding,
	standaloneExplicitAllow **gatewayFinding,
) {
	if len(call.Args) == 0 {
		return
	}
	words := make([]string, len(call.Args))
	anyDynamic := false
	for i, arg := range call.Args {
		v, dyn := executionWord(arg)
		words[i] = v
		anyDynamic = anyDynamic || dyn
	}
	redactedTrigger := redactCommandWords(words, req.config.Gates)

	// Inspect decoded words for Hard Denies (handles quote-obfuscated paths and flags).
	for _, w := range words {
		if larkMentionsConfigPath(w) {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyCLIConfig,
				humanReason:    "Accessing ~/.lark-cli credentials or config is strictly denied.",
				triggerSegment: redactedTrigger,
				targetResource: "path:~/.lark-cli",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
		if strings.Contains(w, "/proc/") && strings.Contains(w, "environ") {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyProcEnviron,
				humanReason:    "Reading /proc/*/environ is strictly denied.",
				triggerSegment: redactedTrigger,
				targetResource: "path:/proc/*/environ",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
		for _, gate := range req.config.Gates {
			for _, secret := range gate.Secret {
				if secret != "" && strings.Contains(w, secret) {
					buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
						reasonCode:     reasonCodeHardDenySecret,
						humanReason:    "Command references a protected gate credential variable.",
						triggerSegment: redactedTrigger,
						targetResource: "secret:gate_credential",
						rollbackHint:   rollbackHintDeniedNotExecuted,
					})
				}
			}
		}
	}

	// Check tee explicitly as file-writing redirection risk.
	rawBaseName := filepath.Base(strings.TrimPrefix(words[0], "="))
	if rawBaseName == "tee" {
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeRedirectOrHeredoc,
			humanReason:    "tee writes to files and is not allowed in Tier 0.",
			triggerSegment: "tee [args redacted]",
			targetResource: "command:tee",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
	}

	// Check non-allowlisted pipeline stages (for example, `| sh`, `| bash`, `| python3`, `| xargs`).
	if isPipedStage {
		pipeBase := rawBaseName
		if effPipe, _, lookupOnly := unwrapCommandWrappers(words, req.config.Gates); !lookupOnly && len(effPipe) > 0 {
			pipeBase = filepath.Base(strings.TrimPrefix(effPipe[0], "="))
		}
		if !gwReadOnlyPipeStages[pipeBase] {
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeNonReadOnlyPipeStage,
				humanReason:    fmt.Sprintf("Pipeline stage %q is not in the strict read-only pipe filter allowlist.", pipeBase),
				triggerSegment: pipeBase + " [args redacted]",
				targetResource: "pipe:" + pipeBase,
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})
			// Piping arbitrary stdin into a shell interpreter can execute upstream quoted text
			// (for example `echo 'ol POST /messages {}' | sh` or `echo 'op read ...' | bash`).
			if gwShellBins[pipeBase] {
				g.scanRawHardDenies(req, enforceOp, false, buckets)
				g.scanRawCompoundGateWrites(req, buckets)
			}
		}
	}

	g.inspectCallWordsPass1(words, anyDynamic, req, enforceOp, isCompound, depth, buckets, standaloneWrite, standaloneExplicitAllow)
}

func (g *permissionTierGateway) inspectCallWordsPass1(
	words []string,
	anyDynamic bool,
	req gatewayRequest,
	enforceOp bool,
	isCompound bool,
	depth int,
	buckets *gatewayBuckets,
	standaloneWrite **gatewayFinding,
	standaloneExplicitAllow **gatewayFinding,
) {
	if len(words) == 0 || depth > 8 {
		return
	}

	// Extract and recursively inspect embedded shell scripts, including attached `-c<script>`,
	// `-lc<script>`, `-xc<script>`, `-ec<script>`, `env ... bash -c<script>`, `env -S`, and `eval`.
	if embedded, ok := extractEmbeddedShellScript(words); ok {
		g.inspectEmbeddedScriptPass1(embedded, req, enforceOp, depth+1, buckets)
	}

	// Unwrap command wrappers (`timeout`, `env`, `sudo`, `exec`, `command`, `nice`, `nohup`,
	// `time`, `stdbuf`, `busybox`) so wrapped `op`, direct HTTP, gate, and `lark-cli` calls
	// are always classified accurately by the AST pass.
	effWords, wrappedNonTimeout, lookupOnly := unwrapCommandWrappers(words, req.config.Gates)
	if lookupOnly || len(effWords) == 0 {
		return
	}

	cmdName := strings.TrimPrefix(effWords[0], "=")
	baseName := filepath.Base(cmdName)

	// Check tee after unwrapping wrappers (e.g., `timeout 5 tee /tmp/x`).
	if baseName == "tee" {
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeRedirectOrHeredoc,
			humanReason:    "tee writes to files and is not allowed in Tier 0.",
			triggerSegment: "tee [args redacted]",
			targetResource: "command:tee",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
	}

	// Inspect the target command executed by xargs (for example `| xargs ol POST /messages`
	// or `| xargs op read ...`) as a compound invocation.
	if baseName == "xargs" {
		if targetWords := extractXargsTargetWords(effWords[1:]); len(targetWords) > 0 {
			g.inspectCallWordsPass1(targetWords, anyDynamic, req, enforceOp, true, depth+1, buckets, standaloneWrite, standaloneExplicitAllow)
		}
		return
	}

	// Check direct HTTP clients aimed at any gated API.
	if gwDirectHTTPBins[baseName] {
		joined := strings.Join(effWords, " ")
		if gate, ok := gateAimed(req.config.Gates, joined); ok {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyDirectAPI,
				humanReason:    fmt.Sprintf("Direct %s call targeting gated API %q is denied; use %q instead.", baseName, gate.Title, gate.Command),
				triggerSegment: baseName + " [args redacted]",
				targetResource: "gate_api:" + gate.Command,
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
	}

	// Check 1Password CLI (`op`) invocations.
	if enforceOp && baseName == "op" {
		if len(effWords) != 2 || !isAllowedOpSubcommand(effWords[1]) {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyOpSecret,
				humanReason:    "Direct 1Password CLI secret access is denied; only read-only metadata subcommands (--version, -v, version, whoami) are allowed.",
				triggerSegment: "op [args redacted]",
				targetResource: "cli:op",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
	}

	// Check configured command gates (for example `ol`, `/usr/bin/ol`, `\ol`, `'o'l`).
	if gateIdx := gatewayGateIndex(req.config.Gates, cmdName); gateIdx >= 0 {
		g.inspectGateCallPass1(gateIdx, effWords[1:], anyDynamic || wrappedNonTimeout, req, isCompound, buckets, standaloneWrite, standaloneExplicitAllow)
		return
	}

	// Check lark-cli invocations.
	if isLarkCLI(cmdName) {
		g.inspectLarkCLICallPass1(effWords[1:], anyDynamic || wrappedNonTimeout, req, isCompound, buckets, standaloneWrite, standaloneExplicitAllow)
	}
}

func unwrapCommandWrappers(words []string, gates []proto.CommandGate) (inner []string, wrappedNonTimeout bool, lookupOnly bool) {
	w := words
	for step := 0; step < 8 && len(w) > 0; step++ {
		for len(w) > 0 && isAssignment(w[0]) {
			wrappedNonTimeout = true
			w = w[1:]
		}
		if len(w) == 0 {
			return nil, wrappedNonTimeout, false
		}
		cmd := strings.TrimPrefix(w[0], "=")
		if gatewayGateIndex(gates, cmd) >= 0 {
			break
		}
		base := filepath.Base(cmd)
		switch base {
		case "env":
			wrappedNonTimeout = true
			w = w[1:]
			for len(w) > 0 {
				if w[0] == "--" {
					w = w[1:]
					break
				}
				if w[0] == "-S" || w[0] == "--split-string" ||
					strings.HasPrefix(w[0], "--split-string=") ||
					(strings.HasPrefix(w[0], "-S") && len(w[0]) > 2) {
					return nil, true, false
				}
				if w[0] == "-u" || w[0] == "--unset" || w[0] == "-C" || w[0] == "--chdir" {
					if len(w) <= 2 {
						return nil, true, false
					}
					w = w[2:]
					continue
				}
				if strings.HasPrefix(w[0], "-") || isAssignment(w[0]) {
					w = w[1:]
					continue
				}
				break
			}
			continue
		case "timeout":
			origLen := len(w)
			w = w[1:]
			hadFlags := false
			for len(w) > 0 && strings.HasPrefix(w[0], "-") {
				hadFlags = true
				if w[0] == "-s" || w[0] == "--signal" || w[0] == "-k" || w[0] == "--kill-after" {
					if len(w) <= 2 {
						return nil, true, false
					}
					w = w[2:]
					continue
				}
				w = w[1:]
			}
			if len(w) > 0 {
				if hadFlags || !timeoutArg.MatchString(w[0]) || origLen < 3 {
					wrappedNonTimeout = true
				}
				w = w[1:] // duration
			}
			continue
		case "sudo", "nice", "nohup", "exec", "command", "time", "stdbuf":
			wrappedNonTimeout = true
			w = w[1:]
			for len(w) > 0 && strings.HasPrefix(w[0], "-") {
				if w[0] == "--" {
					w = w[1:]
					break
				}
				if base == "command" && (w[0] == "-v" || w[0] == "-V") {
					return nil, true, true
				}
				if opWrapperValues[base][w[0]] && len(w) > 1 {
					w = w[2:]
					continue
				}
				w = w[1:]
			}
			continue
		case "busybox":
			wrappedNonTimeout = true
			if len(w) > 1 {
				w = w[1:]
				continue
			}
			return nil, true, false
		}
		break
	}
	return w, wrappedNonTimeout, false
}

var gwXargsValueFlags = map[string]bool{
	"-a": true, "--arg-file": true,
	"-d": true, "--delimiter": true,
	"-E": true, "-e": true,
	"-I": true,
	"-L": true, "--max-lines": true, "-l": true,
	"-n": true, "--max-args": true,
	"-P": true, "--max-procs": true,
	"-s": true, "--max-chars": true,
	"--process-slot-var": true,
}

func extractXargsTargetWords(args []string) []string {
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		if strings.Contains(a, "=") {
			i++
			continue
		}
		if gwXargsValueFlags[a] {
			i += 2
			continue
		}
		i++
	}
	if i >= len(args) {
		return nil
	}
	return args[i:]
}

// extractEmbeddedShellScript extracts inline script payloads from shell invocations
// including separate (`bash -c 'CODE'`), attached (`bash -c'CODE'`), combined short
// flags (`bash -lc'CODE'`, `sh -xc'CODE'`, `bash -ec'CODE'`), long flags
// (`--command=...`), `eval`, and wrapped forms (`env ... bash -c'CODE'`, `env -S`).
func extractEmbeddedShellScript(words []string) (string, bool) {
	if len(words) == 0 {
		return "", false
	}
	w := words
	for step := 0; step < 8 && len(w) > 0; step++ {
		for len(w) > 0 && isAssignment(w[0]) {
			w = w[1:]
		}
		if len(w) == 0 {
			return "", false
		}
		base := filepath.Base(strings.TrimPrefix(w[0], "="))
		switch base {
		case "env":
			w = w[1:]
			for len(w) > 0 {
				if w[0] == "--" {
					w = w[1:]
					break
				}
				if w[0] == "-S" || w[0] == "--split-string" {
					if len(w) > 1 {
						return w[1], true
					}
					return "", false
				}
				if s, ok := strings.CutPrefix(w[0], "--split-string="); ok && s != "" {
					return s, true
				}
				if s, ok := strings.CutPrefix(w[0], "-S"); ok && s != "" {
					return s, true
				}
				if w[0] == "-u" || w[0] == "--unset" || w[0] == "-C" || w[0] == "--chdir" {
					if len(w) <= 2 {
						return "", false
					}
					w = w[2:]
					continue
				}
				if strings.HasPrefix(w[0], "-") || isAssignment(w[0]) {
					w = w[1:]
					continue
				}
				break
			}
			continue
		case "timeout":
			w = w[1:]
			for len(w) > 0 && strings.HasPrefix(w[0], "-") {
				if w[0] == "-s" || w[0] == "--signal" || w[0] == "-k" || w[0] == "--kill-after" {
					if len(w) <= 2 {
						return "", false
					}
					w = w[2:]
					continue
				}
				w = w[1:]
			}
			if len(w) > 0 {
				w = w[1:] // duration
			}
			continue
		case "sudo", "nice", "nohup", "exec", "command", "time", "stdbuf":
			w = w[1:]
			for len(w) > 0 && strings.HasPrefix(w[0], "-") {
				if w[0] == "--" {
					w = w[1:]
					break
				}
				if opWrapperValues[base][w[0]] && len(w) > 1 {
					w = w[2:]
					continue
				}
				w = w[1:]
			}
			continue
		case "busybox":
			if len(w) > 1 {
				w = w[1:]
				continue
			}
			return "", false
		}
		break
	}
	if len(w) == 0 {
		return "", false
	}
	base := filepath.Base(strings.TrimPrefix(w[0], "="))
	if base == "eval" {
		if len(w) > 1 {
			return strings.Join(w[1:], " "), true
		}
		return "", false
	}
	if !gwShellBins[base] {
		return "", false
	}
	for i := 1; i < len(w); i++ {
		opt := w[i]
		if opt == "--" || (!strings.HasPrefix(opt, "-") && !strings.HasPrefix(opt, "+")) {
			return "", false
		}
		if opt == "--command" {
			if i+1 < len(w) {
				return w[i+1], true
			}
			return "", false
		}
		if script, ok := strings.CutPrefix(opt, "--command="); ok {
			return script, true
		}
		if opt == "-o" || opt == "-O" || opt == "+o" || opt == "+O" || opt == "--rcfile" || opt == "--init-file" {
			i++
			continue
		}
		if strings.HasPrefix(opt, "--") || strings.HasPrefix(opt, "+") {
			continue
		}
		// Short option cluster: e.g., `-c`, `-cCODE`, `-lcCODE`, `-xcCODE`, `-ecCODE`, `-ucCODE`.
		for j := 1; j < len(opt); j++ {
			ch := opt[j]
			if ch == 'c' {
				if j+1 < len(opt) {
					return opt[j+1:], true
				}
				if i+1 < len(w) {
					return w[i+1], true
				}
				return "", false
			}
			if ch == 'o' || ch == 'O' {
				if j+1 == len(opt) {
					i++
				}
				break
			}
			if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')) {
				break
			}
		}
	}
	return "", false
}

func (g *permissionTierGateway) inspectEmbeddedScriptPass1(script string, req gatewayRequest, enforceOp bool, depth int, buckets *gatewayBuckets) {
	if strings.TrimSpace(script) == "" {
		return
	}
	subReq := req
	subReq.command = script
	subTree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(script), "")
	subParsed := err == nil && subTree != nil && len(subTree.Stmts) > 0
	g.scanRawHardDenies(subReq, enforceOp, subParsed, buckets)
	if subParsed {
		var ignored []*syntax.CallExpr
		var ignoredWrite *gatewayFinding
		var ignoredAllow *gatewayFinding
		g.collectASTPass1(subTree, subReq, enforceOp, true, depth, buckets, &ignored, map[*syntax.CallExpr]bool{}, &ignoredWrite, &ignoredAllow)
	} else {
		g.scanRawCompoundGateWrites(subReq, buckets)
	}
}

func (g *permissionTierGateway) inspectGateCallPass1(
	gateIdx int,
	args []string,
	anyDynamic bool,
	req gatewayRequest,
	isCompound bool,
	buckets *gatewayBuckets,
	standaloneWrite **gatewayFinding,
	standaloneExplicitAllow **gatewayFinding,
) {
	gate := req.config.Gates[gateIdx]

	// Check forbidden curl flags regardless of method/subcommand parsing.
	for _, a := range args {
		if badFlag, ok := forbiddenCurlFlag(a); ok {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyCurlLeakFlag,
				humanReason:    fmt.Sprintf("Forbidden curl flag %q on gated command %q can leak auth headers or alter the request.", badFlag, gate.Command),
				triggerSegment: fmt.Sprintf("%s %s [args redacted]", gate.Command, badFlag),
				targetResource: "gate:" + gate.Command,
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
	}

	// Usage invocation (`ol --help | -h | help | --version`) with zero extra args.
	if gateUsageRequested(args) {
		return
	}

	// Attempt to parse as an HTTP gated call (`METHOD PATH [BODY] [flags]`).
	c, denyReason, ok := parseGateCall(gate, args, nil, nil, req.cwd)
	if denyReason != "" {
		buckets.ruleDenies = append(buckets.ruleDenies, gatewayFinding{
			reasonCode:     reasonCodeRuleDenyConfig,
			humanReason:    fmt.Sprintf("Gated command %q violated a non-overridable gate policy constraint.", gate.Command),
			triggerSegment: fmt.Sprintf("%s [args redacted]", gate.Command),
			targetResource: "gate:" + gate.Command,
			rollbackHint:   rollbackHintDeniedNotExecuted,
		})
		return
	}
	if !ok {
		// Check whether an unparsed/prefixed subcommand still attempts an HTTP write method
		// (for example, `ol -s POST /messages` or `ol --config x POST /messages`).
		if writeMethod, found := findHTTPWriteMethodArg(args); found {
			if isCompound {
				buckets.compoundWriteDenies = append(buckets.compoundWriteDenies, gatewayFinding{
					reasonCode:     reasonCodeCompoundWriteDeny,
					humanReason:    fmt.Sprintf("Gated write (%s %s) inside a compound command is denied; run it as a standalone command.", gate.Command, writeMethod),
					triggerSegment: fmt.Sprintf("%s %s [payload redacted]", gate.Command, writeMethod),
					targetResource: "gate:" + gate.Command,
					rollbackHint:   rollbackHintDeniedNotExecuted,
				})
				return
			}
			f := gatewayFinding{
				reasonCode:     reasonCodeStandaloneWriteApproval,
				humanReason:    fmt.Sprintf("Standalone gated write through %q requires owner approval.", gate.Command),
				triggerSegment: fmt.Sprintf("%s %s [payload redacted]", gate.Command, writeMethod),
				targetResource: "gate:" + gate.Command,
				rollbackHint:   rollbackHintIrreversibleManualComp,
			}
			*standaloneWrite = &f
			return
		}
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeUnknownSubcommand,
			humanReason:    fmt.Sprintf("Unknown or non-standard subcommand for %q cannot be proven read-only.", gate.Command),
			triggerSegment: fmt.Sprintf("%s [args redacted]", gate.Command),
			targetResource: "gate:" + gate.Command,
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
		return
	}

	c.Gate = gateIdx
	safePath := sanitizeRoutePath(c.Path)
	target := fmt.Sprintf("gate:%s:%s %s", gate.Command, c.Method, safePath)
	trigger := fmt.Sprintf("%s %s %s [payload redacted]", gate.Command, c.Method, safePath)
	decision := larkDecision(req.config, c)
	if decision == "deny" {
		buckets.ruleDenies = append(buckets.ruleDenies, gatewayFinding{
			reasonCode:     reasonCodeRuleDenyConfig,
			humanReason:    fmt.Sprintf("Configured gate policy explicitly denies %s %s on %q.", c.Method, safePath, gate.Command),
			triggerSegment: trigger,
			targetResource: target,
			rollbackHint:   rollbackHintDeniedNotExecuted,
		})
		return
	}

	isWrite := !larkCallRead(req.config.Gates, c) || isHTTPWriteMethod(c.Method) || larkDeletionCall(c)
	if isWrite {
		if req.origin == originInbox || g.profile.denyOutbound {
			buckets.ruleDenies = append(buckets.ruleDenies, gatewayFinding{
				reasonCode:     reasonCodeRuleDenyInboxOutbound,
				humanReason:    fmt.Sprintf("Outbound write %s %s is denied in this inbox/outbound-restricted policy profile.", c.Method, safePath),
				triggerSegment: trigger,
				targetResource: target,
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			return
		}
		if isCompound {
			buckets.compoundWriteDenies = append(buckets.compoundWriteDenies, gatewayFinding{
				reasonCode:     reasonCodeCompoundWriteDeny,
				humanReason:    fmt.Sprintf("Gated write %s %s is forbidden inside a compound or piped command; split it into a standalone command.", c.Method, safePath),
				triggerSegment: trigger,
				targetResource: target,
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			return
		}
		// Single unambiguous contract for explicit standalone allow rules:
		// only when the profile honors explicit standalone user allow rules AND the call
		// matched an explicit LarkRule{Action: "allow"} AND the session is not in a
		// confirm-writes boundary (space, remote, guest, plan, manual downgrade, dynamic).
		if g.profile.honorExplicitStandaloneAllowRules &&
			!g.profile.strictOutboundConfirm &&
			!req.inSpace && !req.remote && !req.guest &&
			req.permissionMode != proto.ModePlan && !req.manualDowngrade &&
			!anyDynamic && !c.queryUnknown && !c.fileBody && !c.dataInQuery &&
			decision == "allow" && explicitAllowRuleMatched(req.config, c) {
			f := gatewayFinding{
				reasonCode:     reasonCodeExplicitRuleAllow,
				humanReason:    fmt.Sprintf("Standalone gated call %s %s matched an explicit user allow rule.", c.Method, safePath),
				triggerSegment: trigger,
				targetResource: target,
				rollbackHint:   rollbackHintExplicitRuleAllow,
			}
			*standaloneExplicitAllow = &f
			return
		}
		f := gatewayFinding{
			reasonCode:     reasonCodeStandaloneWriteApproval,
			humanReason:    fmt.Sprintf("Standalone gated write %s %s on %q requires explicit owner approval.", c.Method, safePath, gate.Command),
			triggerSegment: trigger,
			targetResource: target,
			rollbackHint:   rollbackHintIrreversibleManualComp,
		}
		*standaloneWrite = &f
		return
	}

	if decision != "allow" || !larkCallCanBypass(req.config.Gates, c) || anyDynamic {
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeConfirmRuleApproval,
			humanReason:    fmt.Sprintf("Gated call %s %s on %q is not explicitly allowlisted for silent read-only execution.", c.Method, safePath, gate.Command),
			triggerSegment: trigger,
			targetResource: target,
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
	}
}

func (g *permissionTierGateway) inspectLarkCLICallPass1(
	args []string,
	anyDynamic bool,
	req gatewayRequest,
	isCompound bool,
	buckets *gatewayBuckets,
	standaloneWrite **gatewayFinding,
	standaloneExplicitAllow **gatewayFinding,
) {
	trigger := redactLarkCLISubcommand(args)
	c, denyReason, ok := parseLarkCLIWithOpts(args, req.risk, larkDownloadOpts{remote: req.remote})
	if denyReason != "" {
		buckets.ruleDenies = append(buckets.ruleDenies, gatewayFinding{
			reasonCode:     reasonCodeRuleDenyCLIAdmin,
			humanReason:    "Administrative lark-cli profile, auth, or config mutation is denied.",
			triggerSegment: trigger,
			targetResource: "cli:lark-cli",
			rollbackHint:   rollbackHintDeniedNotExecuted,
		})
		return
	}
	if !ok {
		if isCompound {
			buckets.compoundWriteDenies = append(buckets.compoundWriteDenies, gatewayFinding{
				reasonCode:     reasonCodeCompoundWriteDeny,
				humanReason:    "Unclassifiable lark-cli call inside a compound command is denied; run it as a standalone command.",
				triggerSegment: trigger,
				targetResource: "cli:lark-cli",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			return
		}
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeUnknownSubcommand,
			humanReason:    "lark-cli subcommand could not be statically classified as read-only.",
			triggerSegment: trigger,
			targetResource: "cli:lark-cli",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
		return
	}

	safePath := sanitizeRoutePath(c.Path)
	target := "cli:lark-cli:" + strings.TrimPrefix(safePath, "/")
	decision := larkDecision(req.config, c)
	if decision == "deny" {
		buckets.ruleDenies = append(buckets.ruleDenies, gatewayFinding{
			reasonCode:     reasonCodeRuleDenyConfig,
			humanReason:    fmt.Sprintf("Configured policy explicitly denies lark-cli %s.", safePath),
			triggerSegment: trigger,
			targetResource: target,
			rollbackHint:   rollbackHintDeniedNotExecuted,
		})
		return
	}

	isWrite := !c.cliRead() || larkKnownWrite(c) || c.isCLIResourceDownload()
	if isWrite {
		if req.origin == originInbox || g.profile.denyOutbound {
			buckets.ruleDenies = append(buckets.ruleDenies, gatewayFinding{
				reasonCode:     reasonCodeRuleDenyInboxOutbound,
				humanReason:    fmt.Sprintf("Outbound lark-cli write %s is denied in this inbox/outbound-restricted policy profile.", safePath),
				triggerSegment: trigger,
				targetResource: target,
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			return
		}
		if isCompound {
			buckets.compoundWriteDenies = append(buckets.compoundWriteDenies, gatewayFinding{
				reasonCode:     reasonCodeCompoundWriteDeny,
				humanReason:    fmt.Sprintf("Non-read lark-cli operation %s is forbidden inside a compound or piped command; split it into a standalone command.", safePath),
				triggerSegment: trigger,
				targetResource: target,
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			return
		}
		if g.profile.honorExplicitStandaloneAllowRules &&
			!g.profile.strictOutboundConfirm &&
			!req.inSpace && !req.remote && !req.guest &&
			req.permissionMode != proto.ModePlan && !req.manualDowngrade &&
			!anyDynamic && !c.isCLIResourceDownload() && decision == "allow" && explicitAllowRuleMatched(req.config, c) {
			f := gatewayFinding{
				reasonCode:     reasonCodeExplicitRuleAllow,
				humanReason:    fmt.Sprintf("Standalone lark-cli call %s matched an explicit user allow rule.", safePath),
				triggerSegment: trigger,
				targetResource: target,
				rollbackHint:   rollbackHintExplicitRuleAllow,
			}
			*standaloneExplicitAllow = &f
			return
		}
		f := gatewayFinding{
			reasonCode:     reasonCodeStandaloneWriteApproval,
			humanReason:    fmt.Sprintf("Standalone lark-cli write %s requires explicit owner approval.", safePath),
			triggerSegment: trigger,
			targetResource: target,
			rollbackHint:   rollbackHintIrreversibleManualComp,
		}
		*standaloneWrite = &f
		return
	}

	if decision != "allow" || anyDynamic {
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeConfirmRuleApproval,
			humanReason:    fmt.Sprintf("lark-cli call %s requires owner confirmation under active rules.", safePath),
			triggerSegment: trigger,
			targetResource: target,
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
	}
}

// explicitAllowRuleMatched reports whether c matched an explicit user-configured
// allow rule (not a fallback or blanket catch-all).
func explicitAllowRuleMatched(cfg proto.AssistantLark, c larkCall) bool {
	if c.CLI {
		rule, ok := firstLark(cfg.Rules, c)
		return ok && rule.Action == "allow"
	}
	if c.Gate < 0 || c.Gate >= len(cfg.Gates) {
		return false
	}
	rule, ok := firstLark(cfg.Gates[c.Gate].Rules, c)
	return ok && rule.Action == "allow"
}

// ---- Pass 2 Stage B: Per-argument strict read-only allowlist proof ----

func (g *permissionTierGateway) proveReadOnlySegment(call *syntax.CallExpr, isPipedStage bool, req gatewayRequest, enforceOp bool) *gatewayFinding {
	redactedTrigger := redactNodeTrigger(call, req.config.Gates)
	if call == nil || len(call.Assigns) != 0 || len(call.Args) == 0 {
		return &gatewayFinding{
			reasonCode:     reasonCodeAssignFuncOrExpansion,
			humanReason:    "Command segment contains assignments or no executable command.",
			triggerSegment: redactedTrigger,
			targetResource: "bash:segment",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}
	}

	words, ok := literalOnlyWords(call.Args)
	if !ok || len(words) == 0 {
		return &gatewayFinding{
			reasonCode:     reasonCodeUnallowlistedCmdOrArg,
			humanReason:    "Command arguments contain unallowlisted shell metacharacters, unquoted globs/braces, or unsafe escapes.",
			triggerSegment: redactedTrigger,
			targetResource: "bash:arguments",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}
	}

	// Optional static `timeout <duration>` wrapper.
	if words[0] == "timeout" && gateOf(req.config.Gates, "timeout") < 0 {
		if len(words) < 3 || !timeoutArg.MatchString(words[1]) {
			return &gatewayFinding{
				reasonCode:     reasonCodeUnallowlistedCmdOrArg,
				humanReason:    "timeout wrapper must supply a static numeric duration and target command.",
				triggerSegment: "timeout [args redacted]",
				targetResource: "command:timeout",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			}
		}
		words = words[2:]
	}

	cmd := words[0]
	args := words[1:]
	if cmd == "" || strings.Contains(cmd, "/") || strings.Contains(cmd, `\`) || strings.HasPrefix(cmd, "=") {
		return &gatewayFinding{
			reasonCode:     reasonCodeUnallowlistedCmdOrArg,
			humanReason:    "Executable must be a bare allowlisted command name without path prefixes.",
			triggerSegment: filepath.Base(cmd) + " [args redacted]",
			targetResource: "command:path_prefixed",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}
	}

	if isPipedStage && !gwReadOnlyPipeStages[cmd] {
		return &gatewayFinding{
			reasonCode:     reasonCodeNonReadOnlyPipeStage,
			humanReason:    fmt.Sprintf("Pipeline stage %q is not in the strict read-only pipe filter allowlist.", cmd),
			triggerSegment: cmd + " [args redacted]",
			targetResource: "pipe:" + cmd,
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}
	}

	// 1. Configured command gate (Usage or rule-allowed static GET/HEAD).
	if gateIdx := gateOf(req.config.Gates, cmd); gateIdx >= 0 {
		gate := req.config.Gates[gateIdx]
		if gateUsageRequested(args) {
			if req.hasManagedWrapper != nil && !req.hasManagedWrapper(gate) {
				return &gatewayFinding{
					reasonCode:     reasonCodeUnallowlistedCmdOrArg,
					humanReason:    fmt.Sprintf("Command gate %q does not have a verified managed usage wrapper.", gate.Command),
					triggerSegment: fmt.Sprintf("%s %s", gate.Command, args[0]),
					targetResource: "gate:" + gate.Command,
					rollbackHint:   rollbackHintUnprovenReadOnlySplit,
				}
			}
			return nil
		}
		if proveGateReadOnlyCall(gate, gateIdx, args, req) {
			return nil
		}
		return &gatewayFinding{
			reasonCode:     reasonCodeUnknownSubcommand,
			humanReason:    fmt.Sprintf("Command gate %q arguments are not a proven read-only usage or rule-allowed GET/HEAD call.", gate.Command),
			triggerSegment: fmt.Sprintf("%s [args redacted]", gate.Command),
			targetResource: "gate:" + gate.Command,
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}
	}

	// 2. lark-cli read-only commands.
	if cmd == "lark-cli" {
		if proveLarkCLIReadOnly(args, req) {
			return nil
		}
		return &gatewayFinding{
			reasonCode:     reasonCodeUnallowlistedCmdOrArg,
			humanReason:    "lark-cli arguments could not be statically proven read-only.",
			triggerSegment: redactLarkCLISubcommand(args),
			targetResource: "cli:lark-cli",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}
	}

	// 3. Built-in strict per-argument read-only allowlist.
	// Note: cat, head, tail, grep, wc, and jq are strictly restricted to pure
	// piped stdin filters (isPipedStage == true AND zero file operands) so Tier 0
	// can never silently read arbitrary local files such as `.env` or `~/.config`.
	switch cmd {
	case "op":
		if len(args) == 1 && isAllowedOpSubcommand(args[0]) {
			return nil
		}
		if enforceOp {
			return &gatewayFinding{
				reasonCode:     reasonCodeHardDenyOpSecret,
				humanReason:    "Only read-only op metadata subcommands (--version, -v, version, whoami) are allowed.",
				triggerSegment: "op [args redacted]",
				targetResource: "cli:op",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			}
		}
		return failArgProof(cmd, "op arguments are restricted to --version, -v, version, or whoami.")
	case "which":
		if proveWhichArgs(args) {
			return nil
		}
		return failArgProof(cmd, "which only permits optional -a and static command names.")
	case "command":
		if proveCommandVArgs(args) {
			return nil
		}
		return failArgProof(cmd, "command only permits `-v` with static command names.")
	case "ls":
		if proveLSArgs(args) {
			return nil
		}
		return failArgProof(cmd, "ls arguments contain an unallowlisted option, recursive traversal, or sensitive path.")
	case "find":
		if proveFindArgs(args) {
			return nil
		}
		return failArgProof(cmd, "find only permits strict read-only predicates (-maxdepth, -mindepth, -type f|d|l, -name, -iname, -path, -print, -print0) on non-sensitive paths.")
	case "ps":
		if provePsArgs(args) {
			return nil
		}
		return failArgProof(cmd, "ps arguments are outside the strict read-only allowlist (environment dump flags such as `e` are forbidden).")
	case "head":
		if isPipedStage && proveStdinHeadTailArgs(args, false) {
			return nil
		}
		return failArgProof(cmd, "head is allowed in Tier 0 only as a piped stdin filter with no file operands.")
	case "tail":
		if isPipedStage && proveStdinHeadTailArgs(args, true) {
			return nil
		}
		return failArgProof(cmd, "tail is allowed in Tier 0 only as a piped stdin filter with no file operands and no -f/-F follow flags.")
	case "jq":
		if isPipedStage && proveStdinJqArgs(args) {
			return nil
		}
		return failArgProof(cmd, "jq is allowed in Tier 0 only as a piped stdin filter with no file operands and safe static expressions.")
	case "cat":
		if isPipedStage && proveStdinCatArgs(args) {
			return nil
		}
		return failArgProof(cmd, "cat is allowed in Tier 0 only as a piped stdin passthrough with no file operands.")
	case "grep":
		if isPipedStage && proveStdinGrepArgs(args) {
			return nil
		}
		return failArgProof(cmd, "grep is allowed in Tier 0 only as a non-recursive piped stdin filter with no file operands.")
	case "wc":
		if isPipedStage && proveStdinWCArgs(args) {
			return nil
		}
		return failArgProof(cmd, "wc is allowed in Tier 0 only as a piped stdin counter with no file operands.")
	}

	// 4. Optional classifierPlugin read-only proofs.
	for _, plugin := range g.plugins {
		matched, allowed, reason := plugin.allowReadOnlyCommand(words, req)
		if matched {
			if allowed {
				return nil
			}
			if reason == "" {
				reason = fmt.Sprintf("Plugin %q rejected command %q for Tier 0.", plugin.name(), cmd)
			}
			return failArgProof(cmd, reason)
		}
	}

	return failArgProof(cmd, fmt.Sprintf("Command %q is not in the Tier 0 strict read-only allowlist.", cmd))
}

func failArgProof(cmd, reason string) *gatewayFinding {
	return &gatewayFinding{
		reasonCode:     reasonCodeUnallowlistedCmdOrArg,
		humanReason:    reason,
		triggerSegment: cmd + " [args redacted]",
		targetResource: "command:" + cmd,
		rollbackHint:   rollbackHintUnprovenReadOnlySplit,
	}
}

func proveGateReadOnlyCall(gate proto.CommandGate, gateIdx int, args []string, req gatewayRequest) bool {
	if len(args) < 2 {
		return false
	}
	method := strings.ToUpper(args[0])
	if method != "GET" && method != "HEAD" {
		return false
	}
	if !strings.HasPrefix(args[1], "/") {
		return false
	}
	for i := 2; i < len(args); i++ {
		arg := args[i]
		if _, bad := forbiddenCurlFlag(arg); bad {
			return false
		}
		key, val, inline := strings.Cut(arg, "=")
		switch key {
		case "-s", "--silent", "-S", "--show-error", "-i", "--include":
			if inline {
				return false
			}
		case "-m", "--max-time", "--url-query", "-H", "--header":
			if !inline {
				if i+1 >= len(args) {
					return false
				}
				i++
				val = args[i]
			}
			if strings.HasPrefix(val, "@") {
				return false
			}
		default:
			return false
		}
	}
	c, deny, ok := parseGateCall(gate, args, nil, nil, req.cwd)
	if !ok || deny != "" || c.fileBody || c.queryUnknown || c.dataInQuery {
		return false
	}
	c.Gate = gateIdx
	return larkCallRead(req.config.Gates, c) && larkDecision(req.config, c) == "allow" && larkCallCanBypass(req.config.Gates, c)
}

func proveLarkCLIReadOnly(args []string, req gatewayRequest) bool {
	if len(args) == 0 {
		return false
	}
	for _, a := range args {
		key, _, _ := strings.Cut(a, "=")
		if key == "-o" || key == "--output" || strings.HasPrefix(a, "-o") || key == "--profile" {
			return false
		}
	}
	c, deny, ok := parseLarkCLIWithOpts(args, req.risk, larkDownloadOpts{remote: req.remote})
	if !ok || deny != "" || !c.cliRead() || c.isCLIResourceDownload() {
		return false
	}
	return larkDecision(req.config, c) == "allow"
}

func proveWhichArgs(args []string) bool {
	if len(args) == 0 || len(args) > 16 {
		return false
	}
	seenName := false
	for _, a := range args {
		if a == "-a" && !seenName {
			continue
		}
		if strings.HasPrefix(a, "-") || !gwCmdNameRe.MatchString(a) {
			return false
		}
		seenName = true
	}
	return seenName
}

func proveCommandVArgs(args []string) bool {
	if len(args) < 2 || len(args) > 17 || args[0] != "-v" {
		return false
	}
	for _, a := range args[1:] {
		if strings.HasPrefix(a, "-") || !gwCmdNameRe.MatchString(a) {
			return false
		}
	}
	return true
}

func proveLSArgs(args []string) bool {
	// Non-recursive display flags only (no -R / --recursive).
	const shortAllowed = "laAh1dtrFS"
	afterEnd := false
	for _, a := range args {
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			switch a {
			case "--color=never", "--color=auto", "--all", "--almost-all", "--directory", "--human-readable":
				continue
			default:
				return false
			}
		}
		if !afterEnd && strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				if !strings.ContainsRune(shortAllowed, rune(a[j])) {
					return false
				}
			}
			continue
		}
		if !isSafeReadOnlyPath(a) {
			return false
		}
	}
	return true
}

func proveFindArgs(args []string) bool {
	i := 0
	// Leading static non-sensitive start paths.
	for i < len(args) {
		a := args[i]
		if strings.HasPrefix(a, "-") || a == "(" || a == ")" || a == "!" || a == "," {
			break
		}
		if !isSafeReadOnlyPath(a) {
			return false
		}
		i++
	}
	// Strictly allowlisted read-only predicates only.
	for i < len(args) {
		pred := args[i]
		switch pred {
		case "-maxdepth", "-mindepth":
			if i+1 >= len(args) || !gwDigitsRe.MatchString(args[i+1]) {
				return false
			}
			i += 2
		case "-type":
			if i+1 >= len(args) {
				return false
			}
			switch args[i+1] {
			case "f", "d", "l":
			default:
				return false
			}
			i += 2
		case "-name", "-iname", "-path":
			if i+1 >= len(args) || args[i+1] == "" {
				return false
			}
			if pred == "-path" && !isSafeReadOnlyPath(args[i+1]) {
				return false
			}
			i += 2
		case "-print", "-print0":
			i++
		default:
			return false
		}
	}
	return true
}

func provePsArgs(args []string) bool {
	if len(args) == 0 {
		return true
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "aux", "ax", "-ef", "-e", "-f", "-A", "--no-headers":
			continue
		case "-o":
			if i+1 >= len(args) || !gwPsColsRe.MatchString(args[i+1]) {
				return false
			}
			i++
		case "-p":
			if i+1 >= len(args) || !gwPsPIDsRe.MatchString(args[i+1]) {
				return false
			}
			i++
		default:
			if val, ok := strings.CutPrefix(a, "-o"); ok && val != "" && gwPsColsRe.MatchString(val) {
				continue
			}
			if val, ok := strings.CutPrefix(a, "-p"); ok && val != "" && gwPsPIDsRe.MatchString(val) {
				continue
			}
			// Reject BSD `e` (environment dump, e.g., `ps auxe`, `ps eww`, `ps e`) and all other unknown flags.
			return false
		}
	}
	return true
}

// proveStdinHeadTailArgs permits head/tail ONLY with line/byte count options and zero file operands.
func proveStdinHeadTailArgs(args []string, isTail bool) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || len(a) <= 1 || a == "--" {
			return false // file operand rejected
		}
		if isTail && (a == "-f" || a == "-F" || a == "--follow" || strings.HasPrefix(a, "--follow=") || a == "--retry") {
			return false
		}
		switch a {
		case "-n", "-c":
			if i+1 >= len(args) || !isCountSpec(args[i+1]) {
				return false
			}
			i++
		case "-q", "--quiet", "--silent":
		default:
			if val, ok := strings.CutPrefix(a, "-n"); ok && isCountSpec(val) {
				continue
			}
			if val, ok := strings.CutPrefix(a, "-c"); ok && isCountSpec(val) {
				continue
			}
			if gwDigitsRe.MatchString(a[1:]) {
				continue
			}
			return false
		}
	}
	return true
}

var (
	gwJqUnsafeKeywordRe = lazyre.New(`(?i)(?:^|[^A-Za-z0-9_])(?:import|include|module|modulemeta|env|debug|stderr|input|inputs|halt|halt_error|error|builtins|getpath|setpath|delpaths)(?:[^A-Za-z0-9_]|$)`)
	gwJqSafeIdentRe     = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*$`)
	gwJqSafeBuiltins    = map[string]bool{
		"keys": true, "keys_unsorted": true, "length": true, "type": true,
		"values": true, "empty": true, "first": true, "last": true,
		"reverse": true, "sort": true, "unique": true, "add": true,
		"min": true, "max": true, "tonumber": true, "tostring": true,
		"not": true, "ascii_downcase": true, "ascii_upcase": true,
		"flatten": true, "to_entries": true, "from_entries": true,
	}
)

// proveStdinJqArgs permits jq ONLY as a pure stdin filter with safe output
// formatting flags (no -n/--null-input, no -L/--library-path, no file flags),
// zero file operands, and a strictly allowlisted read-only filter expression.
func proveStdinJqArgs(args []string) bool {
	// Deliberately excludes -n/--null-input, -L/--library-path, -f/--from-file,
	// --rawfile, --slurpfile, --argfile, --arg, --argjson.
	const shortBool = "rceSMas"
	afterEnd := false
	filterSeen := false
	for _, a := range args {
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && !filterSeen && strings.HasPrefix(a, "--") {
			switch a {
			case "--raw-output", "--compact-output", "--exit-status", "--sort-keys",
				"--monochrome-output", "--ascii-output", "--slurp":
				continue
			default:
				return false
			}
		}
		if !afterEnd && !filterSeen && strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				if !strings.ContainsRune(shortBool, rune(a[j])) {
					return false
				}
			}
			continue
		}
		if !filterSeen {
			if !isSafeJqFilterExpr(a) {
				return false
			}
			filterSeen = true
			continue
		}
		// Any positional argument after the filter is a file operand: rejected for Tier 0.
		return false
	}
	return filterSeen
}

// isSafeJqFilterExpr enforces a strict allowlisted pure read-only jq subset
// (field/index traversal and pure read-only builtins separated by `|`).
// Rejects all module imports/includes (with or without whitespace), quotes,
// semicolons, `::`, `$` variables, and unsafe builtins.
func isSafeJqFilterExpr(expr string) bool {
	expr = strings.TrimSpace(expr)
	if expr == "" || len(expr) > 256 {
		return false
	}
	// Reject quotes, semicolons, module separators, variables, escapes, control chars.
	if strings.ContainsAny(expr, `"'`+";$\\`\n\r\x00") || strings.Contains(expr, "::") {
		return false
	}
	if gwJqUnsafeKeywordRe.MatchString(expr) {
		return false
	}
	for _, stage := range strings.Split(expr, "|") {
		stage = strings.TrimSpace(stage)
		if stage == "" {
			return false
		}
		if gwJqSafeBuiltins[stage] {
			continue
		}
		if !isSafeJqFieldPath(stage) {
			return false
		}
	}
	return true
}

// isSafeJqFieldPath accepts pure JSON path projections such as `.`, `.name`,
// `.data.id`, `.items[]`, `.items[0].name`, `.a?.b`.
func isSafeJqFieldPath(s string) bool {
	if s == "." {
		return true
	}
	if !strings.HasPrefix(s, ".") {
		return false
	}
	i := 0
	for i < len(s) {
		switch s[i] {
		case '.':
			i++
			if i == len(s) {
				return false
			}
			if s[i] == '[' {
				continue
			}
			start := i
			for i < len(s) && ((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z') || (s[i] >= '0' && s[i] <= '9') || s[i] == '_') {
				i++
			}
			if i == start || !gwJqSafeIdentRe.MatchString(s[start:i]) {
				return false
			}
		case '[':
			i++
			if i < len(s) && s[i] == ']' {
				i++
			} else {
				start := i
				for i < len(s) && s[i] >= '0' && s[i] <= '9' {
					i++
				}
				if i == start || i >= len(s) || s[i] != ']' {
					return false
				}
				i++
			}
		case '?':
			i++
		default:
			return false
		}
	}
	return true
}

// proveStdinCatArgs permits cat ONLY as a stdin passthrough with display flags and zero file operands.
func proveStdinCatArgs(args []string) bool {
	const shortBool = "nbsvETA"
	for _, a := range args {
		if strings.HasPrefix(a, "--") {
			switch a {
			case "--number", "--number-nonblank", "--squeeze-blank", "--show-ends", "--show-tabs", "--show-all":
				continue
			default:
				return false
			}
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				if !strings.ContainsRune(shortBool, rune(a[j])) {
					return false
				}
			}
			continue
		}
		// Any file operand is rejected for Tier 0.
		return false
	}
	return true
}

// proveStdinGrepArgs permits grep ONLY as a non-recursive stdin filter with zero file operands.
func proveStdinGrepArgs(args []string) bool {
	// Strictly excludes -r, -R (recursive), -d (directories), -f (pattern file).
	const shortBool = "ivnclLqEFwxohHs"
	afterEnd := false
	patternSeen := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			switch a {
			case "--ignore-case", "--invert-match", "--line-number", "--count",
				"--files-with-matches", "--quiet", "--silent", "--extended-regexp",
				"--fixed-strings", "--word-regexp", "--line-regexp", "--only-matching",
				"--no-filename", "--with-filename", "--color=never", "--color=auto":
				continue
			default:
				return false
			}
		}
		if !afterEnd && strings.HasPrefix(a, "-") && len(a) > 1 {
			switch a {
			case "-e":
				if i+1 >= len(args) {
					return false
				}
				patternSeen = true
				i++
				continue
			case "-m", "-A", "-B", "-C":
				if i+1 >= len(args) || !gwDigitsRe.MatchString(args[i+1]) {
					return false
				}
				i++
				continue
			}
			for j := 1; j < len(a); j++ {
				if !strings.ContainsRune(shortBool, rune(a[j])) {
					return false
				}
			}
			continue
		}
		if !patternSeen {
			patternSeen = true
			continue
		}
		// Any positional argument after the pattern is a file/directory operand: rejected for Tier 0.
		return false
	}
	return patternSeen
}

// proveStdinWCArgs permits wc ONLY with count flags and zero file operands.
func proveStdinWCArgs(args []string) bool {
	const shortBool = "lwcmL"
	for _, a := range args {
		if strings.HasPrefix(a, "--") {
			switch a {
			case "--lines", "--words", "--bytes", "--chars", "--max-line-length":
				continue
			default:
				return false
			}
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				if !strings.ContainsRune(shortBool, rune(a[j])) {
					return false
				}
			}
			continue
		}
		// Any file operand is rejected for Tier 0.
		return false
	}
	return true
}

// ---- Redaction & Security Helpers ----

// gatewayReadOnlyRedirAllowed permits ONLY pure fd duplication (2>&1, 1>&2) and
// static output discard to /dev/null (>/dev/null, 1>/dev/null, 2>/dev/null, &>/dev/null).
// Zero /tmp exemption, zero input redirection (<), zero here-doc/here-string.
func gatewayReadOnlyRedirAllowed(r *syntax.Redirect) bool {
	if r == nil || r.Hdoc != nil || r.Word == nil {
		return false
	}
	target, ok := literalOnlyWord(r.Word)
	if !ok {
		return false
	}
	switch r.Op {
	case syntax.DplOut:
		if r.N == nil {
			return target == "2"
		}
		return (r.N.Value == "2" && target == "1") || (r.N.Value == "1" && target == "2")
	case syntax.RdrOut:
		if r.N != nil && r.N.Value != "1" && r.N.Value != "2" {
			return false
		}
		return target == "/dev/null"
	case syntax.RdrAll:
		return r.N == nil && target == "/dev/null"
	default:
		return false
	}
}

// isSafeReadOnlyPath rejects credential files, secret directories, parent
// traversal, and sensitive system paths for directory-listing tools (ls/find).
func isSafeReadOnlyPath(p string) bool {
	if p == "" || strings.ContainsAny(p, "\x00$`*?[]{}") {
		return false
	}
	if strings.HasPrefix(p, "~") && p != "~" && !strings.HasPrefix(p, "~/") {
		return false // reject ~otheruser
	}
	slash := filepath.ToSlash(p)
	lower := strings.ToLower(slash)
	if larkMentionsConfigPath(p) || (strings.Contains(lower, "/proc/") && strings.Contains(lower, "environ")) {
		return false
	}
	// Reject parent-directory traversal segments.
	for _, seg := range strings.Split(lower, "/") {
		if seg == ".." {
			return false
		}
		if seg == ".env" || strings.HasPrefix(seg, ".env.") || strings.HasSuffix(seg, ".env") {
			return false
		}
		switch seg {
		case ".config", ".ssh", ".aws", ".kube", ".docker", ".gnupg",
			".netrc", ".npmrc", ".pypirc", "hub.json",
			"credentials", "secrets", "id_rsa", "id_ed25519":
			return false
		}
		if strings.Contains(seg, "secret") || strings.Contains(seg, "credential") ||
			strings.Contains(seg, "token") || strings.HasSuffix(seg, ".pem") || strings.HasSuffix(seg, ".key") {
			return false
		}
	}
	if strings.HasPrefix(lower, "/etc/shadow") || strings.HasPrefix(lower, "/etc/gshadow") {
		return false
	}
	return true
}

func gatewayGateIndex(gates []proto.CommandGate, name string) int {
	if idx := gateOf(gates, name); idx >= 0 {
		return idx
	}
	trimmed := strings.TrimPrefix(name, "=")
	base := filepath.Base(trimmed)
	if base != "" && base != "." && base != "/" && base != trimmed {
		return gateOf(gates, base)
	}
	return -1
}

func findHTTPWriteMethodArg(args []string) (string, bool) {
	for _, a := range args {
		if isHTTPWriteMethod(a) {
			return strings.ToUpper(a), true
		}
	}
	return "", false
}

func isAllowedOpSubcommand(sub string) bool {
	switch sub {
	case "--version", "-v", "version", "whoami":
		return true
	default:
		return false
	}
}

func isHTTPWriteMethod(m string) bool {
	switch strings.ToUpper(m) {
	case "POST", "PUT", "PATCH", "DELETE":
		return true
	default:
		return false
	}
}

func isCountSpec(s string) bool {
	if s == "" {
		return false
	}
	if s[0] == '+' {
		s = s[1:]
	}
	return gwDigitsRe.MatchString(s)
}

func forbiddenCurlFlag(arg string) (string, bool) {
	if gwForbiddenCurl[arg] {
		return arg, true
	}
	if key, _, inline := strings.Cut(arg, "="); inline && gwForbiddenCurl[key] {
		return key, true
	}
	for _, short := range []string{"-D", "-K", "-w"} {
		if strings.HasPrefix(arg, short) && len(arg) > len(short) {
			return short, true
		}
	}
	return "", false
}

func astIsCompound(tree *syntax.File) bool {
	if tree == nil {
		return false
	}
	if len(tree.Stmts) > 1 {
		return true
	}
	compound := false
	syntax.Walk(tree, func(node syntax.Node) bool {
		if compound || node == nil {
			return !compound
		}
		switch x := node.(type) {
		case *syntax.BinaryCmd, *syntax.Subshell, *syntax.Block,
			*syntax.ForClause, *syntax.WhileClause, *syntax.IfClause,
			*syntax.CaseClause, *syntax.CoprocClause, *syntax.FuncDecl,
			*syntax.CmdSubst, *syntax.ProcSubst:
			compound = true
		case *syntax.Stmt:
			if x.Background || x.Coprocess {
				compound = true
			}
		}
		return !compound
	})
	return compound
}

func markPipedStage(stmt *syntax.Stmt, piped map[*syntax.CallExpr]bool) {
	if stmt == nil {
		return
	}
	switch c := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		piped[c] = true
	case *syntax.BinaryCmd:
		if c.Op == syntax.Pipe || c.Op == syntax.PipeAll {
			markPipedStage(c.X, piped)
			markPipedStage(c.Y, piped)
		}
	}
}

func stripShellQuotesAndEscapes(s string) string {
	return strings.NewReplacer("'", "", `"`, "", `\`, "").Replace(s)
}

func splitRawCommandSegments(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == ';' || r == '|' || r == '&' || r == '\n'
	})
}

func rawVarConcatMentionsCLIConfig(cmd string) bool {
	if !strings.Contains(cmd, "=") || !strings.Contains(cmd, "lark-cli") {
		return false
	}
	vars := map[string]string{}
	for _, tok := range strings.FieldsFunc(cmd, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == ';'
	}) {
		if isAssignment(tok) {
			k, v, _ := strings.Cut(tok, "=")
			vars[k] = strings.Trim(v, `"'`)
		}
	}
	if len(vars) == 0 {
		return false
	}
	expanded := larkExpandForConfigCheck(cmd, vars, !strings.Contains(cmd, "HOME="))
	return larkMentionsConfigPath(expanded)
}

// rawPrintNode is used ONLY for internal Pass 1 heredoc inspection, never for user-visible output.
func rawPrintNode(node syntax.Node) string {
	if node == nil {
		return ""
	}
	var b strings.Builder
	if err := syntax.NewPrinter().Print(&b, node); err != nil {
		return ""
	}
	return b.String()
}

// redactNodeTrigger produces a structural, payload-free trigger label for any AST node.
func redactNodeTrigger(node syntax.Node, gates []proto.CommandGate) string {
	if node == nil {
		return "shell_node [redacted]"
	}
	switch x := node.(type) {
	case *syntax.CallExpr:
		if len(x.Args) == 0 {
			if len(x.Assigns) > 0 {
				return redactNodeTrigger(x.Assigns[0], gates)
			}
			return "call [redacted]"
		}
		words := make([]string, len(x.Args))
		for i, arg := range x.Args {
			words[i], _ = executionWord(arg)
		}
		return redactCommandWords(words, gates)
	case *syntax.Redirect:
		return fmt.Sprintf("redirect:%s [target redacted]", redirectOpLabel(x.Op))
	case *syntax.Assign:
		return fmt.Sprintf("assign:%s [value redacted]", safeIdentName(x.Name))
	case *syntax.FuncDecl:
		return fmt.Sprintf("func:%s [body redacted]", safeIdentName(x.Name))
	case *syntax.CmdSubst:
		return "cmd_subst:$(...) [redacted]"
	case *syntax.ProcSubst:
		return "proc_subst:<(...) [redacted]"
	case *syntax.ParamExp:
		return fmt.Sprintf("param_exp:$%s", safeIdentName(x.Param))
	case *syntax.ArithmExp:
		return "arithm_exp:$((...)) [redacted]"
	case *syntax.ExtGlob:
		return "extglob [redacted]"
	case *syntax.BraceExp:
		return "brace_exp [redacted]"
	case *syntax.Subshell:
		return "subshell:(...) [redacted]"
	case *syntax.Block:
		return "block:{...} [redacted]"
	case *syntax.ForClause:
		return "control_flow:for [redacted]"
	case *syntax.WhileClause:
		return "control_flow:while [redacted]"
	case *syntax.IfClause:
		return "control_flow:if [redacted]"
	case *syntax.CaseClause:
		return "control_flow:case [redacted]"
	case *syntax.CoprocClause:
		return "control_flow:coproc [redacted]"
	case *syntax.DeclClause:
		variant := "decl"
		if x.Variant != nil && gwSafeIdentRe.MatchString(x.Variant.Value) {
			variant = x.Variant.Value
		}
		return fmt.Sprintf("decl:%s [redacted]", variant)
	case *syntax.TestClause:
		return "control_flow:test [redacted]"
	case *syntax.ArithmCmd:
		return "control_flow:arithm [redacted]"
	case *syntax.TimeClause:
		return "control_flow:time [redacted]"
	case *syntax.LetClause:
		return "control_flow:let [redacted]"
	case *syntax.BinaryCmd:
		return fmt.Sprintf("binary_cmd:%s [redacted]", x.Op.String())
	case *syntax.Stmt:
		if x.Background {
			return "stmt:background [redacted]"
		}
		if x.Coprocess {
			return "stmt:coproc [redacted]"
		}
		if x.Negated {
			return "stmt:negated [redacted]"
		}
		return "stmt [redacted]"
	default:
		return "shell_expr [redacted]"
	}
}

func redactCommandWords(words []string, gates []proto.CommandGate) string {
	if len(words) == 0 {
		return "call [redacted]"
	}
	eff := words
	if len(eff) >= 3 && eff[0] == "timeout" && timeoutArg.MatchString(eff[1]) {
		eff = eff[2:]
	}
	cmd := strings.TrimPrefix(eff[0], "=")
	base := filepath.Base(cmd)
	if !gwCmdNameRe.MatchString(base) {
		return "command [redacted]"
	}
	if gateIdx := gatewayGateIndex(gates, cmd); gateIdx >= 0 {
		gate := gates[gateIdx]
		if gateUsageRequested(eff[1:]) {
			return fmt.Sprintf("%s %s", gate.Command, eff[1])
		}
		if len(eff) >= 3 && httpMethod.MatchString(strings.ToUpper(eff[1])) && strings.HasPrefix(eff[2], "/") {
			return fmt.Sprintf("%s %s %s [payload redacted]", gate.Command, strings.ToUpper(eff[1]), sanitizeRoutePath(eff[2]))
		}
		return fmt.Sprintf("%s [args redacted]", gate.Command)
	}
	if isLarkCLI(cmd) {
		return redactLarkCLISubcommand(eff[1:])
	}
	return base + " [args redacted]"
}

func redactLarkCLISubcommand(args []string) string {
	var sub []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			break
		}
		if gwCmdNameRe.MatchString(strings.TrimPrefix(a, "+")) {
			sub = append(sub, a)
			if len(sub) == 2 {
				break
			}
		} else {
			break
		}
	}
	if len(sub) == 0 {
		return "lark-cli [args redacted]"
	}
	return "lark-cli " + strings.Join(sub, " ") + " [args redacted]"
}

func redactCallListSummary(calls []*syntax.CallExpr, gates []proto.CommandGate) string {
	if len(calls) == 0 {
		return "shell_command [redacted]"
	}
	var names []string
	for _, c := range calls {
		if len(c.Args) == 0 {
			continue
		}
		w, _ := executionWord(c.Args[0])
		base := filepath.Base(strings.TrimPrefix(w, "="))
		if base == "timeout" && len(c.Args) >= 3 {
			w2, _ := executionWord(c.Args[2])
			base = filepath.Base(strings.TrimPrefix(w2, "="))
		}
		if !gwCmdNameRe.MatchString(base) {
			base = "cmd"
		}
		names = append(names, base)
		if len(names) >= 4 {
			break
		}
	}
	if len(names) == 0 {
		return "shell_command [redacted]"
	}
	return "commands:" + strings.Join(names, ";")
}

func redactRawSummary(raw string) string {
	var names []string
	for _, seg := range splitRawCommandSegments(raw) {
		toks := strings.Fields(stripShellQuotesAndEscapes(seg))
		if len(toks) == 0 {
			continue
		}
		base := filepath.Base(strings.TrimPrefix(toks[0], "="))
		if !gwCmdNameRe.MatchString(base) {
			base = "cmd"
		}
		names = append(names, base)
		if len(names) >= 4 {
			break
		}
	}
	if len(names) == 0 {
		return "shell_command [redacted]"
	}
	return "commands:" + strings.Join(names, ";") + " [args redacted]"
}

func sanitizeRoutePath(p string) string {
	route, _, _ := strings.Cut(p, "?")
	route, _, _ = strings.Cut(route, "#")
	if route == "" {
		return "/"
	}
	parts := strings.Split(strings.TrimPrefix(route, "/"), "/")
	out := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		if gwSafeStaticRouteSegments[seg] {
			out = append(out, seg)
		} else {
			out = append(out, "[segment]")
		}
	}
	if len(out) == 0 {
		return "/"
	}
	return "/" + strings.Join(out, "/")
}

func redirectOpLabel(op syntax.RedirOperator) string {
	switch op {
	case syntax.RdrOut:
		return ">"
	case syntax.AppOut:
		return ">>"
	case syntax.RdrIn:
		return "<"
	case syntax.RdrInOut:
		return "<>"
	case syntax.DplIn:
		return "<&"
	case syntax.DplOut:
		return ">&"
	case syntax.ClbOut:
		return ">|"
	case syntax.Hdoc:
		return "<<"
	case syntax.DashHdoc:
		return "<<-"
	case syntax.WordHdoc:
		return "<<<"
	case syntax.RdrAll:
		return "&>"
	case syntax.AppAll:
		return "&>>"
	default:
		return "redir"
	}
}

func safeIdentName(lit *syntax.Lit) string {
	if lit != nil && gwSafeIdentRe.MatchString(lit.Value) {
		return lit.Value
	}
	return "var"
}

// scrubSensitiveLiterals is a defense-in-depth sanitizer ensuring no bearer
// token, key=value secret, raw JSON payload, or quoted literal leaks through
// any verdict explanation field.
func scrubSensitiveLiterals(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = gwScrubBearerRe.ReplaceAllString(s, "$1 [redacted]")
	s = gwScrubKeyValRe.ReplaceAllString(s, "$1=[redacted]")
	s = gwScrubJSONObjRe.ReplaceAllString(s, "[payload redacted]")
	s = gwScrubQuotedRe.ReplaceAllString(s, "[redacted]")
	runes := []rune(s)
	if len(runes) > 200 {
		return string(runes[:200]) + "..."
	}
	return s
}

func denyVerdict(class denyClass, f gatewayFinding, ruleID string) gatewayVerdict {
	return finalizeVerdict(gatewayVerdict{
		decision:    "deny",
		overridable: false,
		tier:        tierDeny,
		denyClass:   class,
		structuredReason: structuredReason{
			reasonCode:     f.reasonCode,
			humanReason:    f.humanReason,
			triggerSegment: f.triggerSegment,
			targetResource: f.targetResource,
			rollbackHint:   rollbackHintDeniedNotExecuted,
		},
		ruleID: ruleID,
	})
}

func tier2Verdict(f gatewayFinding, ruleID string) gatewayVerdict {
	hint := f.rollbackHint
	if hint == "" {
		hint = rollbackHintUnprovenReadOnlySplit
	}
	return finalizeVerdict(gatewayVerdict{
		decision:    "ask",
		overridable: true,
		tier:        tier2OwnerApproval,
		structuredReason: structuredReason{
			reasonCode:     f.reasonCode,
			humanReason:    f.humanReason,
			triggerSegment: f.triggerSegment,
			targetResource: f.targetResource,
			rollbackHint:   hint,
		},
		ruleID: ruleID,
	})
}

func selectPrimaryTier2Finding(findings []gatewayFinding) gatewayFinding {
	best := findings[0]
	bestRank := tier2ReasonRank(best.reasonCode)
	for _, f := range findings[1:] {
		if r := tier2ReasonRank(f.reasonCode); r < bestRank {
			best = f
			bestRank = r
		}
	}
	return best
}

func tier2ReasonRank(code string) int {
	switch code {
	case reasonCodeASTUnparsed:
		return 1
	case reasonCodeCmdOrProcSubst:
		return 2
	case reasonCodeRedirectOrHeredoc:
		return 3
	case reasonCodeAssignFuncOrExpansion:
		return 4
	case reasonCodeSubshellOrControlFlow:
		return 5
	case reasonCodeNonReadOnlyPipeStage:
		return 6
	case reasonCodeUnknownSubcommand:
		return 7
	case reasonCodeConfirmRuleApproval:
		return 8
	default:
		return 9
	}
}

func finalizeVerdict(v gatewayVerdict) gatewayVerdict {
	v.reasonCode = strings.TrimSpace(v.reasonCode)
	v.humanReason = scrubSensitiveLiterals(v.humanReason)
	v.triggerSegment = scrubSensitiveLiterals(v.triggerSegment)
	v.targetResource = scrubSensitiveLiterals(v.targetResource)
	v.rollbackHint = strings.TrimSpace(v.rollbackHint)

	if v.reasonCode == "" {
		v.reasonCode = reasonCodeUnallowlistedCmdOrArg
	}
	if v.humanReason == "" {
		v.humanReason = "Command requires review under fail-closed permission gateway policy."
	}
	if v.triggerSegment == "" {
		v.triggerSegment = "shell_command [redacted]"
	}
	if v.targetResource == "" {
		v.targetResource = "bash:command"
	}
	if v.rollbackHint == "" {
		if v.tier == tierDeny || v.decision == "deny" {
			v.rollbackHint = rollbackHintDeniedNotExecuted
		} else {
			v.rollbackHint = rollbackHintUnprovenReadOnlySplit
		}
	}
	if v.tier == tierDeny || v.decision == "deny" {
		v.overridable = false
	}
	return v
}

// formatTier2CardSummary renders the redacted 5-field structured explanation
// header (zero raw payload or secret values) and optionally appends a fallback body.
func formatTier2CardSummary(v *gatewayVerdict, fallback string) string {
	if v == nil {
		return fallback
	}
	header := fmt.Sprintf("[%s] %s\nTrigger: %s | Target: %s | Rollback: %s",
		v.reasonCode,
		scrubSensitiveLiterals(v.humanReason),
		scrubSensitiveLiterals(v.triggerSegment),
		scrubSensitiveLiterals(v.targetResource),
		v.rollbackHint,
	)
	if strings.TrimSpace(fallback) == "" {
		return header
	}
	return header + "\n" + fallback
}

// formatDenyStructuredReason renders the redacted 5-field denial reason string
// returned to callers when tierDeny blocks a command without a card.
func formatDenyStructuredReason(v gatewayVerdict) string {
	return fmt.Sprintf("[%s] %s (Trigger: %s | Target: %s | Rollback: %s)",
		v.reasonCode,
		scrubSensitiveLiterals(v.humanReason),
		scrubSensitiveLiterals(v.triggerSegment),
		scrubSensitiveLiterals(v.targetResource),
		v.rollbackHint,
	)
}

// SetRelaxCompoundReadOnlyGate enables or disables the opt-in Legacy Adapter for
// compound read-only command evaluation in larkgate (default false).
func (n *Node) SetRelaxCompoundReadOnlyGate(enabled bool) {
	if n == nil {
		return
	}
	n.relaxCompoundReadOnlyGate.Store(enabled)
}

// RelaxCompoundReadOnlyGate reports whether the opt-in compound read-only
// permission tier gateway adapter is active on this Node.
func (n *Node) RelaxCompoundReadOnlyGate() bool {
	if n == nil {
		return false
	}
	return n.relaxCompoundReadOnlyGate.Load()
}
