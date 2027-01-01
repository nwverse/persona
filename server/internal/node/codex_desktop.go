package node

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

const (
	codexDesktopUnavailableKey  = "codex-desktop.control_unavailable"
	codexDesktopQueuePausedKey  = "codex-desktop.queue_paused_after_interrupt"
	codexDesktopRecoverableKey  = "codex-desktop.recoverable_resume_or_continue"
	codexDesktopContinueOnlyKey = "codex-desktop.recoverable_continue_only"
)

func readCodexOriginIn(path string, pass *codexRound) codexdesktop.Origin {
	return codexdesktop.ReadOrigin(path, pass.rolloutFacts().files().stat)
}

// codexThreadOriginIn is where src's thread came from: its rollout's first line, or, once the App moved the rollout into
// its database and deleted it, the database row (appdb.Thread.origin, #8191). Without either it says nothing.
func codexThreadOriginIn(src codexdaemon.Source, pass *codexRound) codexdesktop.Origin {
	if t, ok := codexAppThreadOfIn(src, pass.rolloutFacts()); ok {
		return codexdesktop.AppRowOrigin(t)
	}
	return readCodexOriginIn(src.Path(), pass)
}

// codexAppOriginIn reports whether src is a user-facing Codex App thread (not exec, subagent, or guardian review).
func codexAppOriginIn(src codexdaemon.Source, pass *codexRound) bool {
	return codexThreadOriginIn(src, pass).OfApp()
}

// desktopOriginThread: use the usual desktop safeguards for a desktop origin or an ambiguous stamp
// corroborated by the same home's sidebar.
func desktopOriginThread(o codexdesktop.Origin, src codexdaemon.Source, pass *codexRound) bool {
	return o.Desktop() || o.SharedStamp() && pass.appState(src.Home()).Listed(src.Thread())
}

// Chat supplies the same list-round observations to the App driver and remote routing.
func (pass *codexRound) Chat(src codexdaemon.Source) bool {
	if src.Path() == "" {
		row, ok := codexAppThreadOfIn(src, pass.rolloutFacts())
		return codexdesktop.ChatFromDatabase(row, ok)
	}
	o := readCodexOriginIn(src.Path(), pass)
	db, ok := pass.rolloutFacts().appThreads(src.Home())[src.Thread()]
	return o.Chat(pass.appState(src.Home()).Listed(src.Thread()), db, ok)
}

// answerCodexDesktop answers a question of a chat of the App. A desktop transport receipt can mean only that the App
// queued the input: the reply to this exact question appearing in its own transcript confirms delivery.
func (n *Node) answerCodexDesktop(ctx context.Context, session string, card *codexCard, r proto.Resolution, canWait, allowNative bool) error {
	msg, err := codexReplyText(card, r)
	if err != nil {
		return err
	}
	src := *card.desktop
	row, known := n.codexPool.LastRow(session)
	if !known || !n.nativeQuestionVisible(row, n.ownPersonaOf) || row.IsSubagent || row.ParentThreadID != "" || row.Capabilities == nil || !row.Capabilities.AnswerQuestions {
		return sessionexec.Refusal("codex_read_only", "This session cannot answer native questions.", nil)
	}
	c, owner, ownerErr := n.codexPool.Owner(session)
	if c != nil && owner.Parent() != "" {
		return sessionexec.Refusal("codex_read_only", "This question has no unambiguous writable owner.", nil)
	}
	wait := func(message, reason string, otherwise error) error {
		if canWait {
			return codexask.AnswerWaiting(message, reason)
		}
		return otherwise
	}
	if n.desktopQuestionUnavailable(session) {
		return wait("The question source is temporarily unavailable.", "transcript_unavailable",
			sessionexec.Refusal("codex_read_only", "This question has no unambiguous writable owner.", nil))
	}
	if n.codexBlocked(session) || ownerErr != nil && !errors.Is(ownerErr, codexdaemon.ErrNoOwner) {
		return wait("The question has no unambiguous writable owner right now.", "protocol_unavailable",
			sessionexec.Refusal("codex_read_only", "This question has no unambiguous writable owner.", nil))
	}
	if c == nil && (!(*codexRound)(nil).Chat(src) || !codexdesktop.CodexDesktopAvailable(src.Home())) {
		return wait("The Codex App is unavailable.", "protocol_unavailable", codexdesktop.CodexDesktopUnavailable(ctx))
	}
	path := src.Path()
	if path == "" {
		path = n.codexAppHistoryFile(src)
	}
	tail := n.cx.tail(session, path)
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
	ctx = sessionexec.WithSendTrace(ctx, fmt.Sprintf("%s-%d", card.ix.ID, card.ix.CreatedAt.UnixNano()))
	err = n.codexPool.SubmitAnswer(ctx, session, src, msg, canWait, allowNative, func() error {
		cards := n.codexCardsNow(ctx, session)
		i := slices.IndexFunc(cards, func(c codexCard) bool {
			return c.ix.ID == card.ix.ID && c.ix.CreatedAt.Equal(card.ix.CreatedAt)
		})
		if i < 0 {
			return sessionexec.Refusal(screen.PromptChanged, "Codex is no longer waiting for this answer.", nil)
		}
		if cards[i].ix.QuestionSourceUnavailable || n.codexPool.Blocked(session) {
			return codexask.AnswerWaiting("The writer changed.", "protocol_unavailable")
		}
		return nil
	})
	if err != nil && !sessionexec.MaybeDelivered(err) {
		return err
	}

	// This stays bounded even for older managers that give the node no deadline.
	confirm, cancel := context.WithTimeout(ctx, codexConfirm)
	defer cancel()
	tick := time.NewTicker(codexPoll)
	defer tick.Stop()
	for {
		// Chats migrated out of the rollout are observed through the projected history.
		if src.Path() == "" {
			_ = n.refreshCodexAppHistory(session)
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

func (n *Node) Queued(src codexdesktop.Source, clientID string) {
	n.noteCodexQueued(n.codexPool.SessionIDFor(src.Home(), src.Thread()), src.Home(), src.Thread(), clientID, codexqueue.SourceSQLite)
}

// Undelivered replaces the receipt the sender was given: an accepted send's own result never changes.
func (n *Node) Undelivered(src codexdesktop.Source, clientID string, err, answer error) {
	id := n.codexPool.PublicID(src.Home(), src.Thread())
	n.logf("codex app %s: held message %s delivery failed: %v", id, clientID, err)
	if clientID == "" {
		return
	}
	n.execution().Deliveries().Replace(clientID, answer)
	if _, ok := n.echoes.Record(id, clientID); ok && !sessionexec.MaybeDelivered(err) {
		n.echoes.Forget(id, clientID)
	}
}
