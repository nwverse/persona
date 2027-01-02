package feishubot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	extauth "github.com/nwverse/persona/server/extensions/lark/larkauth"
	"github.com/nwverse/persona/server/extensions/lark/meetingcore"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
)

// Client makes the app's REST calls with a tenant access token it keeps fresh.
type Client struct {
	appID, appSecret string
	// tokens, when set, supplies the tenant tokens and the long connection's address instead of appSecret (then "").
	tokens botcard.TokenSource
	domain string
	http   *http.Client

	mu          sync.Mutex
	token       string
	console     string // the developer console this client links out to, when not what the domain says (tests)
	expires     time.Time
	refresh     chan struct{}
	generation  uint64
	now         func() time.Time
	logf        func(string, ...any)
	writeQPSSet bool
	writeQPS    float64
	writeBurst  int
	quotaPause  *botcodec.QuotaPause
	writePacer  *botcodec.WritePacer
}

// QuotaPausedError reports that outbound calls are paused after Feishu/Lark reported monthly quota exhaustion.
type QuotaPausedError = botcodec.QuotaPausedError

func New(appID, appSecret, domain string) *Client {
	return &Client{appID: appID, appSecret: appSecret, domain: ResolveDomain(domain), http: &http.Client{Timeout: 30 * time.Second}}
}

// NewWithTokens is a client of the app whose tokens come from tokens instead of the app secret: it never holds or sends
// one, and a failure of tokens fails the call (docs/extensions/lark-token-providers.md).
func NewWithTokens(appID string, tokens botcard.TokenSource, domain string) *Client {
	return &Client{appID: appID, tokens: tokens, domain: ResolveDomain(domain), http: &http.Client{Timeout: 30 * time.Second}}
}

// WithHTTP replaces the HTTP client (tests).
func (c *Client) WithHTTP(h *http.Client) *Client {
	c.http = h
	return c
}

// WithNow replaces the clock used for quota pause and write pacing (tests).
func (c *Client) WithNow(now func() time.Time) *Client {
	c.mu.Lock()
	c.now, c.quotaPause, c.writePacer = now, nil, nil
	c.mu.Unlock()
	return c
}

// WithWriteRate configures the outbound write token bucket (qps <= 0 disables pacing).
func (c *Client) WithWriteRate(qps float64, burst int) *Client {
	c.mu.Lock()
	c.writeQPSSet, c.writeQPS, c.writeBurst, c.writePacer = true, qps, burst, nil
	c.mu.Unlock()
	return c
}

// WithLogf replaces the logger used for quota pause notices (tests).
func (c *Client) WithLogf(logf func(string, ...any)) *Client {
	c.mu.Lock()
	c.logf = logf
	c.mu.Unlock()
	return c
}

func (c *Client) quota() *botcodec.QuotaPause {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.quotaPause == nil {
		c.quotaPause = botcodec.NewQuotaPause(c.now)
	}
	return c.quotaPause
}

func (c *Client) pacer() *botcodec.WritePacer {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.writePacer == nil {
		qps, burst := botcodec.DefaultWriteQPS, botcodec.DefaultWriteBurst
		if c.writeQPSSet {
			qps, burst = c.writeQPS, c.writeBurst
		}
		c.writePacer = botcodec.NewWritePacer(qps, burst, c.now)
	}
	return c.writePacer
}

func (c *Client) recordQuotaRefusal() {
	resumeAt, opened := c.quota().RecordRefusal()
	if !opened {
		return
	}
	c.mu.Lock()
	logf := c.logf
	c.mu.Unlock()
	if logf == nil {
		logf = log.Printf
	}
	logf("feishu bot: monthly API quota exceeded (%d) for app %s; pausing calls until %s",
		botcodec.CodeMonthlyQuotaExceeded, c.appID, resumeAt.UTC().Format(time.RFC3339))
}

func (c *Client) AppID() string { return c.appID }

func (c *Client) Domain() string { return c.domain }

func (c *Client) tenantToken(ctx context.Context, fresh bool) (string, error) {
	var waited bool
	var generation uint64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		c.mu.Lock()
		if waited {
			// A successful exchange since we joined satisfies even a forced refresh.
			// Failure leaves the generation unchanged, so try with our own context.
			fresh = c.generation == generation
		}
		if pending := c.refresh; pending != nil {
			waited, generation = true, c.generation
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-pending:
				// Recheck the current exchange and cache; this result may be superseded.
				continue
			}
		}
		if !fresh && c.token != "" && time.Now().Before(c.expires) {
			token := c.token
			c.mu.Unlock()
			return token, nil
		}
		pending := make(chan struct{})
		c.refresh = pending
		c.mu.Unlock()

		token, expires, err := c.fetchTenantToken(ctx)
		c.mu.Lock()
		if err == nil {
			c.token, c.expires = token, expires
			c.generation++
		}
		c.refresh = nil
		close(pending)
		c.mu.Unlock()
		return token, err
	}
}

// finalTokenError is a token failure the token source says asking again soon cannot fix (an extension that is missing,
// refused, answered something unusable or is over its rate): a call stops at it instead of retrying with backoff.
type finalTokenError interface{ FinalToken() bool }

// isPermanentTokenError reports permanent tenant-token credential/app-status codes (excluding refreshable
// token codes 99991661, 99991663, 99991664). Apply only in the token-fetch error path.
func isPermanentTokenError(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return extauth.PermanentTenantTokenCode(apiErr.Code)
}

