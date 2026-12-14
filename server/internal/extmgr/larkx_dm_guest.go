package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/guestworkspace"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Private-DM visitors through larkx (issue #27451). The plugin reports identity; this policy, read from the saved
// extension configuration, decides whether the request may enter the assistant. Defaults are closed and empty.
const (
	larkxDMChannel          = "larkx"
	larkxDMGuestVersion     = 1
	larkxDMModeOff          = "off"
	larkxDMModeShadow       = "shadow"
	larkxDMModeConfirm      = "all_confirm"
	larkxDMModeAuto         = "auto"
	larkxDMDefaultHourly    = 8
	larkxDMDefaultDaily     = 30
	larkxDMQuestionMax      = 2000
	larkxDMAnswerMax        = 3000
	larkxDMDefaultIdleHours = 24
	larkxDMGuestBusy        = "guest_busy"
)

type larkxDMGuestConfig struct {
	Enabled          bool
	Mode             string
	Senders          map[string]bool
	Chats            map[string]bool
	Projects         []string
	Topics           []string
	Memory           []string
	MainSummaries    []string
	OwnerNote        string
	Review           string
	ReviewError      string
	Hourly           int
	Daily            int
	QuestionMax      int
	AnswerMax        int
	IdleHours        int
	WorkspaceEnabled bool
	WorkspaceGrants  []larkxWorkspaceGrant
	// WorkspaceBackend is "guest" for the standard native guest session or ""/"worker" for the extension worker.
	WorkspaceBackend string
	Revision         string
}

type larkxDMGuestDescriptor struct {
	Version   int    `json:"version"`
	SenderID  string `json:"sender_id"`
	ChatID    string `json:"chat_id"`
	Trigger   string `json:"trigger"`
	RequestID string `json:"request_id"`
}

// larkxDMGuestMessage is only the part of channel.Message this path accepts. Unknown fields are ignored here but
// rejected by larkxDMGuestSafe before forwarding; attachments, quotes and gathered owner context never cross it.
type larkxDMGuestMessage struct {
	ID       string                  `json:"id"`
	Text     string                  `json:"text"`
	ChatID   string                  `json:"chat_id"`
	ChatKind channel.ChatKind        `json:"chat_kind"`
	Owner    *bool                   `json:"owner"`
	Guest    *larkxDMGuestDescriptor `json:"guest"`
	Context  string                  `json:"context"`
	Quote    string                  `json:"quote"`
	Forward  string                  `json:"forward"`
	Thread   string                  `json:"thread"`
	Topic    string                  `json:"topic"`
	Images   []json.RawMessage       `json:"images"`
	Files    []json.RawMessage       `json:"files"`
}

