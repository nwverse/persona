package convpins

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// ValidateSupervisorTarget validates that id may receive task_plan(supervisor=...) or agent_transfer work:
// an active space supervisor, a conversation-backed direction lead (never an outside reporting direction),
// or any active eligible non-main assistant conversation.
func ValidateSupervisorTarget(
	id string,
	isSpace, isLeader, hasDirection, directionLoaded, outside, eligibleSide bool,
	errUnavailable error,
) error {
	if isSpace {
		return nil
	}
	if isLeader {
		if !directionLoaded {
			return errUnavailable
		}
		if outside {
			return i18n.Err("assistant-conversations.reporting_direction_supervisor")
		}
		return nil
	}
	if hasDirection && outside {
		return i18n.Err("assistant-conversations.reporting_direction_supervisor")
	}
	if eligibleSide {
		return nil
	}
	return fmt.Errorf("%s is not an active supervisor or eligible assistant conversation (conversations_list or GET /api/v1/assistant/leaders lists them)", id)
}

// CanTransferTasks reports whether caller self may invoke agent_transfer (main, an active supervisor, or an eligible
// non-main assistant conversation handing off its own supervised task).
func CanTransferTasks(isMain, isLeader, eligibleSide bool) bool {
	return isMain || isLeader || eligibleSide
}

// TransferRefusalWho returns the actor clause explaining who may transfer a task currently supervised by cur.
func TransferRefusalWho(isMain, isLeader, eligibleSide bool) string {
	if !isMain && (isLeader || eligibleSide) {
		return "only that supervisor, the main conversation, or the owner can move it"
	}
	return "only the main conversation or the owner can move it"
}

// CanReportProgress reports whether caller self may report goal-level progress through leader_progress.
func CanReportProgress(ctx context.Context, self string, isLeader, eligibleSide func(context.Context, string) bool) bool {
	if strings.TrimSpace(self) == "" {
		return false
	}
	return isLeader(ctx, self) || eligibleSide(ctx, self)
}

// CanCreateConversationDirection reports whether id without an existing direction record may lazily materialize one
// for per-conversation notes or auto-review policy writes.
func CanCreateConversationDirection(id string, requireCurrent, isLeader, eligibleSide bool) bool {
	if strings.TrimSpace(id) == "" {
		return false
	}
	if requireCurrent {
		return isLeader
	}
	return isLeader || eligibleSide
}

// ShouldApplyConversationNotes reports whether conversation id should receive saved direction/conversation notes in
// its own role policy or in newly dispatched Agents. Legacy ended directions (ConversationOnly == false, not in
// assistant.leaders) do not apply notes even before directionsSync sets EndedAt.
func ShouldApplyConversationNotes(isLeader, hasRecord, conversationOnly, ended, outside, hasNotes bool) bool {
	if !hasNotes || outside || !hasRecord || ended {
		return false
	}
	return isLeader || conversationOnly
}

// DeleteProtectionKey returns the i18n key protecting conversation id from deletion, or "" when unprotected.
func DeleteProtectionKey(isMainOrBg, isDirectionLead, isPinned bool) string {
	switch {
	case isMainOrBg:
		return "assistant-conversation_delete.protected"
	case isDirectionLead:
		return "assistant-conversation_delete.lead_protected"
	case isPinned:
		return "assistant-conversation_delete.pinned_protected"
	default:
		return ""
	}
}

// ErrTransferUnauthorized is returned when an ineligible caller invokes agent_transfer.
var ErrTransferUnauthorized = errors.New("only the main conversation or an active assistant conversation supervising its task may transfer tasks")
