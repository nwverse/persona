package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	messagingOutboundIdentitySettingKey = "assistant.outbound_identity"

	maxMessagingOutboundBodyBytes = 64 << 10
	maxMessagingOutboundTextBytes = 16000
	maxMessagingOutboundClientLen = 128
	maxMessagingOutboundMentions  = 50
	maxMessagingMentionRefBytes   = 128
	maxMessagingMentionNameRunes  = 80
	maxMessagingSenderKeyBytes    = 200
)

type messagingSendersResponse struct {
	Options       []proto.SenderOption `json:"options"`
	DefaultSender proto.SenderKey      `json:"default_sender,omitempty"`
}

type messagingOutboundRequest struct {
	SelectedSender proto.SenderKey                 `json:"selected_sender"`
	Text           string                          `json:"text"`
	ClientKey      string                          `json:"client_id"`
	Account        string                          `json:"account,omitempty"`
	ReplyTo        string                          `json:"reply_to,omitempty"`
	Thread         bool                            `json:"thread,omitempty"`
	Mentions       []connectorwire.OutboundMention `json:"mentions,omitempty"`
}

type messagingOutboundResponse struct {
	MessageRef      string                        `json:"message_ref,omitempty"`
	MessageRefAlias string                        `json:"message_id,omitempty"`
	Already         bool                          `json:"already,omitempty"`
	Outcome         connectorwire.OutboundOutcome `json:"outcome"`
	Connector       string                        `json:"connector"`
	LedgerRow       int64                         `json:"ledger_row,omitempty"`
}

type messagingOutboundAuditStore interface {
	sendStore
	RecordSentAsUser(ctx context.Context, s db.SentAsUser) (int64, error)
}

type messagingOutboundSettlementStore interface {
	SetSentAsUserSettlement(ctx context.Context, id int64, outcome, messageRef, action string, targetMerge map[string]string) error
}

type messagingOutboundOutcomeStore interface {
	SetSentAsUserOutcome(ctx context.Context, id int64, outcome string) error
}

var (
	_ messagingOutboundAuditStore      = (*db.DB)(nil)
	_ messagingOutboundSettlementStore = (*db.DB)(nil)
	_ messagingOutboundOutcomeStore    = (*db.DB)(nil)
)

func (h *Manager) messagingOwnerOutboundIdentity(ctx context.Context) string {
	identity := "bot"
	if h.store != nil {
		var stored string
		if found, err := h.store.Setting(ctx, messagingOutboundIdentitySettingKey, &stored); err != nil {
			return ""
		} else if found {
			identity = stored
		}
	}
	if identity != "bot" && identity != "user" {
		return ""
	}
	return identity
}

func messagingOptionMatchesAccount(optionKey, account string) bool {
	if account == "" {
		return false
	}
	return optionKey == account || optionKey == "acct:"+account || strings.HasPrefix(optionKey, "acct:"+account+":")
}

// chooseMessagingDefaultSender selects the initial default sender for a
// messaging composer strictly without silent auto-promotion:
//   - larkcli honors ownerIdentity (never auto-promoting bot -> user).
//   - other sources lock to Connector==source and account (or the single
//     option of source when account is empty); if disabled or absent, never
//     silently switch to another account or to a bot.
func chooseMessagingDefaultSender(options []assistantwire.InboxOutboundOption, source, account, ownerIdentity string) proto.SenderKey {
	if len(options) == 0 {
		return ""
	}
	if source == "larkcli" {
		for _, opt := range options {
			if opt.Connector == "larkcli" && opt.OptionKey == ownerIdentity && string(opt.Identity) == ownerIdentity {
				return opt.Key
			}
		}
		if ownerIdentity == "bot" {
			for _, opt := range options {
				if opt.Identity == connectorwire.OutboundIdentityBot {
					return opt.Key
				}
			}
		}
		return ""
	}
	var sameConn []assistantwire.InboxOutboundOption
	for _, opt := range options {
		if opt.Connector == source {
			sameConn = append(sameConn, opt)
		}
	}
	if len(sameConn) == 0 {
		return ""
	}
	if account != "" {
		var matched []assistantwire.InboxOutboundOption
		for _, opt := range sameConn {
			if messagingOptionMatchesAccount(opt.OptionKey, account) {
				matched = append(matched, opt)
			}
		}
		if len(matched) == 1 {
			return matched[0].Key
		}
		return ""
	}
	if len(sameConn) == 1 {
		return sameConn[0].Key
	}
	return ""
}

