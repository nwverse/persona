package codexdialog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// AnswerDesktop answers a question of a chat of the App. A desktop transport receipt can mean only that the App
// queued the input: the reply to this exact question appearing in its own transcript confirms delivery.
func (n Questions) AnswerDesktop(ctx context.Context, session string, card *Card, r proto.Resolution, canWait, allowNative bool) error {
	msg, err := ReplyText(card, r)
	if err != nil {
		return err
	}
	src := *card.Desktop
	row, known := n.Pool.LastRow(session)
	if !known || !n.Rows.Visibility()(row) || row.IsSubagent || row.ParentThreadID != "" || row.Capabilities == nil || !row.Capabilities.AnswerQuestions {
		return sessionexec.Refusal("codex_read_only", "This session cannot answer native questions.", nil)
	}
	c, owner, ownerErr := n.Pool.Owner(session)
	if c != nil && owner.Parent() != "" {
		return sessionexec.Refusal("codex_read_only", "This question has no unambiguous writable owner.", nil)
	}
	wait := func(message, reason string, otherwise error) error {
		if canWait {
			return codexask.AnswerWaiting(message, reason)
		}
		return otherwise
	}
	if n.DesktopUnavailable(session) {
		return wait("The question source is temporarily unavailable.", "transcript_unavailable",
			sessionexec.Refusal("codex_read_only", "This question has no unambiguous writable owner.", nil))
	}
	if n.Pool.Blocked(session) || ownerErr != nil && !errors.Is(ownerErr, codexdaemon.ErrNoOwner) {
		return wait("The question has no unambiguous writable owner right now.", "protocol_unavailable",
			sessionexec.Refusal("codex_read_only", "This question has no unambiguous writable owner.", nil))
	}
	if c == nil && (!n.Rows.Chat(src) || !codexdesktop.CodexDesktopAvailable(src.Home())) {
		return wait("The Codex App is unavailable.", "protocol_unavailable", codexdesktop.CodexDesktopUnavailable(ctx))
	}
	path := src.Path()
	if path == "" {
		path = n.Rows.HistoryFile(src)
	}
	tail := n.Book.tail(session, path)
	if tail == nil {
		return codexask.AnswerWaiting("The conversation record is unavailable.", "transcript_unavailable")
	}

	// The session typing lock serializes receipt watchers. The desktop reservation
	// is needed only through submission, so other sends can proceed while we wait.
	tail.mu.Lock()
	readable := tail.read()
	open := hasCodexQuestion(tail.asks.Open(), card)
	tail.asks.ExpectReply(msg)
	tail.mu.Unlock()
	defer func() {
		tail.mu.Lock()
		tail.asks.ExpectReply("")
		tail.mu.Unlock()
	}()
	if !readable {
		return codexask.AnswerWaiting("The conversation record is unavailable.", "transcript_unavailable")
	}
	if !open {
		return sessionexec.Refusal(screen.PromptChanged, "Codex is no longer waiting for this answer.", nil)
	}

	// All transport retries of this occurrence carry the same client message ID.
	ctx = sessionexec.WithSendTrace(ctx, fmt.Sprintf("%s-%d", card.Interaction.ID, card.Interaction.CreatedAt.UnixNano()))
	err = n.Pool.SubmitAnswer(ctx, session, src, msg, canWait, allowNative, func() error {
		cards := n.Open(ctx, session)
		i := slices.IndexFunc(cards, func(c Card) bool {
			return c.Interaction.ID == card.Interaction.ID && c.Interaction.CreatedAt.Equal(card.Interaction.CreatedAt)
		})
		if i < 0 {
			return sessionexec.Refusal(screen.PromptChanged, "Codex is no longer waiting for this answer.", nil)
		}
		if cards[i].Interaction.QuestionSourceUnavailable || n.Pool.Blocked(session) {
			return codexask.AnswerWaiting("The writer changed.", "protocol_unavailable")
		}
		return nil
	})
	if err != nil && !sessionexec.MaybeDelivered(err) {
		return err
	}

	// This stays bounded even for older managers that give the node no deadline.
	confirm, cancel := context.WithTimeout(ctx, Confirm)
	defer cancel()
	tick := time.NewTicker(Poll)
	defer tick.Stop()
	for {
		// Chats migrated out of the rollout are observed through the projected history.
		if src.Path() == "" {
			_ = n.Rows.RefreshHistory(session)
		}
		tail.mu.Lock()
		read := tail.read()
		seen := tail.asks.ReplySeen()
		stillOpen := hasCodexQuestion(tail.asks.Open(), card)
		tail.mu.Unlock()
		if read && seen {
			return nil
		}
		if read && !stillOpen {
			return sessionexec.Refusal(proto.CodexAnswerGone, "This question closed without the selected answer.", nil)
		}
		select {
		case <-confirm.Done():
			return sessionexec.Uncertain(errors.New("Codex did not confirm the selected answer in this conversation."))
		case <-tick.C:
		}
	}
}