// retryableTokenError reports whether a token-fetch error is transient and safe to retry.
// Permanent credential failures and monthly quota exhaustion (99991403) always fail fast,
// even when wrapped in a transient HTTP status.
func retryableTokenError(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	var final finalTokenError
	if errors.As(err, &final) && final.FinalToken() {
		return false
	}
	var apiErr *APIError
	hasAPI := errors.As(err, &apiErr)
	code := 0
	if hasAPI {
		code = apiErr.Code
	} else if c := errorCode(err); c != 0 {
		hasAPI, code = true, c
	}
	var httpErr *HTTPStatusError
	status := 0
	if errors.As(err, &httpErr) {
		status = httpErr.HTTPStatus()
	}
	return extauth.RetryableTenantTokenFailure(status, code, hasAPI)
}

// fetchTenantToken performs HTTP outside the cache lock using the refreshing caller's context.
func (c *Client) fetchTenantToken(ctx context.Context) (string, time.Time, error) {
	if c.tokens != nil {
		token, lifetime, err := c.tokens.TenantToken(ctx)
		if err != nil {
			return "", time.Time{}, err
		}
		if token == "" {
			return "", time.Time{}, &APIError{Op: "token", Msg: "the token source answered no token"}
		}
		return token, time.Now().Add(max(lifetime-300*time.Second, 60*time.Second)), nil
	}
	body, _ := json.Marshal(map[string]string{"app_id": c.appID, "app_secret": c.appSecret})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.domain+"/open-apis/auth/v3/tenant_access_token/internal", bytes.NewReader(body))
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", time.Time{}, err
	}
	defer resp.Body.Close()
	var out struct {
		Code   int    `json:"code"`
		Msg    string `json:"msg"`
		Token  string `json:"tenant_access_token"`
		Expire int    `json:"expire"`
	}
	if err := decodeBoundedJSON(resp.Body, controlResponseLimit, &out); err != nil {
		return "", time.Time{}, NewHTTPStatusError("token", resp.StatusCode, err)
	}
	if out.Code != 0 {
		apiErr := &APIError{Op: "token", Code: out.Code, Msg: out.Msg}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError {
			return "", time.Time{}, NewHTTPStatusError("token", resp.StatusCode, apiErr)
		}
		return "", time.Time{}, apiErr
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", time.Time{}, NewHTTPStatusError("token", resp.StatusCode, nil)
	}
	if out.Token == "" {
		return "", time.Time{}, &APIError{Op: "token", Code: out.Code, Msg: out.Msg}
	}
	return out.Token, time.Now().Add(time.Duration(max(out.Expire-300, 60)) * time.Second), nil
}

const controlResponseLimit = 1 << 20

// decodeBoundedJSON rejects an over-limit body, including a valid JSON prefix followed by padding.
func decodeBoundedJSON(r io.Reader, limit int64, out any) error {
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return fmt.Errorf("JSON response exceeds %d bytes", limit)
	}
	return json.Unmarshal(raw, out)
}

// HTTPStatusError records a Feishu HTTP status failure without carrying any response body or credentials: the
// operation, the status (HTTPStatus) and the decode error behind it, if any (Unwrap).
type HTTPStatusError struct {
	op     string
	status int
	err    error
}

// NewHTTPStatusError is op's failure with HTTP status, wrapping err (nil when there is none).
func NewHTTPStatusError(op string, status int, err error) *HTTPStatusError {
	return &HTTPStatusError{op: op, status: status, err: err}
}

func (e *HTTPStatusError) Error() string {
	if e.err != nil {
		return fmt.Sprintf("feishu %s: HTTP %d: %v", e.op, e.status, e.err)
	}
	return fmt.Sprintf("feishu %s: HTTP %d", e.op, e.status)
}

func (e *HTTPStatusError) Unwrap() error   { return e.err }
func (e *HTTPStatusError) HTTPStatus() int { return e.status }

// MissingRealtimeEndpointError reports that GET /open-apis/vc/v1/realtime/endpoint succeeded without a
// recognized WebSocket URL field. ResponseKeys holds only sanitized top-level JSON key names, never field values.
type MissingRealtimeEndpointError = meetingcore.MissingRealtimeEndpointError

// NewMissingRealtimeEndpointError is the failure of a response whose top-level keys were keys (sanitized names only).
func NewMissingRealtimeEndpointError(keys []string) *MissingRealtimeEndpointError {
	return meetingcore.NewMissingRealtimeEndpointError(keys)
}

const (
	codeRateLimited           = botcodec.CodeRateLimited           // the open platform's rate-limit body code
	codeOpRateLimited         = botcodec.CodeOpRateLimited         // operation-level frequency-limit body code
	codePlatformInternalError = botcodec.CodePlatformInternalError // transient platform-internal error body code
	codeChatRateLimited       = botcodec.CodeChatRateLimited       // 5 messages a second into one chat or to one user; also a message updated too often
	codeMessageBeingSent      = botcodec.CodeMessageBeingSent      // message is still being sent; idempotent POST with uuid may retry
	chatLimitWindow           = time.Second                        // 230020's window: a retry waits at least this long
	callMaxAttempts           = 3                                  // includes the first attempt; callSleep is swapped in tests, so no t.Parallel here
	callMaxRetryWait          = 60 * time.Second                   // a server-requested wait longer than this ends the retries instead of hanging on it
)

var (
	callBackoff = []time.Duration{200 * time.Millisecond, 500 * time.Millisecond}
	callSleep   = func(ctx context.Context, d time.Duration) error {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		}
	}
)

// call sends one JSON request and decodes {code, msg, data} into out. Non-POST is safe to repeat; POST retries through callRetry only with an idempotency uuid.
func (c *Client) call(ctx context.Context, op, method, path string, in, out any) error {
	return c.callRetry(ctx, op, method, path, in, out, method != http.MethodPost)
}

func (c *Client) callRetry(ctx context.Context, op, method, path string, in, out any, idempotent bool) error {
	var payload []byte
	if in != nil {
		payload, _ = json.Marshal(in)
	}
	return c.callBody(ctx, op, method, path, payload, "application/json; charset=utf-8", out, idempotent)
}

