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
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/formats"
)

var errNoOwner = ext.CannotSend("the bot has no paired owner yet")

// send is the channel.send implementation. It is safe for concurrent calls with the same ref: the
// in-process singleflight and the durable receipt together guarantee at most one platform send, including
// after a restart.
func (s *Service) send(ctx context.Context, p wire.ChannelSendParams) (wire.ChannelSendResult, error) {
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

	call.result, call.err = s.sendOnce(ctx, p, key)
	return call.result, call.err
}

func (s *Service) sendOnce(ctx context.Context, p wire.ChannelSendParams, key string) (wire.ChannelSendResult, error) {
	fp := fingerprintOf(p)
	doc, rev, found, err := s.loadReceipt(ctx, key)
	if err != nil {
		return wire.ChannelSendResult{}, err
	}
	if found {
		if doc.Fingerprint != fp {
			return wire.ChannelSendResult{}, errFingerprintConflict
		}
		switch doc.State {
		case stateSent:
			return wire.ChannelSendResult{MessageID: doc.MessageID}, nil
		case stateUnknown, stateSending:
			// The platform may have received it before the outcome was lost or the process died.
			return wire.ChannelSendResult{}, errors.New("send outcome unknown; not resending")
		case stateFailed:
			// Definitively not accepted: the same ref may be sent again from this revision.
		default:
			return wire.ChannelSendResult{}, fmt.Errorf("unexpected send receipt state %q", doc.State)
		}
	}

	claim := &receiptDoc{Ref: p.Ref, Fingerprint: fp, State: stateSending, At: s.cfg.now()}
	if err := s.putReceipt(ctx, key, rev, claim); err != nil {
		// The claim is not known to be stored; do not call the platform. A retry reloads and decides.
		return wire.ChannelSendResult{}, err
	}

	ids, card, sendErr := s.platformSend(ctx, p)
	if sendErr != nil {
		state, reason := classifySendError(sendErr)
		claim.State = state
		claim.Err = clip(reason, 300)
		claim.At = s.cfg.now()
		_ = s.putReceipt(ctx, key, rev+1, claim) // best effort; sending is already a safe fence
		return wire.ChannelSendResult{}, sendErr
	}

	primary := ""
	if len(ids) > 0 {
		primary = ids[0]
	}
	claim.State = stateSent
	claim.MessageID = primary
	claim.MessageIDs = ids
	claim.Card = card
	claim.At = s.cfg.now()
	if err := s.putReceipt(ctx, key, rev+1, claim); err != nil {
		// The message was sent; the stale "sending" record only blocks a later resend, which is safe.
		s.cfg.logf("lark bot: record sent receipt: %v", err)
	}
	if primary != "" {
		_ = s.indexMessage(ctx, primary, key)
	}
	return wire.ChannelSendResult{MessageID: primary}, nil
}

// edit implements channel.edit. It replaces a text message or a card with plain markdown content.
func (s *Service) edit(ctx context.Context, p wire.ChannelEditParams) error {
	api := s.api()
	content, err := s.editContent(ctx, p.MessageID, p.Text)
	if err != nil {
		return err
	}
	return api.updateMessage(ctx, p.MessageID, content)
}

func (s *Service) editContent(ctx context.Context, messageID, text string) (string, error) {
	key, err := s.receiptForMessage(ctx, messageID)
	if err != nil {
		return "", err
	}
	if key != "" {
		doc, _, found, err := s.loadReceipt(ctx, key)
		if err != nil {
			return "", err
		}
		if found && doc.Card {
			card, err := renderCard(text, nil)
			if err != nil {
				return "", err
			}
			return card, nil
		}
	}
	b, _ := json.Marshal(map[string]string{"text": text})
	return string(b), nil
}

// channelHandler answers the hub's channel namespace calls. It is wired into program.go only when the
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

