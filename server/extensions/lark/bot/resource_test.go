package bot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
)

type rotatingTokenPlatform struct {
	tokens []string
	calls  atomic.Int32
}

func (p *rotatingTokenPlatform) Endpoint(context.Context) (larkauth.Endpoint, error) {
	return larkauth.Endpoint{}, nil
}

func (p *rotatingTokenPlatform) TenantToken(context.Context) (string, int64, error) {
	idx := int(p.calls.Add(1)) - 1
	if idx >= len(p.tokens) {
		idx = len(p.tokens) - 1
	}
	return p.tokens[idx], 3600, nil
}

func (p *rotatingTokenPlatform) BotInfo(context.Context) (larkauth.BotInfo, error) {
	return larkauth.BotInfo{OpenID: testBotOpenID, AppName: "Test Bot"}, nil
}

func newResourceAPI(feishu *feishuFake, platform Platform) (*feishuAPI, *[]time.Duration) {
	waits := []time.Duration{}
	if platform == nil {
		platform = &fakePlatform{bot: testBotOpenID}
	}
	api := &feishuAPI{
		domain:   feishu.server.URL,
		http:     feishu.server.Client(),
		platform: platform,
		now:      time.Now,
		wait: func(_ context.Context, d time.Duration) error {
			waits = append(waits, d)
			return nil
		},
	}
	return api, &waits
}

func TestDownloadResourceSuccessAndSizeBounds(t *testing.T) {
	t.Run("image_exact_3MiB_succeeds_and_3MiB_plus_1_fails", func(t *testing.T) {
		feishu := newFeishuFake(t)
		exact := bytes.Repeat([]byte{0x89}, maxImageBytes)
		over := bytes.Repeat([]byte{0x89}, maxImageBytes+1)
		feishu.setResource("om_1", "image", "img_exact", fakeResource{contentType: "image/png", body: exact})
		feishu.setResource("om_1", "image", "img_over", fakeResource{contentType: "image/png", body: over})

		api, waits := newResourceAPI(feishu, nil)
		got, ct, err := api.downloadResource(context.Background(), "om_1", "img_exact", "image", maxImageBytes)
		if err != nil {
			t.Fatalf("exact 3 MiB image failed: %v", err)
		}
		if len(got) != maxImageBytes || ct != "image/png" {
			t.Fatalf("got len=%d ct=%q", len(got), ct)
		}

		_, _, err = api.downloadResource(context.Background(), "om_1", "img_over", "image", maxImageBytes)
		if !errors.Is(err, errResourceTooLarge) {
			t.Fatalf("over 3 MiB err = %v, want errResourceTooLarge", err)
		}
		if len(*waits) != 0 {
			t.Fatalf("oversized download must not retry, waits=%v", *waits)
		}
	})

	t.Run("file_50MiB_plus_1_content_length_fast_reject_and_streaming_bound", func(t *testing.T) {
		var bodyServed atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "file_cl") {
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Length", fmt.Sprintf("%d", maxFileBytes+1))
				w.WriteHeader(http.StatusOK)
				return
			}
			// Chunked stream with unknown Content-Length exceeding 1024-byte cap.
			w.Header().Set("Content-Type", "application/json")
			flusher, _ := w.(http.Flusher)
			w.WriteHeader(http.StatusOK)
			if flusher != nil {
				flusher.Flush()
			}
			bodyServed.Store(true)
			_, _ = w.Write(bytes.Repeat([]byte("a"), 2048))
		}))
		t.Cleanup(srv.Close)

		waits := []time.Duration{}
		api := &feishuAPI{
			domain: srv.URL, http: srv.Client(), platform: &fakePlatform{bot: testBotOpenID},
			now: time.Now, wait: func(_ context.Context, d time.Duration) error {
				waits = append(waits, d)
				return nil
			},
		}

		if _, _, err := api.downloadResource(context.Background(), "om_f", "file_cl", "file", maxFileBytes); !errors.Is(err, errResourceTooLarge) {
			t.Fatalf("Content-Length > 50 MiB err = %v, want errResourceTooLarge", err)
		}
		if _, _, err := api.downloadResource(context.Background(), "om_f", "file_stream", "file", 1024); !errors.Is(err, errResourceTooLarge) {
			t.Fatalf("streamed over-limit err = %v, want errResourceTooLarge", err)
		}
		if !bodyServed.Load() || len(waits) != 0 {
			t.Fatalf("bodyServed=%v waits=%v", bodyServed.Load(), waits)
		}
	})

	t.Run("http_200_json_file_returned_as_raw_bytes", func(t *testing.T) {
		feishu := newFeishuFake(t)
		payload := []byte(`{"code":99991672,"msg":"user data json file"}`)
		feishu.setResource("om_json", "file", "file_json", fakeResource{
			contentType: "application/json",
			body:        payload,
		})
		api, _ := newResourceAPI(feishu, nil)
		got, ct, err := api.downloadResource(context.Background(), "om_json", "file_json", "file", maxFileBytes)
		if err != nil {
			t.Fatalf("HTTP 200 JSON file must succeed: %v", err)
		}
		if !bytes.Equal(got, payload) || ct != "application/json" {
			t.Fatalf("got=(%q, %q), want=(%q, application/json)", got, ct, payload)
		}
	})
}