func (c *Client) callBody(ctx context.Context, op, method, path string, payload []byte, contentType string, out any, idempotent bool) error {
	return c.callBodyAs(ctx, c.tenantToken, true, op, method, path, payload, contentType, out, idempotent)
}

// callBodyAs is callBody with the access token token gives (the app's tenant token, or a user's). refreshable says a
// token Feishu refuses may be fetched fresh and the call made again (the tenant token); a user's token handed in as it
// is is not, so a refusal is not sent a second time with the same token.
func (c *Client) callBodyAs(ctx context.Context, token func(context.Context, bool) (string, error), refreshable bool, op, method, path string, payload []byte, contentType string, out any, idempotent bool) error {
	var lastErr error
	giveUp := func() error {
		if e := ctx.Err(); e != nil {
			return e // a cancel during the waits wins over the stored error
		}
		return lastErr
	}
	refreshed := false             // a forced refresh is allowed once, independently of transient attempts
	forcedFresh, waits := false, 0 // forcedFresh makes the next token fetch bypass the cache (after a tokenGone answer); waits counts backoff slots used
	for attempt := 0; attempt < callMaxAttempts; attempt++ {
		gen, err := c.quota().Allow()
		if err != nil {
			return err
		}
		tok, err := token(ctx, forcedFresh)
		if err != nil {
			if errorCode(err) == botcodec.CodeMonthlyQuotaExceeded {
				c.recordQuotaRefusal()
				return err
			}
			if !retryableTokenError(ctx, err) {
				return err
			}
			// Idempotent endpoint and unsent body: keep forcedFresh on failure so a forced fetch retries, never replays the stale token.
			lastErr = err
			if !c.waitRetry(ctx, attempt, waits, 0) {
				return giveUp()
			}
			waits++
			continue
		}
		forcedFresh = false // the fresh token is cached; a later transient retry reuses it
		if botcodec.IsWriteMethod(method) {
			if err := c.pacer().Wait(ctx); err != nil {
				return err
			}
		}
		var body io.Reader
		if payload != nil {
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.domain+path, body)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if payload != nil {
			req.Header.Set("Content-Type", contentType)
		}
		retry, after := false, time.Duration(0)
		resp, err := c.http.Do(req)
		switch {
		case err != nil:
			if ctx.Err() != nil { // a done context: retrying cannot help
				return err
			}
			lastErr, retry = err, true
		default:
			after = botcodec.RetryWait(resp.Header, resp.StatusCode, 0, chatLimitWindow)
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
			resp.Body.Close()
			switch {
			case readErr != nil:
				if ctx.Err() != nil {
					return readErr
				}
				lastErr, retry = readErr, true
			default:
				var env struct {
					Code int             `json:"code"`
					Msg  string          `json:"msg"`
					Data json.RawMessage `json:"data"`
				}
				jerr := json.Unmarshal(raw, &env)
				after = botcodec.RetryWait(resp.Header, resp.StatusCode, env.Code, chatLimitWindow)
				switch {
				case jerr != nil: // a gateway's HTML page on 429/5xx is transient; other non-JSON answers fail at once
					lastErr = NewHTTPStatusError(op, resp.StatusCode, jerr)
					retry = resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
				case env.Code == botcodec.CodeMonthlyQuotaExceeded:
					c.recordQuotaRefusal()
					return &APIError{Op: op, Code: env.Code, Msg: env.Msg}
				case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
					if env.Code != 0 { // a parseable body on 429/5xx still means the request did not land
						lastErr = NewHTTPStatusError(op, resp.StatusCode, &APIError{Op: op, Code: env.Code, Msg: env.Msg})
					} else {
						lastErr = NewHTTPStatusError(op, resp.StatusCode, nil)
					}
					retry = true
				case env.Code != 0:
					if refreshable && tokenGone(env.Code) && !refreshed && attempt+1 < callMaxAttempts {
						refreshed, forcedFresh = true, true
						continue // one fresh token, one immediate retry, no backoff slot spent
					}
					lastErr = &APIError{Op: op, Code: env.Code, Msg: env.Msg}
					// Per-chat rate limits (230020) and in-flight sends (230049) retry only on an idempotent POST with a uuid.
					retry = env.Code == codeRateLimited || env.Code == codeOpRateLimited || (env.Code == codeChatRateLimited || env.Code == codeMessageBeingSent) && method == http.MethodPost
				case resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices:
					// A gateway's JSON may omit code or report zero despite rejecting the request.
					// Keep its body out of the error and never decode it as a successful receipt.
					lastErr = NewHTTPStatusError(op, resp.StatusCode, nil)
				default:
					c.quota().RecordSuccess(gen)
					switch {
					case out == nil:
						return nil
					case len(env.Data) > 0 && string(env.Data) != "null":
						return json.Unmarshal(env.Data, out)
					default:
						return json.Unmarshal(raw, out)
					}
				}
			}
		}
		if updatesMessage(method) {
			after = 0 // the short backoff only: a longer wait the server names is the caller's (updatesMessage)
		}
		if !idempotent || !retry || !c.waitRetry(ctx, attempt, waits, after) {
			return giveUp()
		}
		waits++
	}
	return lastErr
}

// updatesMessage: a card update (PATCH) or an agent message's append (PUT). Such a call is retried on the short backoff
// only and does not sit out a longer wait the server names (x-ogw-ratelimit-reset, Retry-After): once the tries are
// used up, its caller gets the rate-limit error, backs off on RateLimited and sends what is newest by then. The
// progress tick makes these calls while it holds the run's progress lock, so waiting out a throttle window here would
// hold back the run's answer.
func updatesMessage(method string) bool {
	return method == http.MethodPatch || method == http.MethodPut
}

