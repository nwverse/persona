package cmdrules

import (
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// Request is the evaluation input for operator-defined command-gate rules. It is the
// exported shape of the internal commandGateRuleRequest; the node root builds it from the
// surrounding Lark classification and its inbox secret-path guard.
type Request struct {
	RawCommand      string
	AnalysisCommand string
	Cwd             string
	Home            string
	// PathEnv overrides the ambient PATH used to resolve bare executables. Empty means the
	// process PATH is read.
	PathEnv        string
	PermissionMode string
	// AllowEligible reports whether the surrounding gate permits any custom allow rule to
	// apply: non-plan mode, no unknown/dynamic/unparsed/unsure classification, and no gated
	// connector touch.
	AllowEligible bool
	// SecretCheck optionally flags sensitive/credential paths (the node root supplies its
	// inbox secret-path decision).
	SecretCheck func(rawPath, cwd string) bool
}

// Verdict is a matched rule together with the action and the conservative (uncertain) flag
// that drives confirm-vs-deny escalation.
type Verdict struct {
	Rule         proto.CommandGateRule
	Action       proto.CommandGateAction
	Conservative bool
}

// Match evaluates the compiled rule matrix against req and returns the first effective
// verdict under the non-shadowing / fail-closed precedence documented in the package
// charter. The boolean reports whether any rule matched.
func Match(rules []proto.CommandGateRule, req Request) (Verdict, bool) {
	v, ok := matchCommandGateRules(rules, commandGateRuleRequest{
		rawCommand:      req.RawCommand,
		analysisCommand: req.AnalysisCommand,
		cwd:             req.Cwd,
		home:            req.Home,
		pathEnv:         req.PathEnv,
		permissionMode:  req.PermissionMode,
		allowEligible:   req.AllowEligible,
		secretCheck:     req.SecretCheck,
	})
	return Verdict{Rule: v.rule, Action: v.action, Conservative: v.conservative}, ok
}

// TouchesGatedConnector reports whether a parsed Lark verdict, the command text or a found
// write touches a gated connector/CLI, which makes custom allow rules ineligible.
func TouchesGatedConnector(cfg proto.AssistantLark, v larkgate.LarkVerdict, rawCommand, analysisCommand string, gateWriteFound bool) bool {
	return commandTouchesGatedConnector(cfg, v, rawCommand, analysisCommand, gateWriteFound)
}

// IsExecEnvName reports whether name is an executable-environment override that can
// redirect which binary runs (the managed executable env map plus LD_*/DYLD_*).
func IsExecEnvName(name string) bool {
	return isCustomRuleExecEnvName(name)
}

// ResolveBareExec resolves a bare command name against pathEnv (falling back to the process
// PATH) without memoization, matching the node launcher's single-shot lookup.
func ResolveBareExec(name, pathEnv, cwd string) string {
	return resolveBareExecViaPath(name, pathEnv, cwd, nil)
}

// FormatDenyReason renders the operator-facing deny reason for a matched rule.
func FormatDenyReason(lang i18n.Lang, rule proto.CommandGateRule) string {
	return formatCustomRuleDenyReason(lang, rule)
}

// FormatAllowReason renders the operator-facing allow reason for a matched rule.
func FormatAllowReason(lang i18n.Lang, rule proto.CommandGateRule) string {
	return formatCustomRuleAllowReason(lang, rule)
}

// FormatConfirmSummary renders the confirmation card summary for a matched rule.
func FormatConfirmSummary(lang i18n.Lang, rule proto.CommandGateRule, command string) string {
	return formatCustomRuleConfirmSummary(lang, rule, command)
}
