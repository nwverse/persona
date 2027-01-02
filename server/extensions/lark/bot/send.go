package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"github.com/nwverse/persona/server/extensions/lark/formats"
)

var errNoOwner = ext.CannotSend("the bot has no paired owner yet")

type plannedSegment struct {
	kind    string // card | text | image | file
	uuid    string
	msgType string
	content string // known for text/card; empty for media until uploaded
	blob    *wire.ChannelBlob
	images  []wire.ChannelBlob
}

// planSegments fixes the deterministic order and per-segment uuid before any platform call. The index
// and type make the uuid stable across retries and distinct for text, images and files. A card or content
// encoding failure is returned before any receipt is occupied or platform request is made.
func (s *Service) planSegments(p wire.ChannelSendParams) ([]plannedSegment, error) {
	var segs []plannedSegment
	add := func(kind, msgType, content string, blob *wire.ChannelBlob) {
		uuid := formats.FeishuHashedKey("cs", p.Ref, strconv.Itoa(len(segs)), kind)
		segs = append(segs, plannedSegment{kind: kind, uuid: uuid, msgType: msgType, content: content, blob: blob})
	}
	if p.Kind == "answer" && len(p.Images) > 0 && !slices.ContainsFunc(p.Images, func(b wire.ChannelBlob) bool { return !strings.HasPrefix(b.Mime, "image/") }) {
		add("answer", "interactive", "", nil)
		segs[0].images = p.Images
		return segs, nil
	}
	if p.Ask != nil || p.Kind == "note" && (strings.HasSuffix(p.Ref, ":progress") || strings.HasSuffix(p.Ref, ":progress:replacement")) {
		card, err := s.cfg.renderCard(p.Text, p.Ask)
		if err != nil {
			return nil, err
		}
		add("card", "interactive", card, nil)
	} else if strings.TrimSpace(p.Text) != "" {
		b, err := json.Marshal(map[string]string{"text": p.Text})
		if err != nil {
			return nil, err
		}
		add("text", "text", string(b), nil)
	}
	for i := range p.Images {
		blob := p.Images[i]
		if strings.HasPrefix(strings.ToLower(blob.Mime), "image/") {
			add("image", "image", "", &blob)
		} else {
			add("file", "file", "", &blob)
		}
	}
	return segs, nil
}

func newSegmentDocs(plans []plannedSegment) []segmentDoc {
	segs := make([]segmentDoc, len(plans))
	for i, pl := range plans {
		segs[i] = segmentDoc{Index: i, Kind: pl.kind, UUID: pl.uuid, State: segPending}
	}
	return segs
}

// storedCardText is the question body kept for an ask card so an over click can
// take the buttons off without losing the text. Only button cards store it; it is
// clipped to the host's takeDown bound to keep the record within its value cap.
func storedCardText(p wire.ChannelSendParams) string {
	if p.Ask == nil || len(p.Ask.Actions) == 0 {
		return ""
	}
	return clipOverCardText(p.Text)
}