// waitRetry applies +/-25% jittered backoff (or a longer wait the server asked for) and reports whether to try once more.
// A wait that would outlast ctx's deadline is not started: the caller gets the last answer's error (a rate limit it can
// back off on) now, rather than a bare deadline error once the wait has used up its time.
func (c *Client) waitRetry(ctx context.Context, attempt, n int, after time.Duration) bool {
	if attempt+1 >= callMaxAttempts || n >= len(callBackoff) || after > callMaxRetryWait {
		return false
	}
	base := callBackoff[n]
	d := max(base*3/4+time.Duration(rand.Int64N(int64(base/2))), after) // the server's throttle window wins over the short backoff
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < d {
		return false
	}
	return callSleep(ctx, d) == nil
}

func (c *Client) BotInfo(ctx context.Context) (BotInfo, error) {
	var out struct {
		Bot BotInfo `json:"bot"`
	}
	err := c.call(ctx, "bot info", http.MethodGet, "/open-apis/bot/v3/info", nil, &out)
	return out.Bot, err
}

type sent struct {
	MessageID string `json:"message_id"`
	ChatID    string `json:"chat_id"`
}

// Send posts a message to a user (idType "open_id") or into a chat ("chat_id"); uuid (≤ 50 chars, may be "") makes
// a retried send land once.
func (c *Client) Send(ctx context.Context, idType, id, msgType, content, uuid string) (string, error) {
	var out sent
	in := map[string]any{"receive_id": id, "msg_type": msgType, "content": content}
	if uuid != "" {
		in["uuid"] = uuid
	}
	// uuid makes a retried send land once: with it, transient failures are retried; without it, a POST is not.
	err := c.callRetry(ctx, "send", http.MethodPost, "/open-apis/im/v1/messages?receive_id_type="+url.QueryEscape(idType), in, &out, uuid != "")
	return out.MessageID, err
}

// SendUser posts a message to a user by open id, and gives the chat it landed in: the bot's private chat with them,
// which the platform makes on the first message.
func (c *Client) SendUser(ctx context.Context, openID, msgType, content, uuid string) (messageID, chatID string, err error) {
	var out sent
	in := map[string]any{"receive_id": openID, "msg_type": msgType, "content": content}
	if uuid != "" {
		in["uuid"] = uuid
	}
	err = c.callRetry(ctx, "send", http.MethodPost, "/open-apis/im/v1/messages?receive_id_type=open_id", in, &out, uuid != "")
	return out.MessageID, out.ChatID, err
}

// Reply answers a message (quoting it); inThread puts the answer in the message's thread.
func (c *Client) Reply(ctx context.Context, messageID, msgType, content, uuid string, inThread bool) (string, error) {
	var out sent
	in := map[string]any{"msg_type": msgType, "content": content}
	if uuid != "" {
		in["uuid"] = uuid
	}
	if inThread {
		in["reply_in_thread"] = true
	}
	err := c.callRetry(ctx, "reply", http.MethodPost, "/open-apis/im/v1/messages/"+url.PathEscape(messageID)+"/reply", in, &out, uuid != "")
	return out.MessageID, err
}

const (
	codeInvalidEmojiType = botcodec.CodeInvalidEmojiType // Feishu IM reaction error: invalid emoji_type (case-sensitive, e.g. THUMBSUP)
	maxEmojiTypeRunes    = botcodec.MaxEmojiTypeRunes
)

// React puts an emoji under a message (emoji_type: OK, DONE, OnIt…) and returns the reaction's id.
func (c *Client) React(ctx context.Context, messageID, emoji string) (string, error) {
	if strings.TrimSpace(emoji) == "" {
		return "", &APIError{Op: "react", Code: codeInvalidEmojiType, Msg: botcodec.InvalidEmojiTypeMessage("")}
	}
	var out struct {
		ReactionID string `json:"reaction_id"`
	}
	err := c.call(ctx, "react", http.MethodPost, "/open-apis/im/v1/messages/"+url.PathEscape(messageID)+"/reactions",
		map[string]any{"reaction_type": map[string]string{"emoji_type": emoji}}, &out)
	if err != nil {
		return "", classifyReactionError(emoji, err)
	}
	return out.ReactionID, nil
}

// sanitizeEmojiType delegates to botcodec.SanitizeEmojiType as the single source of truth.
func sanitizeEmojiType(raw string) string {
	return botcodec.SanitizeEmojiType(raw)
}

// classifyReactionError enriches Feishu 231001 errors with sanitized emoji and case-sensitivity guidance.
func classifyReactionError(emoji string, err error) error {
	var apiErr *APIError
	if err == nil || !errors.As(err, &apiErr) || apiErr.Code != codeInvalidEmojiType {
		return err
	}
	op := apiErr.Op
	if op == "" {
		op = "react"
	}
	classified := &APIError{Op: op, Code: apiErr.Code, Msg: botcodec.InvalidEmojiTypeMessage(emoji)}
	var httpErr *HTTPStatusError
	if errors.As(err, &httpErr) {
		return NewHTTPStatusError(op, httpErr.HTTPStatus(), classified)
	}
	return classified
}

// Unreact takes a reaction away.
func (c *Client) Unreact(ctx context.Context, messageID, reactionID string) error {
	return c.call(ctx, "unreact", http.MethodDelete, "/open-apis/im/v1/messages/"+url.PathEscape(messageID)+"/reactions/"+url.PathEscape(reactionID), nil, nil)
}

// Pin pins a message in its chat (needs im:message.pins:write_only).
func (c *Client) Pin(ctx context.Context, messageID string) error {
	return c.call(ctx, "pin", http.MethodPost, "/open-apis/im/v1/pins", map[string]any{"message_id": messageID}, nil)
}

// Unpin takes a message off its chat's pins.
func (c *Client) Unpin(ctx context.Context, messageID string) error {
	return c.call(ctx, "unpin", http.MethodDelete, "/open-apis/im/v1/pins/"+url.PathEscape(messageID), nil, nil)
}

