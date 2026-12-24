package wa

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const hubMaxResponseBytes = 16 << 20

// hubAPI talks to Persona Hub's HTTP API using the extension's scoped Bearer token.
type hubAPI struct {
	base, token string
	http        *http.Client
}

func newHubAPI(base, token string) *hubAPI {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	token = strings.TrimSpace(token)
	if base == "" || token == "" {
		return nil
	}
	return &hubAPI{
		base:  base,
		token: token,
		http:  &http.Client{Timeout: 2 * time.Minute},
	}
}

// hubError captures structured non-2xx responses from the Persona Hub HTTP API.
type hubError struct {
	method, path       string
	status             int
	code, reason, text string
	launcher           string
	model              string
	machineName        string
	availableModels    []string
	availableLaunchers []string
	retryable          *bool
	delivered          string
	retryAfter         time.Duration
	cause              error
}

func (e *hubError) Error() string { return fmt.Sprintf("hub %s %s: %s", e.method, e.path, e.text) }
func (e *hubError) Unwrap() error { return e.cause }

func hubErrorOf(err error) *hubError {
	var he *hubError
	if errors.As(err, &he) {
		return he
	}
	return nil
}

func (h *hubAPI) call(ctx context.Context, method, path string, in, out any) error {
	_, err := h.callWithStatus(ctx, method, path, in, out)
	return err
}

func (h *hubAPI) callWithStatus(ctx context.Context, method, path string, in, out any) (int, error) {
	return h.callWithHeaders(ctx, method, path, nil, in, out)
}