func TestDownloadResourceRefusalCodesFailFastWithoutRetry(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		wantErr  error
		wantCode int
	}{
		{"234009_on_403", http.StatusForbidden, `{"code":234009,"msg":"external group permission"}`, errResourceRestricted, 234009},
		{"234009_on_500_no_retry", http.StatusInternalServerError, `{"code":234009,"msg":"external group permission"}`, errResourceRestricted, 234009},
		{"234038_on_400", http.StatusBadRequest, `{"code":234038,"msg":"file is restricted"}`, errResourceRestricted, 234038},
		{"234038_on_503_no_retry", http.StatusServiceUnavailable, `{"code":234038,"msg":"file is restricted"}`, errResourceRestricted, 234038},
		{"234037_on_400", http.StatusBadRequest, `{"code":234037,"msg":"file size exceeds limit"}`, errResourceTooLarge, 234037},
		{"234037_on_500_no_retry", http.StatusInternalServerError, `{"code":234037,"msg":"file size exceeds limit"}`, errResourceTooLarge, 234037},
		{"http_413_empty_body", http.StatusRequestEntityTooLarge, "", errResourceTooLarge, 0},
		{"monthly_quota_99991403_on_429", http.StatusTooManyRequests, `{"code":99991403,"msg":"quota exceeded"}`, nil, botcodec.CodeMonthlyQuotaExceeded},
		{"no_permission_99991672", http.StatusForbidden, `{"code":99991672,"msg":"no permission"}`, nil, 99991672},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			feishu := newFeishuFake(t)
			for range resourceMaxAttempts {
				feishu.queueResource("om_ref", "file", "file_k", fakeResource{
					status:      tc.status,
					contentType: "application/json",
					body:        []byte(tc.body),
				})
			}
			api, waits := newResourceAPI(feishu, nil)
			_, _, err := api.downloadResource(context.Background(), "om_ref", "file_k", "file", maxFileBytes)
			if err == nil {
				t.Fatal("expected refusal error")
			}
			if feishu.resourceCallCount() != 1 || len(*waits) != 0 {
				t.Fatalf("calls=%d waits=%v, want 1 call and 0 waits", feishu.resourceCallCount(), *waits)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			var pe *platformError
			if !errors.As(err, &pe) || pe.code != tc.wantCode {
				t.Fatalf("platformError = %+v, want code %d", pe, tc.wantCode)
			}
		})
	}
}