// pinsPagesMost bounds how many pages of a chat's pins are read (50 each).
const pinsPagesMost = 4

// Pins are a chat's pins, newest first (needs im:message.pins:read).
func (c *Client) Pins(ctx context.Context, chatID string) ([]Pin, error) {
	var all []Pin
	token := ""
	for range pinsPagesMost {
		var out struct {
			Items     []Pin  `json:"items"`
			HasMore   bool   `json:"has_more"`
			PageToken string `json:"page_token"`
		}
		path := "/open-apis/im/v1/pins?page_size=50&chat_id=" + url.QueryEscape(chatID)
		if token != "" {
			path += "&page_token=" + url.QueryEscape(token)
		}
		if err := c.call(ctx, "pins", http.MethodGet, path, nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Items...)
		if !out.HasMore || out.PageToken == "" {
			break
		}
		token = out.PageToken
	}
	return all, nil
}

// ChatKind is a chat's chat_mode ("group", "topic", "p2p") and group_message_type ("chat", "thread"), read with
// GET /open-apis/im/v1/chats/:chat_id (needs im:chat:readonly, or the bot being in the chat).
func (c *Client) ChatKind(ctx context.Context, chatID string) (chatMode, groupMessageType string, err error) {
	var out struct {
		ChatMode         string `json:"chat_mode"`
		GroupMessageType string `json:"group_message_type"`
	}
	if err := c.call(ctx, "chat", http.MethodGet, "/open-apis/im/v1/chats/"+url.PathEscape(chatID), nil, &out); err != nil {
		return "", "", err
	}
	return out.ChatMode, out.GroupMessageType, nil
}

// InChat asks about the principal of this client's tenant token, the bot.
func (c *Client) InChat(ctx context.Context, chatID string) (bool, error) {
	var out struct {
		InChat bool `json:"is_in_chat"`
	}
	err := c.call(ctx, "chat membership", http.MethodGet, "/open-apis/im/v1/chats/"+url.PathEscape(chatID)+"/members/is_in_chat", nil, &out)
	return err == nil && out.InChat, err
}

// Recall withdraws a message the bot sent.
func (c *Client) Recall(ctx context.Context, messageID string) error {
	return c.call(ctx, "recall", http.MethodDelete, "/open-apis/im/v1/messages/"+url.PathEscape(messageID), nil, nil)
}

// UpdateCard replaces a card the bot sent (shared cards: update_multi).
func (c *Client) UpdateCard(ctx context.Context, messageID, card string) error {
	return c.call(ctx, "update card", http.MethodPatch, "/open-apis/im/v1/messages/"+url.PathEscape(messageID), map[string]any{"content": card}, nil)
}

func (c *Client) Message(ctx context.Context, messageID string) ([]Item, error) {
	return c.message(ctx, messageID, false)
}

// MessageCardContent reads one interactive message with card_msg_content_type=user_card_content so Feishu returns
// the full Card JSON 2.0 payload instead of the simplified fallback. Callers must only opt in for single cards.
func (c *Client) MessageCardContent(ctx context.Context, messageID string) ([]Item, error) {
	return c.message(ctx, messageID, true)
}

func (c *Client) message(ctx context.Context, messageID string, userCardContent bool) ([]Item, error) {
	var out struct {
		Items []Item `json:"items"`
	}
	q := "?user_id_type=open_id"
	if userCardContent {
		q += "&card_msg_content_type=user_card_content"
	}
	err := c.call(ctx, "read message", http.MethodGet, "/open-apis/im/v1/messages/"+url.PathEscape(messageID)+q, nil, &out)
	return out.Items, err
}

// UserName is a user's name (contact API; needs a contact permission, so "" with an error when the app lacks it).
func (c *Client) UserName(ctx context.Context, openID string) (string, error) {
	var out struct {
		User struct {
			Name string `json:"name"`
		} `json:"user"`
	}
	err := c.call(ctx, "user", http.MethodGet, "/open-apis/contact/v3/users/"+url.PathEscape(openID)+"?user_id_type=open_id", nil, &out)
	return out.User.Name, err
}

// Resource downloads an image or file of a message the bot received (kind "image" or "file"); at most limit bytes.
// It is a GET, so like call it tries again on a throttled answer, a server failure or a dropped connection, and renews
// a stale token once. https://open.feishu.cn/document/server-docs/im-v1/message/get-2
func (c *Client) Resource(ctx context.Context, messageID, key, kind string, limit int64) ([]byte, string, error) {
	u := c.domain + "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/resources/" + url.PathEscape(key) + "?type=" + url.QueryEscape(kind)
	var lastErr error
	refreshed := false
	forcedFresh, waits := false, 0
	for attempt := 0; attempt < callMaxAttempts; attempt++ {
		gen, err := c.quota().Allow()
		if err != nil {
			return nil, "", err
		}
		tok, err := c.tenantToken(ctx, forcedFresh)
		if err != nil {
			if errorCode(err) == botcodec.CodeMonthlyQuotaExceeded {
				c.recordQuotaRefusal()
				return nil, "", err
			}
			if !retryableTokenError(ctx, err) {
				return nil, "", err
			}
			// Keep forcedFresh on failure so a forced fetch retries instead of replaying a stale cached token.
			lastErr = err
			if !c.waitRetry(ctx, attempt, waits, 0) {
				if e := ctx.Err(); e != nil {
					return nil, "", e // a cancel during the wait wins over the stored error
				}
				return nil, "", lastErr
			}
			waits++
			continue
		}
		forcedFresh = false
		b, ct, retry, after, err := c.resourceOnce(ctx, u, tok, limit)
		var apiErr *APIError
		switch {
		case err == nil:
			c.quota().RecordSuccess(gen)
			return b, ct, nil
		case errors.As(err, &apiErr) && apiErr.Code == botcodec.CodeMonthlyQuotaExceeded:
			c.recordQuotaRefusal()
			return nil, "", err
		case errors.As(err, &apiErr) && tokenGone(apiErr.Code) && !refreshed && attempt+1 < callMaxAttempts:
			refreshed, forcedFresh = true, true
			continue // one fresh token, one immediate retry, no backoff slot spent
		case !retry:
			return nil, "", err
		}
		lastErr = err
		if !c.waitRetry(ctx, attempt, waits, after) {
			if e := ctx.Err(); e != nil {
				return nil, "", e // a cancel during the wait wins over the stored error
			}
			return nil, "", err
		}
		waits++
	}
	return nil, "", lastErr
}

