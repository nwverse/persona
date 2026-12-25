package memrecall

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// ToolErrorAntidoteMaxBytes is the hard UTF-8 byte ceiling for one
	// first-error antidote returned on a local shell/CLI tool failure.
	ToolErrorAntidoteMaxBytes = 256
	// ToolErrorRecallTimeout keeps PostToolUseFailure strictly non-blocking.
	ToolErrorRecallTimeout = 150 * time.Millisecond
)

// ToolErrorInput holds the verified session context and normalized error
// coordinates for one local shell/CLI tool_error recall request.
type ToolErrorInput struct {
	Enabled   bool
	SessionID wire.MemoryBriefSessionID
	ToolScope string
	ErrorSig  string
	Projects  []string
	Ownership SpaceOwnership
	Timeout   time.Duration
}

// ExecuteToolErrorRecall invokes O(1) memory.recall(trigger="tool_error"),
// returning at most one <= 256 B antidote deduplicated once per (session_id, item_id).
// Any timeout, extension error, unsupported method or disabled switch fails open
// with an empty reply.
func ExecuteToolErrorRecall(
	ctx context.Context,
	caller RecallCaller,
	ledger *TurnRecallLedger,
	in ToolErrorInput,
) assistantwire.ToolErrorRecallReply {
	if !in.Enabled || caller == nil {
		return assistantwire.ToolErrorRecallReply{}
	}
	session := strings.TrimSpace(string(in.SessionID))
	scope := strings.TrimSpace(in.ToolScope)
	sig := strings.TrimSpace(in.ErrorSig)
	if session == "" || scope == "" || sig == "" {
		return assistantwire.ToolErrorRecallReply{}
	}
	domain, ok := ResolveRecallDomain(in.Ownership.Space, in.Ownership.Domain)
	if !ok {
		return assistantwire.ToolErrorRecallReply{}
	}
	isPrivate := IsOwnerPrivateSpace(in.Ownership)

	timeout := ToolErrorRecallTimeout
	if in.Timeout > 0 {
		timeout = in.Timeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	excludeIDs := ledger.ToolErrorSeenIDs(session)
	params := wire.MemoryRecallParams{
		SessionID:           in.SessionID,
		Trigger:             wire.MemoryRecallTriggerToolError,
		Domain:              domain,
		Space:               strings.TrimSpace(in.Ownership.Space),
		IsOwnerPrivateSpace: isPrivate,
		Projects:            in.Projects,
		ToolScopes:          []string{scope},
		ErrorSig:            sig,
		ExcludeIds:          excludeIDs,
		MaxBytes:            ToolErrorAntidoteMaxBytes,
		BudgetMs:            int(timeout / time.Millisecond),
	}

	res, err := caller.MemoryRecall(callCtx, "", params)
	if err != nil || len(res.Items) == 0 {
		return assistantwire.ToolErrorRecallReply{}
	}
	for _, it := range res.Items {
		if !recallItemAllowed(it, isPrivate) {
			continue
		}
		antidote := collapseSingleLine(it.DoInstead)
		if antidote == "" {
			antidote = collapseSingleLine(it.Text)
		}
		antidote = TruncateUTF8Bytes(antidote, ToolErrorAntidoteMaxBytes)
		if antidote == "" {
			continue
		}
		itemID := it.ID
		if itemID == "" {
			itemID = wire.MemoryRecallItemID(scope + ":" + sig)
		}
		if !ledger.TryMarkToolErrorSeen(session, itemID) {
			continue
		}
		return assistantwire.ToolErrorRecallReply{
			ItemID:   assistantwire.ToolErrorRecallItemID(itemID),
			Antidote: antidote,
		}
	}
	return assistantwire.ToolErrorRecallReply{}
}
