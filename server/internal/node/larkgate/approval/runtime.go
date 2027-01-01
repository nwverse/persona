package approval

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// ApproveCLI binds the shim invocation to the session and space on its lease.
// The requested directory can only tighten that boundary. The shim executes it.
func (n Gate) ApproveCLI(ctx context.Context, session string, space, remote bool, in nodeproto.CLIInvocation, actionID string) (reply nodeproto.CLIApproval) {
	cfg := n.link.Config(ctx)
	if n.link.Policy().Snapshot().Invalid() || cfg.CLI == nil || len(in.Args) == 0 {
		return
	}
	c, reason, known := larkgate.ParseLarkCLIArgs(in.Args, n.cli.Risk(cfg), remote || n.link.RemoteSession(session), true)
	if reason != "" {
		reply.Reason = reason
		return
	}
	if reason := larkgate.LarkInvalidClientIDReason(c); reason != "" {
		reply.Reason = reason
		return
	}
	command := "lark-cli " + larkgateport.ShellJoinCLI(in.Args, osproc.ShellQuote)
	origin, _ := n.sessions.AssistantOriginCwd(session)
	if origin == originInbox && (!known || larkgate.InboxOutbound(cfg, larkgate.LarkVerdict{Calls: []larkgate.LarkCall{c}}, command)) {
		reply.Reason = InboxRefusal
		return
	}
	decision := "confirm"
	if known {
		decision = larkgate.LarkDecision(cfg, c)
	}
	if decision == "deny" {
		reply.Reason = i18n.T(i18n.From(ctx), "node-larkgate.runtime_denied")
		return
	}
	// Pre-exec shim boundary: checks inherited X-Persona-Outbound-Action-ID for wrapper-spawned lark-cli doc writes.
	if reason, deny := n.DocWriteRedirect(ctx, session, in.Cwd, command, larkgateport.NormalizeOutboundActionID(actionID)); deny {
		reply.Reason = reason
		return
	}
	confirmWrites := space || remote || n.link.RemoteSession(session) || identity.InSpace(in.Cwd)
	mode, _, _ := n.sessions.CommandContext(session, false)
	guest, _, _, _, _ := n.guests.Resolve(session, in.Cwd)
	bypass := !confirmWrites && mode == proto.ModeBypass && origin != originInbox && !guest
	if confirmWrites && (!known || !larkgate.LarkCallRead(cfg.Gates, c)) {
		decision = "confirm"
	}
	if bypass && origin != originInbox && decision != "allow" && !larkgate.LarkCallUserMessageSend(c) {
		decision = "allow" // Full access means no approval cards (#25228); deny rules and Inbox limits refused above
	}
	if decision != "allow" && n.assistant(session) && !n.readOnly(session) && !n.link.TaintConfirms(session) &&
		larkgateport.AllowsLarkCLIApproval(cfg.Policy, mode, guest, remote || n.link.RemoteSession(session), origin == originInbox, larkgate.LarkCallUserMessageSend(c), known && larkgate.LarkCallRead(cfg.Gates, c)) {
		decision = "allow"
	}
	if decision != "allow" {
		lang := i18n.From(ctx)
		v := larkgate.LarkVerdict{Calls: []larkgate.LarkCall{c}, Unknown: !known}
		ix := proto.Interaction{SessionID: session, Cwd: in.Cwd, ExecutionCwd: in.Cwd, Kind: proto.IxPermission, ToolName: larkgate.CallTitle(cfg.Gates, c), CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(nodeclient.HookTimeout).UTC()}
		ix.ToolInput, _ = json.Marshal(map[string]any{"command": command})
		ix.GatedCommand = larkgate.SummarizeGatedCommand(cfg.Gates, v, command)
		contexts := larkgate.LarkCardContexts(ctx, n.link.MetadataPeer(), cfg, []larkgate.LarkCall{c})
		ix.Summary = larkgate.LarkSummaryWithContext(cfg.Gates, []larkgate.LarkCall{c}, contexts, lang)
		if known {
			ix.MessagePreview = larkgate.LarkMessagePreviewForCalls(cfg, []larkgate.LarkCall{c}, contexts)
		}
		ix.WriteOperation = larkgate.LarkKnownWrite(c)
		ix.OutwardWrite = !known || larkgate.LarkCallOutwardWrite(cfg.Gates, c)
		larkgate.DescribeLarkDownloadApproval(&ix, cfg.Gates, v, command, false, lang)
		larkgate.EnsureOutboundPreview(&ix, cfg, []larkgate.LarkCall{c}, contexts, known, known, lang)
		larkgate.EnforceOutboundPreviewReviewFloor(&ix)
		// Every outbound emit (including the documented --as bot shortcut) is excluded from a route-only session
		// Always key: LarkPattern carries no --as actor, so a remembered bot route must not later cover --as user.
		// Guests never persist either scope.
		hasSendPreview := ix.MessagePreview != nil && (ix.MessagePreview.Operation == "send" || len(ix.MessagePreview.Attachments) > 0)
		if known && !confirmWrites && !bypass && !guest && !hasSendPreview && !c.IsCLIResourceDownload() && !larkgate.LarkCallOutboundMessage(c) {
			ix.AlwaysKeys = []string{"lark:" + larkgate.LarkPattern(c)}
		}
		// Global command-family grants apply to owner-local assistant calls; the helper withholds the
		// key for any message send, so a family never covers this card's send boundary.
		if known && !confirmWrites && !guest && origin != originInbox && n.assistant(session) {
			ix.FamilyKeys = larkgate.LarkFamilyKeys([]larkgate.LarkCall{c}, true)
		}
		out, err := n.Confirm(ctx, session, ix, nil, confirmWrites, cfg.OutboundVoiceGate == proto.OutboundVoiceGateModeStrict, ix.ToolName)
		if err != nil || out.Decision() != "allow" {
			reply.Reason = out.Reason()
			return
		}
	}
	reply.Bin = n.cli.Bin(cfg.CLI)
	reply.Prefix = larkgate.LarkCLIProfile(cfg.CLI)
	reply.Allow = reply.Bin != "" && ctx.Err() == nil
	if reply.Allow && !larkgate.LarkCallRead(cfg.Gates, c) {
		larkgateport.ObserveLarkCLIWrite(c.Method, c.Path, in.Args, c.Body, n.link.Logf)
	}
	return
}