const (
	codeResourceTooLarge      = 234037 // Feishu refused download because the file exceeds its limit
	codeResourceExternalGroup = 234009 // Feishu refused download due to external group permission restrictions
	codeResourceRestricted    = 234038 // Feishu refused download because the file is restricted
)

// resourceOnce makes one download. retry: the failure may pass (a throttle, a server failure, the connection); after:
// the wait the server asked for first.
func (c *Client) resourceOnce(ctx context.Context, u, tok string, limit int64) (b []byte, ct string, retry bool, after time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", false, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", ctx.Err() == nil, 0, err // a done context: retrying cannot help
	}
	defer resp.Body.Close()
	// Only a non-200 answer is an error. A 200 is the file whatever its type (a .json file the user sent comes
	// labeled application/json), as in the official SDK, which never reads a 200 download as an error.
	if resp.StatusCode != http.StatusOK {
		var env struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&env)
		if env.Code == 0 {
			env.Code, env.Msg = resp.StatusCode, http.StatusText(resp.StatusCode)
		}
		apiErr := &APIError{Op: "download", Code: env.Code, Msg: env.Msg}
		if env.Code == codeResourceTooLarge || resp.StatusCode == http.StatusRequestEntityTooLarge {
			return nil, "", false, 0, fmt.Errorf("%w: %w", ErrTooLarge, apiErr)
		}
		if env.Code == codeResourceExternalGroup || env.Code == codeResourceRestricted {
			return nil, "", false, 0, apiErr
		}
		retry = env.Code != botcodec.CodeMonthlyQuotaExceeded && (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 || env.Code == codeRateLimited || env.Code == codeOpRateLimited)
		after = botcodec.RetryWait(resp.Header, resp.StatusCode, env.Code, chatLimitWindow)
		return nil, "", retry, after, apiErr
	}
	if resp.ContentLength > limit { // said up front: refused without downloading it
		return nil, "", false, 0, fmt.Errorf("%w: larger than %d MB", ErrTooLarge, limit>>20)
	}
	b, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, "", ctx.Err() == nil, 0, err
	}
	if int64(len(b)) > limit {
		return nil, "", false, 0, fmt.Errorf("%w: larger than %d MB", ErrTooLarge, limit>>20)
	}
	return b, resp.Header.Get("Content-Type"), false, 0, nil
}

// --- video conferencing (VC) bot meeting APIs ---

const (
	codeMeetingEnded       = meetingcore.CodeMeetingEnded
	meetingJoinMaxAttempts = meetingcore.JoinMaxAttempts
)

func (c *Client) meetingCore() *meetingcore.Client {
	return meetingcore.NewClient(c.call, c.callAsUser, feishuMeetingErrorInfo).
		WithSleep(func(ctx context.Context, d time.Duration) error { return callSleep(ctx, d) }).
		WithExtraDocHost(meetingcore.HostOfURL(c.domain))
}

func feishuMeetingErrorInfo(err error) (code int, msg string, hasAPI bool, tooLarge bool) {
	if err == nil {
		return 0, "", false, false
	}
	tooLarge = errors.Is(err, ErrTooLarge)
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Code, apiErr.Msg, true, tooLarge
	}
	return errorCode(err), "", false, tooLarge
}

// BotJoin joins a live meeting by meeting number (join_type 1), echoing back callID from the invite event when
// supplied, and returns the live meeting_id required by BotEvents, MeetingGet, RealtimeEndpoint and BotLeave.
func (c *Client) BotJoin(ctx context.Context, meetingNo, callID string) (string, error) {
	return c.meetingCore().BotJoin(ctx, meetingNo, callID)
}

// BotLeave removes the bot from a meeting. Codes 131006 (meeting not found / already ended) and 121104 (bot not in
// meeting) are treated as benign success.
func (c *Client) BotLeave(ctx context.Context, meetingID string) error {
	return c.meetingCore().BotLeave(ctx, meetingID)
}

// BotEvents polls one page of in-meeting events from GET /open-apis/vc/v1/bots/events.
// When Feishu reports code 20001 or "meeting has ended", it returns an error matching larkmeetingwire.ErrMeetingEnded.
func (c *Client) BotEvents(ctx context.Context, meetingID, pageToken string, pageSize int) (larkmeetingwire.EventsPage, error) {
	page, err := c.meetingCore().BotEvents(ctx, meetingID, pageToken, pageSize)
	if err != nil {
		if errors.Is(err, meetingcore.ErrMeetingEnded) {
			return larkmeetingwire.EventsPage{Ended: true}, fmt.Errorf("%w: %w", larkmeetingwire.ErrMeetingEnded, err)
		}
		return larkmeetingwire.EventsPage{}, err
	}
	return toWireEventsPage(page), nil
}