func toMessagingProtoSenderOptions(options []assistantwire.InboxOutboundOption) []proto.SenderOption {
	if len(options) == 0 {
		return []proto.SenderOption{}
	}
	out := make([]proto.SenderOption, len(options))
	for i, opt := range options {
		out[i] = proto.SenderOption{
			Key:               opt.Key,
			Label:             sanitizeOutboundDisplay(opt.Label, maxOutboundLabelRunes),
			Detail:            sanitizeOutboundDisplay(opt.Detail, maxOutboundDetailRunes),
			Connector:         opt.Connector,
			Identity:          proto.OutboundIdentity(opt.Identity),
			ChatScope:         proto.OutboundChatScope(opt.ChatScope),
			Disabled:          opt.Disabled,
			UnavailableReason: sanitizeOutboundDisplay(opt.UnavailableReason, maxOutboundReasonRunes),
			Hint:              sanitizeOutboundDisplay(opt.Hint, maxOutboundHintRunes),
		}
	}
	return out
}

func validateMessagingOutboundPath(r *http.Request) (source, convID string, ok bool) {
	if dotSegment(r.URL.EscapedPath()) {
		return "", "", false
	}
	rawSource := r.PathValue("source")
	rawID := r.PathValue("id")
	source = sanitizeOutboundCanonicalTarget(rawSource)
	convID = sanitizeOutboundCanonicalTarget(rawID)
	if source == "" || source != rawSource || len(source) > maxOutboundChannelBytes {
		return "", "", false
	}
	if convID == "" || convID != rawID {
		return "", "", false
	}
	return source, convID, true
}

func parseMessagingThreadParam(raw string) (bool, bool) {
	switch strings.TrimSpace(raw) {
	case "", "0", "false":
		return false, true
	case "1", "true":
		return true, true
	default:
		return false, false
	}
}

// serveMessagingSenders handles
// GET /api/v1/messaging/{source}/conversations/{id}/senders.
func (h *Manager) serveMessagingSenders(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r.Context())
	if p.Role != roleFull || p.Extension != "" {
		writeErr(w, http.StatusForbidden, errors.New("only a full credential may inspect messaging senders"))
		return
	}
	source, convID, ok := validateMessagingOutboundPath(r)
	if !ok {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid messaging source or conversation id"))
		return
	}
	q := r.URL.Query()
	account := strings.TrimSpace(q.Get("account"))
	if account != "" {
		account = sanitizeOutboundSourceAccount(account)
		if account == "" {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid account parameter"))
			return
		}
	}
	replyTo := strings.TrimSpace(q.Get("reply_to"))
	if replyTo != "" {
		replyTo = sanitizeOutboundReplyTo(replyTo)
		if replyTo == "" {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid reply_to parameter"))
			return
		}
	}
	replyInThread, threadOK := parseMessagingThreadParam(q.Get("thread"))
	if !threadOK {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("thread must be 0 or 1"))
		return
	}
	ownerIdentity := h.messagingOwnerOutboundIdentity(r.Context())
	res, err := h.outboundPrepare(r.Context(), assistantwire.InboxOutboundPrepareParams{
		Channel:         source,
		Target:          convID,
		DefaultIdentity: connectorwire.OutboundIdentity(ownerIdentity),
		ReplyTo:         replyTo,
		ReplyInThread:   replyInThread,
		SourceAccount:   account,
	})
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "bad_request", err)
		return
	}
	writeJSON(w, messagingSendersResponse{
		Options:       toMessagingProtoSenderOptions(res.Options),
		DefaultSender: chooseMessagingDefaultSender(res.Options, source, account, ownerIdentity),
	})
}

func sanitizeMessagingMentions(raw []connectorwire.OutboundMention) ([]connectorwire.OutboundMention, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > maxMessagingOutboundMentions {
		return nil, errors.New("too many mentions")
	}
	out := make([]connectorwire.OutboundMention, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, m := range raw {
		ref := sanitizeOutboundNoSpaceToken(m.Ref, maxMessagingMentionRefBytes)
		if ref == "" {
			return nil, errors.New("invalid mention ref")
		}
		if !utf8.ValidString(m.Name) {
			return nil, errors.New("invalid mention name")
		}
		name := strings.TrimSpace(m.Name)
		if name != "" {
			if utf8.RuneCountInString(name) > maxMessagingMentionNameRunes || hasUnsafeMessagingMentionName(name) {
				return nil, errors.New("invalid mention name")
			}
		}
		if _, dup := seen[ref]; dup {
			continue
		}
		seen[ref] = struct{}{}
		out = append(out, connectorwire.OutboundMention{Ref: ref, Name: name})
	}
	return out, nil
}

func hasUnsafeMessagingMentionName(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029 || isUnsafeOutboundBidi(r) || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

var messagingXMLEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")

func validLarkCLIMentionRef(raw string) (string, bool) {
	if strings.EqualFold(raw, "all") {
		return "all", true
	}
	if !strings.HasPrefix(raw, "ou_") || len(raw) < 4 || len(raw) > maxMessagingMentionRefBytes {
		return "", false
	}
	for _, ch := range raw[3:] {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return "", false
		}
	}
	return raw, true
}

func isMessagingEmailLocalChar(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
		b == '.' || b == '_' || b == '%' || b == '+' || b == '-'
}

func isMessagingMentionBoundary(rest string) bool {
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
		return true
	}
	return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-')
}

