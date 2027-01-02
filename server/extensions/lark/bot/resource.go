package bot

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"github.com/nwverse/persona/server/extensions/lark/formats"
)

const (
	// Feishu IM resource download refusal codes (never retried, even on 5xx/429 wrappers).
	codeResourceTooLarge      = 234037
	codeResourceExternalGroup = 234009
	codeResourceRestricted    = 234038

	// Feishu tenant token refreshable error codes.
	codeTokenInvalid = 99991661
	codeTokenExpired = 99991663
	codeTokenMissing = 99991664

	defaultResourceTimeout = 15 * time.Second
	resourceMaxAttempts    = 3
	resourceRetryBudget    = 5 * time.Second
	maxQuoteBytes          = 4000
	maxMessageReadBytes    = 8 << 20
	maxErrorBodyBytes      = 1 << 20

	maxInboundWorkers      = 8
	maxInboundPending      = 64
	maxSeenInboundEntries  = 2048
	seenInboundTTL         = 30 * time.Minute
	defaultForwardNoteWait = 3 * time.Second
	carriedForwardTTL      = 10 * time.Minute
	maxCarriedEntries      = 256
)

var (
	resourceBackoff       = []time.Duration{200 * time.Millisecond, 500 * time.Millisecond}
	errResourceTooLarge   = errors.New("lark bot: resource exceeds size limit")
	errResourceRestricted = errors.New("lark bot: resource download restricted")
	errInboundOverloaded  = errors.New("lark bot: inbound worker queue full")
)

type seenEntry struct {
	at       time.Time
	inFlight bool
}

type pendingForward struct {
	until   time.Time
	settled chan struct{}
	over    bool
	noteID  string
}

func (f *pendingForward) settle(noteID string) {
	if !f.over {
		f.over = true
		f.noteID = noteID
		close(f.settled)
	}
}

type inboundMedia struct {
	messageID string
	kind      string // "image" | "file"
	key       string
	name      string
	quoted    bool
}

type getAttemptResult struct {
	header    http.Header
	status    int
	code      int
	transport bool
	noRetry   bool
	err       error
}

func tokenGone(code int) bool {
	return code == codeTokenInvalid || code == codeTokenExpired || code == codeTokenMissing
}

func resourceErrorRetryable(status, code int, transport bool) bool {
	if code == codeResourceTooLarge || code == codeResourceExternalGroup ||
		code == codeResourceRestricted || code == botcodec.CodeMonthlyQuotaExceeded ||
		status == http.StatusRequestEntityTooLarge {
		return false
	}
	if transport || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError {
		return true
	}
	return code == botcodec.CodeRateLimited || code == botcodec.CodeOpRateLimited || code == botcodec.CodePlatformInternalError
}

func (a *feishuAPI) doGetRetry(ctx context.Context, attemptFn func(tok string) getAttemptResult) error {
	var lastErr error
	var waited time.Duration
	refreshed, waits := false, 0
	for attempt := 0; attempt < resourceMaxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		tok, err := a.token(ctx)
		if err != nil {
			return scrubError(err, "")
		}
		res := attemptFn(tok)
		if res.err == nil {
			return nil
		}
		lastErr = res.err
		if res.noRetry {
			return res.err
		}
		if tokenGone(res.code) && !refreshed && attempt+1 < resourceMaxAttempts {
			refreshed = true
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !resourceErrorRetryable(res.status, res.code, res.transport) || attempt+1 >= resourceMaxAttempts {
			return res.err
		}
		after := botcodec.RetryWait(res.header, res.status, res.code, 0)
		delay := max(resourceBackoff[min(waits, len(resourceBackoff)-1)], after)
		if remaining := resourceRetryBudget - waited; delay > remaining {
			return res.err
		}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < delay {
			return res.err
		}
		wait := a.wait
		if wait == nil {
			wait = waitTimer
		}
		if waitErr := wait(ctx, delay); waitErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return waitErr
		}
		waited += delay
		waits++
	}
	return lastErr
}