// MeetingGet reads a meeting's status (3 = ended), topic, and participants from GET /open-apis/vc/v1/meetings/{id}.
func (c *Client) MeetingGet(ctx context.Context, meetingID string) (larkmeetingwire.MeetingInfo, error) {
	info, err := c.meetingCore().MeetingGet(ctx, meetingID)
	if err != nil {
		return larkmeetingwire.MeetingInfo{}, err
	}
	src := info.Participants()
	participants := make([]larkmeetingwire.MeetingParticipant, 0, len(src))
	for _, p := range src {
		participants = append(participants, larkmeetingwire.MeetingParticipant{
			UserName:  p.UserName(),
			OpenID:    larkmeetingwire.OpenID(p.OpenID()),
			UserType:  p.UserType(),
			Status:    larkmeetingwire.ParticipantStatus(p.Status()),
			JoinTime:  p.JoinTime(),
			LeaveTime: p.LeaveTime(),
		})
	}
	return larkmeetingwire.MeetingInfo{
		MeetingID:        larkmeetingwire.MeetingID(info.MeetingID()),
		MeetingNo:        info.MeetingNo(),
		Topic:            info.Topic(),
		Status:           larkmeetingwire.MeetingStatus(info.Status()),
		StartTime:        info.StartTime(),
		EndTime:          info.EndTime(),
		ParticipantCount: info.ParticipantCount(),
		Participants:     participants,
	}, nil
}

// RealtimeEndpoint fetches the pre-authenticated realtime WebSocket endpoint for a live meeting from
// GET /open-apis/vc/v1/realtime/endpoint.
func (c *Client) RealtimeEndpoint(ctx context.Context, meetingID string) (larkmeetingwire.RealtimeEndpoint, error) {
	ep, err := c.meetingCore().RealtimeEndpoint(ctx, meetingID)
	if err != nil {
		return larkmeetingwire.RealtimeEndpoint{}, err
	}
	return larkmeetingwire.NewRealtimeEndpoint(ep.WebSocketURL()), nil
}

// RealtimeEndpointAsUser is RealtimeEndpoint asked as a user (the owner, through their user access token).
func (c *Client) RealtimeEndpointAsUser(ctx context.Context, meetingID, userToken string) (larkmeetingwire.RealtimeEndpoint, error) {
	ep, err := c.meetingCore().RealtimeEndpointAsUser(ctx, meetingID, userToken)
	if err != nil {
		return larkmeetingwire.RealtimeEndpoint{}, err
	}
	return larkmeetingwire.NewRealtimeEndpoint(ep.WebSocketURL()), nil
}

func toWireEventsPage(p meetingcore.EventsPage) larkmeetingwire.EventsPage {
	out := larkmeetingwire.EventsPage{
		PageToken: p.PageToken(),
		HasMore:   p.HasMore(),
		Ended:     p.Ended(),
	}
	for _, t := range p.Transcripts() {
		out.Transcripts = append(out.Transcripts, larkmeetingwire.TranscriptItem{
			Speaker:       t.Speaker(),
			SpeakerOpenID: larkmeetingwire.OpenID(t.SpeakerOpenID()),
			Text:          t.Text(),
			StartTimeMs:   t.StartTimeMs(),
			EndTimeMs:     t.EndTimeMs(),
			SentenceID:    larkmeetingwire.SentenceID(t.SentenceID()),
		})
	}
	for _, ch := range p.Chats() {
		out.Chats = append(out.Chats, larkmeetingwire.ChatItem{
			Sender:       ch.Sender(),
			SenderOpenID: larkmeetingwire.OpenID(ch.SenderOpenID()),
			MsgType:      larkmeetingwire.ChatMsgType(ch.MsgType()),
			Text:         ch.Text(),
			ImageKey:     larkmeetingwire.ResourceKey(ch.ImageKey()),
			FileKey:      larkmeetingwire.ResourceKey(ch.FileKey()),
			FileName:     ch.FileName(),
			Links:        ch.Links(),
			TimeMs:       ch.TimeMs(),
			MessageID:    larkmeetingwire.MessageID(ch.MessageID()),
		})
	}
	for _, sh := range p.Shares() {
		out.Shares = append(out.Shares, larkmeetingwire.ShareItem{
			Action:         larkmeetingwire.ShareAction(sh.Action()),
			ShareID:        larkmeetingwire.ShareID(sh.ShareID()),
			Title:          sh.Title(),
			URL:            sh.URL(),
			ObjType:        larkmeetingwire.DocObjType(sh.ObjType()),
			FileToken:      larkmeetingwire.DocToken(sh.FileToken()),
			SharedBy:       sh.SharedBy(),
			SharedByOpenID: larkmeetingwire.OpenID(sh.SharedByOpenID()),
			TimeMs:         sh.TimeMs(),
		})
	}
	for _, pe := range p.Participants() {
		out.Participants = append(out.Participants, larkmeetingwire.ParticipantEvent{
			Action:   larkmeetingwire.ParticipantAction(pe.Action()),
			UserName: pe.UserName(),
			OpenID:   larkmeetingwire.OpenID(pe.OpenID()),
			EventID:  larkmeetingwire.EventID(pe.EventID()),
			TimeMs:   pe.TimeMs(),
		})
	}
	return out
}

// BotJoinByNumber joins a live meeting the owner picked by its number (join_type 1), with its password when it has one,
// and returns the live meeting_id. It asks once and never retries 121005.
func (c *Client) BotJoinByNumber(ctx context.Context, meetingNo, password string) (string, error) {
	return c.meetingCore().BotJoinByNumber(ctx, meetingNo, password)
}

// BotMessage posts text into the meeting's chat as the bot; uuid makes a retried post land once.
func (c *Client) BotMessage(ctx context.Context, meetingID, text, uuid string) error {
	return c.meetingCore().BotMessage(ctx, meetingID, text, uuid)
}

// CalendarPrimaryAsUser returns the ID of the user's primary calendar using their user access token.
func (c *Client) CalendarPrimaryAsUser(ctx context.Context, userToken string) (string, error) {
	return c.meetingCore().CalendarPrimaryAsUser(ctx, userToken)
}