// formatMessagingTextForLarkCLI rewrites matched @Name mentions with validated
// ou_/all refs into XML-escaped <at user_id="...">...</at> tags for lark-cli.
func formatMessagingTextForLarkCLI(text string, mentions []connectorwire.OutboundMention) string {
	if len(mentions) == 0 || !strings.ContainsRune(text, '@') {
		return text
	}
	type entry struct {
		name string
		tag  string
	}
	var list []entry
	for _, m := range mentions {
		if m.Name == "" || strings.Contains(m.Name, "@") {
			continue
		}
		canon, ok := validLarkCLIMentionRef(m.Ref)
		if !ok {
			continue
		}
		list = append(list, entry{
			name: m.Name,
			tag:  `<at user_id="` + canon + `">` + messagingXMLEscaper.Replace(m.Name) + `</at>`,
		})
	}
	if len(list) == 0 {
		return text
	}
	sort.SliceStable(list, func(i, j int) bool {
		return len(list[i].name) > len(list[j].name)
	})
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		if text[i] == '@' && (i == 0 || !isMessagingEmailLocalChar(text[i-1])) {
			rest := text[i+1:]
			matched := false
			for _, e := range list {
				if strings.HasPrefix(rest, e.name) && isMessagingMentionBoundary(rest[len(e.name):]) {
					b.WriteString(e.tag)
					i += 1 + len(e.name)
					matched = true
					break
				}
			}
			if matched {
				continue
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

func messagingOutboundRequestKey(source, convID, clientID string) string {
	sum := sha256.Sum256([]byte("messaging-outbound\x00" + source + "\x00" + convID + "\x00" + clientID))
	return "msgout:" + hex.EncodeToString(sum[:16])
}

// serveMessagingOutbound handles
// POST /api/v1/messaging/{source}/conversations/{id}/outbound.
// Strictly gated by refuseMessagingWrite (user's own signed-in device only),
// live server-side prepare whitelist validation, single-channel dispatch with
// zero fallback, and atomic SentAsUser + sent_messages settlement for recall
// parity.
func (h *Manager) serveMessagingOutbound(w http.ResponseWriter, r *http.Request) {
	if refuseMessagingWrite(w, r) {
		return
	}
	source, convID, ok := validateMessagingOutboundPath(r)
	if !ok {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid messaging source or conversation id"))
		return
	}
	var in messagingOutboundRequest
	if err := decodeJSONBody(w, r, &in, maxMessagingOutboundBodyBytes); err != nil {
		writeBodyErr(w, err, errors.New("invalid outbound message body"))
		return
	}
	lang := i18n.OfWriter(w)
	selectedRaw := string(in.SelectedSender)
	if cleanSel := sanitizeOutboundNoSpaceToken(selectedRaw, maxMessagingSenderKeyBytes); cleanSel == "" || cleanSel != selectedRaw {
		writeErrorBody(w, http.StatusBadRequest, map[string]any{
			"code":      "invalid_sender_selection",
			"error":     i18n.T(lang, "assistant-outbound.invalid_sender_selection"),
			"delivered": "none",
			"retryable": false,
		})
		return
	}
	if !utf8.ValidString(in.Text) || strings.TrimSpace(in.Text) == "" || len(in.Text) > maxMessagingOutboundTextBytes {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("text must be non-empty UTF-8 within 16000 bytes"))
		return
	}
	rawClientID := in.ClientKey
	clientID := sanitizeOutboundNoSpaceToken(rawClientID, maxMessagingOutboundClientLen)
	if clientID == "" || clientID != rawClientID {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("client_id is required"))
		return
	}
	account := strings.TrimSpace(in.Account)
	if account != "" {
		account = sanitizeOutboundSourceAccount(account)
		if account == "" {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid account"))
			return
		}
	}
	replyTo := strings.TrimSpace(in.ReplyTo)
	if replyTo != "" {
		replyTo = sanitizeOutboundReplyTo(replyTo)
		if replyTo == "" {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid reply_to"))
			return
		}
	}
	if in.Thread && replyTo == "" {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("reply_to is required when thread is true"))
		return
	}
	cleanMentions, err := sanitizeMessagingMentions(in.Mentions)
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "bad_request", err)
		return
	}

	// Live server-side whitelist verification before claiming send or calling transport.
	ownerIdentity := h.messagingOwnerOutboundIdentity(r.Context())
	prep, err := h.outboundPrepare(r.Context(), assistantwire.InboxOutboundPrepareParams{
		Channel:         source,
		Target:          convID,
		Text:            in.Text,
		Mentions:        cleanMentions,
		DefaultIdentity: connectorwire.OutboundIdentity(ownerIdentity),
		ReplyTo:         replyTo,
		ReplyInThread:   in.Thread,
		SourceAccount:   account,
	})
	if err != nil {
		writeErrorBody(w, http.StatusBadRequest, map[string]any{
			"code":      "invalid_sender_selection",
			"error":     i18n.T(lang, "assistant-outbound.invalid_sender_selection"),
			"delivered": "none",
			"retryable": false,
		})
		return
	}
	var chosen *assistantwire.InboxOutboundOption
	for i := range prep.Options {
		if prep.Options[i].Key == in.SelectedSender {
			chosen = &prep.Options[i]
			break
		}
	}
	if chosen == nil || chosen.Disabled {
		writeErrorBody(w, http.StatusBadRequest, map[string]any{
			"code":      "invalid_sender_selection",
			"error":     i18n.T(lang, "assistant-outbound.invalid_sender_selection"),
			"delivered": "none",
			"retryable": false,
		})
		return
	}

	sendText := in.Text
	if chosen.Connector == "larkcli" {
		sendText = formatMessagingTextForLarkCLI(in.Text, cleanMentions)
		if len(sendText) > maxMessagingOutboundTextBytes {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("formatted message exceeds 16000 bytes"))
			return
		}
	}

	st, ok := h.store.(messagingOutboundAuditStore)
	if !ok {
		writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{
			"code":      assistantwire.CodeInboxSendUnrecorded,
			"error":     i18n.T(lang, "inbox-errors.send_unrecorded"),
			"delivered": "none",
			"retryable": true,
		})
		return
	}

	requestKey := messagingOutboundRequestKey(source, convID, clientID)
	claimKey := "messaging-outbound:" + requestKey
	state, err := st.ClaimSend(r.Context(), claimKey, "messaging", source+"/"+convID)
	if err != nil {
		writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{
			"code":      assistantwire.CodeInboxSendUnrecorded,
			"error":     i18n.T(lang, "inbox-errors.send_unrecorded"),
			"delivered": "none",
			"retryable": true,
		})
		return
	}
	if state == db.SendStateDelivered {
		writeJSON(w, messagingOutboundResponse{
			Already:   true,
			Outcome:   connectorwire.OutboundOutcomeAlreadyDelivered,
			Connector: chosen.Connector,
		})
		return
	}
	if state != "" {
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
		return
	}

	dispatchTarget := chosen.DispatchTarget
	if dispatchTarget == "" {
		dispatchTarget = convID
	}
	p := principalOf(r.Context())
	marshal := func(v any) json.RawMessage { raw, _ := json.Marshal(v); return raw }
	targetMeta := map[string]string{
		"chat":      dispatchTarget,
		"identity":  string(chosen.Identity),
		"connector": chosen.Connector,
	}
	through := map[string]string{
		"kind":            "user_direct",
		"surface":         "composer",
		"selected_sender": string(chosen.Key),
		"outcome":         "pending",
	}
	origin := map[string]string{
		"device_id": p.ID,
	}
	ledgerID, err := st.RecordSentAsUser(r.Context(), db.SentAsUser{
		At:         sentLedgerNow(),
		Connector:  chosen.Connector,
		Action:     "message_send",
		Text:       cutRunes(cleanText(sendText), connector.SentTextMost),
		Summary:    cutRunes(oneLine(cleanText(sendText)), sentSummaryMost),
		Target:     marshal(targetMeta),
		Origin:     marshal(origin),
		LetThrough: marshal(through),
	})
	if err != nil {
		_ = st.SettleSend(context.WithoutCancel(r.Context()), claimKey, "")
		writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{
			"code":      assistantwire.CodeInboxSendUnrecorded,
			"error":     i18n.T(lang, "inbox-errors.send_unrecorded"),
			"delivered": "none",
			"retryable": true,
		})
		return
	}

	sendReplyTo := replyTo
	if chosen.Connector != source {
		// Never forward a connector-private reply_to reference across
		// connectors. Plain quote-replies send as a new chat message;
		// reply_in_thread=true fails closed in outboundSend if ever reached.
		sendReplyTo = ""
	}
	// Once transport begins, run to completion even if the caller disconnects
	// so audit and idempotency state stay consistent with external delivery.
	sendRes, sendErr := h.outboundSend(context.WithoutCancel(r.Context()), assistantwire.InboxOutboundSendParams{
		Connector:      chosen.Connector,
		OptionKey:      chosen.OptionKey,
		RequestKey:     requestKey,
		Channel:        source,
		Target:         dispatchTarget,
		ResolvedTarget: chosen.ResolvedTarget,
		Text:           sendText,
		Mentions:       cleanMentions,
		ReplyTo:        sendReplyTo,
		ReplyInThread:  in.Thread,
	})

	auditOutcome := "failed_or_unknown"
	sendState := db.SendStateUnknown
	ref := ""
	recallAction := ""
	var targetMerge map[string]string
	if sendErr == nil {
		switch sendRes.Outcome {
		case connectorwire.OutboundOutcomeSent:
			auditOutcome = "sent"
			sendState = db.SendStateDelivered
			ref = proto.CleanMessageRef(sendRes.MessageRef)
			recallAction = sendRes.RecallAction
			targetMerge = sendRes.Target
		case connectorwire.OutboundOutcomeAlreadyDelivered:
			auditOutcome = "already_delivered"
			sendState = db.SendStateDelivered
			ref = proto.CleanMessageRef(sendRes.MessageRef)
			recallAction = sendRes.RecallAction
			targetMerge = sendRes.Target
		case connectorwire.OutboundOutcomeRefused:
			auditOutcome = "refused"
			sendState = ""
		case connectorwire.OutboundOutcomeUnavailable:
			auditOutcome = "unavailable"
			sendState = ""
		default:
			auditOutcome = "failed_or_unknown"
			sendState = db.SendStateUnknown
		}
	}

	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	var saveErr error
	if ss, ok := h.store.(messagingOutboundSettlementStore); ok {
		saveErr = ss.SetSentAsUserSettlement(saveCtx, ledgerID, auditOutcome, ref, recallAction, targetMerge)
	} else if os, ok := h.store.(messagingOutboundOutcomeStore); ok {
		saveErr = os.SetSentAsUserOutcome(saveCtx, ledgerID, auditOutcome)
	}
	if saveErr != nil {
		h.logf("messaging outbound: settle audit row %d: %v", ledgerID, saveErr)
		_ = st.SettleSend(saveCtx, claimKey, db.SendStateUnknown)
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
		return
	}
	if settleErr := st.SettleSend(saveCtx, claimKey, sendState); settleErr != nil {
		h.logf("messaging outbound: settle send claim %s: %v", claimKey, settleErr)
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
		return
	}

	if sendErr != nil {
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
		return
	}
	switch sendRes.Outcome {
	case connectorwire.OutboundOutcomeSent, connectorwire.OutboundOutcomeAlreadyDelivered:
		writeJSON(w, messagingOutboundResponse{
			MessageRef:      ref,
			MessageRefAlias: ref,
			Already:         sendRes.Outcome == connectorwire.OutboundOutcomeAlreadyDelivered,
			Outcome:         sendRes.Outcome,
			Connector:       chosen.Connector,
			LedgerRow:       ledgerID,
		})
	case connectorwire.OutboundOutcomeRefused:
		msg := sanitizeOutboundDisplay(sendRes.Reason, maxOutboundReasonRunes)
		if msg == "" {
			msg = i18n.T(lang, "assistant-outbound.outbound_send_refused")
		}
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      "outbound_send_refused",
			"error":     msg,
			"delivered": "none",
			"retryable": true,
		})
	case connectorwire.OutboundOutcomeUnavailable:
		msg := sanitizeOutboundDisplay(sendRes.Reason, maxOutboundReasonRunes)
		if msg == "" {
			msg = i18n.T(lang, "assistant-outbound.outbound_send_unavailable")
		}
		writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{
			"code":      "outbound_send_unavailable",
			"error":     msg,
			"delivered": "none",
			"retryable": true,
		})
	default:
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
	}
}