// downloadResource downloads one image or file attached to messageID with a hard byte bound
// and bounded transient retries honoring ctx and Retry-After / X-Ogw-Ratelimit-Reset headers.
func (a *feishuAPI) downloadResource(ctx context.Context, messageID, key, kind string, limit int64) ([]byte, string, error) {
	if messageID == "" || key == "" || (kind != "image" && kind != "file") || limit <= 0 {
		return nil, "", errors.New("lark bot: invalid resource request")
	}
	rawURL := strings.TrimRight(a.domain, "/") + "/open-apis/im/v1/messages/" +
		url.PathEscape(messageID) + "/resources/" + url.PathEscape(key) + "?type=" + url.QueryEscape(kind)

	var data []byte
	var ct string
	err := a.doGetRetry(ctx, func(tok string) getAttemptResult {
		b, mimeType, res := a.downloadResourceOnce(ctx, rawURL, tok, limit)
		if res.err == nil {
			data, ct = b, mimeType
		}
		return res
	})
	return data, ct, err
}

func (a *feishuAPI) downloadResourceOnce(ctx context.Context, rawURL, tok string, limit int64) ([]byte, string, getAttemptResult) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", getAttemptResult{noRetry: true, err: scrubError(err, tok)}
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, "", getAttemptResult{transport: true, err: &platformError{transport: true, msg: scrubSecret(err.Error(), tok)}}
	}
	defer resp.Body.Close()
	header, status := resp.Header.Clone(), resp.StatusCode

	// Only a non-200 status is an error: a 200 body is the raw resource bytes whatever its Content-Type.
	if status != http.StatusOK {
		var env struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, maxErrorBodyBytes)).Decode(&env)
		msg := scrubSecret(env.Msg, tok)
		if msg == "" {
			msg = http.StatusText(status)
		}
		pe := &platformError{status: status, code: env.Code, msg: msg, header: header}
		if env.Code == codeResourceTooLarge || status == http.StatusRequestEntityTooLarge {
			return nil, "", getAttemptResult{header: header, status: status, code: env.Code, noRetry: true, err: fmt.Errorf("%w: %w", errResourceTooLarge, pe)}
		}
		if env.Code == codeResourceExternalGroup || env.Code == codeResourceRestricted {
			return nil, "", getAttemptResult{header: header, status: status, code: env.Code, noRetry: true, err: fmt.Errorf("%w: %w", errResourceRestricted, pe)}
		}
		return nil, "", getAttemptResult{header: header, status: status, code: env.Code, err: pe}
	}

	if resp.ContentLength > limit {
		return nil, "", getAttemptResult{header: header, status: status, noRetry: true, err: errResourceTooLarge}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, "", getAttemptResult{header: header, status: status, transport: true, err: &platformError{transport: true, header: header, msg: scrubSecret(err.Error(), tok)}}
	}
	if int64(len(body)) > limit {
		return nil, "", getAttemptResult{header: header, status: status, noRetry: true, err: errResourceTooLarge}
	}
	return body, resp.Header.Get("Content-Type"), getAttemptResult{header: header, status: status}
}

// getMessage fetches message items (including merge_forward children) from GET /open-apis/im/v1/messages/:id
// with bounded transient retries and token scrubbing.
func (a *feishuAPI) getMessage(ctx context.Context, messageID string, userCardContent bool) ([]formats.ForwardItem, error) {
	if messageID == "" {
		return nil, errors.New("lark bot: empty message_id")
	}
	q := url.Values{"user_id_type": {"open_id"}}
	if userCardContent {
		q.Set("card_msg_content_type", "user_card_content")
	}
	rawURL := strings.TrimRight(a.domain, "/") + "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "?" + q.Encode()

	var rawData json.RawMessage
	err := a.doGetRetry(ctx, func(tok string) getAttemptResult {
		d, res := a.getMessageOnce(ctx, rawURL, tok)
		if res.err == nil {
			rawData = d
		}
		return res
	})
	if err != nil {
		return nil, err
	}
	return formats.ParseForwardItemsResponse(rawData)
}

func (a *feishuAPI) getMessageOnce(ctx context.Context, rawURL, tok string) (json.RawMessage, getAttemptResult) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, getAttemptResult{noRetry: true, err: scrubError(err, tok)}
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, getAttemptResult{transport: true, err: &platformError{transport: true, msg: scrubSecret(err.Error(), tok)}}
	}
	defer resp.Body.Close()
	header, status := resp.Header.Clone(), resp.StatusCode

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMessageReadBytes))
	if err != nil {
		return nil, getAttemptResult{header: header, status: status, transport: true, err: &platformError{transport: true, header: header, msg: scrubSecret(err.Error(), tok)}}
	}
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		retryable := status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
		return nil, getAttemptResult{header: header, status: status, transport: retryable, err: &platformError{status: status, transport: retryable, header: header, msg: "invalid platform response"}}
	}
	if status/100 != 2 || env.Code != 0 {
		msg := scrubSecret(env.Msg, tok)
		if msg == "" {
			msg = http.StatusText(status)
		}
		return nil, getAttemptResult{header: header, status: status, code: env.Code, err: &platformError{status: status, code: env.Code, header: header, msg: msg}}
	}
	return env.Data, getAttemptResult{header: header, status: status}
}