// send is the channel.send implementation. In-process singleflight plus the durable per-segment receipt
// guarantee each segment is actually sent at most once, including concurrent calls and restart.
func (s *Service) send(ctx context.Context, p wire.ChannelSendParams) (wire.ChannelSendResult, error) {
	if strings.TrimSpace(p.Ref) == "" {
		// The host requires a non-empty ref; reject before deriving the receipt key or touching storage.
		return wire.ChannelSendResult{}, &ext.Error{Code: "invalid_params", Message: "channel.send requires a ref"}
	}
	who, err := s.cfg.identity(ctx, "")
	if err != nil {
		return wire.ChannelSendResult{}, err
	}
	if p.ReplyTo == "" && who.Owner == "" {
		return wire.ChannelSendResult{}, errNoOwner
	}
	if strings.HasPrefix(p.Ref, "bg:") {
		v, err := s.visitor(ctx, p.ReplyTo)
		if err != nil {
			return wire.ChannelSendResult{}, err
		}
		if v.Message == "" || v.Message != p.ReplyTo || !who.Visitors[v.Chat] || v.Pair != who.Pair || who.Generation != v.Generation || p.Ask != nil || len(p.Images) > 0 || who.Owner == "" {
			return wire.ChannelSendResult{}, ext.CannotSend("visitor reply outside its original conversation")
		}
	}
	if p.Ask != nil && p.ReplyTo != "" {
		return wire.ChannelSendResult{}, ext.CannotSend("buttons require a private chat")
	}
	key := receiptKeyOf(p.Ref)

	s.sendMu.Lock()
	if call, ok := s.inflight[key]; ok {
		s.sendMu.Unlock()
		select {
		case <-call.done:
			return call.result, call.err
		case <-ctx.Done():
			return wire.ChannelSendResult{}, ctx.Err()
		}
	}
	call := &sendCall{done: make(chan struct{})}
	s.inflight[key] = call
	s.sendMu.Unlock()

	defer func() {
		s.sendMu.Lock()
		delete(s.inflight, key)
		s.sendMu.Unlock()
		close(call.done)
	}()

	call.result, call.err = s.sendOnce(ctx, p, key, who)
	return call.result, call.err
}

