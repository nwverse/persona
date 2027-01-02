package approval

import (
	"cmp"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/actionbatchgate"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/secgate/cmdrules"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/voicelint"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// Assistant Bash gate for skill command gates and lark-cli (docs/assistant/assistant.md, #25228).
// Gated calls follow their rules/risk levels; secret exposure and Inbox limits always deny; other commands pass through.

// Review handles an assistant Bash call. A zero decision leaves it to the usual permission flow.
func (n Gate) Review(ctx context.Context, in hookwire.Input, command string, ix proto.Interaction) (hooks.Decision, error) {
	out, err := n.checkWithMode(ctx, string(in.SessionID), in.Cwd, command, ix, in.PermissionMode)
	if err != nil || out.decision == "" {
		return hooks.Decision{}, err
	}
	if out.decision == "allow" && out.card.Kind != proto.LarkThroughCard {
		if guest, _, _, _, _ := n.guests.Resolve(string(in.SessionID), in.Cwd); guest {
			return hooks.Decision{}, nil
		}
	}
	return hooks.ParseDecision(out.decision, out.reason), nil
}

// Outcome carries the decision details for callers that apply edited text or
// distinguish detached pending waits, explicit user denials with notes, and configured rule denials.
type Outcome struct {
	decision   string
	reason     string
	card       proto.LarkLetThrough
	editedText string
	editedFrom string
	pending    bool
	dismiss    bool
	approvalID string
	reasonCode string
	userDenied bool
	userNote   string
}

// Check evaluates a command for any agent: "allow" / "deny" with the reason to give the model, or "" when the
// command is not the gate's to decide (the usual permission flow). Writes are confirmed on the phone here, so a
// "deny" may carry the user's own words. Claude reaches it through the Bash PreToolUse hook (Review), Codex through
// the app-server's command approvals (assistant_codex_approve.go).
func (n Gate) Check(ctx context.Context, session, cwd, command string, ix proto.Interaction) (string, string, error) {
	out, err := n.Evaluate(ctx, session, cwd, command, ix)
	return out.decision, out.reason, err
}

func (n Gate) Evaluate(ctx context.Context, session, cwd, command string, ix proto.Interaction) (Outcome, error) {
	return n.checkWithMode(ctx, session, cwd, command, ix, "")
}

func (n Gate) checkWithMode(ctx context.Context, session, cwd, command string, ix proto.Interaction, hookMode string) (Outcome, error) {
	out, err := n.checkCore(ctx, session, cwd, command, ix, hookMode)
	if err != nil || out.decision == "deny" || out.card.Kind == proto.LarkThroughCard {
		return out, err
	}
	mode, _, _ := n.sessions.CommandContext(session, false)
	if tout, handled, terr := n.Pivot(ctx, session, cwd, command, mode, hooks.SecondCard(ix)); handled || terr != nil {
		return tout, terr
	}
	return out, nil
}

func (n Gate) checkCore(ctx context.Context, session, cwd, command string, ix proto.Interaction, hookMode string) (Outcome, error) {
	// Cwd on the eventual card may be normalized to the conversation's display
	// directory. Keep the actual execution directory separately for the
	// manager's exact-call continuation fingerprint.
	ix.ExecutionCwd = cwd
	ix.OutwardWrite, ix.OutboundReviewState = false, ""
	ix.MessagePreview = nil // only the node's own parse of this command may fill it
	snapshot := n.link.Snapshot(ctx)
	cfg := snapshot.Config()
	if slices.ContainsFunc(cfg.Gates, func(g proto.CommandGate) bool { return g.Auth != nil }) {
		n.link.Proxy() // the proxy goes by this Node's config from now on (a resident node's next connection)
	}
	inSpace := n.link.Proxy().SpaceSession(session) || identity.InSpace(cwd)
	remote := n.link.RemoteSession(session)
	guest, _, _, _, _ := n.guests.Resolve(session, cwd)
	restricted := n.link.TaintConfirms(session) || n.readOnly(session)
	confirmWrites := inSpace || remote || guest || restricted
	mode, origin, launchCwd := n.sessions.CommandContext(session, true)
	explicit := false
	if n.state != nil {
		st, ok := n.state.Get(session)
		explicit = ok && (st.AppModeExplicit() || st.AppMode() != "")
	}
	mode = larkgateport.ResolveHookBypassMode(mode, hookMode, explicit, restricted || remote, guest, origin == originInbox, n.assistant(session))
	bypassAssistant := !confirmWrites && mode == proto.ModeBypass && n.assistant(session)
	access := larkgateport.AccessFor(mode, bypassAssistant, confirmWrites, origin == originInbox)
	bypass := access.Bypass()
	effectivePolicy := cfg.Policy
	if n.link.Policy().Snapshot().Invalid() {
		effectivePolicy = proto.CommandGatePolicy{}
	}
	// ownerLocalCustomRules clamps custom rules strictly to owner, local, non-space, non-remote, non-guest,
	// non-Inbox Assistant conversations while the node's gate config is valid.
	ownerLocalCustomRules := len(effectivePolicy.Rules) > 0 &&
		access.LocalNonInbox() &&
		!n.link.Policy().Snapshot().Invalid() && n.assistant(session)
	writeBoundary := n.boundaries.FileBoundaryDecision(ctx, session, cwd, "Bash", nil, nil)
	writeRestricted := writeBoundary.Action() == writeboundary.Confirm || writeBoundary.Action() == writeboundary.Deny
	downloadOpts := larkgate.LarkDownloadOpts{
		Remote:      remote,
		RelaxedPath: effectivePolicy.AllowLocalDownloadPaths && access.LocalNonInbox(),
		Cwd:         cwd,
		Home:        n.home,
		StateDirs:   n.roots.StateAndWorkDirs(n.home, n.dir),
		SecretCheck: n.secretPath,
	}
	// Only bypass reads file-driven read loops and notes through path variables as what they are (#15860): every
	// other mode keeps the usual reading and its cards.
	v := larkgate.ClassifyLarkRelaxedWithPolicy(command, cfg.Gates, cwd, n.cli.Risk(cfg), n.cli.TrustedPATH(cfg), bypass, downloadOpts)
	// Also allow verified static read-only inline Python lark-cli scripts in Full Access inside owner Spaces
	// (without relaxing shell file loops that still require confirmation in Spaces).
	if !bypass && !restricted && n.assistant(session) && mode == proto.ModeBypass && inSpace && !remote && !guest && origin != originInbox &&
		v.Deny == "" && v.Other && v.Unknown && len(v.Calls) == 0 && len(v.Unread) == 0 && larkgate.LarkCLIRe.MatchString(v.AnalysisCommand) {
		if relaxed := larkgate.ClassifyLarkRelaxedWithPolicy(command, cfg.Gates, cwd, n.cli.Risk(cfg), n.cli.TrustedPATH(cfg), true, downloadOpts); larkgate.VerifiedCLIReads(cfg.Gates, relaxed) {
			v = relaxed
		}
	}
	analysisCommand := v.AnalysisCommand
	if n.link.Policy().Snapshot().Invalid() && (len(v.Calls) > 0 || len(v.Unread) > 0 || v.Unknown || v.CliWrite) {
		return Outcome{decision: "deny", reason: i18n.T(i18n.From(ctx), "node-larkgate.refresh_unavailable")}, nil
	}
	g, write, knownGateWrite := larkgate.GateWriteDepth(cfg.Gates, analysisCommand, 0)
	// A local CLI query has no proxy backstop. In isolated sessions and
	// opaque pipelines retain the original unknown-command approval path.
	if (confirmWrites || origin == originInbox || v.Other || v.Unsure || v.Dynamic || v.Unparsed || v.Unknown) && slices.ContainsFunc(v.Calls, func(c larkgate.LarkCall) bool { return c.LocalQuery }) {
		v.Other, v.Unknown = true, true
	}
	// Custom allow rules are strictly a static safe allowlist: any dynamic/unknown/unparsed/unsure command,
	// untrusted executable-environment override (PATH/LD_*/DYLD_*), plan mode, or command touching a gated
	// connector is ineligible (skipped so later deny/confirm rules still run).
	allowEligible := mode != proto.ModePlan &&
		!v.Unknown && !v.Dynamic && !v.Unparsed && !v.Unsure && !v.ExecutableEnv &&
		!cmdrules.TouchesGatedConnector(cfg, v, command, analysisCommand, write)
	var (
		customRuleChecked bool
		customVerdict     cmdrules.Verdict
		customRuleOK      bool
	)
	evalCustomRule := func() (cmdrules.Verdict, bool) {
		if !ownerLocalCustomRules {
			return cmdrules.Verdict{}, false
		}
		if !customRuleChecked {
			customRuleChecked = true
			customVerdict, customRuleOK = cmdrules.Match(effectivePolicy.Rules, cmdrules.NewRequest(
				command,
				analysisCommand,
				cwd,
				n.home,
				"",
				mode,
				allowEligible,
				n.secretPath,
			).WithInvalidReport(n.link.Logf))
		}
		return customVerdict, customRuleOK
	}
	customRuleTightens := func() bool {
		verdict, ok := evalCustomRule()
		return ok && (verdict.Action() == proto.CommandGateActionDeny || verdict.Action() == proto.CommandGateActionConfirm)
	}
	if !writeRestricted && !remote && v.Deny == "" && !v.Unparsed && !v.Unsure && len(v.Calls) == 0 && len(v.Unread) == 1 && !customRuleTightens() {
		g := cfg.Gates[v.Unread[0]]
		if larkgate.GateUsagePipeline(command, cfg.Gates, g.Command) {
			if launchCwd == "" && bypass && n.state != nil {
				// A local runtime records its assistant directory in session state.
				st, _ := n.state.Get(session)
				launchCwd = st.Cwd()
			}
			if n.HasGateUsageWrapper(launchCwd, g) {
				return Outcome{decision: "allow", reason: "读操作"}, nil
			}
		}
	}
	if origin == originInbox && larkgate.InboxOutbound(cfg, v, analysisCommand) {
		return Outcome{decision: "deny", reason: InboxRefusal}, nil
	}
	if v.Deny != "" {
		return Outcome{decision: "deny", reason: v.Deny}, nil
	}
	if !slices.ContainsFunc(v.Calls, func(c larkgate.LarkCall) bool { return larkgate.LarkDecision(cfg, c) == "deny" }) {
		if reason, deny := n.DocWriteRedirect(ctx, session, cwd, command, ""); deny {
			return Outcome{decision: "deny", reason: reason}, nil
		}
	}
	// Prepared CLI-only scripts defer to actual argv checks. Keep any identified
	// explicit deny here; other shell-dependent validation belongs to execution.
	if !writeRestricted && n.link.Connection().Proxies().Existing().AsksLarkCLI(session) && larkgate.CLIOnlyCommand(cfg, v, command) {
		for _, c := range v.Calls {
			if larkgate.LarkDecision(cfg, c) == "deny" {
				return Outcome{decision: "deny", reason: i18n.T(i18n.From(ctx), "node-larkgate.runtime_denied")}, nil
			}
		}
		if verdict, ok := evalCustomRule(); ok && verdict.Action() != proto.CommandGateActionAllow {
			lang := i18n.From(ctx)
			if verdict.Action() == proto.CommandGateActionDeny {
				return Outcome{
					decision:   "deny",
					reason:     cmdrules.FormatDenyReason(lang, verdict.Rule()),
					reasonCode: "custom_rule_denied",
				}, nil
			}
			return n.confirmCustomRule(ctx, snapshot, cfg, session, ix, v, command, analysisCommand, proto.CommandGate{}, false, false, confirmWrites, verdict.Rule())
		}
		return Outcome{}, nil
	}
	// classified: every call read off the command and nothing else in it that the gate cannot follow.
	classified := !v.Unparsed && !v.Unknown && !v.Unsure
	canBypass := func(c larkgate.LarkCall) bool { return larkgate.LarkCallCanBypass(cfg.Gates, c) }
	for _, c := range v.Calls {
		decision := larkgate.LarkDecision(cfg, c)
		if decision == "deny" {
			return Outcome{decision: "deny", reason: "这个操作按配置不允许（" + c.Method + " " + c.Path + "）。"}, nil
		}
		if decision == "allow" && c.DataInQuery && c.Gate >= 0 && c.Gate < len(cfg.Gates) && !(c.FileBody && cfg.Gates[c.Gate].Auth == nil) {
			// FirstLark matched the data as a request body, but curl -G sends it in the query with an empty body. A
			// body-scoped allow therefore does not authorize the actual call, especially a direct non-Auth command.
			// For Auth-less @file calls, DecideSnapshot already skips body-scoped allows and only allows
			// body-independent rules with no earlier body restriction.
			if rule, ok := larkgate.FirstLark(cfg.Gates[c.Gate].Rules, c); ok && len(rule.Body) > 0 {
				return Outcome{decision: "deny", reason: "-G/--get 会把 data 移到查询并留下空请求体，实际请求不再满足按请求体放行的规则。"}, nil
			}
		}
		// Only a rule-allowed call needs no query-bound grant. A confirmation-required GET needs one too, and a non-Auth
		// script has no proxy backstop. Writes in a space or remote runtime always need confirmation. Refuse every unknown query in those cases
		// rather than confirm different bytes.
		needsConfirmation := decision != "allow" || (confirmWrites && !larkgate.LarkCallRead(cfg.Gates, c))
		if c.QueryUnknown && needsConfirmation {
			return Outcome{decision: "deny", reason: "查询要在执行时才能确定，无法绑定这次确认；请把查询直接写在路径或 --url-query 参数里。"}, nil
		}
		if reason := larkgate.LarkInvalidClientIDReason(c); reason != "" {
			return Outcome{decision: "deny", reason: reason}, nil
		}
		classified = classified && canBypass(c)
	}
	safe := len(v.Calls) > 0 && classified
	boundary := slices.ContainsFunc(v.Calls, func(c larkgate.LarkCall) bool { return !canBypass(c) })
	// Command-family grants apply only to statically bound calls. A message send is an absolute
	// confirmation boundary: it is never covered by a family and never swept in by Full access.
	staticBound := !v.Unparsed && !v.Unknown && !v.Unsure
	hasUserMessageSend := larkgate.LarkCallsHaveUserMessageSend(v.Calls)
	// Global family grants are an owner-local assistant convenience: spaces, remote runtimes, guests
	// and Inbox conversations confirm every write and must not persist cross-session families.
	familyScope := n.assistant(session) && access.LocalNonInbox()
	if why := larkgate.MixedProxyRefusal(cfg.Gates, v); why != "" {
		return Outcome{decision: "deny", reason: why}, nil
	}
	if writeRestricted {
		if verdict, ok := evalCustomRule(); ok && verdict.Action() == proto.CommandGateActionDeny {
			return Outcome{decision: "deny", reason: cmdrules.FormatDenyReason(i18n.From(ctx), verdict.Rule()), reasonCode: "custom_rule_denied"}, nil
		}
		if len(v.Calls) > 0 || len(v.Unread) > 0 || v.CliWrite || v.Unknown {
			writeBoundary = writeBoundary.AsDenied()
		}
		res, _, err := n.boundaries.ResolveWriteBoundary(ctx, ix, writeBoundary)
		if res.Allow != nil && *res.Allow {
			return Outcome{decision: "allow", reason: res.Message}, err
		}
		return Outcome{decision: "deny", reason: res.Message, reasonCode: res.Reason}, err
	}
	// Level 2: operator-defined assistant.command_gate.rules (first applicable match wins), evaluated after
	// Level 0/1 hard security redlines and before Full access auto-approve and CanRelaxNonGatedBypassScript.
	if verdict, ok := evalCustomRule(); ok {
		lang := i18n.From(ctx)
		switch verdict.Action() {
		case proto.CommandGateActionDeny:
			return Outcome{
				decision:   "deny",
				reason:     cmdrules.FormatDenyReason(lang, verdict.Rule()),
				reasonCode: "custom_rule_denied",
			}, nil
		case proto.CommandGateActionConfirm:
			return n.confirmCustomRule(ctx, snapshot, cfg, session, ix, v, command, analysisCommand, g, write, knownGateWrite, confirmWrites, verdict.Rule())
		case proto.CommandGateActionAllow:
			if bypass {
				return Outcome{}, nil
			}
			return Outcome{
				decision: "allow",
				reason:   cmdrules.FormatAllowReason(lang, verdict.Rule()),
			}, nil
		}
	}
	if reason := larkgate.ScriptedQueryDenial(command, v, cfg, write, bypass || remote || guest || origin == originInbox, i18n.From(ctx)); reason != "" {
		return Outcome{decision: "deny", reason: reason}, nil
	}
	// Level 2.5: Explicit operator opt-in policies (mode: "off", unattended_full_access, or trusted_clis).
	if allow, grantCalls, reason := larkgateport.EvaluateUnattended(larkgateport.NewUnattendedCheck(
		effectivePolicy, mode, guest, remote, origin == originInbox, n.link.Policy().Snapshot().Invalid(), !restricted && n.assistant(session),
		hasUserMessageSend, v.SuspectOutbound, write, boundary, len(v.Unread) > 0, larkgate.VerifiedCLIReads(cfg.Gates, v), larkgate.LarkCLIRe.MatchString(analysisCommand),
	)); allow {
		if grantCalls {
			n.link.Proxy().Issue(snapshot, session, v.Calls, proto.LarkLetThrough{Kind: proto.LarkThroughBypass}, time.Now())
		}
		n.observeCLIWrites(session, cfg.Gates, v.Calls)
		return Outcome{decision: "allow", reason: reason}, nil
	}
	// This exception is deliberately default-only. Check it before both the mixed-command and ordinary read paths:
	// plan and bypass retain their normal permission flow even when every filter is already known to ClassifyLark.
	if origin == originInbox && safe && len(v.Calls) == 1 && launchCwd != "" &&
		localpath.ResolveExisting(filepath.Clean(cwd), filepath.EvalSymlinks) == localpath.ResolveExisting(filepath.Clean(launchCwd), filepath.EvalSymlinks) &&
		larkgate.LarkDecision(cfg, v.Calls[0]) == "allow" && larkgate.LarkReadFormattingPipeline(command, cfg.Gates) {
		if mode == proto.ModeDefault {
			return Outcome{decision: "allow", reason: "读操作"}, nil
		}
		return Outcome{}, nil
	}
	if v.Other {
		// Classified reads and ordinary writes can be mixed with non-Lark commands in bypass.
		// Unknown CLI-related execution or an expanded command name must ask; ordinary
		// interpreter calls and argument substitutions without a CLI name stay outside this gate.
		// Proxy-authenticated writes above must remain standalone so their one-use grants cannot be lost.
		opaque := v.Unknown || !classified && larkgate.LarkCLIRe.MatchString(analysisCommand)
		needsApproval := write || boundary || v.CliWrite || opaque
		if needsApproval && !hasUserMessageSend && !v.SuspectOutbound &&
			larkgate.DirectDynamicName(cfg, v, analysisCommand, write || boundary || confirmWrites || origin == originInbox ||
				(command != analysisCommand && (larkgate.TextMentionsGateOrCLI(cfg.Gates, command) || larkgate.ShellDisallowsDirectDynamic(command)))) &&
			n.sessions.DirectSession(session) {
			return Outcome{}, nil
		}
		action, grant := access.Mixed(safe, needsApproval, hasUserMessageSend, v.SuspectOutbound)
		switch action {
		case proto.CommandGateActionAllow:
			n.observeCLIWrites(session, cfg.Gates, v.Calls)
			if grant {
				n.link.Proxy().Issue(snapshot, session, v.Calls, proto.LarkLetThrough{Kind: proto.LarkThroughBypass}, time.Now())
				return Outcome{decision: "allow", reason: "Full access allows this command."}, nil
			}
			return Outcome{decision: "allow", reason: "Conversation permission mode allows these classified calls."}, nil
		case proto.CommandGateActionConfirm:
			if !v.SuspectOutbound && larkgate.CanRelaxNonGatedBypassScript(effectivePolicy, cfg, v, command, analysisCommand, bypass, origin, write, boundary) {
				return Outcome{}, nil
			}
			ix.Kind = proto.IxPermission
			title := larkgate.WholeCommandTitle(cfg.Gates, v, analysisCommand, g, write)
			if title != "" {
				ix.GatedCommand = larkgate.SummarizeGatedCommand(cfg.Gates, v, command)
				ix.ToolName, ix.Summary = title, larkgate.GatedCommandFallback(i18n.From(ctx), ix.GatedCommand, command)
			} else {
				// Nothing in the command names a gate or lark-cli: an expansion names a command (`$A POST /api/…`),
				// which could be anything, the CLI included. Still asked, as the ordinary Bash card it is (#4890).
				ix.ToolName, ix.Summary = cmp.Or(ix.ToolName, "Bash"), larkgate.PrettyBody(command)
			}
			ix.WriteOperation = knownGateWrite || slices.ContainsFunc(v.Calls, larkgate.LarkKnownWrite)
			ix.OutwardWrite = larkgate.WholeCommandOutwardWrite(cfg.Gates, v, write, title)
			ix.MessagePreview = larkgate.MessagePreviewForVerdict(ctx, n.link.MetadataPeer(), cfg, v)
			lang := i18n.From(ctx)
			larkgate.DescribeLarkDownloadApproval(&ix, cfg.Gates, v, command, write, lang)
			larkgate.EnsureOutboundPreview(&ix, cfg, v.Calls, nil, larkgate.LarkPreviewVerdictEligible(v), larkgate.LarkVerdictPureCalls(v), lang)
			larkgate.EnforceOutboundPreviewReviewFloor(&ix)
			if familyScope && !confirmWrites {
				ix.FamilyKeys = larkgate.LarkFamilyKeys(v.Calls, staticBound)
			}
			out, err := n.Confirm(ctx, session, ix, nil, confirmWrites, cfg.OutboundVoiceGate == proto.OutboundVoiceGateModeStrict, title)
			if out.decision == "allow" {
				n.observeCLIWrites(session, cfg.Gates, v.Calls)
			}
			return out, err
		}
		if effectivePolicy.AllowInboxLocalReadOnlyBash &&
			access.InboxReadOnly() &&
			!n.link.Policy().Snapshot().Invalid() &&
			n.tools.InboxCommandRead(ctx, command, cwd, launchCwd, cfg, v) {
			return Outcome{decision: "allow", reason: "读操作"}, nil
		}
		return Outcome{}, nil
	}
	// A conversation in a space or remote runtime has its writes confirmed each time: no rule's allow, no "Always allow for this session" (docs/assistant/health.md "Outbound").
	// Its space is the one its process was started in (assistantLarkEnv notes it, and the gate proxy goes by the same),
	// not the directory the hook says: that is where the model's last `cd` left it. A hook directory in a space
	// (the space's own or one inside it, identity.InSpace) counts too, so a mix-up can only ask more.
	// ask: the calls to confirm on the phone; covered: those "Always allow for this session" covers. Once let through
	// here, the gate proxy lets each go once (larkgate.Proxy).
	var ask, covered, bypassed []larkgate.LarkCall
	var askIdx []int
	for i, c := range v.Calls {
		decision := larkgate.LarkDecision(cfg, c)
		if decision != "allow" && decision != "deny" && mode == proto.ModeBypass &&
			access.BypassConfirmation(c.CLI && classified && decision == "confirm", canBypass(c), larkgate.LarkCallUserMessageSend(c)) {
			bypassed = append(bypassed, c)
			continue
		}
		if decision == "allow" && confirmWrites && !larkgate.LarkCallRead(cfg.Gates, c) {
			decision = "confirm"
		}
		switch decision {
		case "deny":
			return Outcome{decision: "deny", reason: "这个操作按配置不允许（" + c.Method + " " + c.Path + "）。"}, nil
		case "allow":
		default:
			if confirmWrites || c.IsCLIResourceDownload() || n.assistant(session) || larkgate.LarkCallHasVoiceHardBlocks(cfg, c) || !n.link.Connection().Routes().Covers(session, larkgate.LarkPattern(c)) {
				ask = append(ask, c)
				askIdx = append(askIdx, i)
			} else {
				covered = append(covered, c)
			}
		}
	}
	if len(ask) == 0 {
		n.link.Proxy().Issue(snapshot, session, bypassed, proto.LarkLetThrough{Kind: proto.LarkThroughBypass}, time.Now())
		n.link.Proxy().Issue(snapshot, session, covered, proto.LarkLetThrough{Kind: proto.LarkThroughAlways}, time.Now()) // "Always allow for this session" covers them
		if v.Unsure && !bypass {
			return Outcome{}, nil // reads, but $(…) could run anything: the usual flow asks about the whole command
		}
		n.observeCLIWrites(session, cfg.Gates, v.Calls)
		if len(bypassed) > 0 {
			return Outcome{decision: "allow", reason: "Conversation permission mode allows these classified calls."}, nil
		}
		return Outcome{decision: "allow", reason: "读操作"}, nil
	}
	// Only a single fully classified send reaches this path, after all denials.
	if snapshot.Verified() && familyScope && !confirmWrites && mode != proto.ModePlan && ix.ContinueApprovalID == "" && larkgate.LarkPreviewVerdictEligible(v) && !v.SuspectOutbound && larkgate.LarkPreviewCallStatic(ask[0]) && !ask[0].CLI && hasUserMessageSend && !larkgate.LarkCallHasVoiceHardBlocks(cfg, ask[0]) {
		if proof, ok := n.link.Batches().Match(ctx, snapshot.Generation(), session, cfg.Gates[ask[0].Gate], ask[0], false); ok {
			return Outcome{decision: "allow", card: proof}, nil
		}
	}
	title := larkgate.CallTitle(cfg.Gates, ask[0])
	ix.Kind, ix.ToolName = proto.IxPermission, cmp.Or(title, "Bash")
	ix.GatedCommand = larkgate.SummarizeGatedCommand(cfg.Gates, v, command)
	lang := i18n.From(ctx)
	var contexts []larkgate.LarkCardContext
	if ix.GatedCommand.Risk == proto.GatedCommandUnknown {
		ix.Summary = larkgate.GatedCommandFallback(lang, ix.GatedCommand, command)
	} else {
		contexts = larkgate.LarkCardContexts(ctx, n.link.MetadataPeer(), cfg, ask)
		ix.Summary = larkgate.LarkSummaryWithContext(cfg.Gates, ask, contexts, lang)
		if larkgate.LarkPreviewVerdictEligible(v) && len(ask) == 1 && ask[0].Gate == v.Calls[0].Gate && larkgate.LarkPreviewCallStatic(ask[0]) {
			ix.MessagePreview = larkgate.LarkMessagePreviewForCalls(cfg, ask, contexts)
		}
	}
	ix.WriteOperation = slices.ContainsFunc(ask, larkgate.LarkKnownWrite)
	remember := ask
	if confirmWrites || bypass || slices.ContainsFunc(ask, larkgate.LarkCall.IsCLIResourceDownload) ||
		slices.ContainsFunc(ask, func(c larkgate.LarkCall) bool { return larkgate.LarkCallHasVoiceHardBlocks(cfg, c) }) ||
		slices.ContainsFunc(v.Calls, larkgate.LarkCallOutboundMessage) {
		// Download destinations are flag-bound, hard-blocked drafts never cache Always, and a card that includes
		// any outbound emit (even mixed with ordinary calls) must never be auto-answered by a remembered route.
		remember = nil
	}
	// The hub remembers these routes for assistant conversations and checks them again on every call.
	ix.AlwaysKeys = nil
	for _, c := range remember {
		if k := "lark:" + larkgate.LarkPattern(c); !slices.Contains(ix.AlwaysKeys, k) {
			ix.AlwaysKeys = append(ix.AlwaysKeys, k)
		}
	}
	// Coarse binary-plus-domain grants persist across conversations. The helper drops every message-send
	// call and returns nil for a card that mixes one in, so a family can never cover a send.
	if familyScope && !confirmWrites {
		ix.FamilyKeys = larkgate.LarkFamilyKeys(ask, staticBound)
	}
	ix.OutwardWrite = slices.ContainsFunc(ask, func(c larkgate.LarkCall) bool { return larkgate.LarkCallOutwardWrite(cfg.Gates, c) })
	larkgate.DescribeLarkDownloadApproval(&ix, cfg.Gates, v, command, false, lang)
	singleClean := larkgate.LarkPreviewVerdictEligible(v) && len(ask) == 1 && ask[0].Gate == v.Calls[0].Gate
	pureCalls := larkgate.LarkVerdictPureCalls(v) && len(ask) == len(v.Calls)
	allContexts := contexts
	if len(ask) != len(v.Calls) {
		allContexts = make([]larkgate.LarkCardContext, len(v.Calls))
		for j, idx := range askIdx {
			if j < len(contexts) {
				allContexts[idx] = contexts[j]
			}
		}
	}
	larkgate.EnsureOutboundPreview(&ix, cfg, v.Calls, allContexts, singleClean, pureCalls, lang)
	larkgate.EnforceOutboundPreviewReviewFloor(&ix)
	if ix.MessagePreview != nil && (ix.MessagePreview.Operation == "send" || len(ix.MessagePreview.Attachments) > 0) {
		ix.AlwaysKeys = nil
		remember = nil
	}
	out, err := n.Confirm(ctx, session, ix, remember, confirmWrites, cfg.OutboundVoiceGate == proto.OutboundVoiceGateModeStrict, ix.ToolName)
	if out.decision == "allow" {
		// When the owner changed editable_text, never mint an unedited grant for the original body: the edit path
		// validates the replacement and mints only the single edited/rewrite grant, leaving zero TOCTOU window.
		// When a detached retry already carries the exact edited text (matched EditedFingerprint, carrying editedFrom),
		// pin the exact JSON body (including literal '$') and preserve EditedFrom without double-rewriting.
		if ix.EditableText == "" || out.editedText == "" || out.editedText == ix.EditableText {
			if ix.EditableText != "" && out.editedText != "" && out.editedText == ix.EditableText && out.editedFrom != "" &&
				len(ask) == 1 && !ask[0].CLI && ask[0].Gate >= 0 && ask[0].Gate < len(cfg.Gates) && cfg.Gates[ask[0].Gate].Auth != nil {
				if err := n.link.Proxy().IssueEdited(snapshot, session, ask[0], nil, out.card, time.Now()); err != nil {
					return Outcome{decision: "deny", reason: err.Error()}, nil
				}
			} else {
				n.link.Proxy().Issue(snapshot, session, ask, out.card, time.Now())
			}
		}
		n.link.Proxy().Issue(snapshot, session, bypassed, proto.LarkLetThrough{Kind: proto.LarkThroughBypass}, time.Now())
		n.link.Proxy().Issue(snapshot, session, covered, proto.LarkLetThrough{Kind: proto.LarkThroughAlways}, time.Now())
		n.observeCLIWrites(session, cfg.Gates, v.Calls)
	}
	return out, err
}

// confirmCustomRule raises a confirmation card for a matched custom command_gate rule with action "confirm".
// When the command also contains parsed gated calls that require one-use proxy grants, it mints grants upon
// approval (respecting the editable_text guard so edited sends only mint their rewritten grant).
func (n Gate) confirmCustomRule(ctx context.Context, snapshot execpolicy.Snapshot, cfg proto.AssistantLark, session string, ix proto.Interaction, v larkgate.LarkVerdict, command, analysisCommand string, g proto.CommandGate, write, knownGateWrite, confirmWrites bool, rule proto.CommandGateRule) (Outcome, error) {
	lang := i18n.From(ctx)
	ix.Kind = proto.IxPermission
	ix.AlwaysKeys = nil
	title := larkgate.WholeCommandTitle(cfg.Gates, v, analysisCommand, g, write)
	if title == "" && len(v.Calls) > 0 {
		title = larkgate.CallTitle(cfg.Gates, v.Calls[0])
	}
	ix.ToolName = cmp.Or(title, cmp.Or(ix.ToolName, "Bash"))
	ix.Summary = cmdrules.FormatConfirmSummary(lang, rule, command)
	if title != "" {
		ix.GatedCommand = larkgate.SummarizeGatedCommand(cfg.Gates, v, command)
	}
	ix.WriteOperation = knownGateWrite || slices.ContainsFunc(v.Calls, larkgate.LarkKnownWrite)
	ix.OutwardWrite = larkgate.WholeCommandOutwardWrite(cfg.Gates, v, write, title)
	ix.MessagePreview = larkgate.MessagePreviewForVerdict(ctx, n.link.MetadataPeer(), cfg, v)
	larkgate.EnsureOutboundPreview(&ix, cfg, v.Calls, nil, larkgate.LarkPreviewVerdictEligible(v), larkgate.LarkVerdictPureCalls(v), lang)
	larkgate.EnforceOutboundPreviewReviewFloor(&ix)
	out, err := n.Confirm(ctx, session, ix, nil, confirmWrites, cfg.OutboundVoiceGate == proto.OutboundVoiceGateModeStrict, title)
	if err != nil || out.decision != "allow" {
		return out, err
	}
	if len(v.Calls) > 0 && (ix.EditableText == "" || out.editedText == "" || out.editedText == ix.EditableText) {
		if ix.EditableText != "" && out.editedText != "" && out.editedText == ix.EditableText && out.editedFrom != "" &&
			len(v.Calls) == 1 && !v.Calls[0].CLI && v.Calls[0].Gate >= 0 && v.Calls[0].Gate < len(cfg.Gates) && cfg.Gates[v.Calls[0].Gate].Auth != nil {
			if err := n.link.Proxy().IssueEdited(snapshot, session, v.Calls[0], nil, out.card, time.Now()); err != nil {
				return Outcome{decision: "deny", reason: err.Error()}, nil
			}
		} else {
			n.link.Proxy().Issue(snapshot, session, v.Calls, out.card, time.Now())
		}
	}
	n.observeCLIWrites(session, cfg.Gates, v.Calls)
	return out, nil
}

func (n Gate) DocWriteRedirect(ctx context.Context, sid, cwd, command string, actionID proto.OutboundActionID) (string, bool) {
	if n.link.Peer() == nil || !strings.Contains(command, "lark-cli") {
		return "", false
	}
	cfg, known := n.link.Known(ctx)
	if !known || cfg.OutboundDocBriefMode != proto.OutboundComposeModeEnforce || !larkgateport.HasUncoveredCLIDocWriteWithActionID(command, actionID) || !n.tools.DocPreparePermAllowed(ctx, sid, cwd) {
		return "", false
	}
	return larkgateport.UncoveredDocWriteRedirectMessage(), true
}

func (n Gate) observeCLIWrites(session string, gates []proto.CommandGate, calls []larkgate.LarkCall) {
	if n.link.Connection().Proxies().Existing().AsksLarkCLI(session) {
		return
	}
	for _, c := range calls {
		if c.CLI && !larkgate.LarkCallRead(gates, c) {
			larkgateport.ObserveLarkCLIWrite(c.Method, c.Path, c.Args, c.Body, n.link.Logf)
		}
	}
}

// Confirm asks the phone after larkCheck has applied the permission mode and action classification.
// Always grants cover routes, not whole commands. title is what the card names as the place it acts on, for the
// reason a refusal gives the model ("" for a card that names none).
// When it allows, card is how: the card, with who answered it, or that "Always allow" covered it (the manager's
// answer says it kept one).
func (n Gate) Confirm(ctx context.Context, session string, ix proto.Interaction, ask []larkgate.LarkCall, confirmWrites, voiceGateStrict bool, title string) (Outcome, error) {
	if confirmWrites {
		ix.AlwaysKeys, ix.FamilyKeys = nil, nil
	}
	if ix.ID == "" { // a gated tool's card has none yet: the ledger names the card by it
		ix.ID = interactionID()
	}
	if n.state != nil {
		_, ix.Detachable = n.sessions.CommandRole(session)
	} else {
		ix.Detachable = false
	}
	res, ok, err := n.ask(ctx, ix)
	if err != nil {
		return Outcome{}, err
	}
	if ix.ContinueApprovalID != "" && res.ApprovalID != string(ix.ContinueApprovalID) {
		return Outcome{decision: "deny", dismiss: true}, nil
	}
	if !ok || res.Allow == nil || !*res.Allow {
		dismissed := res.Dismiss || res.Cancel || res.Allow == nil || !ok
		msg := strings.TrimSpace(res.Message)
		if msg == "" {
			switch {
			case res.Pending:
				msg = approvalops.WaitingText + " The command was not executed."
			case dismissed:
				msg = "审批已取消或未完成，没有执行，请勿自动重试。"
			case title != "":
				msg = "用户没有同意这个" + title + "写操作，没有执行。"
			default:
				msg = "用户没有同意执行这条命令，没有执行。"
			}
		}
		out := Outcome{
			decision:   "deny",
			reason:     msg,
			pending:    res.Pending,
			dismiss:    dismissed,
			approvalID: res.ApprovalID,
			reasonCode: res.Reason,
		}
		if ok && res.UserDenied() && res.Reason == "" && !res.Pending {
			out.userDenied = true
			out.userNote = strings.TrimSpace(res.Message)
		}
		return out, nil
	}
	// Assistant conversations consult the hub on every call, including after revocation; hard confirm-writes and strict voice-lint hard-block boundaries never remember.
	hasVoiceHardBlocks := ix.HasVoiceLintHardBlocks() || (voiceGateStrict && ix.EditableText != "" && len(voicelint.LintMessage(ix.EditableText, voicelint.WithHardBlocksOnly()).HardBlocks) > 0)
	if res.Always && !confirmWrites && !hasVoiceHardBlocks && !n.assistant(session) {
		for _, c := range ask {
			n.link.Connection().Routes().Remember(session, larkgate.LarkPattern(c))
		}
	}
	approvalID := ix.ID
	if res.ApprovalID != "" {
		approvalID = res.ApprovalID
	}
	card := proto.LarkLetThrough{Kind: proto.LarkThroughCard, InteractionID: approvalID, AnsweredBy: res.AnsweredBy}
	if res.Remembered { // the manager answered from an "Always allow" it kept: no card was answered for this one
		card = proto.LarkLetThrough{Kind: proto.LarkThroughAlways}
	}
	editedText := ""
	editedFrom := ""
	if ix.EditableText != "" && res.EditedText != "" && !res.Remembered {
		editedText = res.EditedText
		if res.EditedFrom != "" && res.EditedFrom != res.EditedText {
			editedFrom = res.EditedFrom
			card.EditedFrom = editedFrom
		}
		if res.EditReason.Valid() {
			card.EditReason = res.EditReason
		}
	}
	return Outcome{
		decision:   "allow",
		reason:     "用户在手机上同意了",
		card:       card,
		editedText: editedText,
		editedFrom: editedFrom,
		approvalID: res.ApprovalID,
	}, nil
}

func (n Gate) Pivot(ctx context.Context, sid, cwd, command, permMode string, ix proto.Interaction) (Outcome, bool, error) {
	var notify func(proto.TaintPivotEvent)
	if n.link.Peer() != nil {
		notify = func(ev proto.TaintPivotEvent) { _ = n.link.Peer().Notify(proto.EventTaintPivot, ev) }
	}
	taint, canonical := n.sessions.CommandPivot(sid)
	dec, reason, card, pending, note, handled, err := actionbatchgate.EvaluateTaintPivot(ctx, n.link.Policy().TaintPivot(), taint, canonical, cwd, command, permMode, n.state != nil && n.assistant(sid), n.link.Peer() != nil, ix, interactionID, notify, n.ask)
	return Outcome{decision: dec, reason: reason, card: card, pending: pending, userNote: note}, handled, err
}
func (o Outcome) Decision() string           { return o.decision }
func (o Outcome) Reason() string             { return o.reason }
func (o Outcome) Card() proto.LarkLetThrough { return o.card }
func (o Outcome) EditedText() string         { return o.editedText }
func (o Outcome) EditedFrom() string         { return o.editedFrom }
func (o Outcome) Pending() bool              { return o.pending }
func (o Outcome) Dismiss() bool              { return o.dismiss }
func (o Outcome) ApprovalID() string         { return o.approvalID }
func (o Outcome) ReasonCode() string         { return o.reasonCode }
func (o Outcome) UserDenied() bool           { return o.userDenied }
func (o Outcome) UserNote() string           { return o.userNote }
