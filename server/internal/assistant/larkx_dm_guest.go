package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	larkxDMReplyTool       = "larkx_guest_reply"
	larkxDMSessionsKey     = "assistant.larkx_dm_sessions"
	larkxDMStateAsked      = "asked"
	larkxDMStateReview     = "review"
	larkxDMStateSent       = "sent"
	larkxDMStateDeclined   = "declined"
	larkxDMStateExpired    = "expired"
	larkxDMSessionKeep     = 7 * 24 * time.Hour
	larkxDMDecisionTimeout = 24 * time.Hour
)

// larkxDMRecord is one sender+chat conversation. Draft and question are stored only for a pending owner decision;
// terminal records keep metadata and hashes, not the message body.
type larkxDMRecord struct {
	Key           string    `json:"key"`
	ChatID        string    `json:"chat_id"`
	SenderID      string    `json:"sender_id"`
	MachineID     string    `json:"machine_id"`
	SessionID     string    `json:"session_id"`
	RequestID     string    `json:"request_id"`
	State         string    `json:"state"`
	Started       bool      `json:"started,omitempty"`
	Answering     bool      `json:"-"`
	Mode          string    `json:"mode"`
	Review        string    `json:"review,omitempty"`
	OnReviewError string    `json:"on_review_error,omitempty"`
	Revision      string    `json:"revision,omitempty"`
	DecisionID    string    `json:"decision_id,omitempty"`
	Question      string    `json:"question,omitempty"`
	Draft         string    `json:"draft,omitempty"`
	DraftHash     string    `json:"draft_hash,omitempty"`
	Reason        string    `json:"reason,omitempty"`
	At            time.Time `json:"at"`
	ExpiresAt     time.Time `json:"expires_at,omitempty"`
}

type larkxDMBook struct {
	mu      sync.Mutex
	loaded  bool
	records map[string]*larkxDMRecord
}

func (s *Service) larkxDMBook() *larkxDMBook {
	// The book is attached lazily through the service field added next to guests.
	return &s.larkxDM
}

func (b *larkxDMBook) load(ctx context.Context, s *Service) error {
	if b.loaded {
		return nil
	}
	if s.store() == nil {
		return errors.New("larkx dm sessions require the manager store")
	}
	var raw map[string]*larkxDMRecord
	if _, err := s.store().Setting(ctx, larkxDMSessionsKey, &raw); err != nil {
		return err
	}
	if raw == nil {
		raw = map[string]*larkxDMRecord{}
	}
	b.records, b.loaded = raw, true
	return nil
}

func (b *larkxDMBook) save(ctx context.Context, s *Service) error {
	if s.store() == nil {
		return errors.New("larkx dm sessions require the manager store")
	}
	cutoff := time.Now().Add(-larkxDMSessionKeep)
	for key, rec := range b.records {
		if rec != nil && !rec.At.IsZero() && rec.At.Before(cutoff) {
			delete(b.records, key)
		}
	}
	return s.store().PutSetting(context.WithoutCancel(ctx), larkxDMSessionsKey, b.records)
}

func larkxDMKey(sender, chat string) string { return sender + "/" + chat }

func larkxDMDefaultIdleHoursForAssistant() int { return 24 }

func larkxDMHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:16])
}

