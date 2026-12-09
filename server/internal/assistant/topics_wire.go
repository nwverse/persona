package assistant

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The conversation topics' side of the root package: what they read of the settings and the conversations' spaces,
// and which errors of a history read say the history is not ready yet.

// conversationTopicLauncher is the launcher the settings name, which a conversation with no engine of its own is
// adopted under.
func (s *Service) conversationTopicLauncher(ctx context.Context) string {
	return s.settings(ctx).Launcher
}

// conversationTopicNoteSpace notes the space machine's conversation id runs in: an assistant conversation's run space,
// from its row as its machine lists it (listed), or the main conversation's. False when it is neither, and nothing
// was noted.
func (s *Service) conversationTopicNoteSpace(ctx context.Context, machine, id string, row proto.Session, listed bool) bool {
	if listed && !row.LogicalPlaceholder && s.isAssistantRow(row) {
		s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: machine, SessionID: id, Space: runSpace(row)}})
		return true
	}
	cfg := s.settings(ctx)
	if id == cfg.Main && machine == cfg.mainRouteMachine() {
		s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: machine, SessionID: id, Space: ""}})
		return true
	}
	return false
}

func isConversationTopicHistoryNotReady(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if isLogicalRefusal(err, "missing_generation") ||
		errors.Is(err, errHistoryGenerationUnavailable) ||
		errors.Is(err, db.ErrConversationHistoryChanged) ||
		errors.Is(err, db.ErrConversationSwitchBusy) {
		return true
	}
	var callErr *rpc.Error
	if errors.As(err, &callErr) {
		if callErr.Code == "missing_generation" {
			return true
		}
		if callErr.Message == i18n.T(i18n.From(ctx), "assistant-conversation_segments.missing_generation") {
			return true
		}
	}
	return false
}
