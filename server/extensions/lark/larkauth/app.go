package larkauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/larkauth/internal/wire"
)

// What the app itself asks for with its secret.
const (
	tenantTokenPath = "/open-apis/auth/v3/tenant_access_token/internal"
	endpointPath    = "/callback/ws/endpoint"
)

// TenantToken is the app's tenant access token and its lifetime in seconds.
// Transient transport, HTTP 429/5xx, and retryable Feishu business errors (99991400, 230429,
// 99991500) are retried boundedly up to tenantTokenAttempts; permanent credential/app-status
// errors (10003, 10014, 20001, 99991660, 99991665) and monthly quota exhaustion (99991403)
// fail fast without retrying, even when wrapped in HTTP 429/5xx.
func (u *Client) TenantToken(ctx context.Context) (token string, expiresIn int64, err error) {
	var lastErr error
	for attempt := range tenantTokenAttempts {
		if attempt > 0 {
			wait := tenantTokenBackoff[min(attempt-1, len(tenantTokenBackoff)-1)]
			var le *Error
			if errors.As(lastErr, &le) && le.RetryAfter > 0 {
				if le.RetryAfter > tenantTokenMostWait {
					return "", 0, lastErr
				}
				wait = max(wait, le.RetryAfter)
			}
			if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
				return "", 0, lastErr
			}
			if err := tenantTokenSleep(ctx, wait); err != nil {
				return "", 0, err
			}
		}
		tok, exp, retry, err := u.tenantTokenOnce(ctx)
		if err == nil {
			return tok, exp, nil
		}
		lastErr = err
		if !retry || ctx.Err() != nil {
			return "", 0, err
		}
	}
	return "", 0, lastErr
}

func (u *Client) tenantTokenOnce(ctx context.Context) (token string, expiresIn int64, retry bool, err error) {
	var out struct {
		Code   int    `json:"code"`
		Token  string `json:"tenant_access_token"`
		Expire int64  `json:"expire"`
	}
	status, h, err := u.postApp(ctx, "tenant token", tenantTokenPath, map[string]string{
		"app_id": string(u.app.AppID), "app_secret": u.app.AppSecret}, &out)
	if err != nil {
		var le *Error
		if errors.As(err, &le) {
			return "", 0, RetryableTenantTokenFailure(status, le.Code, false), err
		}
		return "", 0, false, err
	}
	if status/100 != 2 || out.Code != 0 || out.Token == "" {
		e := u.tenantTokenError(status, h, out.Code)
		return "", 0, RetryableTenantTokenFailure(status, out.Code, true), e
	}
	return out.Token, out.Expire, false, nil
}

// tenantTokenError classifies a failed tenant-token response. Permanent credential/app-status
// codes and monthly quota exhaustion (99991403) keep non-transient kinds even when returned
// with an HTTP 429/5xx status so callers fail fast instead of retrying.
func (u *Client) tenantTokenError(status int, h http.Header, code int) *Error {
	e := u.statusError("tenant token", status, h, code)
	switch {
	case PermanentTenantTokenCode(code):
		e.Kind = wire.ErrKindAuth
		e.RetryAfter = 0
	case code == codeMonthlyQuotaExceeded:
		e.Kind = wire.ErrKindOther
		e.RetryAfter = 0
	}
	return e
}

// BotInfo returns the app bot's open id, which the long connection matches real mentions against.
func (u *Client) BotInfo(ctx context.Context) (BotInfo, error) {
	token, _, err := u.TenantToken(ctx)
	if err != nil {
		return BotInfo{}, err
	}
	var out struct {
		Code int     `json:"code"`
		Msg  string  `json:"msg"`
		Bot  BotInfo `json:"bot"`
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.app.Open+"/open-apis/bot/v3/info", nil)
	if err != nil {
		return BotInfo{}, &Error{Kind: wire.ErrKindOther, Op: "bot_info", Msg: err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	status, h, err := u.do(req, "bot_info", &out)
	if err != nil {
		return BotInfo{}, err
	}
	if status/100 != 2 || out.Code != 0 || out.Bot.OpenID == "" {
		return BotInfo{}, u.statusError("bot_info", status, h, out.Code)
	}
	return out.Bot, nil
}

// Endpoint is where the app's event long connection is opened.
func (u *Client) Endpoint(ctx context.Context) (Endpoint, error) {
	var out struct {
		Code int      `json:"code"`
		Data Endpoint `json:"data"`
	}
	status, h, err := u.postApp(ctx, "endpoint", endpointPath, map[string]string{
		"AppID": string(u.app.AppID), "AppSecret": u.app.AppSecret}, &out)
	if err != nil {
		return Endpoint{}, err
	}
	if status/100 != 2 || out.Code != 0 || out.Data.URL == "" {
		return Endpoint{}, u.statusError("endpoint", status, h, out.Code)
	}
	return out.Data, nil
}

func (u *Client) postApp(ctx context.Context, op, path string, body map[string]string, out any) (int, http.Header, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.app.Open+path, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, &Error{Kind: wire.ErrKindOther, Op: op, Msg: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	return u.do(req, op, out)
}
