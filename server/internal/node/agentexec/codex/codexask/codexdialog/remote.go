package codexdialog

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// codexReplyRemote answers async questions of a joined thread: the same reply envelope as typed into its box
// (codexReply), sent as a message through the app-server — the TUI's box and anything drafted in it stay as they are.
func (n Questions) codexReplyRemote(ctx context.Context, session string, card *Card, r proto.Resolution) error {
	var replies []transcript.CodexReply
	for _, q := range card.Ask.Questions {
		if a := strings.TrimSpace(r.Answers[q.Question]); a != "" {
			replies = append(replies, transcript.CodexReply{QuestionItemID: transcript.QuestionItemID(card.Ask.CallID, q.Index), Question: q.Question, Answer: a})
		}
	}
	if len(replies) == 0 {
		return errors.New("没有回答任何一道题")
	}
	if err := n.Pool.Send(ctx, session, transcript.CodexReplyMessage(replies), nil); err != nil {
		return err
	}
	return n.codexTaken(ctx, session, card, nil)
}