func (s *Service) sendOnce(ctx context.Context, p wire.ChannelSendParams, key string, who policy) (wire.ChannelSendResult, error) {
	// Plan and encode before touching storage or the platform: an encoding failure leaves no receipt.
	plans, err := s.planSegments(p)
	if err != nil {
		return wire.ChannelSendResult{}, err
	}
	if len(plans) == 0 {
		return wire.ChannelSendResult{}, errors.New("channel.send carried nothing to send")
	}
	fp, err := fingerprintOf(p)
	if err != nil {
		return wire.ChannelSendResult{}, err
	}

	doc, found, err := s.loadReceipt(ctx, key)
	if err != nil {
		return wire.ChannelSendResult{}, err
	}
	var segs []segmentDoc
	if found {
		if doc.Fingerprint != fp {
			return wire.ChannelSendResult{}, errFingerprintConflict
		}
		if doc.Pair != who.Pair || doc.Generation != who.Generation {
			if p.ReplyTo != "" || !doc.failedBeforePairing() {
				return wire.ChannelSendResult{}, errFingerprintConflict
			}
			doc.Pair, doc.Generation = who.Pair, who.Generation
		}
		if len(doc.Segments) != len(plans) {
			return wire.ChannelSendResult{}, errors.New("send receipt segment plan differs from payload")
		}
		segs = doc.Segments
		for _, seg := range segs {
			switch seg.State {
			case segUnknown, segSending:
				// sending is persisted immediately before dispatch, so it may have reached the platform;
				// never resume it. pending means the claim was stored but the request was never sent.
				return wire.ChannelSendResult{}, errors.New("send segment outcome unknown; not resending")
			}
		}
	} else {
		segs = newSegmentDocs(plans)
		doc = &receiptDoc{
			Ref: p.Ref, Fingerprint: fp, State: segSending, Segments: segs, At: s.cfg.now(),
			CardText: storedCardText(p), Pair: who.Pair, Generation: who.Generation,
		}
		if err := s.saveReceipt(ctx, key, doc, ""); err != nil {
			return wire.ChannelSendResult{}, err
		}
	}

	primaryID := ""
	allSent := true
	for _, seg := range segs {
		if seg.State != segSent {
			allSent = false
		} else if primaryID == "" {
			primaryID = seg.MessageID
		}
	}
	if allSent {
		// Completed replay: return the stored id without any platform call.
		return wire.ChannelSendResult{MessageID: primaryID}, nil
	}

	persist := func() error {
		doc.Segments = segs
		doc.At = s.cfg.now()
		return s.saveReceipt(ctx, key, doc, "")
	}

	// Phase 1: upload every media segment before sending the first message, so a later upload failure
	// cannot leave a partially sent message batch without a known upload set.
	for i, pl := range plans {
		if len(pl.images) > 0 {
			var keys []string
			for j := range pl.images {
				key, err := s.api().uploadBlob(ctx, plannedSegment{kind: "image", blob: &pl.images[j]})
				if err != nil {
					return wire.ChannelSendResult{}, err
				}
				keys = append(keys, key)
			}
			plans[i].content, err = cardWithImages(p.Text, nil, keys)
			if err != nil {
				return wire.ChannelSendResult{}, err
			}
		}
		if pl.blob == nil || segs[i].UploadKey != "" {
			continue
		}
		key, err := s.api().uploadBlob(ctx, pl)
		if err != nil {
			// No message segment has been dispatched in the upload phase, so every unsent segment is safe to retry.
			s.markAllFailed(doc, segs)
			_ = persist()
			return wire.ChannelSendResult{}, err
		}
		segs[i].UploadKey = key
		if err := persist(); err != nil {
			return wire.ChannelSendResult{}, err
		}
	}

	// Phase 2: send segments in order; earlier sent segments are never repeated.
	for i, pl := range plans {
		if segs[i].State == segSent {
			if primaryID == "" {
				primaryID = segs[i].MessageID
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			s.markFromFailed(doc, segs, i)
			_ = persist()
			return wire.ChannelSendResult{}, errors.Join(errDefiniteNotSent, err)
		}
		segs[i].State = segSending
		if err := persist(); err != nil {
			return wire.ChannelSendResult{}, err
		}

		content := pl.content
		if pl.blob != nil {
			if pl.kind == "image" {
				b, _ := json.Marshal(map[string]string{"image_key": segs[i].UploadKey})
				content = string(b)
			} else {
				b, _ := json.Marshal(map[string]string{"file_key": segs[i].UploadKey})
				content = string(b)
			}
		}

		mid, err := s.dispatchSegment(ctx, p, pl, content, who.Owner)
		if err != nil {
			state, reason := classifySendError(err)
			segs[i].State = state
			doc.State = state
			if state == segFailed {
				// Later segments were not sent; mark them retryable. An unknown segment already blocks them.
				s.markFromFailed(doc, segs, i+1)
			}
			doc.Err = clip(reason, 300)
			_ = persist()
			if pl.kind == "card" && state == segFailed && primaryID == "" {
				// The question card was definitively refused and nothing was sent: the hub asks in text.
				return wire.ChannelSendResult{}, ext.NoButtons(reason)
			}
			return wire.ChannelSendResult{}, err
		}

		segs[i].State = segSent
		segs[i].MessageID = mid
		if primaryID == "" {
			// Receipt and reverse index commit together so a crash cannot leave edit without a kind.
			doc.MessageID = mid
			if err := s.saveReceipt(ctx, key, doc, mid); err != nil {
				s.cfg.logf("lark bot: record receipt with index: %v", err)
			}
			primaryID = mid
		} else if err := persist(); err != nil {
			// The message was sent; a stale claim only blocks a later resend, which is safe.
			s.cfg.logf("lark bot: record segment receipt: %v", err)
		}
	}

	doc.State = segSent
	doc.MessageID = primaryID
	doc.Err = ""
	_ = persist()
	return wire.ChannelSendResult{MessageID: primaryID}, nil
}

// Older senders claimed the ref before checking for an owner. A failed batch can still contain sent segments.
func (d *receiptDoc) failedBeforePairing() bool {
	if d.Pair != "" || d.State != segFailed || d.MessageID != "" {
		return false
	}
	for _, seg := range d.Segments {
		if seg.State != segFailed || seg.MessageID != "" {
			return false
		}
	}
	return true
}

func (s *Service) dispatchSegment(ctx context.Context, p wire.ChannelSendParams, pl plannedSegment, content, owner string) (string, error) {
	api := s.api()
	if p.ReplyTo != "" {
		// Do not set reply_in_thread: when the anchor is already a topic message, Feishu replies in
		// that topic by default. This keeps replies working with send-only scopes; the default was
		// verified against the official reply API documentation, not against a live tenant.
		return api.replyMessage(ctx, p.ReplyTo, pl.msgType, content, pl.uuid)
	}

	return api.sendMessage(ctx, "open_id", owner, pl.msgType, content, pl.uuid)
}

// markFromFailed marks index i and every later, not-yet-sent segment failed (definitely not sent).
func (s *Service) markFromFailed(doc *receiptDoc, segs []segmentDoc, from int) {
	for i := from; i < len(segs); i++ {
		if segs[i].State != segSent {
			segs[i].State = segFailed
		}
	}
	doc.State = segFailed
}

func (s *Service) markAllFailed(doc *receiptDoc, segs []segmentDoc) {
	s.markFromFailed(doc, segs, 0)
}

// edit implements channel.edit. Text messages use the message PUT API; cards use the card PATCH API.
func (s *Service) edit(ctx context.Context, p wire.ChannelEditParams) error {
	content, card, err := s.editContent(ctx, p.MessageID, p.Text)
	if err != nil {
		return err
	}
	api := s.api()
	if card {
		if err := api.updateCardMessage(ctx, p.MessageID, content); err != nil {
			return err
		}
	} else {
		if err := api.updateTextMessage(ctx, p.MessageID, content); err != nil {
			return err
		}
	}
	// The edit replaces the card text, so the stored question body is no longer needed.
	if card {
		s.clearCardText(ctx, p.MessageID)
	}
	return nil
}

func (s *Service) editContent(ctx context.Context, messageID, text string) (content string, card bool, err error) {
	kind, found, err := s.segmentKindForMessage(ctx, messageID)
	if err != nil {
		return "", false, err
	}
	if !found {
		// The kind is unknown (older/missing receipt); never guess text and PATCH the wrong API.
		return "", false, errors.New("cannot determine sent message kind for edit")
	}
	if kind == "card" || kind == "answer" {
		rendered, rerr := renderCard(text, nil)
		if rerr != nil {
			return "", false, rerr
		}
		return rendered, true, nil
	}
	b, _ := json.Marshal(map[string]string{"text": text})
	return string(b), false, nil
}

// ChannelHandler answers the hub's channel namespace calls. It is wired into program.go only when the
// contribution is active (P5); until then the package has no entry point.
func (s *Service) ChannelHandler() ext.Handler {
	return func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case "send":
			var p wire.ChannelSendParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			return s.send(ctx, p)
		case "edit":
			var p wire.ChannelEditParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			return struct{}{}, s.edit(ctx, p)
		default:
			return nil, &ext.Error{Code: "unknown_method", Message: "unknown channel method"}
		}
	}
}

