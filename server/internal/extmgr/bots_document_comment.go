package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
)

const documentCommentMaxAge = 10 * time.Minute

func (h *Manager) queueDocumentComment(api botport.Client, appID, eventID string, at time.Time, ev botcard.DocumentCommentEvent) {
	meta := ev.NoticeMeta
	if appID == "" || eventID == "" || at.IsZero() || !ev.IsMentioned || meta.FileType != "docx" ||
		!documentCommentID(meta.FileToken) || !documentCommentID(ev.CommentID) ||
		meta.NoticeType != "add_comment" && meta.NoticeType != "add_reply" ||
		(ev.ReplyID != "" || meta.NoticeType == "add_reply") && !documentCommentID(ev.ReplyID) {
		return
	}
	b := &h.bots
	b.mu.Lock()
	now := b.clock()
	allowed := b.acceptBotEventLocked(api, appID) && b.set.Owner != nil &&
		meta.FromUserID.OpenID != "" && b.set.Owner.OpenID == meta.FromUserID.OpenID &&
		meta.ToUserID.OpenID != "" && meta.ToUserID.OpenID != meta.FromUserID.OpenID &&
		(b.info.OpenID == "" || b.info.OpenID == meta.ToUserID.OpenID) &&
		now.Sub(at) <= documentCommentMaxAge && at.Sub(now) <= time.Minute &&
		b.claimBotEventLocked(botcard.EventDocumentComment+":"+eventID)
	b.mu.Unlock()
	if allowed {
		go h.handleDocumentComment(api, appID, ev)
	}
}

// documentCommentID accepts the opaque, path-safe identifiers used by Drive.
func documentCommentID(id string) bool {
	return len(id) > 0 && len(id) <= 128 && strings.IndexFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}) == -1
}

func (h *Manager) handleDocumentComment(api botport.Client, appID string, ev botcard.DocumentCommentEvent) {
	meta := ev.NoticeMeta
	sender, recipient := meta.FromUserID.OpenID, meta.ToUserID.OpenID
	if botID := h.botOpenID(api); botID == "" || botID != recipient {
		return
	}
	target := botcard.DocumentCommentTarget{FileToken: meta.FileToken, CommentID: ev.CommentID}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	comment, err := api.ReadDocumentComment(ctx, target, ev.ReplyID)
	if err != nil {
		h.logf("bots: could not read the triggering document comment")
		return
	}
	if comment.Author != sender || strings.TrimSpace(comment.Text) == "" {
		return
	}

	doc, err := api.ReadSharedDoc(ctx, "", "docx", larkmeetingwire.DocToken(target.FileToken))
	var question strings.Builder
	question.WriteString("Question in the Feishu document comment:\n")
	question.WriteString(clip(comment.Text, botGuestQuestionMax))
	if comment.Quote != "" {
		question.WriteString("\n\nSelected passage:\n")
		question.WriteString(clip(comment.Quote, 1200))
	}
	if err == nil && doc.Content != "" {
		question.WriteString("\n\nDocument excerpt:\n")
		question.WriteString(clip(doc.Content, 6000))
	}

	src, ok := h.reserveDocumentComment(api, appID, target, ev.ReplyID, sender)
	if !ok {
		return
	}
	turn := assistantwire.FeishuGuestTurn{
		ID: assistantwire.FeishuGuestID(src.ID), ChatID: assistantwire.FeishuChatID(src.ChatID),
		Conversation: src.Conv, Question: question.String(), ExpiresAt: src.At.Add(botGuestReplyFor),
	}
	if err := h.callAssistantWaiting(assistantwire.MethodFeishuGuest, turn, nil, time.Now().Add(inboundWait), 20*time.Second); err != nil {
		h.finishGuest(src.ID, "failed")
		h.logf("bots: could not hand the document comment to the assistant")
	}
}

// reserveDocumentComment binds delivery to one thread and persists the claim before starting the
// isolated turn. Replayed notifications for the same reply cannot start another turn after restart.
func (h *Manager) reserveDocumentComment(api botport.Client, appID string, target botcard.DocumentCommentTarget, replyID, sender string) (botGuestSource, bool) {
	b := &h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.acceptBotEventLocked(api, appID) || b.set.Owner == nil || b.set.Owner.OpenID != sender {
		return botGuestSource{}, false
	}
	now := b.clock().UTC()
	fingerprint := sha256.Sum256([]byte(target.FileToken))
	chat := "doc-comment:" + hex.EncodeToString(fingerprint[:16])
	if replyID == "" {
		replyID = target.CommentID
	}
	message := chat + ":" + target.CommentID + ":" + replyID
	kept := guestKept(b.set.GuestSources, now)
	if guestByMessage(kept, message) != nil || b.set.guestLimits(chat, sender, target.CommentID, now) != "" {
		return botGuestSource{}, false
	}
	src := botGuestSource{
		ID: "bg_" + handoffHex(8), ChatID: chat, MessageID: message, Conv: target.CommentID,
		Sender: sender, At: now, Document: &target,
	}
	return src, h.saveGuestSourceLocked(kept, src)
}