func TestDownloadResourceTransientRetriesMixedSequenceAndBudget(t *testing.T) {
	t.Run("recovers_after_503_and_429_honoring_retry_wait", func(t *testing.T) {
		feishu := newFeishuFake(t)
		feishu.queueResource("om_r", "image", "img_r",
			fakeResource{status: http.StatusServiceUnavailable, contentType: "application/json", body: []byte(`{"code":99991500,"msg":"busy"}`)},
			fakeResource{
				status: http.StatusTooManyRequests, contentType: "application/json",
				body:    []byte(`{"code":99991400,"msg":"throttled"}`),
				headers: http.Header{"X-Ogw-Ratelimit-Reset": []string{"1"}},
			},
			fakeResource{status: http.StatusOK, contentType: "image/jpeg", body: []byte("JPEGDATA")},
		)
		api, waits := newResourceAPI(feishu, nil)
		got, ct, err := api.downloadResource(context.Background(), "om_r", "img_r", "image", maxImageBytes)
		if err != nil {
			t.Fatalf("transient failures should recover: %v", err)
		}
		if string(got) != "JPEGDATA" || ct != "image/jpeg" {
			t.Fatalf("got=(%q, %q)", got, ct)
		}
		if feishu.resourceCallCount() != 3 {
			t.Fatalf("calls = %d, want 3", feishu.resourceCallCount())
		}
		if len(*waits) != 2 || (*waits)[0] != 200*time.Millisecond || (*waits)[1] != time.Second {
			t.Fatalf("waits = %v, want [200ms 1s]", *waits)
		}
	})

	t.Run("mixed_transient_then_permanent_stops_immediately", func(t *testing.T) {
		feishu := newFeishuFake(t)
		feishu.queueResource("om_mix", "file", "file_mix",
			fakeResource{status: http.StatusServiceUnavailable, contentType: "application/json", body: []byte(`{"code":99991500,"msg":"temporary"}`)},
			fakeResource{status: http.StatusForbidden, contentType: "application/json", body: []byte(`{"code":234009,"msg":"restricted"}`)},
			fakeResource{status: http.StatusOK, contentType: "text/plain", body: []byte("unreachable")},
		)
		api, waits := newResourceAPI(feishu, nil)
		_, _, err := api.downloadResource(context.Background(), "om_mix", "file_mix", "file", maxFileBytes)
		if !errors.Is(err, errResourceRestricted) {
			t.Fatalf("err = %v, want errResourceRestricted", err)
		}
		if feishu.resourceCallCount() != 2 || len(*waits) != 1 {
			t.Fatalf("calls=%d waits=%v, want 2 calls and 1 wait", feishu.resourceCallCount(), *waits)
		}
	})

	t.Run("retry_after_exceeding_budget_stops_without_extra_request", func(t *testing.T) {
		feishu := newFeishuFake(t)
		feishu.queueResource("om_b", "image", "img_b",
			fakeResource{
				status: http.StatusTooManyRequests, contentType: "application/json",
				body:    []byte(`{"code":99991400,"msg":"throttled"}`),
				headers: http.Header{"Retry-After": []string{"10"}},
			},
			fakeResource{status: http.StatusOK, contentType: "image/png", body: []byte("ok")},
		)
		api, waits := newResourceAPI(feishu, nil)
		if _, _, err := api.downloadResource(context.Background(), "om_b", "img_b", "image", maxImageBytes); err == nil {
			t.Fatal("expected rate-limit error")
		}
		if feishu.resourceCallCount() != 1 || len(*waits) != 0 {
			t.Fatalf("calls=%d waits=%v, want 1 call and 0 waits", feishu.resourceCallCount(), *waits)
		}
	})

	t.Run("token_expired_refreshes_once", func(t *testing.T) {
		feishu := newFeishuFake(t)
		feishu.queueResource("om_t", "image", "img_t",
			fakeResource{status: http.StatusBadRequest, contentType: "application/json", body: []byte(`{"code":99991663,"msg":"token expired"}`)},
			fakeResource{status: http.StatusOK, contentType: "image/png", body: []byte("PNG")},
		)
		plat := &rotatingTokenPlatform{tokens: []string{"old-tok", "fresh-tok"}}
		api, waits := newResourceAPI(feishu, plat)
		got, _, err := api.downloadResource(context.Background(), "om_t", "img_t", "image", maxImageBytes)
		if err != nil || string(got) != "PNG" {
			t.Fatalf("got=(%q, %v), want PNG", got, err)
		}
		if feishu.resourceCallCount() != 2 || plat.calls.Load() != 2 || len(*waits) != 0 {
			t.Fatalf("calls=%d tokens=%d waits=%v", feishu.resourceCallCount(), plat.calls.Load(), *waits)
		}
	})

	t.Run("context_cancel_and_timeout_respected", func(t *testing.T) {
		feishu := newFeishuFake(t)
		feishu.queueResource("om_c", "image", "img_c",
			fakeResource{status: http.StatusInternalServerError, contentType: "application/json", body: []byte(`{"code":99991500,"msg":"err"}`)},
			fakeResource{status: http.StatusOK, contentType: "image/png", body: []byte("ok")},
		)
		ctx, cancel := context.WithCancel(context.Background())
		api := &feishuAPI{
			domain: feishu.server.URL, http: feishu.server.Client(), platform: &fakePlatform{bot: testBotOpenID},
			now: time.Now, wait: func(wctx context.Context, _ time.Duration) error {
				cancel()
				return wctx.Err()
			},
		}
		_, _, err := api.downloadResource(ctx, "om_c", "img_c", "image", maxImageBytes)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if feishu.resourceCallCount() != 1 {
			t.Fatalf("calls = %d, want 1", feishu.resourceCallCount())
		}

		// Slow endpoint respects ctx timeout.
		slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		}))
		t.Cleanup(slow.Close)
		tctx, tcancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer tcancel()
		slowAPI := &feishuAPI{domain: slow.URL, http: slow.Client(), platform: &fakePlatform{bot: testBotOpenID}, now: time.Now}
		_, _, err = slowAPI.downloadResource(tctx, "om_slow", "img_slow", "image", maxImageBytes)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("slow err = %v, want context.DeadlineExceeded", err)
		}
	})
}