// CalendarMeetingsAsUser lists non-cancelled timed occurrences in calendarID overlapping from..to.
func (c *Client) CalendarMeetingsAsUser(ctx context.Context, userToken, calendarID string, from, to time.Time) ([]larkmeetingwire.CalendarMeeting, error) {
	list, err := c.meetingCore().CalendarMeetingsAsUser(ctx, userToken, calendarID, from, to)
	if err != nil {
		return nil, err
	}
	return toWireCalendarMeetings(list), nil
}

// CalendarSeriesAsUser lists one page of occurrences of a repeating event series overlapping from..to.
func (c *Client) CalendarSeriesAsUser(ctx context.Context, userToken, calendarID string, series larkmeetingwire.LarkCalendarSeriesID, from, to time.Time, pageToken string) ([]larkmeetingwire.CalendarMeeting, string, error) {
	list, next, err := c.meetingCore().CalendarSeriesAsUser(ctx, userToken, calendarID, string(series), from, to, pageToken)
	if err != nil {
		return nil, "", err
	}
	return toWireCalendarMeetings(list), next, nil
}

// CalendarEventAsUser reads one event (or occurrence) of calendarID by its ID.
func (c *Client) CalendarEventAsUser(ctx context.Context, userToken, calendarID, eventID string) (larkmeetingwire.CalendarMeeting, bool, error) {
	m, found, err := c.meetingCore().CalendarEventAsUser(ctx, userToken, calendarID, eventID)
	if err != nil || !found {
		return larkmeetingwire.CalendarMeeting{}, false, err
	}
	return toWireCalendarMeeting(m), true, nil
}

// ParseFeishuDocURL recognizes a Feishu / Lark cloud document URL (plus any extraHosts) and returns
// its canonical object type and token.
func ParseFeishuDocURL(rawURL string, extraHosts ...string) (larkmeetingwire.DocObjType, larkmeetingwire.DocToken, bool) {
	objType, token, ok := meetingcore.ParseFeishuDocURL(rawURL, extraHosts...)
	return larkmeetingwire.DocObjType(objType), larkmeetingwire.DocToken(token), ok
}

// ReadSharedDoc attempts to read a shared Feishu / Lark cloud document using the bot's tenant token.
func (c *Client) ReadSharedDoc(ctx context.Context, rawURL string, objType larkmeetingwire.DocObjType, token larkmeetingwire.DocToken) (larkmeetingwire.SharedDoc, error) {
	doc, err := c.meetingCore().ReadSharedDoc(ctx, rawURL, string(objType), string(token))
	return toWireSharedDoc(doc), err
}

// ReadSharedDocAsUser is ReadSharedDoc using a user access token (read-only GET only).
func (c *Client) ReadSharedDocAsUser(ctx context.Context, userToken, rawURL string, objType larkmeetingwire.DocObjType, token larkmeetingwire.DocToken) (larkmeetingwire.SharedDoc, error) {
	doc, err := c.meetingCore().ReadSharedDocAsUser(ctx, userToken, rawURL, string(objType), string(token))
	return toWireSharedDoc(doc), err
}

// ClassifyMaterialError turns a Feishu document or resource API error into a concise, secret-free reason.
func ClassifyMaterialError(kind string, err error) string {
	if err == nil {
		return ""
	}
	code, msg, hasAPI, tooLarge := feishuMeetingErrorInfo(err)
	return meetingcore.ClassifyMaterialError(kind, code, hasAPI, msg, tooLarge)
}

func seriesOf(eventID, recurringEventID string) larkmeetingwire.LarkCalendarSeriesID {
	return larkmeetingwire.LarkCalendarSeriesID(meetingcore.SeriesOf(eventID, recurringEventID))
}

func toWireCalendarMeetings(src []meetingcore.CalendarMeeting) []larkmeetingwire.CalendarMeeting {
	out := make([]larkmeetingwire.CalendarMeeting, 0, len(src))
	for _, m := range src {
		out = append(out, toWireCalendarMeeting(m))
	}
	return out
}

func toWireCalendarMeeting(m meetingcore.CalendarMeeting) larkmeetingwire.CalendarMeeting {
	return larkmeetingwire.CalendarMeeting{
		Event:         larkmeetingwire.LarkCalendarEventID(m.Event()),
		Title:         m.Title(),
		Start:         m.Start(),
		End:           m.End(),
		FeishuVideo:   m.FeishuVideo(),
		MeetingURL:    m.MeetingURL(),
		OwnOrganized:  m.OwnOrganized(),
		OrganizerName: m.OrganizerName(),
		Private:       m.Private(),
		Series:        larkmeetingwire.LarkCalendarSeriesID(m.Series()),
		RSVP:          m.RSVP(),
	}
}

func toWireSharedDoc(d meetingcore.SharedDoc) larkmeetingwire.SharedDoc {
	return larkmeetingwire.SharedDoc{
		Title:            d.Title(),
		URL:              d.URL(),
		ObjType:          larkmeetingwire.DocObjType(d.ObjType()),
		Token:            larkmeetingwire.DocToken(d.Token()),
		Content:          d.Content(),
		UnreadableReason: d.UnreadableReason(),
	}
}

// callAsUser is call with a user's access token handed in as it is (never refreshed here: the caller asks its grant for
// a fresh one when Feishu refuses it). Neither the token nor a URL that carries one is ever in an error.
func (c *Client) callAsUser(ctx context.Context, userToken, op, method, path string, in, out any) error {
	userToken = strings.TrimSpace(userToken)
	if userToken == "" {
		return errors.New("feishu " + op + ": a user token is required")
	}
	var payload []byte
	if in != nil {
		payload, _ = json.Marshal(in)
	} else if method == http.MethodPost {
		payload = []byte("{}")
	}
	return c.callBodyAs(ctx, func(context.Context, bool) (string, error) { return userToken, nil }, false, op, method, path,
		payload, "application/json; charset=utf-8", out, method != http.MethodPost)
}