// classifySendError decides whether a message request outcome is unknown (never resend) or a definite
// refusal/not-sent (the same segment may be retried).
func classifySendError(err error) (string, string) {
	if errors.Is(err, errDefiniteNotSent) {
		return segFailed, err.Error()
	}
	var pe *platformError
	if errors.As(err, &pe) {
		switch {
		case pe.transport:
			return segUnknown, pe.Error()
		case pe.status >= 500 || pe.code == codeMessageBeingSent || pe.code == codePlatformInternalError:
			return segUnknown, pe.Error()
		case pe.status == http.StatusTooManyRequests ||
			pe.code == botcodec.CodeRateLimited || pe.code == botcodec.CodeChatRateLimited || pe.code == codeOpRateLimited ||
			pe.status >= 400 ||
			(pe.status >= 200 && pe.status < 300 && pe.code != 0):
			return segFailed, pe.Error()
		}
	}
	return segUnknown, err.Error()
}

type platformError struct {
	status    int
	code      int
	msg       string
	transport bool
	header    http.Header
}

func (e *platformError) Error() string {
	if e.transport {
		return "lark bot: platform transport error"
	}
	return fmt.Sprintf("lark bot: HTTP %d code %d: %s", e.status, e.code, e.msg)
}

const (
	codeMessageBeingSent      = botcodec.CodeMessageBeingSent
	codeOpRateLimited         = botcodec.CodeOpRateLimited
	codePlatformInternalError = botcodec.CodePlatformInternalError
)

