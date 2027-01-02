package larkgate

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// MessagePreviewForVerdict previews a whole-command card (a command_gate rule or an unclassified wrapper) only
// when inline preview is enabled and the command is one clean send/reply call. The metadata lookup is the same
// bounded, read-only one the summary uses.
func MessagePreviewForVerdict(ctx context.Context, n RelayPeer, cfg proto.AssistantLark, v LarkVerdict) *proto.ApprovalMessagePreview {
	if !LarkPreviewEnabled(cfg) || !LarkPreviewVerdictEligible(v) || !LarkPreviewCallStatic(v.Calls[0]) {
		return nil
	}
	return LarkMessagePreviewForCalls(cfg, v.Calls, LarkCardContexts(ctx, n, cfg, v.Calls))
}

// InboxOutbound says whether a parsed command can make a Lark change or is too opaque to prove read-only. It runs
// before configured allows, bypass-safe bot send/reply, and phone confirmation: none of those is an Inbox confirmation.
func InboxOutbound(cfg proto.AssistantLark, v LarkVerdict, command string) bool {
	for _, c := range v.Calls {
		if !LarkCallRead(cfg.Gates, c) {
			return true
		}
	}
	if v.CliWrite || v.Unknown {
		return true
	}
	if _, write := GateWrite(cfg.Gates, command); write {
		return true
	}
	// A command substitution or unparsed fragment associated with a gated call cannot be shown to be read-only.
	return (v.Unsure || v.Unparsed) && (len(v.Calls) > 0 || LarkCLIRe.MatchString(command))
}

func CLIOnlyCommand(cfg proto.AssistantLark, v LarkVerdict, command string) bool {
	if !LarkCLIRe.MatchString(command) || len(v.Unread) > 0 {
		return false
	}
	for _, c := range v.Calls {
		if !c.CLI {
			return false
		}
	}
	for _, g := range cfg.Gates {
		if strings.Contains(command, g.Command) {
			return false
		}
	}
	return true
}

// MixedProxyRefusal rejects writes that cannot be bound to a single
// authenticated call. It runs before custom rules and Full access.
func MixedProxyRefusal(gates []proto.CommandGate, v LarkVerdict) string {
	if v.Other {
		// A write through a gate whose credentials are at the proxy goes there only as a call read off the command and
		// let through here: in a command the gate cannot follow it would be refused after the phone said yes.
		for _, c := range v.Calls {
			if !c.CLI && c.Gate >= 0 && gates[c.Gate].Auth != nil && !LarkCallRead(gates, c) {
				return "Proxy-authenticated writes must be standalone gated calls, outside loops, scripts and substitutions."
			}
		}
		for _, g := range gates {
			if _, write := GateWrite([]proto.CommandGate{g}, v.AnalysisCommand); write && g.Auth != nil {
				return "写操作要单独一条 `" + g.Command + " METHOD PATH [BODY]` 发：不放进循环、脚本或 $(…) 里，输出可以接 jq / head / grep，" +
					"或者用 -o 写到 /tmp。这样手机上能逐条确认，确认过的才发得出去。"
			}
		}
	}
	return ""
}
