package transcript

import (
	"crypto/sha256"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Automatic resume is deliberately narrower than "the transcript has no error".
// Only tools whose complete result is already durable and whose nature is read-only
// are accepted. The resumed process is started with no tools at all; this allow-list
// classifies history, it never grants the new model another tool.
var autoResumeReadOnlyTools = map[string]bool{
	"Read": true, "Glob": true, "Grep": true,
	"WebFetch": true, "WebSearch": true,
	"mcp__persona__kb_search": true,
	"mcp__persona__kb_list":   true,
	"mcp__persona__kb_get":    true,
}

// TurnResumeReason says why an owner turn may or may not be resumed. It is a string alias, not a
// new named primitive, because the verdict is a closed set of diagnostics shared across packages.
type TurnResumeReason = string

const (
	TurnResumeEligible        TurnResumeReason = ""
	TurnResumeNoOwner         TurnResumeReason = "owner input is not the latest ordinary turn"
	TurnResumeTruncated       TurnResumeReason = "the turn page is truncated"
	TurnResumeStopped         TurnResumeReason = "the turn was stopped or interrupted"
	TurnResumeNewInput        TurnResumeReason = "a newer input or automated wake followed the owner turn"
	TurnResumeDanglingTool    TurnResumeReason = "a tool call has no complete result"
	TurnResumeUnsafeTool      TurnResumeReason = "a tool may have side effects or is not proven read-only"
	TurnResumeAlreadyAnswered TurnResumeReason = "the owner turn already has a final answer"
	TurnResumeBadBoundary     TurnResumeReason = "the transcript boundary cannot be verified"
)

// TurnResumeBoundary is the verified end of the owner's latest unfinished turn. Fields stay
// unexported: transcript is a frozen application package and the verdict leaves it only through
// accessors.
type TurnResumeBoundary struct {
	ownerSeq       int
	ownerItemID    string
	lastSeq        int
	lastItemID     string
	toolCalls      int
	readOnly       bool
	hasFinalAnswer bool
}

func (b TurnResumeBoundary) OwnerSeq() int        { return b.ownerSeq }
func (b TurnResumeBoundary) OwnerItemID() string  { return b.ownerItemID }
func (b TurnResumeBoundary) LastSeq() int         { return b.lastSeq }
func (b TurnResumeBoundary) LastItemID() string   { return b.lastItemID }
func (b TurnResumeBoundary) ToolCalls() int       { return b.toolCalls }
func (b TurnResumeBoundary) ReadOnly() bool       { return b.readOnly }
func (b TurnResumeBoundary) HasFinalAnswer() bool { return b.hasFinalAnswer }

// AssessTurnResume inspects an unfolded page containing exactly the latest exchange(s).
// ownerID is the authenticated app message identity. The owner must be the first
// ordinary input and no later ordinary input, wake or injected round may follow.
// hasMore must be false: a cut page cannot prove that an earlier tool call belongs
// to this turn or that this is the conversation's first owner input.
func AssessTurnResume(items []proto.Item, hasMore bool, ownerID string, ownerHash ...[]byte) (TurnResumeBoundary, TurnResumeReason) {
	var hash []byte
	if len(ownerHash) > 0 {
		hash = ownerHash[0]
	}
	return assessTurnResume(items, ownerID, hash, false, 0)
}

// AssessTurnResumeSettled allows the single exact answer_again prompt emitted
// by this feature after the original checkpoint. It is used only to observe
// the continuation's terminal state, never to dispatch another attempt.
func AssessTurnResumeSettled(items []proto.Item, ownerID string, checkpointSeq int, ownerHash []byte) (TurnResumeBoundary, TurnResumeReason) {
	return assessTurnResume(items, ownerID, ownerHash, true, checkpointSeq)
}

func assessTurnResume(items []proto.Item, ownerID string, wantHash []byte, settled bool, checkpointSeq int) (TurnResumeBoundary, TurnResumeReason) {
	var out TurnResumeBoundary
	if len(items) == 0 || ownerID == "" {
		return out, TurnResumeTruncated
	}
	ownerIndex := -1
	for i, it := range items {
		if it.Role != "user" || it.Kind != proto.KindText {
			continue
		}
		if it.ClientMsgID == ownerID {
			ownerIndex = i
			break
		}
		if len(wantHash) == 32 && it.ClientMsgID == "" && it.FullSize == 0 {
			digest := sha256.Sum256([]byte(it.Text))
			if string(digest[:]) == string(wantHash) {
				ownerIndex = i
				break
			}
		}
	}
	if ownerIndex < 0 {
		return out, TurnResumeNoOwner
	}
	owner := items[ownerIndex]
	if owner.Queued || owner.Wake || owner.Withdrawn || owner.From != "" || owner.Injected != nil ||
		prompts.ItemSource(owner) != nil || prompts.ParseInjected(owner.Text) != nil {
		return out, TurnResumeNoOwner
	}
	out.ownerSeq, out.ownerItemID = owner.Seq, owner.ID
	out.lastSeq, out.lastItemID = owner.Seq, owner.ID
	uses := make(map[string]proto.Item)
	results := make(map[string]proto.Item)
	continuationPrompts := 0
	for _, it := range items[ownerIndex+1:] {
		if it.Wake {
			return out, TurnResumeNewInput
		}
		if it.Role == "user" && it.ToolUseID == "" && (it.Kind == proto.KindText || it.Kind == proto.KindImage) {
			injected := prompts.ParseInjected(it.Text)
			if settled && it.Seq > checkpointSeq && it.ClientMsgID == "" && it.Queued == false &&
				injected != nil && injected.State == "answer_again" {
				continuationPrompts++
				if continuationPrompts > 1 {
					return out, TurnResumeNewInput
				}
				continue
			}
			return out, TurnResumeNewInput
		}
		if it.Kind == proto.KindNotice && it.Text == InterruptedNotice {
			// Only the normalized user-Stop notice is terminal here. API/network
			// errors may quote "interrupted" and are exactly the killed-request
			// case this feature resumes; the durable Stop generation is separate.
			return out, TurnResumeStopped
		}
		switch it.Kind {
		case proto.KindToolUse:
			if it.ToolUseID == "" {
				return out, TurnResumeBadBoundary
			}
			if _, duplicate := uses[it.ToolUseID]; duplicate {
				return out, TurnResumeBadBoundary
			}
			if settled && it.Seq > checkpointSeq {
				return out, TurnResumeUnsafeTool
			}
			uses[it.ToolUseID] = it
		case proto.KindToolResult:
			if it.ToolUseID == "" {
				return out, TurnResumeBadBoundary
			}
			if _, duplicate := results[it.ToolUseID]; duplicate {
				return out, TurnResumeBadBoundary
			}
			results[it.ToolUseID] = it
		}
		out.lastSeq, out.lastItemID = it.Seq, it.ID
		if it.Role == "assistant" && it.Kind == proto.KindText && !it.Narration &&
			strings.TrimSpace(it.Text) != "" && it.FullSize == 0 && !isPlaceholderText(it.Text) {
			out.hasFinalAnswer = true
		}
	}
	if out.hasFinalAnswer {
		return out, TurnResumeAlreadyAnswered
	}
	for id, use := range uses {
		result, ok := results[id]
		if !ok || result.Seq < use.Seq {
			return out, TurnResumeDanglingTool
		}
		name := canonicalAutoResumeToolName(use.ToolName)
		if !autoResumeReadOnlyTools[name] {
			return out, TurnResumeUnsafeTool
		}
	}
	if len(results) != len(uses) {
		return out, TurnResumeDanglingTool
	}
	out.toolCalls = len(uses)
	out.readOnly = true
	return out, TurnResumeEligible
}

func canonicalAutoResumeToolName(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.LastIndex(name, "__"); i >= 0 && strings.HasPrefix(name, "mcp__") {
		// The server may be renamed by configuration; the tool suffix remains the
		// same, but only Persona's read-only knowledge tools are accepted below.
		if strings.Contains(name, "persona") {
			return "mcp__persona__" + name[i+2:]
		}
	}
	return name
}

func isPlaceholderText(text string) bool {
	trimmed := strings.TrimSpace(text)
	return trimmed == "" || trimmed == "..." || trimmed == "…" || trimmed == "No response requested."
}