func TestDownloadResourceAndGetMessageNeverLeakToken(t *testing.T) {
	const secretTok = "t-super-secret-tenant-token-9988"
	const querySecret = "ticket=top-secret-ticket-7766"

	feishu := newFeishuFake(t)
	feishu.setResource("om_leak", "file", "file_leak", fakeResource{
		status: http.StatusForbidden, contentType: "application/json",
		body: []byte(fmt.Sprintf(`{"code":234038,"msg":"denied Bearer %s token=%s url=https://open.feishu.cn/x?%s"}`, secretTok, secretTok, querySecret)),
	})
	feishu.queueMessageGet("om_leak_msg", false, scriptedGetReply{
		status: http.StatusForbidden,
		body:   fmt.Sprintf(`{"code":99991672,"msg":"no perm Bearer %s raw %s https://open.feishu.cn/m?%s"}`, secretTok, secretTok, querySecret),
	})

	plat := &rotatingTokenPlatform{tokens: []string{secretTok}}
	api, _ := newResourceAPI(feishu, plat)
	if _, _, err := api.downloadResource(context.Background(), "om_leak", "file_leak", "file", maxFileBytes); err == nil || strings.Contains(err.Error(), secretTok) || strings.Contains(err.Error(), querySecret) {
		t.Fatalf("resource err = %v", err)
	}
	if _, err := api.getMessage(context.Background(), "om_leak_msg", false); err == nil || strings.Contains(err.Error(), secretTok) || strings.Contains(err.Error(), querySecret) {
		t.Fatalf("getMessage err = %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
		_, _ = io.WriteString(w, "")
	}))
	t.Cleanup(srv.Close)
	badAPI := &feishuAPI{domain: srv.URL, http: srv.Client(), platform: plat, now: time.Now, wait: func(context.Context, time.Duration) error { return nil }}
	if _, _, err := badAPI.downloadResource(context.Background(), "om_t", "k", "image", maxImageBytes); err == nil || strings.Contains(err.Error(), secretTok) {
		t.Fatalf("transport err = %v", err)
	}
}

func TestGetMessageRetriesTransientAndFailsFastPermanent(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.queueMessageGet("om_fwd", false,
		scriptedGetReply{status: http.StatusBadGateway, body: `{"code":99991500,"msg":"temporary"}`},
		scriptedGetReply{
			status: http.StatusOK,
			body:   `{"code":0,"data":{"items":[{"message_id":"om_fwd","msg_type":"text","body":{"content":"{\"text\":\"hello\"}"}}]}}`,
		},
	)
	api, waits := newResourceAPI(feishu, nil)
	items, err := api.getMessage(context.Background(), "om_fwd", false)
	if err != nil {
		t.Fatalf("transient getMessage should recover: %v", err)
	}
	if len(items) != 1 || items[0].MessageID() != "om_fwd" {
		t.Fatalf("items = %+v", items)
	}
	if feishu.messageReadCalls() != 2 || len(*waits) != 1 {
		t.Fatalf("reads=%d waits=%v, want 2/1", feishu.messageReadCalls(), *waits)
	}

	// Permanent 403 fails fast with 0 retries.
	before := feishu.messageReadCalls()
	_, err = api.getMessage(context.Background(), "om_denied", false)
	if err == nil {
		t.Fatal("expected permanent 403 error")
	}
	if feishu.messageReadCalls()-before != 1 || len(*waits) != 1 {
		t.Fatalf("permanent 403 retried: reads=%d waits=%v", feishu.messageReadCalls()-before, *waits)
	}
}
