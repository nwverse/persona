package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/inbox/kbchat"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/kb"
)

// inboxKBChats binds the knowledge-base chat reads to the current source desk. It holds no state of its own, so a
// Service built as a literal before module assembly works once inboxReady has initialized the desk.
func (s *Service) inboxKBChats() *kbchat.Chats {
	return kbchat.New(s.inbox.sources, kbChatHost{s})
}

// inboxKBChat is the knowledge base chat an item came from, and the path of its page (deeplink.KnowledgeEntry).
type inboxKBChat struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}

// itemKBChat converts the KB chat reference to the detail response's unchanged JSON shape.
func (s *Service) itemKBChat(ctx context.Context, it *record.InboxItem) *inboxKBChat {
	ref := s.inboxKBChats().ItemChat(ctx, it)
	if ref == nil {
		return nil
	}
	return &inboxKBChat{ID: ref.ID(), Path: ref.Path()}
}

type kbChatHost struct{ s *Service }

func (h kbChatHost) Ready(ctx context.Context) error { return h.s.inboxReady(ctx) }

func (h kbChatHost) Knowledge(ctx context.Context) (*kb.Engine, error) { return h.s.knowledge.Get(ctx) }

var _ kbchat.Host = kbChatHost{}
