package conversationhistory

import (
	"context"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	conversationsLimit     = 50
	conversationsLimitMost = 200
	messagesLimit          = 200
	messagesLimitMost      = 500
	// MessagesScanPages bounds the node pages (500 items each) one call reads before returning next_seq.
	MessagesScanPages = 8
)

func ExtensionConversations(ctx context.Context, p assistantwire.AssistantConversationsParams, own func(context.Context, bool) ([]proto.Session, string, error), options func(context.Context, bool) Options) (assistantwire.AssistantConversationsResult, error) {
	m := assistantwire.MethodAssistantConversations
	out := assistantwire.AssistantConversationsResult{Items: []assistantwire.AssistantConversation{}}
	since, err := ParseTimeParam(m, "since", p.Since, true)
	if err != nil {
		return out, err
	}
	until, err := ParseTimeParam(m, "until", p.Until, false)
	if err != nil {
		return out, err
	}
	if p.Limit < 0 || p.Limit > conversationsLimitMost || p.Offset < 0 {
		return out, invalidParams(m, fmt.Sprintf("limit is 0 to %d, offset nonnegative", conversationsLimitMost))
	}
	if p.Limit == 0 {
		p.Limit = conversationsLimit
	}
	list, main, err := own(ctx, p.IncludeArchived)
	if err != nil {
		return out, err
	}
	// Live inventory has offline caps; conversationhistory adds the history window and owns mapping and paging.
	return Run(ctx, options(ctx, p.IncludeArchived).Read(since, until, p.Limit, p.Offset, main), list), nil
}

func ExtensionMessages(ctx context.Context, p assistantwire.AssistantMessagesParams, store any, own func(context.Context, bool) ([]proto.Session, string, error), options func(context.Context, bool) Options, callError func(error) error) (assistantwire.AssistantMessagesResult, error) {
	m := assistantwire.MethodAssistantMessages
	out := assistantwire.AssistantMessagesResult{Messages: []assistantwire.AssistantMessage{}}
	if strings.TrimSpace(p.ID) == "" {
		return out, invalidParams(m, "id is required")
	}
	since, err := ParseTimeParam(m, "since", p.Since, false)
	if err != nil {
		return out, err
	}
	until, err := ParseTimeParam(m, "until", p.Until, false)
	if err != nil {
		return out, err
	}
	if p.Limit < 0 || p.Limit > messagesLimitMost || p.AfterSeq != nil && *p.AfterSeq < 0 {
		return out, invalidParams(m, fmt.Sprintf("limit is 0 to %d, after_seq nonnegative", messagesLimitMost))
	}
	if p.Limit == 0 {
		p.Limit = messagesLimit
	}
	list, _, err := own(ctx, true)
	if err != nil {
		return out, err
	}
	// Find covers live and history rows, old and archived conversations included, and the durable copy (#28304).
	opts := options(ctx, true)
	c, err := Find(ctx, opts, list, p.ID)
	if err != nil {
		return out, &rpc.Error{Code: assistantwire.CodeConversationNotFound, Message: m + ": no conversation " + p.ID + " in the assistant's own space"}
	}
	after := 0
	if p.AfterSeq != nil {
		after = *p.AfterSeq
	}
	out, err = opts.ReadMessages(ctx, store, *c, after, since, until, p.Limit, MessagesScanPages)
	if err != nil {
		return out, callError(err)
	}
	return out, nil
}
