package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/guestworkspace"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const larkxDMDraftMax = 3000

// larkxDMReplyCall is the guest's only tool. It reviews before any transport call. In shadow mode nothing is sent;
// all_confirm and a sensitive auto draft raise an owner decision instead. The tool is idempotent per request state.
func (s *Service) larkxDMReplyCall(ctx context.Context, key, session string, name string, args json.RawMessage) proto.ToolResult {
	if name != larkxDMReplyTool {
		return proto.TextResult("unknown tool "+name, true)
	}
	var in struct {
		RequestID string `json:"request_id"`
		Text      string `json:"text"`
	}
	if json.Unmarshal(args, &in) != nil {
		return proto.TextResult("invalid reply arguments", true)
	}
	text := strings.TrimSpace(in.Text)
	if text == "" || utf8.RuneCountInString(text) > larkxDMDraftMax {
		return proto.TextResult("text is required and must be at most 3000 characters", true)
	}
	b := s.larkxDMBook()
	b.mu.Lock()
	if err := b.load(ctx, s); err != nil {
		b.mu.Unlock()
		return proto.TextResult("reply unavailable", true)
	}
	rec := b.records[key]
	if rec == nil || !s.larkxDMKnownSession(ctx, rec, session) {
		b.mu.Unlock()
		return proto.TextResult("no waiting private-chat request", true)
	}
	if rec.State == larkxDMStateSent {
		b.mu.Unlock()
		return proto.TextResult("already sent; end the turn", false)
	}
	if rec.State != larkxDMStateAsked {
		b.mu.Unlock()
		return proto.TextResult("this request is not accepting a reply", true)
	}
	if !rec.ExpiresAt.IsZero() && time.Now().After(rec.ExpiresAt) {
		rec.State = larkxDMStateExpired
		_ = b.save(ctx, s)
		b.mu.Unlock()
		return proto.TextResult("the request expired; do not send", true)
	}
	if in.RequestID == "" || in.RequestID != rec.RequestID {
		b.mu.Unlock()
		return proto.TextResult("request_id does not match the current visitor request; do not answer an older request", true)
	}
	if rec.Answering || rec.WorkspaceReading {
		b.mu.Unlock()
		return proto.TextResult("this answer is already being delivered; end the turn", true)
	}
	rec.Answering = true
	mode, requestID, chatID, senderID := rec.Mode, rec.RequestID, rec.ChatID, rec.SenderID
	question, reviewPolicy, reviewError := rec.Question, rec.Review, rec.OnReviewError
	binding := rec.workspaceBinding()
	workspace := binding.Revision != ""
	workspaceAuto := workspace && mode == "auto"
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		if current := b.records[key]; current != nil {
			current.Answering = false
		}
		b.mu.Unlock()
	}()

	review := reviewLarkxDMRules(text)
	if questionReview := reviewLarkxDMRules(question); questionReview.Action == "confirm" && review.Action == "allow" {
		review = larkxDMReview{Action: "confirm", Reason: "sensitive_question_" + questionReview.Reason}
	}
	if workspace && !s.larkxWorkspaceCheck(ctx, binding) {
		s.finishLarkxDMRecord(ctx, key, larkxDMStateDeclined, "workspace_review_blocked")
		return proto.TextResult("workspace answer could not pass review", true)
	}
	if workspace && (guestworkspace.Restricted(text) || review.Action != "allow") {
		review = larkxDMReview{Action: "block", Reason: "workspace_review_blocked"}
	}
	if review.Action == "allow" && (workspace || (mode == "auto" && reviewPolicy == "model_and_rules")) {
		modelReview, err := s.reviewLarkxDMWithModel(ctx, question, text)
		if err != nil {
			if workspaceAuto {
				review = larkxDMReview{Action: "confirm", Reason: "review_unavailable"}
			} else if workspace || reviewError == "block" {
				review = larkxDMReview{Action: "block", Reason: "review_unavailable"}
			} else {
				review = larkxDMReview{Action: "confirm", Reason: "review_unavailable"}
			}
		} else if modelReview.Action != "allow" {
			review = modelReview
		}
	}
	if workspace && (!s.larkxWorkspaceCheck(ctx, binding) || review.Action == "block" && !workspaceAuto) {
		s.finishLarkxDMRecord(ctx, key, larkxDMStateDeclined, "workspace_review_blocked")
		return proto.TextResult("workspace answer could not pass review", true)
	}
	if workspaceAuto && review.Action == "block" {
		fallback := i18n.T(s.lang(ctx), "assistant-feishu.larkx_dm_research_review_fallback")
		return s.holdLarkxDMDraft(ctx, key, "", fallback, "workspace_review_blocked")
	}
	if mode == "shadow" {
		s.larkxDMAudit(ctx, "shadow_draft", review.Reason, assistantwire.LarkxDMGuestTurn{RequestID: assistantwire.LarkxDMRequestID(requestID), ChatID: assistantwire.LarkxDMRequestChatID(chatID), SenderID: assistantwire.LarkxDMSenderID(senderID)}, session)
		s.finishLarkxDMRecord(ctx, key, larkxDMStateSent, "shadow")
		return proto.TextResult("shadow mode: the draft was recorded for the owner and nothing was sent; end the turn", false)
	}
	if mode == "all_confirm" || review.Action == "confirm" {
		return s.holdLarkxDMDraft(ctx, key, question, text, review.Reason)
	}
	if review.Action == "block" {
		s.finishLarkxDMRecord(ctx, key, larkxDMStateDeclined, review.Reason)
		return proto.TextResult("this answer may not be sent; give a brief refusal instead", true)
	}
	if err := s.sendLarkxDMAnswer(ctx, chatID, requestID, text, binding, workspaceAuto); err != nil {
		return proto.TextResult("the answer could not be delivered; do not retry blindly", true)
	}
	s.finishLarkxDMRecord(ctx, key, larkxDMStateSent, review.Reason)
	s.larkxDMAudit(ctx, "sent", review.Reason, assistantwire.LarkxDMGuestTurn{RequestID: assistantwire.LarkxDMRequestID(requestID), ChatID: assistantwire.LarkxDMRequestChatID(chatID), SenderID: assistantwire.LarkxDMSenderID(senderID)}, session)
	return proto.TextResult("sent; end the turn now", false)
}