type feishuAPI struct {
	domain   string
	http     *http.Client
	platform Platform
	now      func() time.Time
	wait     func(ctx context.Context, d time.Duration) error
}

const (
	// sendMaxAttempts bounds the message POSTs in one host invocation: the first
	// attempt plus at most two retries. The stable uuid makes every attempt idempotent.
	sendMaxAttempts = 3
	// sendRetryBudget caps the cumulative retry wait inside one send call. When the
	// platform-named window does not fit the remaining budget, the call stops without
	// another request rather than retrying into an open throttle (same rule as the
	// built-in feishubot client's server-named-wait cap).
	sendRetryBudget = 5 * time.Second
	// sendChatLimitWindow is the minimum wait for Feishu 230020 per-chat throttling.
	sendChatLimitWindow = time.Second
)

// sendBackoff is the local floor between attempts; the server-named Retry-After /
// ratelimit-reset wait from botcodec.RetryWait wins when it is longer.
var sendBackoff = []time.Duration{200 * time.Millisecond, 500 * time.Millisecond}

func (s *Service) api() *feishuAPI {
	return &feishuAPI{
		domain: s.cfg.domain, http: s.cfg.httpClient, platform: s.cfg.platform,
		now: s.cfg.now, wait: s.cfg.wait,
	}
}

func (a *feishuAPI) token(ctx context.Context) (string, error) {
	token, _, err := a.platform.TenantToken(ctx)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errDefiniteNotSent, err)
	}
	return token, nil
}

func (a *feishuAPI) do(ctx context.Context, method, path string, query url.Values, body []byte, contentType string) ([]byte, error) {
	token, err := a.token(ctx)
	if err != nil {
		return nil, err
	}
	u := strings.TrimRight(a.domain, "/") + path
	if query != nil {
		u += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, &platformError{transport: true, msg: err.Error()}
	}
	defer resp.Body.Close()
	header := resp.Header.Clone()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, &platformError{transport: true, header: header, msg: err.Error()}
	}
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, &platformError{status: resp.StatusCode, transport: true, header: header, msg: "invalid platform response"}
	}
	if resp.StatusCode/100 != 2 || env.Code != 0 {
		return nil, &platformError{status: resp.StatusCode, code: env.Code, header: header, msg: clip(env.Msg, 200)}
	}
	return env.Data, nil
}

// doSend posts a uuid-bearing message create/reply request with bounded in-call retries.
// The same uuid and body are reused on every attempt, so Feishu deduplicates a request that
// actually landed. A request without a uuid is not safe to repeat and is sent once.
func (a *feishuAPI) doSend(ctx context.Context, path string, query url.Values, body []byte, uuid string) ([]byte, error) {
	if uuid == "" {
		return a.do(ctx, http.MethodPost, path, query, body, "application/json; charset=utf-8")
	}
	var lastErr, uncertainErr error
	var waited time.Duration
	terminalErr := func(err error) error {
		if uncertainErr != nil {
			return uncertainErr
		}
		return err
	}
	for attempt := 0; attempt < sendMaxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data, err := a.do(ctx, http.MethodPost, path, query, body, "application/json; charset=utf-8")
		if err == nil {
			return data, nil
		}
		lastErr = err
		if state, _ := classifySendError(err); state == segUnknown && uncertainErr == nil {
			uncertainErr = err
		}
		// A canceled call wins immediately; no wait or further attempt can help.
		if ctx.Err() != nil || !sendErrorRetryable(err) || attempt+1 >= sendMaxAttempts {
			return nil, terminalErr(err)
		}
		delay := sendRetryDelay(err, attempt)
		if remaining := sendRetryBudget - waited; delay > remaining {
			// The platform's throttle window is longer than this call's wait budget; stop
			// without another request instead of retrying before the window resets.
			return nil, terminalErr(err)
		}
		wait := a.wait
		if wait == nil {
			wait = waitTimer
		}
		if waitErr := wait(ctx, delay); waitErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, waitErr
		}
		waited += delay
	}
	return nil, terminalErr(lastErr)
}