func (s *Service) resourceContext(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := s.cfg.resourceTimeout
	if timeout <= 0 {
		timeout = defaultResourceTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

func (s *Service) fetchMessageItems(ctx context.Context, messageID string, userCardContent bool) ([]formats.ForwardItem, error) {
	rctx, cancel := s.resourceContext(ctx)
	defer cancel()
	return s.api().getMessage(rctx, messageID, userCardContent)
}

// expandMergeForward expands a merge_forward message into plain text via formats.ExpandMergeForward
// without recursively downloading child attachments.
func (s *Service) expandMergeForward(ctx context.Context, containerID string, existing []formats.ForwardItem) (string, error) {
	res, err := formats.ExpandMergeForward(
		containerID, existing,
		func(userCardContent bool) ([]formats.ForwardItem, error) {
			return s.fetchMessageItems(ctx, containerID, userCardContent)
		},
		func(item formats.ForwardItem, _ int, nested bool) string {
			body := formats.FormatForwardBody(item, nested, s.message("forward_image"))
			who := s.message("forward_user_sender")
			if strings.EqualFold(strings.TrimSpace(item.SenderType()), "app") {
				who = s.message("forward_bot_sender")
			}
			if at := item.At(); !at.IsZero() {
				return fmt.Sprintf("[%s] %s: %s", at.UTC().Format("01-02 15:04"), who, body)
			}
			return who + ": " + body
		},
		s.message("forward_clipped"),
		s.message("forward_empty"),
	)
	if err != nil {
		return "", err
	}
	return res.Text(), nil
}

// resolveQuote reads a quoted parent message and populates msg.Quote (or msg.Forward when replying
// to a merge_forward) plus any downloadable quoted images/files. Read failures are logged and never
// drop the owner's message; if the parent was a suppressed private forward carried by this note,
// an unsupported notice is added so the missing history is visible.
func (s *Service) resolveQuote(ctx context.Context, parentID, msgType string, msg *wire.ChannelMessage) ([]inboundMedia, error) {
	items, err := s.fetchMessageItems(ctx, parentID, false)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		s.cfg.logf("lark bot: read quoted message: %v", err)
		if s.isCarriedForward(parentID) {
			msg.Unsupported = append(msg.Unsupported, s.message("unsupported_forward"))
		}
		return nil, nil
	}
	if len(items) == 0 || items[0].Deleted() {
		return nil, nil
	}
	parent := items[0]
	if strings.EqualFold(strings.TrimSpace(parent.MsgType()), "merge_forward") {
		if msg.Forward == "" {
			if canBeForwardNote(msgType, msg.Text, parentID) {
				s.markCarriedForward(parentID)
			}
			text, ferr := s.expandMergeForward(ctx, parentID, items)
			if ferr != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				s.cfg.logf("lark bot: expand quoted merge_forward: %v", ferr)
				msg.Unsupported = append(msg.Unsupported, s.message("unsupported_forward"))
			} else {
				msg.Forward = text
			}
			if msgType == "text" {
				msg.Text = forwardNoteText(msg.Text)
			}
		}
		return nil, nil
	}
	quotedText := formats.ResolveQuotedItemText(parent, func() ([]formats.ForwardItem, error) {
		return s.fetchMessageItems(ctx, parentID, true)
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if q := strings.TrimSpace(quotedText); q != "" {
		msg.Quote = clip(q, maxQuoteBytes)
	}
	return extractQuotedMedia(parentID, parent), nil
}

// canBeForwardNote reports whether a private reply can carry a merged forward's note
// (non-empty text or post reply that is not a bot command).
func canBeForwardNote(msgType, text, parentID string) bool {
	if parentID == "" || (msgType != "text" && msgType != "post") {
		return false
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	// i18n-ignore: full-width slash command prefix typed by users
	return !strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, "／")
}

// forwardNoteText unwraps Feishu's <p>...</p> paragraph wrappers from a forward-with-note reply,
// preserving the original text whenever anything sits outside the wrappers.
func forwardNoteText(text string) string {
	var paragraphs []string
	rest := strings.TrimSpace(text)
	for strings.HasPrefix(rest, "<p>") {
		paragraph, tail, ok := strings.Cut(rest[len("<p>"):], "</p>")
		if !ok || strings.Contains(paragraph, "<p>") {
			return text
		}
		paragraphs = append(paragraphs, paragraph)
		rest = strings.TrimSpace(tail)
	}
	if len(paragraphs) == 0 || rest != "" {
		return text
	}
	return strings.TrimSpace(strings.Join(paragraphs, "\n"))
}

func (s *Service) markCarriedForward(forwardID string) {
	if forwardID == "" {
		return
	}
	s.inboundMu.Lock()
	defer s.inboundMu.Unlock()
	now := s.cfg.now()
	pruneTimestampMap(s.carriedForwards, now, carriedForwardTTL, maxCarriedEntries)
	s.carriedForwards[forwardID] = now
}

func (s *Service) isCarriedForward(forwardID string) bool {
	if forwardID == "" {
		return false
	}
	s.inboundMu.Lock()
	defer s.inboundMu.Unlock()
	t, ok := s.carriedForwards[forwardID]
	return ok && s.cfg.now().Sub(t) <= carriedForwardTTL
}

func pruneTimestampMap(m map[string]time.Time, now time.Time, ttl time.Duration, maxEntries int) {
	for k, t := range m {
		if now.Sub(t) > ttl {
			delete(m, k)
		}
	}
	for len(m) > maxEntries {
		var oldestKey string
		var oldestTime time.Time
		first := true
		for k, t := range m {
			if first || t.Before(oldestTime) {
				oldestKey, oldestTime, first = k, t, false
			}
		}
		delete(m, oldestKey)
	}
}

func pruneSeenInbound(m map[string]seenEntry, now time.Time) {
	for k, e := range m {
		if !e.inFlight && now.Sub(e.at) > seenInboundTTL {
			delete(m, k)
		}
	}
	for len(m) > maxSeenInboundEntries {
		var oldestKey string
		var oldestTime time.Time
		found := false
		for k, e := range m {
			if e.inFlight {
				continue
			}
			if !found || e.at.Before(oldestTime) {
				oldestKey, oldestTime, found = k, e.at, true
			}
		}
		if !found {
			break
		}
		delete(m, oldestKey)
	}
}

func extractQuotedMedia(parentID string, item formats.ForwardItem) []inboundMedia {
	msgType := strings.ToLower(strings.TrimSpace(item.MsgType()))
	if msgType != "image" && msgType != "file" && msgType != "post" {
		return nil
	}
	var out []inboundMedia
	for _, att := range formats.ExtractForwardMedia(msgType, item.Content()) {
		if msgType == "post" && att.Kind() != "image" {
			continue
		}
		out = append(out, inboundMedia{messageID: parentID, kind: att.Kind(), key: att.Key(), name: att.Name(), quoted: true})
	}
	return out
}

// attachMedia downloads each image/file within the per-item (3 MiB / 50 MiB), count (4 images),
// and total message (40 MiB) bounds, recording refusals, limit hits, or failures in msg.Unsupported
// instead of silently dropping the message.
func (s *Service) attachMedia(ctx context.Context, msg *wire.ChannelMessage, media []inboundMedia) error {
	remaining := int64(maxMessageBlobBytes)
	api := s.api()
	for _, md := range media {
		if err := ctx.Err(); err != nil {
			return err
		}
		if md.kind != "image" && md.kind != "file" {
			continue
		}
		isImage := md.kind == "image"
		if isImage && len(msg.Images) >= maxImagesPerMessage {
			msg.Unsupported = append(msg.Unsupported, s.message("unsupported_extra_images"))
			continue
		}
		itemCap := int64(maxFileBytes)
		label := safeUploadFileName(md.name)
		if isImage {
			itemCap, label = int64(maxImageBytes), md.name
		}
		limit := min(itemCap, remaining)
		if limit <= 0 {
			if isImage {
				msg.Unsupported = append(msg.Unsupported, s.message("unsupported_total_too_large"))
			} else {
				msg.Unsupported = append(msg.Unsupported, fmt.Sprintf(s.message("unsupported_file_total_too_large"), label))
			}
			continue
		}
		rctx, cancel := s.resourceContext(ctx)
		data, ct, err := api.downloadResource(rctx, md.messageID, md.key, md.kind, limit)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			msg.Unsupported = append(msg.Unsupported, s.mediaFailureNote(isImage, label, err, limit, itemCap))
			continue
		}
		remaining -= int64(len(data))
		if isImage {
			msg.Images = append(msg.Images, wire.ChannelBlob{
				Name: label, Mime: detectImageMIME(ct, data), Data: base64.StdEncoding.EncodeToString(data),
			})
		} else {
			msg.Files = append(msg.Files, wire.ChannelBlob{
				Name: label, Mime: detectFileMIME(ct, label, data), Data: base64.StdEncoding.EncodeToString(data),
			})
		}
	}
	return nil
}

func (s *Service) mediaFailureNote(isImage bool, label string, err error, limit, itemCap int64) string {
	var pe *platformError
	hasPlatformErr := errors.As(err, &pe)
	var key string
	switch {
	case errors.Is(err, errResourceTooLarge):
		if !hasPlatformErr && limit < itemCap {
			if isImage {
				return s.message("unsupported_total_too_large")
			}
			key = "unsupported_file_total_too_large"
		} else if isImage {
			return s.message("unsupported_image_too_large")
		} else {
			key = "unsupported_file_too_large"
		}
	case errors.Is(err, errResourceRestricted):
		if isImage {
			return s.message("unsupported_image_restricted")
		}
		key = "unsupported_file_restricted"
	default:
		if isImage {
			s.cfg.logf("lark bot: download image: %v", err)
			return s.message("unsupported_image_failed")
		}
		s.cfg.logf("lark bot: download file: %v", err)
		key = "unsupported_file_failed"
	}
	return fmt.Sprintf(s.message(key), label)
}

func normalizeMIME(raw string) string {
	m := strings.ToLower(strings.TrimSpace(raw))
	if i := strings.IndexByte(m, ';'); i >= 0 {
		m = strings.TrimSpace(m[:i])
	}
	return m
}

func detectImageMIME(contentType string, data []byte) string {
	if ct := normalizeMIME(contentType); strings.HasPrefix(ct, "image/") {
		return ct
	}
	if det := normalizeMIME(http.DetectContentType(data)); strings.HasPrefix(det, "image/") {
		return det
	}
	return "image/png"
}

func detectFileMIME(contentType, name string, data []byte) string {
	if ct := normalizeMIME(contentType); ct != "" && ct != "application/octet-stream" {
		return ct
	}
	if det := normalizeMIME(http.DetectContentType(data)); det != "" && det != "application/octet-stream" {
		return det
	}
	if extMIME := normalizeMIME(mime.TypeByExtension(strings.ToLower(path.Ext(name)))); extMIME != "" {
		return extMIME
	}
	return "application/octet-stream"
}

func scrubError(err error, token string) error {
	if err == nil {
		return nil
	}
	var pe *platformError
	if errors.As(err, &pe) {
		return err
	}
	return errors.New(scrubSecret(err.Error(), token))
}

// scrubSecret strips URLs with query/credentials, bearer tokens and the active tenant token from
// diagnostic strings so secrets never enter logs or errors.
func scrubSecret(s, token string) string {
	s = sanitizeURLsInText(s)
	if token != "" {
		s = strings.ReplaceAll(s, token, "[redacted]")
	}
	s = redactBearerTokens(s)
	return clip(s, 200)
}

func redactBearerTokens(s string) string {
	lower := strings.ToLower(s)
	const needle = "bearer "
	if !strings.Contains(lower, needle) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		idx := strings.Index(lower[i:], needle)
		if idx < 0 {
			b.WriteString(s[i:])
			break
		}
		b.WriteString(s[i : i+idx+len(needle)])
		j := i + idx + len(needle)
		for j < len(s) && s[j] == ' ' {
			j++
		}
		tokStart := j
		for j < len(s) && s[j] > ' ' && !strings.ContainsRune(`"',;)]}`, rune(s[j])) {
			j++
		}
		if j > tokStart {
			b.WriteString("[redacted]")
		}
		i = j
	}
	return b.String()
}

func sanitizeMsgType(raw string) string {
	cleaned := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return -1
	}, strings.TrimSpace(raw))
	if cleaned == "" {
		return "unknown"
	}
	return clip(strings.ToLower(cleaned), 32)
}

func dedupeStrings(in []string) []string {
	if len(in) <= 1 {
		return in
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