// larkxDMReplyTools is the complete tool list for this guest kind. It is not a connector write tool and can never be
// offered to an ordinary conversation.
func (s *Service) larkxDMReplyTools() []proto.Tool {
	return []proto.Tool{{Name: larkxDMReplyTool, Description: "Send the one final answer to the waiting private-chat visitor. Pass the current request_id from the visitor request exactly. The hub reviews the answer before delivery.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"request_id":{"type":"string"},"text":{"type":"string"}},"required":["request_id","text"]}`)}}
}

// StartLarkxDMGuest accepts one manager-admitted request. It starts or resumes only the visitor's own session and
// returns after the message is queued; the reply tool performs delivery later.
func (s *Service) StartLarkxDMGuest(ctx context.Context, turn assistantwire.LarkxDMGuestTurn) error {
	requestID, chatID, senderID := string(turn.RequestID), string(turn.ChatID), string(turn.SenderID)
	key := larkxDMKey(senderID, chatID)
	b := s.larkxDMBook()
	b.mu.Lock()
	if err := b.load(ctx, s); err != nil {
		b.mu.Unlock()
		return err
	}
	rec := b.records[key]
	if rec != nil && rec.RequestID == requestID && rec.Started && (rec.State == larkxDMStateAsked || rec.State == larkxDMStateSent) {
		b.mu.Unlock()
		return nil // repeated receipt after acceptance
	}
	if rec != nil && rec.State == larkxDMStateAsked && requestID != rec.RequestID && time.Since(rec.At) < 10*time.Minute {
		b.mu.Unlock()
		return &rpc.Error{Code: assistantwire.CodeGuestBusy, Message: "the previous question is still being answered"}
	}
	if rec != nil && rec.State == larkxDMStateReview && time.Now().Before(rec.ExpiresAt) {
		b.mu.Unlock()
		return &rpc.Error{Code: assistantwire.CodeGuestBusy, Message: "the previous answer is waiting for the owner"}
	}
	machine := s.settings(ctx).MachineID
	idleHours := turn.IdleHours
	if idleHours <= 0 {
		idleHours = larkxDMDefaultIdleHoursForAssistant()
	}
	if rec == nil || rec.SessionID == "" || time.Since(rec.At) > time.Duration(idleHours)*time.Hour {
		id := newGuestSessionID()
		rec = &larkxDMRecord{Key: key, ChatID: chatID, SenderID: senderID, SessionID: id}
		b.records[key] = rec
	}
	isNew := rec.SessionID == "" || rec.MachineID == ""
	rec.RequestID, rec.State, rec.Mode = requestID, larkxDMStateAsked, turn.Mode
	rec.Started = false
	rec.Review, rec.OnReviewError = turn.Review, turn.OnReviewError
	rec.At, rec.ExpiresAt = time.Now().UTC(), turn.ExpiresAt
	rec.Question, rec.Draft, rec.DecisionID, rec.DraftHash, rec.Reason = turn.Question, "", "", "", ""
	if err := b.save(ctx, s); err != nil {
		b.mu.Unlock()
		return err
	}
	session := rec.SessionID
	rec.MachineID = machine
	b.mu.Unlock()

	ref, err := s.loadLarkxDMReference(ctx, turn)
	if err != nil {
		s.larkxDMAudit(ctx, "context_refused", "selected_source_unavailable", turn, session)
		return err
	}
	prompt := prompts.RenderLarkxDMGuestTurn(prompts.LarkxDMGuestTurn{Owner: s.owner(ctx), Language: answerLanguage(s.hello(ctx).Locale),
		Max: turn.MaxAnswer, Sender: "visitor", RequestID: requestID, Question: turn.Question,
		Projects: ref.Projects, Memories: ref.Memories, Published: ref.Published, OwnerNote: turn.OwnerNote})
	if isNew || rec.SessionID == "" {
		err = s.startLarkxDMSession(ctx, machine, session, key, prompt)
	} else {
		err = s.sendOnce(ctx, machine, map[string]any{"session_id": session, "text": prompt,
			"client_msg_id": "larkxdm:" + requestID})
	}
	if err != nil {
		b.mu.Lock()
		rec.State, rec.Reason = "failed", "start_or_send_failed"
		rec.MachineID = ""
		_ = b.save(ctx, s)
		b.mu.Unlock()
		return err
	}
	b.mu.Lock()
	if current := b.records[key]; current != nil && current.RequestID == requestID {
		current.Started = true
		_ = b.save(ctx, s)
	}
	b.mu.Unlock()
	s.larkxDMAudit(ctx, "triggered", "", turn, session)
	return nil
}

func (s *Service) startLarkxDMSession(ctx context.Context, machine, id, key, prompt string) error {
	if err := s.guestSetLarkxDM(ctx, machine, id, key); err != nil {
		return err
	}
	sess, err := s.Start(ctx, StartParams{Text: prompt, MachineID: machine, GuestTools: []string{larkxDMReplyTool},
		GuestLarkxDM: key, NewSessionID: id, Origin: OriginChannel, OriginRef: "larkx"})
	if err != nil {
		_ = s.guestDrop(context.WithoutCancel(ctx), id)
		return err
	}
	if sess.SessionID != id {
		return fmt.Errorf("guest session id changed")
	}
	return nil
}

func (s *Service) larkxDMAudit(ctx context.Context, action, reason string, turn assistantwire.LarkxDMGuestTurn, session string) {
	// The manager owns plugin_audit; the assistant reports metadata through the existing extension event seam.
	raw, _ := json.Marshal(assistantwire.LarkxDMGuestAudit{Action: action, Reason: reason, ChatID: turn.ChatID,
		SenderID: turn.SenderID, Request: turn.RequestID, Session: session})
	if local, ok := s.hub.(interface{ TellLocal(string, json.RawMessage) }); ok {
		local.TellLocal("channels.larkx_guest_audit", raw)
	}
}
