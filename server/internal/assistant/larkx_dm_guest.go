package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/guestworkspace"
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

// larkxWorkspaceBackend reports which research execution backend a turn uses. The worker path is the historical
// extension-managed one-shot Codex; the guest path runs the standard isolated Persona guest session.
func larkxWorkspaceBackend(turn assistantwire.LarkxDMGuestTurn) string {
	switch turn.WorkspaceBackend {
	case assistantwire.WorkspaceBackendGuest:
		return assistantwire.WorkspaceBackendGuest
	default:
		return assistantwire.WorkspaceBackendWorker
	}
}

// larkxDMRecord is one sender+chat conversation. Draft and question are stored only for a pending owner decision;
// terminal records keep metadata and hashes, not the message body.
type larkxDMRecord struct {
	Key               string    `json:"key"`
	ChatID            string    `json:"chat_id"`
	SenderID          string    `json:"sender_id"`
	MachineID         string    `json:"machine_id"`
	SessionID         string    `json:"session_id"`
	RequestID         string    `json:"request_id"`
	State             string    `json:"state"`
	Started           bool      `json:"started,omitempty"`
	Answering         bool      `json:"-"`
	Mode              string    `json:"mode"`
	Review            string    `json:"review,omitempty"`
	OnReviewError     string    `json:"on_review_error,omitempty"`
	Revision          string    `json:"revision,omitempty"`
	DecisionID        string    `json:"decision_id,omitempty"`
	Question          string    `json:"question,omitempty"`
	Draft             string    `json:"draft,omitempty"`
	DraftHash         string    `json:"draft_hash,omitempty"`
	Reason            string    `json:"reason,omitempty"`
	At                time.Time `json:"at"`
	ExpiresAt         time.Time `json:"expires_at,omitempty"`
	WorkspaceRevision string    `json:"workspace_revision,omitempty"`
	WorkspaceBackend  string    `json:"workspace_backend,omitempty"`
	WorkspaceCalls    int       `json:"workspace_calls,omitempty"`
	WorkspaceBytes    int       `json:"workspace_bytes,omitempty"`
	WorkspaceReading  bool      `json:"-"`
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

// larkxDMReplyTools contains the only delivery tool for this guest kind.
func (s *Service) larkxDMReplyTools() []proto.Tool {
	return []proto.Tool{{Name: larkxDMReplyTool, Description: "Send the one final answer to the waiting private-chat visitor. Pass the current request_id from the visitor request exactly. The hub reviews the answer before delivery.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"request_id":{"type":"string"},"text":{"type":"string"}},"required":["request_id","text"]}`)}}
}

func (r *larkxDMRecord) workspaceBinding() assistantwire.LarkxWorkspaceBinding {
	return assistantwire.LarkxWorkspaceBinding{
		SenderID: assistantwire.LarkxDMSenderID(r.SenderID), ChatID: assistantwire.LarkxDMRequestChatID(r.ChatID),
		RequestID: assistantwire.LarkxDMRequestID(r.RequestID), Revision: r.WorkspaceRevision,
	}
}

func (s *Service) larkxWorkspaceCheck(ctx context.Context, binding assistantwire.LarkxWorkspaceBinding) bool {
	return s.appCall(ctx, AppPlugins, guestworkspace.Method, assistantwire.LarkxWorkspaceRequest{LarkxWorkspaceBinding: binding, Action: "check"}, nil) == nil
}

func (s *Service) larkxDMTools(ctx context.Context, key, session string) []proto.Tool {
	b := s.larkxDMBook()
	b.mu.Lock()
	if err := b.load(ctx, s); err != nil {
		b.mu.Unlock()
		return nil
	}
	rec := b.records[key]
	if rec == nil || !s.larkxDMKnownSession(ctx, rec, session) {
		b.mu.Unlock()
		return nil
	}
	binding := rec.workspaceBinding()
	active := rec.State == larkxDMStateAsked && time.Now().Before(rec.ExpiresAt)
	b.mu.Unlock()
	if binding.Revision == "" {
		return s.larkxDMReplyTools()
	}
	if !active || !s.larkxWorkspaceCheck(ctx, binding) {
		return nil
	}
	return append(s.larkxDMReplyTools(), guestworkspace.Tools()...)
}

func (s *Service) larkxWorkspaceRead(ctx context.Context, key, session, name string, args json.RawMessage) proto.ToolResult {
	const unavailable = "workspace read is unavailable for this request"
	b := s.larkxDMBook()
	b.mu.Lock()
	if err := b.load(ctx, s); err != nil {
		b.mu.Unlock()
		return proto.TextResult(unavailable, true)
	}
	rec := b.records[key]
	if rec == nil || rec.WorkspaceRevision == "" || rec.State != larkxDMStateAsked ||
		!time.Now().Before(rec.ExpiresAt) || !s.larkxDMKnownSession(ctx, rec, session) ||
		rec.Answering || rec.WorkspaceReading || rec.WorkspaceCalls >= guestworkspace.MaxCalls {
		b.mu.Unlock()
		return proto.TextResult(unavailable, true)
	}
	binding, expires := rec.workspaceBinding(), rec.ExpiresAt
	rec.WorkspaceCalls++
	if err := b.save(ctx, s); err != nil {
		b.mu.Unlock()
		return proto.TextResult(unavailable, true)
	}
	rec.WorkspaceReading = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		rec.WorkspaceReading = false
		b.mu.Unlock()
	}()
	query, err := guestworkspace.Parse(name, args)
	if err != nil || query.RequestID != binding.RequestID {
		return proto.TextResult("workspace tool arguments are outside the allowed scope", true)
	}
	readCtx, cancel := context.WithDeadline(ctx, expires)
	defer cancel()
	var response assistantwire.LarkxWorkspaceResponse
	req := assistantwire.LarkxWorkspaceRequest{LarkxWorkspaceBinding: binding, Action: "read", Tool: name, Args: args}
	if err := s.appCall(readCtx, AppPlugins, guestworkspace.Method, req, &response); err != nil ||
		response.Text == "" || len(response.Text) > guestworkspace.MaxResult || guestworkspace.Restricted(response.Text) {
		return proto.TextResult(unavailable, true)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if readCtx.Err() != nil || rec != b.records[key] || rec.State != larkxDMStateAsked ||
		rec.WorkspaceBytes+len(response.Text) > guestworkspace.MaxTotal {
		return proto.TextResult(unavailable, true)
	}
	rec.WorkspaceBytes += len(response.Text)
	if err := b.save(ctx, s); err != nil {
		return proto.TextResult(unavailable, true)
	}
	return proto.TextResult(response.Text, false)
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
	if rec != nil && rec.State == larkxDMStateAsked && requestID != rec.RequestID && time.Since(rec.At) < 10*time.Minute &&
		(rec.WorkspaceRevision == "" || time.Now().Before(rec.ExpiresAt)) {
		b.mu.Unlock()
		return &rpc.Error{Code: assistantwire.CodeGuestBusy, Message: "the previous question is still being answered"}
	}
	// A new question replaces a draft still waiting for the owner: the visitor moved on, and refusing it as busy would
	// lose it. The old card is withdrawn below; an answer to it finds no pending record and sends nothing.
	var supersededDecision, supersededRequest string
	if rec != nil && rec.State == larkxDMStateReview && time.Now().Before(rec.ExpiresAt) {
		if rec.RequestID == requestID {
			b.mu.Unlock()
			return nil // repeated receipt of the request whose draft is already waiting
		}
		supersededDecision, supersededRequest = rec.DecisionID, rec.RequestID
	}
	machine := s.settings(ctx).MachineID
	idleHours := turn.IdleHours
	if idleHours <= 0 {
		idleHours = larkxDMDefaultIdleHoursForAssistant()
	}
	if rec == nil || rec.SessionID == "" || time.Since(rec.At) > time.Duration(idleHours)*time.Hour ||
		turn.WorkspaceRevision != "" || rec.WorkspaceRevision != "" {
		id := newGuestSessionID()
		rec = &larkxDMRecord{Key: key, ChatID: chatID, SenderID: senderID, SessionID: id}
		b.records[key] = rec
	}
	isNew := rec.SessionID == "" || rec.MachineID == ""
	rec.RequestID, rec.State, rec.Mode = requestID, larkxDMStateAsked, turn.Mode
	rec.Started = false
	rec.Review, rec.OnReviewError = turn.Review, turn.OnReviewError
	rec.WorkspaceRevision = turn.WorkspaceRevision
	rec.WorkspaceBackend = larkxWorkspaceBackend(turn)
	nativeBackend := rec.WorkspaceRevision != "" && rec.WorkspaceBackend == assistantwire.WorkspaceBackendGuest
	if rec.WorkspaceRevision != "" {
		if !nativeBackend {
			// The worker runs as a detached goroutine: mark accepted immediately so a repeated receipt is ignored.
			rec.Started = true
		}
		if rec.Mode != "shadow" {
			rec.Mode = "all_confirm"
			if turn.WorkspaceAutoSend {
				rec.Mode = "auto"
			}
		}
	}
	rec.At, rec.ExpiresAt = time.Now().UTC(), turn.ExpiresAt
	rec.Question, rec.Draft, rec.DecisionID, rec.DraftHash, rec.Reason = turn.Question, "", "", "", ""
	session := rec.SessionID
	binding := rec.workspaceBinding()
	rec.MachineID = machine
	if err := b.save(ctx, s); err != nil {
		b.mu.Unlock()
		return err
	}
	b.mu.Unlock()
	if supersededRequest != "" {
		s.supersedeLarkxDMDecision(ctx, supersededDecision, supersededRequest, turn, session)
	}
	if binding.Revision != "" && rec.WorkspaceBackend == assistantwire.WorkspaceBackendWorker {
		go s.runLarkxWorkspaceResearch(context.WithoutCancel(ctx), turn, binding, key, session)
		s.larkxDMAudit(ctx, "triggered", "workspace_worker", turn, session)
		return nil
	}

	ref, err := s.loadLarkxDMReference(ctx, turn)
	if err != nil {
		s.larkxDMAudit(ctx, "context_refused", "selected_source_unavailable", turn, session)
		return err
	}
	nativeWorkspace := binding.Revision != "" && rec.WorkspaceBackend == assistantwire.WorkspaceBackendGuest
	workspaceTools := []string(nil)
	if nativeWorkspace {
		for _, name := range guestworkspace.Names() {
			if slices.Contains(turn.WorkspaceTools, name) {
				workspaceTools = append(workspaceTools, name)
			}
		}
	}
	prompt := prompts.RenderLarkxDMGuestTurn(prompts.LarkxDMGuestTurn{Owner: s.owner(ctx), Language: answerLanguage(s.hello(ctx).Locale),
		Max: turn.MaxAnswer, Sender: "visitor", RequestID: requestID, Question: turn.Question, Empty: larkxDMEmptyQuestion(turn.Question),
		Workspace: nativeWorkspace, WorkspaceTools: workspaceTools,
		Projects: ref.Projects, Memories: ref.Memories, Published: ref.Published, OwnerNote: turn.OwnerNote})
	if isNew {
		tools := []string{larkxDMReplyTool}
		tools = append(tools, workspaceTools...)
		err = s.startLarkxDMSession(ctx, machine, session, key, prompt, tools)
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

// RevokeLarkxWorkspace is the manager's notification that a workspace grant or the read-only provider changed.
// The manager already cancels in-flight extension app calls; for the native guest backend the running Claude Code
// process must also be stopped, otherwise it keeps executing multi-turn tool calls until its next revision check.
// An empty sender/chat revokes every active workspace request whose live revision no longer checks out.
func (s *Service) RevokeLarkxWorkspace(ctx context.Context, revoke assistantwire.LarkxWorkspaceRevoke) error {
	b := s.larkxDMBook()
	b.mu.Lock()
	if err := b.load(ctx, s); err != nil {
		b.mu.Unlock()
		return err
	}
	type target struct {
		key, machine, session string
		binding               assistantwire.LarkxWorkspaceBinding
	}
	var targets []target
	for key, rec := range b.records {
		if rec == nil || rec.WorkspaceRevision == "" || rec.State != larkxDMStateAsked {
			continue
		}
		if revoke.SenderID != "" || revoke.ChatID != "" {
			if key != larkxDMKey(string(revoke.SenderID), string(revoke.ChatID)) {
				continue
			}
		}
		if revoke.Request != "" && rec.RequestID != string(revoke.Request) {
			continue
		}
		targets = append(targets, target{key: key, machine: rec.MachineID, session: rec.SessionID, binding: rec.workspaceBinding()})
	}
	b.mu.Unlock()
	for _, t := range targets {
		// The live check is the race-safe authority: a notification that leaves this revision valid does not
		// kill a healthy session. The manager answers check against the current grant/provider revision.
		if s.larkxWorkspaceCheck(ctx, t.binding) {
			continue
		}
		b.mu.Lock()
		rec := b.records[t.key]
		native := rec != nil && rec.WorkspaceBackend == assistantwire.WorkspaceBackendGuest
		if rec != nil && rec.State == larkxDMStateAsked {
			rec.State, rec.Reason = larkxDMStateDeclined, "workspace_revoked"
			rec.Question, rec.Draft = "", ""
			_ = b.save(ctx, s)
		}
		b.mu.Unlock()
		if native && t.machine != "" && t.session != "" {
			stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			if err := s.call(stopCtx, t.machine, deviceSessionStop, map[string]any{"session_id": t.session}, nil); err != nil &&
				!retirementPaneMissing(err) {
				s.logf("larkx dm: stop revoked guest %s: %v", t.session, err)
			}
			cancel()
		}
	}
	return nil
}

func (s *Service) runLarkxWorkspaceResearch(ctx context.Context, turn assistantwire.LarkxDMGuestTurn, binding assistantwire.LarkxWorkspaceBinding, key, session string) {
	ctx, cancel := context.WithDeadline(ctx, turn.ExpiresAt)
	defer cancel()
	var result assistantwire.LarkxWorkspaceResponse
	req := assistantwire.LarkxWorkspaceRequest{LarkxWorkspaceBinding: binding, Action: "research", Text: turn.Question}
	if err := s.appCall(ctx, AppPlugins, guestworkspace.Method, req, &result); err != nil || ctx.Err() != nil {
		s.larkxDMAudit(context.WithoutCancel(ctx), "workspace_failed", "research_unavailable", turn, session)
		b := s.larkxDMBook()
		b.mu.Lock()
		if current := b.records[key]; current != nil && current.RequestID == string(binding.RequestID) && current.State == larkxDMStateAsked {
			current.State, current.Reason, current.Question = larkxDMStateDeclined, "research_unavailable", ""
			_ = b.save(ctx, s)
		}
		b.mu.Unlock()
		return
	}
	args, _ := json.Marshal(map[string]string{"request_id": string(binding.RequestID), "text": result.Text})
	_ = s.larkxDMReplyCall(ctx, key, session, larkxDMReplyTool, args)
}

// supersedeLarkxDMDecision withdraws the owner card of a draft a newer question replaced. Best effort: a card the
// owner already answered stays answered, and its answer finds no pending record, so nothing old is sent either way.
func (s *Service) supersedeLarkxDMDecision(ctx context.Context, decisionID, oldRequest string, turn assistantwire.LarkxDMGuestTurn, session string) {
	if decisionID != "" {
		if _, err := s.withdrawOutsideDecision(ctx, larkxDMDMCaller(), decisionID); err != nil {
			s.logf("larkx dm: withdraw superseded decision %s: %v", decisionID, err)
		}
	}
	old := turn
	old.RequestID = assistantwire.LarkxDMRequestID(oldRequest)
	s.larkxDMAudit(ctx, "review_superseded", "new_question", old, session)
}

// larkxDMEmptyRequest is the text larkx sends for a request with nothing after the trigger or the mention.
var larkxDMEmptyRequest = regexp.MustCompile(`^（只发了 \S+：看上面的上下文和引用的消息，判断要做什么。）$`) // i18n-ignore: matches the larkx extension's empty-request text, never shown

// larkxDMEmptyQuestion reports a visitor request that asks nothing. A visitor sees no owner context, so the
// owner-side "read the context above" text must not make the guest restate its reference material.
func larkxDMEmptyQuestion(q string) bool {
	q = strings.TrimSpace(q)
	return q == "" || larkxDMEmptyRequest.MatchString(q)
}

func (s *Service) startLarkxDMSession(ctx context.Context, machine, id, key, prompt string, tools []string) error {
	sess, err := s.Start(ctx, StartParams{Text: prompt, MachineID: machine, GuestTools: tools,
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
	_ = s.appCall(ctx, AppPlugins, assistantwire.PluginsLarkxDMAudit,
		assistantwire.LarkxDMGuestAudit{Action: action, Reason: reason, ChatID: turn.ChatID,
			SenderID: turn.SenderID, Request: turn.RequestID, Session: session}, nil)
}