func (s *Service) larkxDMKnownSession(ctx context.Context, rec *larkxDMRecord, session string) bool {
	if session == rec.SessionID {
		return true
	}
	b := &s.guests
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestsLocked(ctx); err != nil {
		return false
	}
	g := b.m[rec.SessionID]
	return g != nil && g.Kind == guestKindLarkxDM && g.LarkxDM == rec.Key &&
		(g.RuntimeSession == session || session == rec.SessionID)
}

func (s *Service) sendLarkxDMAnswer(ctx context.Context, chatID, requestID, text string, binding assistantwire.LarkxWorkspaceBinding, automatic bool) error {
	if binding.Revision != "" {
		action := "send"
		if automatic {
			action = "auto_send"
		}
		return s.appCall(ctx, AppPlugins, guestworkspace.Method, assistantwire.LarkxWorkspaceRequest{
			LarkxWorkspaceBinding: binding, Action: action, Text: text,
		}, nil)
	}
	return s.appCall(ctx, AppChannels, ChannelsSend, map[string]any{
		"channel": "larkx", "ref": "larkxdm:" + requestID, "text": text, "kind": "answer", "reply_to": requestID,
	}, nil)
}

func (s *Service) finishLarkxDMRecord(ctx context.Context, key, state, reason string) {
	b := s.larkxDMBook()
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx, s); err != nil {
		return
	}
	rec := b.records[key]
	if rec == nil {
		return
	}
	draft := rec.Draft
	rec.State, rec.Reason, rec.Draft, rec.Question, rec.DecisionID = state, reason, "", "", ""
	rec.DraftHash = larkxDMHash(draft)
	_ = b.save(ctx, s)
}