func larkxDMConfig(raw json.RawMessage) larkxDMGuestConfig {
	var in struct {
		Enabled       bool     `json:"guest_dm_enabled"`
		Mode          string   `json:"guest_dm_mode"`
		Senders       []string `json:"guest_dm_allowed_senders"`
		Chats         []string `json:"guest_dm_allowed_chats"`
		Projects      []string `json:"guest_dm_project_summaries"`
		Topics        []string `json:"guest_dm_topic_summaries"`
		Memory        []string `json:"guest_dm_memory_files"`
		MainSummaries []string `json:"guest_dm_main_chat_summaries"`
		OwnerNote     string   `json:"guest_dm_owner_note"`
		Review        string   `json:"guest_dm_review"`
		ReviewError   string   `json:"guest_dm_on_review_error"`
		Hourly        int      `json:"guest_dm_per_sender_hourly"`
		Daily         int      `json:"guest_dm_per_sender_daily"`
		QuestionMax   int      `json:"guest_dm_question_max_chars"`
		AnswerMax     int      `json:"guest_dm_max_answer_chars"`
		IdleHours     int      `json:"guest_dm_conversation_idle_hours"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &in) != nil {
		return larkxDMConfig(nil)
	}
	c := larkxDMGuestConfig{Enabled: in.Enabled, Mode: in.Mode, Senders: map[string]bool{}, Chats: map[string]bool{},
		Projects: in.Projects, Topics: in.Topics, Memory: in.Memory, MainSummaries: in.MainSummaries,
		OwnerNote: in.OwnerNote, Review: in.Review, ReviewError: in.ReviewError, Hourly: in.Hourly, Daily: in.Daily,
		QuestionMax: in.QuestionMax, AnswerMax: in.AnswerMax, IdleHours: in.IdleHours}
	for _, id := range in.Senders {
		if id = strings.TrimSpace(id); id != "" {
			c.Senders[id] = true
		}
	}
	for _, id := range in.Chats {
		if id = strings.TrimSpace(id); id != "" {
			c.Chats[id] = true
		}
	}
	if c.Mode == "" {
		c.Mode = larkxDMModeOff
	}
	if c.Review == "" {
		c.Review = "model_and_rules"
	}
	if c.ReviewError == "" {
		c.ReviewError = "confirm"
	}
	if c.Hourly <= 0 {
		c.Hourly = larkxDMDefaultHourly
	}
	if c.Daily <= 0 {
		c.Daily = larkxDMDefaultDaily
	}
	if c.QuestionMax <= 0 {
		c.QuestionMax = larkxDMQuestionMax
	}
	if c.AnswerMax <= 0 {
		c.AnswerMax = larkxDMAnswerMax
	}
	if c.IdleHours <= 0 {
		c.IdleHours = larkxDMDefaultIdleHours
	}
	return c
}

// larkxDMAdmission returns a non-empty reason when the request must be ignored. It performs no model or file access.
func larkxDMAdmission(c larkxDMGuestConfig, m larkxDMGuestMessage) string {
	if !c.Enabled || c.Mode == "" || c.Mode == larkxDMModeOff {
		return "off"
	}
	if c.Mode != larkxDMModeShadow && c.Mode != larkxDMModeConfirm && c.Mode != larkxDMModeAuto {
		return "bad_mode"
	}
	if m.Guest == nil || m.Owner == nil || *m.Owner || m.ChatKind != channel.ChatKindDirect {
		return "not_guest_dm"
	}
	g := m.Guest
	if g.Version != larkxDMGuestVersion || g.Trigger != "agent" && g.Trigger != "mention" {
		return "bad_descriptor"
	}
	if m.ID == "" || g.RequestID != m.ID || g.ChatID != m.ChatID || m.ChatID == "" || g.SenderID == "" || g.SenderID == "me" {
		return "bad_identity"
	}
	if !c.Senders[g.SenderID] || len(c.Senders) == 0 {
		return "sender_not_allowed"
	}
	if len(c.Chats) > 0 && !c.Chats[m.ChatID] {
		return "chat_not_allowed"
	}
	if m.Context != "" || m.Quote != "" || m.Forward != "" || m.Thread != "" || m.Topic != "" ||
		len(m.Images) != 0 || len(m.Files) != 0 {
		return "unsupported_context"
	}
	question := strings.TrimSpace(m.Text)
	if question == "" || utf8.RuneCountInString(question) > c.QuestionMax {
		return "bad_question"
	}
	if c.ReviewError != "confirm" && c.ReviewError != "block" || c.Review != "rules" && c.Review != "model_and_rules" {
		return "bad_review_policy"
	}
	return ""
}

// larkxDMState is process-local abuse protection. Message IDs are retained for a day; a manager restart can forget
// them, while the assistant's own start/send idempotency still prevents most duplicate turns. Durable rate limits are
// deliberately not claimed in the PR evidence.
type larkxDMState struct {
	mu        sync.Mutex
	seen      map[string]time.Time
	hours     map[string][]time.Time
	days      map[string][]time.Time
	running   map[string]bool
	workspace map[context.Context]context.CancelFunc
}

func (s *larkxDMState) init() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]time.Time{}
	}
	if s.hours == nil {
		s.hours = map[string][]time.Time{}
	}
	if s.days == nil {
		s.days = map[string][]time.Time{}
	}
	if s.running == nil {
		s.running = map[string]bool{}
	}
}

// take reserves one request. It returns "" when reserved, or why not: duplicate (this id was already accepted),
// busy (another turn for this sender/chat is being handed over) or rate_limited.
func (s *larkxDMState) take(key, message string, now time.Time, hourly, daily int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, at := range s.seen {
		if now.Sub(at) > 24*time.Hour {
			delete(s.seen, id)
		}
	}
	if _, ok := s.seen[message]; ok {
		return "duplicate"
	}
	if s.running[key] {
		return "busy"
	}
	hour := s.hours[key]
	for len(hour) > 0 && now.Sub(hour[0]) >= time.Hour {
		hour = hour[1:]
	}
	day := s.days[key]
	for len(day) > 0 && now.Sub(day[0]) >= 24*time.Hour {
		day = day[1:]
	}
	if len(hour) >= hourly || len(day) >= daily {
		s.hours[key], s.days[key] = hour, day
		return "rate_limited"
	}
	s.seen[message] = now
	s.hours[key] = append(hour, now)
	s.days[key] = append(day, now)
	s.running[key] = true
	return ""
}

// release forgets a reservation the assistant did not accept, so the extension's retry of the same id is not
// refused as a duplicate and the failed attempt does not count against the visitor's limits.
func (s *larkxDMState) release(key, message string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen[message].Equal(at) {
		delete(s.seen, message)
	}
	s.hours[key] = dropTime(s.hours[key], at)
	s.days[key] = dropTime(s.days[key], at)
}

func dropTime(list []time.Time, at time.Time) []time.Time {
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Equal(at) {
			return append(list[:i:i], list[i+1:]...)
		}
	}
	return list
}

func (s *larkxDMState) done(key string) {
	s.mu.Lock()
	delete(s.running, key)
	s.mu.Unlock()
}

func (h *Manager) larkxDMConfig() larkxDMGuestConfig {
	if h.extensions == nil || h.extensions.reg == nil {
		return larkxDMConfig(nil)
	}
	p := h.extensions.reg.Snapshot(larkxDMChannel)
	if p == nil || p.Manifest == nil || !p.Record.Enabled {
		return larkxDMConfig(nil)
	}
	raw, revision := h.extensions.reg.ConfigSnapshot(p)
	cfg := larkxDMConfig(p.Schema.Effective(raw))
	cfg.Revision = revision
	return cfg
}

// receiveLarkxDM handles a plugin channel.receive only after the manager's own policy admits it. It never issues an
// owner action and never calls the ordinary channels.receive path.
func (h *Manager) receiveLarkxDM(ctx context.Context, raw json.RawMessage) (bool, error) {
	var m larkxDMGuestMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return true, err
	}
	cfg := h.larkxDMConfig()
	if why := larkxDMAdmission(cfg, m); why != "" {
		if why != "off" && why != "sender_not_allowed" && why != "not_guest_dm" {
			h.audit(context.Background(), larkxDMChannel, "larkx_dm_refused", "", map[string]any{
				"reason": why, "chat_id": m.ChatID, "request_id": m.ID,
			})
		}
		return true, nil
	}
	key := m.Guest.SenderID + "/" + m.ChatID
	var workspaceTools []string
	var workspaceRevision string
	var workspaceAutoSend bool
	if provider, ok := h.larkxWorkspaceProvider(ctx); ok {
		applyLarkxWorkspaceConfig(&cfg, provider)
		if grant, ok := cfg.workspaceGrant(m.Guest.SenderID, m.ChatID); ok {
			workspaceRevision = larkxWorkspaceRevision(cfg, provider)
			workspaceTools = grant.tools()
			workspaceAutoSend = grant.AutoSend
			cfg.Hourly, cfg.Daily = min(cfg.Hourly, 6), min(cfg.Daily, 20)
		}
	}
	h.larkxDMLimits.init()
	now := time.Now().UTC()
	switch why := h.larkxDMLimits.take(key, m.ID, now, cfg.Hourly, cfg.Daily); why {
	case "":
	case "busy":
		// Another hand-over for this visitor is in flight: fail so the extension retries, never mark the id seen.
		h.audit(context.Background(), larkxDMChannel, "larkx_dm_refused", "", map[string]any{"reason": larkxDMGuestBusy, "chat_id": m.ChatID, "request_id": m.ID})
		return true, &rpc.Error{Code: assistantwire.CodeGuestBusy, Message: "another visitor request is being handed over"}
	default:
		h.audit(context.Background(), larkxDMChannel, "larkx_dm_refused", "", map[string]any{"reason": why, "chat_id": m.ChatID, "request_id": m.ID})
		return true, nil
	}
	question := strings.TrimSpace(m.Text)
	turn := assistantwire.LarkxDMGuestTurn{RequestID: assistantwire.LarkxDMRequestID(m.ID), MessageID: assistantwire.LarkxDMRequestID(m.ID), ChatID: assistantwire.LarkxDMRequestChatID(m.ChatID), SenderID: assistantwire.LarkxDMSenderID(m.Guest.SenderID),
		Question: question, Mode: cfg.Mode, ProjectSlugs: cfg.Projects, TopicSlugs: cfg.Topics,
		MemoryFiles: cfg.Memory, MainSummaries: cfg.MainSummaries, OwnerNote: cfg.OwnerNote, Review: cfg.Review,
		OnReviewError: cfg.ReviewError, MaxAnswer: cfg.AnswerMax, IdleHours: cfg.IdleHours, ExpiresAt: time.Now().Add(30 * time.Minute)}
	if len(workspaceTools) > 0 {
		if turn.Mode != larkxDMModeShadow {
			turn.Mode = larkxDMModeConfirm
		}
		turn.WorkspaceRevision = workspaceRevision
		turn.WorkspaceTools = workspaceTools
		turn.WorkspaceAutoSend = workspaceAutoSend
		turn.WorkspaceBackend = workspaceBackendForTurn(cfg)
		researchWindow := guestworkspace.ResearchDuration + 20*time.Second
		if turn.WorkspaceBackend == assistantwire.WorkspaceBackendGuest {
			researchWindow = guestworkspace.GuestDuration + 20*time.Second
		}
		turn.ExpiresAt = now.Add(researchWindow)
	}
	h.audit(context.Background(), larkxDMChannel, "larkx_dm_triggered", "", map[string]any{
		"chat_id": m.ChatID, "sender_id": m.Guest.SenderID, "request_id": m.ID, "mode": cfg.Mode,
	})
	err := h.callAssistantWaitingCtx(ctx, assistantwire.MethodLarkxDMGuest, turn, nil, time.Now().Add(20*time.Second), 20*time.Second)
	h.larkxDMLimits.done(key)
	if err != nil {
		// Not accepted: forget the id so the extension's retry can still deliver this question.
		h.larkxDMLimits.release(key, m.ID, now)
		reason := "assistant_unavailable"
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == assistantwire.CodeGuestBusy {
			reason = larkxDMGuestBusy
		}
		h.audit(context.Background(), larkxDMChannel, "larkx_dm_failed", "", map[string]any{"reason": reason, "request_id": m.ID})
	}
	return true, err
}

// larkxDMHasGuestMarker selects the separate path before the ordinary owner receive can reject or accept it.
// Admission still verifies every field and the saved allowlist; a marker alone grants nothing.
func larkxDMHasGuestMarker(raw json.RawMessage) bool {
	var in struct {
		Message struct {
			Guest json.RawMessage `json:"guest"`
		} `json:"message"`
	}
	return json.Unmarshal(raw, &in) == nil && len(in.Message.Guest) > 0 && string(in.Message.Guest) != "null"
}

// larkxDMAudit writes metadata only. Action is normalized to a fixed prefix; no question or draft is accepted.
func (h *Manager) larkxDMAudit(a assistantwire.LarkxDMGuestAudit) {
	if a.Action == "" || len(a.Action) > 40 {
		return
	}
	h.audit(context.Background(), larkxDMChannel, "larkx_dm_"+a.Action, "", map[string]any{
		"reason": a.Reason, "chat_id": a.ChatID, "sender_id": a.SenderID, "request_id": a.Request, "session_id": a.Session,
	})
}