// platformSend sends the main text/card and any images/files under one ref, returning every platform id.
func (s *Service) platformSend(ctx context.Context, p wire.ChannelSendParams) (ids []string, card bool, err error) {
	api := s.api()
	uuid := formats.FeishuHashedKey("cs", "channel-send", p.Ref)

	var targetIDType, targetID string
	if p.ReplyTo == "" {
		owner := s.cfg.identity.OwnerOpenID()
		if owner == "" {
			return nil, false, errNoOwner
		}
		targetIDType, targetID = "open_id", owner
	}

	sendOne := func(msgType, content string) (string, error) {
		if p.ReplyTo != "" {
			return api.replyMessage(ctx, p.ReplyTo, msgType, content, uuid)
		}
		return api.sendMessage(ctx, targetIDType, targetID, msgType, content, uuid)
	}

	if p.Ask != nil {
		cardJSON, err := renderCard(p.Text, p.Ask)
		if err != nil {
			return nil, false, err
		}
		id, err := sendOne("interactive", cardJSON)
		if err != nil {
			return nil, true, err
		}
		ids = append(ids, id)
		card = true
	} else if strings.TrimSpace(p.Text) != "" {
		content, _ := json.Marshal(map[string]string{"text": p.Text})
		id, err := sendOne("text", string(content))
		if err != nil {
			return nil, false, err
		}
		ids = append(ids, id)
	}

	for _, blob := range p.Images {
		// The current channel protocol sends JPEG/PNG in images; a non-image blob at this boundary is
		// a file and goes through the file endpoint (the protocol has no separate files field yet).
		if strings.HasPrefix(strings.ToLower(blob.Mime), "image/") {
			key, err := api.uploadImage(ctx, blob.Name, blob.Mime, blob.Data)
			if err != nil {
				return ids, card, err
			}
			content, _ := json.Marshal(map[string]string{"image_key": key})
			id, err := sendOne("image", string(content))
			if err != nil {
				return ids, card, err
			}
			ids = append(ids, id)
			continue
		}
		key, err := api.uploadFile(ctx, blob.Name, blob.Mime, blob.Data)
		if err != nil {
			return ids, card, err
		}
		content, _ := json.Marshal(map[string]string{"file_key": key})
		id, err := sendOne("file", string(content))
		if err != nil {
			return ids, card, err
		}
		ids = append(ids, id)
	}

	if len(ids) == 0 {
		return nil, card, errors.New("channel.send carried nothing to send")
	}
	return ids, card, nil
}

// platformError is a non-success platform answer after the request was dispatched.
type platformError struct {
	status    int
	code      int
	msg       string
	transport bool
}

func (e *platformError) Error() string {
	if e.transport {
		return "lark bot: platform transport error"
	}
	return fmt.Sprintf("lark bot: HTTP %d code %d: %s", e.status, e.code, e.msg)
}

const codeMessageBeingSent = 230049

// classifySendError decides whether the platform definitively did not accept the message (failed, the same
// ref may be retried) or the outcome is unknown (never resend).
func classifySendError(err error) (string, string) {
	var pe *platformError
	if errors.As(err, &pe) {
		switch {
		case pe.status >= 500:
			// A gateway/server error can still have created the message; treat as unknown.
			return stateUnknown, pe.Error()
		case pe.code == codeMessageBeingSent:
			// "message is still being sent": it may yet exist, so never resend.
			return stateUnknown, pe.Error()
		case pe.status == http.StatusTooManyRequests || pe.code == 99991400 || pe.code == 230020:
			return stateFailed, pe.Error()
		case pe.status >= 400:
			return stateFailed, pe.Error()
		}
	}
	return stateUnknown, err.Error()
}

type feishuAPI struct {
	domain   string
	http     *http.Client
	platform Platform
	now      func() time.Time
}

func (s *Service) api() *feishuAPI {
	return &feishuAPI{domain: s.cfg.domain, http: s.cfg.httpClient, platform: s.cfg.platform, now: s.cfg.now}
}

func (a *feishuAPI) token(ctx context.Context) (string, error) {
	token, _, err := a.platform.TenantToken(ctx)
	return token, err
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
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, &platformError{transport: true, msg: err.Error()}
	}
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		// A 200 with an unreadable body may still have sent the message.
		return nil, &platformError{status: resp.StatusCode, transport: true, msg: "invalid platform response"}
	}
	if resp.StatusCode/100 != 2 || env.Code != 0 {
		return nil, &platformError{status: resp.StatusCode, code: env.Code, msg: clip(env.Msg, 200)}
	}
	return env.Data, nil
}

func (a *feishuAPI) sendMessage(ctx context.Context, idType, receiveID, msgType, content, uuid string) (string, error) {
	in := map[string]string{
		"receive_id": receiveID, "msg_type": msgType, "content": content, "uuid": uuid,
	}
	body, _ := json.Marshal(in)
	data, err := a.do(ctx, http.MethodPost, "/open-apis/im/v1/messages",
		url.Values{"receive_id_type": {idType}}, body, "application/json; charset=utf-8")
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
	in := map[string]any{
		"msg_type": msgType, "content": content, "reply_in_thread": false, "uuid": uuid,
	}
	body, _ := json.Marshal(in)
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/reply"
	data, err := a.do(ctx, http.MethodPost, path, nil, body, "application/json; charset=utf-8")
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

func (a *feishuAPI) updateMessage(ctx context.Context, messageID, content string) error {
	body, _ := json.Marshal(map[string]string{"content": content})
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID)
	_, err := a.do(ctx, http.MethodPatch, path, nil, body, "application/json; charset=utf-8")
	return err
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