func (s *Service) holdLarkxDMDraft(ctx context.Context, key, question, draft, reason string) proto.ToolResult {
	b := s.larkxDMBook()
	b.mu.Lock()
	if err := b.load(ctx, s); err != nil {
		b.mu.Unlock()
		return proto.TextResult("the draft could not be held", true)
	}
	rec := b.records[key]
	if rec == nil {
		b.mu.Unlock()
		return proto.TextResult("no request", true)
	}
	rec.State = larkxDMStateReview
	rec.Draft, rec.Reason = draft, reason
	rec.DraftHash = larkxDMHash(draft)
	rec.ExpiresAt = time.Now().Add(larkxDMDecisionTimeout)
	if err := b.save(ctx, s); err != nil {
		b.mu.Unlock()
		return proto.TextResult("the draft could not be saved for approval", true)
	}
	requestID, session := rec.RequestID, rec.SessionID
	b.mu.Unlock()

	reversible := true
	allowDefault := false
	lang := s.lang(ctx)
	sendLabel := i18n.T(lang, "assistant-feishu.larkx_dm_decision_send")
	dropLabel := i18n.T(lang, "assistant-feishu.larkx_dm_decision_drop")
	decision, _, err := s.raiseOutsideDecision(ctx, larkxDMDMCaller(), assistantwire.OutsideDecisionRequest{
		Ref: "larkx_dm:" + requestID, Title: i18n.T(lang, "assistant-feishu.larkx_dm_decision_title"),
		Background: i18n.T(lang, "assistant-feishu.larkx_dm_decision_background", i18n.Args{
			"question": clipRunesTo(question, 500), "draft": draft}),
		WhyOwner: i18n.T(lang, "assistant-feishu.larkx_dm_decision_why"),
		Options: []assistantwire.OutsideDecisionOption{{ID: "send", Label: sendLabel, LeadsTo: i18n.T(lang, "assistant-feishu.larkx_dm_decision_send_leads")},
			{ID: "drop", Label: dropLabel, LeadsTo: i18n.T(lang, "assistant-feishu.larkx_dm_decision_drop_leads")}},
		Recommend: "drop", CostOfWaiting: i18n.T(lang, "assistant-feishu.larkx_dm_decision_wait"),
		Reversible: &reversible, AllowDefault: &allowDefault,
	})
	if err != nil {
		s.logf("larkx dm: raise owner decision: %v", err)
		return proto.TextResult("the owner approval card could not be created; nothing was sent", true)
	}
	b.mu.Lock()
	rec = b.records[key]
	if rec != nil {
		rec.DecisionID = decision.ID
		_ = b.save(ctx, s)
	}
	b.mu.Unlock()
	s.larkxDMAudit(ctx, "review_held", reason, assistantwire.LarkxDMGuestTurn{RequestID: assistantwire.LarkxDMRequestID(requestID)}, session)
	return proto.TextResult("held for the owner's confirmation; do not claim it was sent and end the turn", false)
}

func larkxDMDMCaller() *outsideCaller {
	return &outsideCaller{key: "larkx:dm_guest", kind: assistantwire.OutsideDecisionSourceKindApp}
}

// larkxDMDecisionDecided sends only the stored draft after the exact send option. Any other answer drops it.
func (s *Service) larkxDMDecisionDecided(ctx context.Context, ref, option string) {
	requestID := strings.TrimPrefix(ref, "larkx_dm:")
	if requestID == "" || requestID == ref {
		return
	}
	b := s.larkxDMBook()
	b.mu.Lock()
	if err := b.load(ctx, s); err != nil {
		b.mu.Unlock()
		return
	}
	var found *larkxDMRecord
	for _, rec := range b.records {
		if rec.RequestID == requestID {
			found = rec
			break
		}
	}
	if found == nil || found.State != larkxDMStateReview || time.Now().After(found.ExpiresAt) {
		b.mu.Unlock()
		return
	}
	draft, chatID := found.Draft, found.ChatID
	binding := found.workspaceBinding()
	if option != "send" && option != i18n.T(s.lang(ctx), "assistant-feishu.larkx_dm_decision_send") {
		found.State, found.Draft, found.Question = larkxDMStateDeclined, "", ""
		_ = b.save(ctx, s)
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()
	if err := s.sendLarkxDMAnswer(ctx, chatID, requestID, draft, binding, false); err != nil {
		return // keep the draft and decision state for an explicit retry, never resend blindly
	}
	b.mu.Lock()
	found.State, found.Draft, found.Question = larkxDMStateSent, "", ""
	found.DraftHash = larkxDMHash(draft)
	_ = b.save(ctx, s)
	b.mu.Unlock()
}
