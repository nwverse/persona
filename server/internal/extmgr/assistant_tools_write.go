package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Extension write tools (contributes.mcp_tools items with access: write) are never run directly. Every call first
// asks the program to describe the action (mcp_tools.describe), puts one owner approval card
// (proto.IxPermission, DecisionOutward, 15 minutes) through the same prepared-approval path as subscription and
// connector writes, and only after the owner approves runs mcp_tools.do once with a fresh hub request_id. There are
// no connector_gate rules, no auto-confirm and no "always" for these tools; a denial, an expired card or a failed
// do is reported and the call is never retried (docs/extensions/extensions.md "Assistant tools (`mcp_tools`,
// #13401)", "Serving the write tools"). Write tools never reach coding Agents: offeredTools forces their effective
// Agents flag off, so this path is reached from assistant main-space callers only.

// mcpWriteDescribeTimeout bounds one mcp_tools.describe call. The describe has no side effect and only returns the
// card text; the approved mcp_tools.do keeps the full two-minute mcpToolCallTimeout. It is a variable like the host's
// timing vars so tests can shorten it if needed.
var mcpWriteDescribeTimeout = 30 * time.Second

// mcpWriteSummaryRunes is the longest describe summary the approval card shows. The wire result allows 2000
// characters; the card truncates defensively to a single readable line.
const mcpWriteSummaryRunes = 500

// mcpWriteCardTTL is how long the owner's approval card stays answerable, the same 15 minutes as the other
// prepared permission cards.
const mcpWriteCardTTL = 15 * time.Minute

// mcpWriteDeniedText is the card's denial text the prepared path returns when the owner declines. It is also the
// exact text callMCPWrite recognises to turn the terminal denial into an error result for the model.
const mcpWriteDeniedText = "The user declined: nothing was done. Do not retry unless they ask."