// sendErrorRetryable reports whether a message request failure is transient enough to repeat
// within the same call. Monthly quota exhaustion (99991403) and every other client/4xx error
// fail immediately; the same-set codes are retried even when Feishu returns them on HTTP 200.
func sendErrorRetryable(err error) bool {
	if errors.Is(err, errDefiniteNotSent) {
		// Token acquisition already exhausted its own retry ladder; the request was never sent.
		return false
	}
	var pe *platformError
	if !errors.As(err, &pe) {
		return false
	}
	switch {
	case pe.code == botcodec.CodeMonthlyQuotaExceeded:
		return false
	case pe.transport:
		return true
	case pe.status == http.StatusTooManyRequests || pe.status >= 500:
		return true
	}
	switch pe.code {
	case botcodec.CodeRateLimited,
		botcodec.CodeOpRateLimited,
		botcodec.CodeChatRateLimited,
		botcodec.CodeMessageBeingSent,
		botcodec.CodePlatformInternalError:
		return true
	default:
		return false
	}
}

// sendRetryDelay is the local backoff floor and the server-named wait from RetryWait, whichever
// is longer. The chat window applies to 230020.
func sendRetryDelay(err error, attempt int) time.Duration {
	after := time.Duration(0)
	var pe *platformError
	if errors.As(err, &pe) {
		after = botcodec.RetryWait(pe.header, pe.status, pe.code, sendChatLimitWindow)
	}
	base := sendBackoff[min(attempt, len(sendBackoff)-1)]
	return max(base, after)
}

func (a *feishuAPI) sendMessage(ctx context.Context, idType, receiveID, msgType, content, uuid string) (string, error) {
	in := map[string]string{"receive_id": receiveID, "msg_type": msgType, "content": content, "uuid": uuid}
	body, _ := json.Marshal(in)
	data, err := a.doSend(ctx, "/open-apis/im/v1/messages",
		url.Values{"receive_id_type": {idType}}, body, uuid)
	if err != nil {
		return "", err
	}
	var out struct {
		MessageID string `json:"message_id"`
	}
	if json.Unmarshal(data, &out) != nil || out.MessageID == "" {
		return "", &platformError{status: 200, transport: true, msg: "missing message_id"}
	}
	return out.MessageID, nil
}

func (a *feishuAPI) replyMessage(ctx context.Context, messageID, msgType, content, uuid string) (string, error) {
	in := map[string]string{"msg_type": msgType, "content": content, "uuid": uuid}
	body, _ := json.Marshal(in)
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/reply"
	data, err := a.doSend(ctx, path, nil, body, uuid)
	if err != nil {
		return "", err
	}
	var out struct {
		MessageID string `json:"message_id"`
	}
	if json.Unmarshal(data, &out) != nil || out.MessageID == "" {
		return "", &platformError{status: 200, transport: true, msg: "missing message_id"}
	}
	return out.MessageID, nil
}

// updateTextMessage edits a text message with the PUT update-message API and its msg_type.
func (a *feishuAPI) updateTextMessage(ctx context.Context, messageID, textContent string) error {
	body, _ := json.Marshal(map[string]string{"msg_type": "text", "content": textContent})
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID)
	_, err := a.do(ctx, http.MethodPut, path, nil, body, "application/json; charset=utf-8")
	return err
}

// updateCardMessage replaces an interactive card through the PATCH card-update API.
func (a *feishuAPI) updateCardMessage(ctx context.Context, messageID, cardJSON string) error {
	body, _ := json.Marshal(map[string]string{"content": cardJSON})
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID)
	_, err := a.do(ctx, http.MethodPatch, path, nil, body, "application/json; charset=utf-8")
	return err
}

func clip(s string, n int) string {
	return botcodec.TruncateUTF8Bytes(s, n)
}