func (h *hubAPI) callWithHeaders(ctx context.Context, method, path string, headers map[string]string, in, out any) (int, error) {
	if h == nil {
		return 0, errors.New("the hub's API is not available to the plugin (permissions.hub)")
	}
	var query url.Values
	if method == http.MethodGet {
		if q, ok := in.(url.Values); ok {
			query, in = q, nil
		}
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.base+path, body)
	if err != nil {
		return 0, err
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		if strings.TrimSpace(v) != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := h.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, readErr := readLimitedBody(resp.Body, hubMaxResponseBytes)
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error              string   `json:"error"`
			Code               string   `json:"code"`
			Reason             string   `json:"reason"`
			Launcher           string   `json:"launcher"`
			Model              string   `json:"model"`
			MachineName        string   `json:"machine_name"`
			AvailableModels    []string `json:"available_models"`
			AvailableLaunchers []string `json:"available_launchers"`
			Retryable          *bool    `json:"retryable"`
			Delivered          string   `json:"delivered"`
			RetryAfter         float64  `json:"retry_after"`
		}
		if readErr == nil {
			_ = json.Unmarshal(raw, &e)
		}
		if e.Error == "" {
			e.Error = resp.Status
		}
		return resp.StatusCode, &hubError{
			method:             method,
			path:               path,
			status:             resp.StatusCode,
			code:               e.Code,
			reason:             e.Reason,
			text:               e.Error,
			launcher:           e.Launcher,
			model:              e.Model,
			machineName:        e.MachineName,
			availableModels:    e.AvailableModels,
			availableLaunchers: e.AvailableLaunchers,
			retryable:          e.Retryable,
			delivered:          strings.TrimSpace(e.Delivered),
			retryAfter:         parseRetryAfter(resp.Header.Get("Retry-After"), e.RetryAfter, time.Now()),
		}
	}
	if readErr != nil {
		if method != http.MethodGet && method != http.MethodHead {
			return resp.StatusCode, &hubError{
				method:    method,
				path:      path,
				status:    resp.StatusCode,
				delivered: "unknown",
				text:      "reading response: " + readErr.Error(),
				cause:     readErr,
			}
		}
		return resp.StatusCode, fmt.Errorf("hub %s %s: reading response: %w", method, path, readErr)
	}
	if out != nil {
		if dst, ok := out.(*[]byte); ok {
			*dst = append((*dst)[:0], raw...)
			return resp.StatusCode, nil
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			return resp.StatusCode, nil
		}
		if err := json.Unmarshal(raw, out); err != nil {
			if method != http.MethodGet && method != http.MethodHead {
				return resp.StatusCode, &hubError{
					method:    method,
					path:      path,
					status:    resp.StatusCode,
					delivered: "unknown",
					text:      "decoding response: " + err.Error(),
					cause:     err,
				}
			}
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

func readLimitedBody(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("response body exceeds %d bytes", limit)
	}
	return b, nil
}

func parseRetryAfter(header string, bodySeconds float64, now time.Time) time.Duration {
	if s := strings.TrimSpace(header); s != "" {
		if secs, err := strconv.Atoi(s); err == nil {
			if secs > 0 {
				return time.Duration(secs) * time.Second
			}
			return 0
		}
		if at, err := http.ParseTime(s); err == nil {
			if d := at.Sub(now); d > 0 {
				return d
			}
			return 0
		}
	}
	if bodySeconds > 0 {
		return time.Duration(bodySeconds * float64(time.Second))
	}
	return 0
}

func errorAlreadyDelivered(err error) bool {
	he := hubErrorOf(err)
	if he == nil {
		return false
	}
	return strings.EqualFold(he.delivered, "delivered") || strings.EqualFold(he.delivered, "yes")
}

func isAmbiguousDeliveryError(err error) bool {
	if err == nil {
		return false
	}
	if he := hubErrorOf(err); he != nil {
		return strings.EqualFold(he.delivered, "unknown")
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

func isAmbiguousContinuationTransportError(err error) bool {
	if err == nil {
		return false
	}
	if he := hubErrorOf(err); he != nil {
		return strings.EqualFold(he.delivered, "unknown")
	}
	return isAmbiguousDeliveryError(err)
}

func conversationGone(err error) bool {
	he := hubErrorOf(err)
	if he == nil {
		return false
	}
	return he.status == http.StatusNotFound || he.status == http.StatusGone
}

func notOpened(err error) bool {
	he := hubErrorOf(err)
	if he == nil {
		return false
	}
	return he.status == http.StatusForbidden && (he.reason == "not_opened" || strings.Contains(strings.ToLower(he.text), "not_opened"))
}

func modelOrLauncherRefused(err error) bool {
	he := hubErrorOf(err)
	if he == nil {
		return false
	}
	switch he.code {
	case "model_unavailable", "launcher_unavailable", "launcher_not_found", "invalid_model", "invalid_effort", "effort_unsupported":
		return true
	}
	return false
}

func startRefusal(he *hubError) (string, bool) {
	if he == nil {
		return "", false
	}
	switch {
	case he.status == http.StatusForbidden && (he.reason == "scope" || he.code == "permission_denied"):
		return "无法启动或修改该会话权限：当前扩展缺少所需的 Hub 权限（请在 Persona 扩展管理中检查权限并重新授权）。", true
	case he.code == "launcher_unavailable" || he.code == "launcher_not_found":
		msg := "指定的启动器不可用"
		if he.launcher != "" {
			msg = fmt.Sprintf("指定的启动器「%s」不可用", he.launcher)
		}
		if he.machineName != "" {
			msg += fmt.Sprintf("（电脑：%s）", he.machineName)
		}
		if len(he.availableLaunchers) > 0 {
			msg += "，可用启动器：" + strings.Join(he.availableLaunchers, "、")
		}
		return msg + "。", true
	case he.code == "model_unavailable" || he.code == "invalid_model":
		msg := "指定的模型不可用"
		if he.model != "" {
			msg = fmt.Sprintf("指定的模型「%s」不可用", he.model)
		}
		if len(he.availableModels) > 0 {
			msg += "，可用模型：" + strings.Join(he.availableModels, "、")
		}
		return msg + "。", true
	case he.code == "invalid_effort" || he.code == "effort_unsupported":
		return "指定的思考强度不被当前模型支持，请检查设置。", true
	case he.status == http.StatusServiceUnavailable && strings.Contains(strings.ToLower(he.text), "offline"):
		return "目标电脑当前离线，暂时无法处理这条请求。", true
	case he.status == http.StatusTooManyRequests:
		return "当前模型或服务限流，请稍后再试。", true
	}
	return "", false
}

func safeHubMessage(err error) string {
	if err == nil {
		return ""
	}
	if he := hubErrorOf(err); he != nil {
		if msg, ok := startRefusal(he); ok {
			return msg
		}
		return clipRunes(scrubError(errors.New(he.text)), 240)
	}
	return clipRunes(scrubError(err), 240)
}

func formatStartError(run *AgentRun, err error) string {
	if he := hubErrorOf(err); he != nil {
		if msg, ok := startRefusal(he); ok {
			return msg
		}
	}
	detail := safeHubMessage(err)
	if detail == "" {
		return "暂时无法启动助手处理这条请求，请稍后重试。"
	}
	return "暂时无法启动助手处理这条请求：" + detail
}

func formatStopError(err error) string {
	detail := safeHubMessage(err)
	if detail == "" {
		return "停止请求失败，请在 Persona 应用中手动停止。"
	}
	return "停止请求失败：" + detail
}