// callMCPWrite serves one offered write tool for an assistant conversation. It returns the model-facing ToolResult:
// the do result's text after approval, a refusal/error text (IsError) when the write did not run or its outcome is
// uncertain, or the prepared card's non-final clarification text.
func (h *Manager) callMCPWrite(ctx context.Context, by asker, t offeredTool, args json.RawMessage) proto.ToolResult {
	name := string(t.item.ID)
	ps := h.extensions
	hp := ps.get(t.ext.Record.ID)
	if hp == nil || hp.proc == nil {
		return proto.TextResult(name+": the extension's program is not running; it may be starting or switched off — check it in Settings › Extensions", true)
	}
	if hp.proc.Spec().OnCall {
		release := hp.proc.Hold()
		defer release()
		if err := hp.proc.Wait(ctx); err != nil {
			return proto.TextResult(name+": the extension's program did not start: "+err.Error(), true)
		}
	}
	params := wire.MCPToolCallParams{Contribution: t.item.ID, Args: wire.MCPToolArguments(args)}
	attachMCPToolCallContext(ctx, &params)

	// Describe the action before any card is shown. A describe failure or a blank summary refuses the write and puts
	// no card up, so the owner is never asked to approve an unknown action.
	dctx, dcancel := context.WithTimeout(ctx, mcpWriteDescribeTimeout)
	defer dcancel()
	var describeRaw json.RawMessage
	if err := hp.proc.Call(host.WithCallTimeout(dctx, mcpWriteDescribeTimeout), extwire.MCPToolsDescribeMethod, params, &describeRaw); err != nil {
		return mcpWriteCallError(name, err)
	}
	var describe wire.MCPToolDescribeResult
	if err := json.Unmarshal(describeRaw, &describe); err != nil {
		return proto.TextResult(name+": invalid describe answer: "+err.Error(), true)
	}
	summary := strings.TrimSpace(describe.Summary)
	if summary == "" {
		return proto.TextResult(name+": the extension did not say what this would do", true)
	}
	if runes := []rune(summary); len(runes) > mcpWriteSummaryRunes {
		summary = string(runes[:mcpWriteSummaryRunes])
	}

	// One request id per card/call. The program runs mcp_tools.do at most once for it; the hub never resends a do
	// and never retries the call.
	requestID := wire.MCPToolRequestID("mt_" + randomHex(16))

	// The card summary is the localized write_card template with the extension's localized name (cleaned to one
	// line, as owner-installed extension text is elsewhere) and the program's summary cut to mcpWriteSummaryRunes.
	lang := h.userLang()
	extName, _ := cleanDataText([]byte(t.ext.L10n.Name(lang, t.ext.Manifest.Name)))
	extName = strings.Join(strings.Fields(extName), " ")
	cardSummary := i18n.T(lang, "extmgr-assistant_tools.write_card", i18n.Args{
		"extension": extName,
		"summary":   summary,
	})
	now := time.Now().UTC()
	ix := proto.Interaction{
		ID:            "ix_" + randomHex(6),
		MachineID:     by.machine,
		SessionID:     by.session,
		Kind:          proto.IxPermission,
		ToolName:      name,
		Summary:       cardSummary,
		ToolInput:     args,
		SessionTitle:  "Persona",
		Cwd:           h.askerCwd(by),
		DecisionClass: proto.DecisionOutward,
		CreatedAt:     now,
		ExpiresAt:     now.Add(mcpWriteCardTTL),
	}
	unansweredText := prompts.RenderSettingUnanswered()
	// The replacement scope names the tool so a newer card for the same conversation/tool replaces a pending one,
	// exactly as the subscription and connector prepared cards scope theirs.
	repScope := by.machine + "\x00" + by.session + "\x00mcp_tools\x00" + name

	outcome, err := h.waitPrepared(ctx, ix, approval.Operation{
		Replacement: repScope,
		Denied:      mcpWriteDeniedText,
		Unanswered:  unansweredText,
		Apply: func(actx context.Context, _ proto.Resolution) (string, error) {
			doParams := wire.MCPToolDoParams{
				Contribution: t.item.ID,
				Args:         wire.MCPToolArguments(args),
				RequestID:    requestID,
			}
			attachMCPToolDoCallContext(actx, &doParams)
			dctx, cancel := context.WithTimeout(actx, mcpToolCallTimeout)
			defer cancel()
			var raw json.RawMessage
			// The same per-call two-minute override as reads: an mcp_tools-only package has no Spec.CallTimeout and
			// the host default is 30s.
			if err := hp.proc.Call(host.WithCallTimeout(dctx, mcpToolCallTimeout), extwire.MCPToolsDoMethod, doParams, &raw); err != nil {
				return "", err
			}
			var result wire.MCPToolCallResult
			if err := json.Unmarshal(raw, &result); err != nil {
				return "", err
			}
			return result.Text, nil
		},
	})
	if err != nil {
		// The definite/uncertain split mirrors askSubscriptionCardDurable: a stale proposal or an Apply that never
		// started means nothing was applied; any other wait/Apply error may have run the do, so the model is told the
		// outcome is uncertain and must check before retrying.
		if errors.Is(err, approval.ErrStale) || errors.Is(err, approval.ErrNotApplied) {
			return proto.TextResult(name+": nothing was applied; correct the request or ask for a fresh approval before retrying", true)
		}
		return proto.TextResult(name+": the outcome is uncertain: "+err.Error()+"; check before retrying; do not assume it applied or that nothing changed", true)
	}
	text := outcome.Text
	switch {
	case outcome.Clarifying:
		// The card stays pending while the owner asks a question or the original turn detached; the prepared-approval
		// machinery delivers the later outcome and the Apply (the single do) runs on the owner's decision. This is a
		// non-final answer, not an error.
		return proto.TextResult(text, false)
	case strings.HasPrefix(text, mcpWriteDeniedText), text == unansweredText:
		// The owner declined (the live card path may append an owner note after the fixed denial text) or the card
		// expired unanswered: mcp_tools.do never ran. Report it as an error so the model does not retry unless the
		// owner asks again.
		return proto.TextResult(name+": "+text, true)
	default:
		return proto.TextResult(text, false)
	}
}

// attachMCPToolCallContext copies the calling conversation's context onto an mcp_tools.call/describe params, as
// callMCPTool does for assistant calls, so the program can apply the same scene rules.
func attachMCPToolCallContext(ctx context.Context, params *wire.MCPToolCallParams) {
	cc, ok := connector.CallContextOf(ctx)
	if !ok {
		return
	}
	params.Categories = cc.Categories
	params.ConversationID = wire.ConnectorConversationID(cc.ConversationID)
	params.OriginDeviceID = wire.ConnectorOriginDeviceID(cc.OriginDeviceID)
}

// attachMCPToolDoCallContext is the do-params counterpart of attachMCPToolCallContext.
func attachMCPToolDoCallContext(ctx context.Context, params *wire.MCPToolDoParams) {
	cc, ok := connector.CallContextOf(ctx)
	if !ok {
		return
	}
	params.Categories = cc.Categories
	params.ConversationID = wire.ConnectorConversationID(cc.ConversationID)
	params.OriginDeviceID = wire.ConnectorOriginDeviceID(cc.OriginDeviceID)
}

// mcpWriteCallError maps a describe/do dispatch failure to model-facing text with the tool name, keeping a program
// RPC error's message (as callMCPTool does) and otherwise the host/Go error. Model-facing tool errors stay English
// in code, like connector errors.
func mcpWriteCallError(name string, err error) proto.ToolResult {
	var re *rpc.Error
	if errors.As(err, &re) {
		return proto.TextResult(name+": "+re.Message, true)
	}
	return proto.TextResult(name+": "+err.Error(), true)
}
