package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/senders"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/organize"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxrun"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (s *Service) inboxRoutes() {
	org := s.inboxOrganizer()
	org.RegisterActions(s.handle, inboxBulkMax, errBulkTooMany)
	s.inboxTodoRoutes()
	s.inboxSuggestionRoutes()
	s.inboxSendersRoutes()
	s.inboxRetryRoutes()
	s.inboxHandoffRoutes()
	org.RegisterHistory(s.handle)
	s.inboxTaskLinkRoutes()
	org.RegisterScopes(s.handle)
	s.inboxSourceRoutes()
	inboxrun.NewHTTP(s.Store(), inboxrun.NewCardStore(s.CreateAutomationCard, s.AutomationCardOutcome)).Register(s)
	org.RegisterList(s.handle)
	organize.RegisterDetail(org, s.handle, s.itemKBChat, s.inboxHandoffOffers, s.setInboxDone)
	s.handle("POST /api/v1/inbox/{id}/draft", func(w http.ResponseWriter, r *http.Request) {
		if !s.inboxAccess().ItemUp(w, r) {
			return
		}
		dctx, instruction := inboxcontext.DraftRequestContext(r.Context(), r)
		ver := 0
		text, err := s.draftReplyVersionMode(dctx, r.PathValue("id"), instruction, 0, false, &ver)
		if err == nil {
			inboxcontext.WriteDraftSuccess(w, text, ver)
			return
		}
		inboxcontext.WriteDraftQuickError(w, err, errors.Is(err, ledger.ErrNoItem), errors.Is(err, record.ErrReplyPolicyDenied),
			errors.Is(err, record.ErrSuggestionStale) || errors.Is(err, record.ErrItemDone), modelUnconfigured(err),
			errors.Is(err, inboxsend.ErrDraftWithheld) || errors.Is(err, inboxsend.ErrDraftUngrounded), errors.Is(err, record.ErrReplyPolicyBlocked), i18n.Err("assistant-inbox.draft_no_model"))
	})
	s.handle("POST /api/v1/inbox/{id}/reply", func(w http.ResponseWriter, r *http.Request) {
		if !s.inboxAccess().ItemUp(w, r) {
			return
		}
		var in struct {
			Text            string          `json:"text"`
			Changes         []DocChange     `json:"changes"` // documents: status moves to make with the reply
			ClientID        string          `json:"client_id"`
			ExpectedUID     *uint32         `json:"expected_uid"`
			ExpectedVersion *string         `json:"expected_version"`
			ExpectedSender  string          `json:"expected_sender_identity"`
			SelectedSender  proto.SenderKey `json:"selected_sender,omitempty"`
			Card            string          `json:"card"` // the message card it is sent from (sendFromCard)
			Suggestion      int             `json:"expected_suggestion_version"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || strings.TrimSpace(in.Text) == "" && len(in.Changes) == 0 {
			apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.text_required"))
			return
		}
		if !fullRole(r) {
			// Posted as the user, a configured trigger prefix comes back as their request and starts an agent (docs/extensions/lark-agent.md).
			if len(in.Changes) > 0 || in.SelectedSender != "" {
				apierr.Write(w, http.StatusForbidden, i18n.ErrEnglish("inbox-errors.reply_text_only"))
				return
			}
			cfg, err := s.inboxConfigFresh(r.Context())
			if err != nil || cfg.AgentPrefixesUnreadable || assistantwire.AsksAgentWith(in.Text, cfg.AgentPrefixes) {
				apierr.Write(w, http.StatusForbidden, i18n.ErrEnglish("inbox-errors.reply_text_only"))
				return
			}
		}
		if in.SelectedSender != "" {
			if !senders.OwnFullDevice(r) {
				apierr.Write(w, http.StatusForbidden, i18n.ErrEnglish("inbox-errors.reply_text_only"))
				return
			}
			if len(in.Changes) > 0 || !senders.ValidKey(in.SelectedSender) || !utf8.ValidString(in.Text) || len(strings.TrimSpace(in.Text)) > outboundtext.MaxMessageBytes {
				inboxcontext.WriteReplyCodedError(w, true, false, false, false, false)
				return
			}
		}
		ctx, ok := inboxcontext.BindReplyGuard(r.Context(), w, r, in.Suggestion, inboxcontext.NewReplyRefusals(ledger.ErrNoItem,
			record.ErrItemDone, record.ErrSuggestionStale, record.ErrReplyTargetChanged, record.ErrMailReplyTargetChanged, record.ErrCannotReply))
		if !ok {
			return
		}
		if in.ExpectedSender != "" {
			if !standing.ValidIdentity(in.ExpectedSender) {
				apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-outbound.scope_changed"))
				return
			}
			ctx = senders.WithExpected(ctx, in.ExpectedSender)
		}
		if in.SelectedSender != "" {
			surface := senders.SurfaceReply
			if in.Card != "" {
				surface = senders.SurfaceTaskDraft
			}
			ctx = senders.WithSelection(ctx, in.SelectedSender, surface)
		}
		ctx = context.WithValue(ctx, sentDraftKey{}, s.sentDraft(ctx, r.PathValue("id"), in.Card, strings.TrimSpace(in.Text))) // to the ledger (#28305)
		send := func() (record.InboxItem, error) {
			return s.replyInboxCheckedRole(ctx, r.PathValue("id"), strings.TrimSpace(in.Text), in.ClientID, in.Card != "", fullRole(r), in.ExpectedUID, in.ExpectedVersion, in.Changes...)
		}
		var it record.InboxItem
		var err error
		if in.Card != "" {
			it, _, err = s.sendFromCard(r.Context(), in.Card, r.PathValue("id"), send)
		} else {
			it, err = send()
		}
		if inboxcontext.WriteReplyCodedError(w, errors.Is(err, record.ErrInvalidSender),
			errors.Is(err, errInboxSenderChanged), errors.Is(err, record.ErrMailReplyTargetChanged),
			errors.Is(err, errDraftDismissed), errors.Is(err, record.ErrItemDone)) || inboxcontext.ReplyGuardFrom(ctx).WriteStale(w, err) {
			return
		}
		switch {
		case errors.Is(err, record.ErrReplyTargetChanged):
			s.writeInboxSendError(w, r, "reply", r.PathValue("id"), err, it)
		case err != nil && !errors.Is(err, ledger.ErrNoItem) && !errors.Is(err, errAnswerOnly) && s.writeInboxSendError(w, r, "reply", r.PathValue("id"), err):
			// in doubt (delivered unknown), or why nothing was sent (#9125)
		case err != nil:
			inboxcontext.WriteReplyFallbackError(w, err, errors.Is(err, ledger.ErrNoItem), errors.Is(err, errAnswerOnly))
		default:
			apierr.WriteJSON(w, it)
		}
	})
	s.handle("POST /api/v1/inbox/{id}/doc/status", func(w http.ResponseWriter, r *http.Request) {
		if !s.inboxAccess().ItemUp(w, r) {
			return
		}
		var in DocChange
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Ref == "" || in.Field == "" || in.Value == "" {
			apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.doc_change_required"))
			return
		}
		it, err := s.setDocStatus(r.Context(), r.PathValue("id"), in)
		if err != nil {
			inboxcontext.WriteDocStatusError(w, err, errors.Is(err, ledger.ErrNoItem), errors.Is(err, errNoDocRow))
			return
		}
		apierr.WriteJSON(w, it)
	})

}

func mailTarget(it record.InboxItem) *record.InboxMailTarget { return record.MailTargetOf(it.Mail) }

// replyInboxChecked is the direct /reply route with the mail the app saw (expected_uid / expected_version), if it gave
// one. Except for an old-App card send, a reply with a processing conversation waits for the other side.
func (s *Service) replyInboxChecked(ctx context.Context, id, text, clientID string, fromCard bool, uid *uint32, version *string, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxCheckedRole(ctx, id, text, clientID, fromCard, true, uid, version, changes...)
}

func (s *Service) replyInboxCheckedRole(ctx context.Context, id, text, clientID string, fromCard, full bool, uid *uint32, version *string, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxCheckedDoModeRole(ctx, id, text, clientID, fromCard, true, true, full, uid, version, changes...)
}

// replyInboxCheckedDo also serves a confirmed suggestion (file false): the target was bound when the suggestion was
// created, so a read sync that changed the item's mail cannot redirect the user's confirmation to another message.
func (s *Service) replyInboxCheckedDo(ctx context.Context, id, text, clientID string, fromCard, file bool, uid *uint32, version *string, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxCheckedDoMode(ctx, id, text, clientID, fromCard, file, false, uid, version, changes...)
}

func (s *Service) replyInboxCheckedDoMode(ctx context.Context, id, text, clientID string, fromCard, file, followDirect bool, uid *uint32, version *string, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxCheckedDoModeRole(ctx, id, text, clientID, fromCard, file, followDirect, true, uid, version, changes...)
}

func (s *Service) replyInboxCheckedDoModeRole(ctx context.Context, id, text, clientID string, fromCard, file, followDirect, full bool, uid *uint32, version *string, changes ...DocChange) (record.InboxItem, error) {
	// Reroute an AI mirror before taking the collection mutex: its durable-attempt send reacquires the same mutex for the
	// frozen MailTarget. Genuine direct checked sends remain serialized with collection below.
	if out, rerouted, err := s.inbox.replyFlow.RouteLegacy(ctx, id, text, clientID, fromCard, followDirect, full, uid, version, 0, changes); rerouted {
		return out, err
	}
	if uid == nil && version == nil {
		return s.replyInboxDoModeDirect(ctx, id, text, clientID, fromCard, file, followDirect, 0, changes...)
	}
	var out record.InboxItem
	err := s.inbox.SendToExact(id, uid, version, func() (err error) {
		out, err = s.replyInboxDoModeDirect(ctx, id, text, clientID, fromCard, file, followDirect, 0, changes...)
		return err
	})
	return out, err
}

// inboxList is every open item and the newest of the recently done ones (inbox_list_done.go), newest first;
// connectors' only when all (rows stored before Source was set have none, so it is the connector block that tells).
func (s *Service) inboxList(all bool) []record.InboxItem {
	out, _ := s.inboxListAt(all)
	return out
}

// inboxListAt is inboxList and the moment it was read (as_of): everything listed arrived by then.
func (s *Service) inboxListAt(all bool) ([]record.InboxItem, time.Time) {
	if inboxMemoVerify { // tests: every list checks the bytes GET /api/v1/inbox keeps too (inbox_list_memo.go)
		s.inbox.ListBytes(inboxListing(all), false, nil)
	}
	res := s.inbox.List(ledger.NewListQuery(all))
	return res.Items(), res.AsOf()
}

func (s *Service) setInboxDone(ctx context.Context, id string, done, dismiss bool) (record.InboxItem, error) {
	if !done {
		s.inboxOrganizer().Restore(ctx, []string{id}) // Restore an archived row before staging its reopen.
	}
	b := &s.inbox
	w, err := b.StageDone(id, done, dismiss, time.Now())
	if err != nil {
		return record.InboxItem{}, err
	}
	if failed := b.SaveFilings(ctx, []*ledger.Filing{w}); failed[id] {
		return record.InboxItem{}, ledger.ErrNotPersisted
	}
	if done {
		settleInboxSpawnedTodos(ctx, s, id, inboxcontext.TriggerArchived)
	}
	return b.ListedFor(w.Ref()), nil
}

// ---- what the hub asks of the inbox ----

// InboxItemJSON is inbox.item: the item record for an extension's inbox_item slot.
func (s *Service) InboxItemJSON(ctx context.Context, id string) (json.RawMessage, bool) {
	if s.inboxReady(ctx) != nil {
		return nil, false
	}
	s.syncInboxMainHandoff(ctx)
	raw, ok := s.inbox.DetailJSON(id)
	return raw, ok
}

// InboxForget is inbox.forget: the user deleted a source's data; its items go too, those kept only as history (done
// past ledger.ForgetAfter) included. It says how many went.
func (s *Service) InboxForget(ctx context.Context, source string) (int, error) {
	if s.inbox.ReadyForPurge(ctx) != nil {
		return 0, errInboxUnavailable
	}
	gone, err := s.inbox.ForgetSource(ctx, source)
	if err != nil || gone == 0 {
		return 0, err
	}
	s.inboxChanged(ctx, nil)
	return gone, nil
}

// inboxReport is what the hub shows of the inbox (the snapshot's inbox): the AI twin's conversations; nil while the
// inbox could not be read.
func (s *Service) inboxReport(ctx context.Context) *assistantwire.InboxReport {
	if s.inboxReady(ctx) != nil {
		return nil
	}
	refs := s.inbox.AgentSessions()
	out := &assistantwire.InboxReport{Agents: make([]SessionRef, 0, len(refs))}
	for _, r := range refs {
		out.Agents = append(out.Agents, SessionRef{MachineID: r.MachineID(), SessionID: r.SessionID()})
	}
	return out
}

// inboxSendFailures is the shared typed table (see inboxsend.Failures).
var inboxSendFailures = inboxsend.Failures

// inboxSendSentinels maps the root refusal errors to the shared classifier.
var inboxSendSentinels = inboxsend.NewSentinels(record.ErrCannotReply, record.ErrReplyTargetChanged, outboundvoice.ErrApprovedTextMismatch)

// writeInboxSendError writes err, the failure of a reply's send for item id (what: "reply", "suggestion"), when it
// is one this code words: in doubt (delivered unknown, never retryable), or a coded reason nothing went out. The
// log gets the item, the code and the request's id, never the error's words. False: err is none of them.
func (s *Service) writeInboxSendError(w http.ResponseWriter, r *http.Request, what, id string, err error, items ...record.InboxItem) bool {
	l := i18n.OfWriter(w)
	withItem := func(body map[string]any) map[string]any {
		if len(items) > 0 && items[0].ID != "" {
			body["item"] = items[0]
		}
		return body
	}
	if inboxsend.Doubt(err) {
		// It may have gone out: the apps say so (delivered unknown); the same reply again is not sent twice. The
		// sentence is ours: an older manager's in-doubt message carried the source's own error.
		s.logf("inbox: %s of %s may have gone out: %s (request %s)", what, id, assistantwire.CodeAssistantInDoubt, inboxRequestID(w, r))
		apierr.WriteBody(w, http.StatusBadGateway, withItem(map[string]any{"code": assistantwire.CodeAssistantInDoubt,
			"error": i18n.T(l, "rpc-errors.in_doubt"), "delivered": "unknown", "retryable": false}))
		return true
	}
	code := inboxsend.CodeOf(err, inboxSendSentinels)
	f, ok := inboxSendFailures[code]
	if !ok {
		if err != nil {
			s.logf("inbox: %s of %s failed: %T (request %s)", what, id, err, inboxRequestID(w, r))
		}
		return false
	}
	s.logf("inbox: %s of %s not sent: %s (request %s)", what, id, code, inboxRequestID(w, r))
	body := map[string]any{"code": code, "error": i18n.T(l, f.Key()), "retryable": f.Retryable(), "delivered": "none"}
	var re *rpc.Error
	if errors.As(err, &re) && len(re.Data) > 0 {
		var data struct {
			RetryAfter  int             `json:"retry_after"`
			SourceError json.RawMessage `json:"source_error"`
		}
		if json.Unmarshal(re.Data, &data) == nil {
			if data.RetryAfter > 0 {
				body["retry_after"] = data.RetryAfter
				w.Header().Set("Retry-After", strconv.Itoa(data.RetryAfter))
			}
			// Never trust a connector's reason or free-form message, even inside Data.
			envelope, _ := json.Marshal(map[string]json.RawMessage{"error": data.SourceError})
			if diagnostic := cliwire.ParseDiagnostic(envelope); diagnostic != nil {
				reason := i18n.T(l, f.Key())
				if code == assistantwire.CodeInboxSendFailed {
					reason = i18n.T(l, diagnostic.ReasonKey())
				}
				diagnostic.Reason = reason
				body["source_error"] = diagnostic
				body["error"] = reason
				if diagnostic.Code != "" {
					body["error"] = i18n.T(l, "inbox-errors.source_error_code", i18n.Args{"reason": reason, "code": diagnostic.Code})
				}
			}
		}
	}
	apierr.WriteBody(w, f.Status(), withItem(body))
	return true
}

// inboxRequestID is the request's id as the hub logs it (X-Request-Id, from the app's X-Client-Request-Id), for the
// log line that says why it failed; "-" when there is none. Only an id's characters are taken.
func inboxRequestID(w http.ResponseWriter, r *http.Request) string {
	id := w.Header().Get("X-Request-Id")
	if id == "" {
		id = r.Header.Get("X-Client-Request-Id")
	}
	if n := len(id); n < 4 || n > 64 || strings.Trim(id, "0123456789abcdefABCDEF-") != "" {
		return "-"
	}
	return id
}
