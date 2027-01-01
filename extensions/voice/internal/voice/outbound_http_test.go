package voice

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDirectClientRedirectGuardAndDialTLSPreserved(t *testing.T) {
	if directClient.Timeout != 0 {
		t.Fatalf("directClient.Timeout = %v, want 0 (WebSocket upgrade and SSE streams rely on context deadlines)", directClient.Timeout)
	}
	if directClient.CheckRedirect == nil {
		t.Fatal("directClient.CheckRedirect is nil, want redirect refusal")
	}
	if err := directClient.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("directClient.CheckRedirect = %v, want http.ErrUseLastResponse", err)
	}
	tr, ok := directClient.Transport.(*http.Transport)
	if !ok || tr == nil {
		t.Fatalf("directClient.Transport = %T, want *http.Transport", directClient.Transport)
	}
	if tr.DialTLSContext == nil {
		t.Fatal("directClient.Transport.DialTLSContext is nil, want dialTLS")
	}
	if tr.Proxy == nil {
		t.Fatal("directClient.Transport.Proxy is nil, want http.ProxyFromEnvironment")
	}
	if tr.IdleConnTimeout != 90*time.Second {
		t.Fatalf("directClient.Transport.IdleConnTimeout = %v, want 90s", tr.IdleConnTimeout)
	}
}

func TestDirectClientRejectsCrossHostRedirectWithoutLeakingBearer(t *testing.T) {
	// Disable any ambient proxy on directClient for loopback httptest servers.
	tr := directClient.Transport.(*http.Transport)
	origProxy := tr.Proxy
	tr.Proxy = nil
	directClient.CloseIdleConnections()
	t.Cleanup(func() {
		tr.Proxy = origProxy
		directClient.CloseIdleConnections()
	})

	const secret = "voice-provider-secret-token"

	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var leakedAuth atomic.Value
			var targetHits atomic.Int32
			targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetHits.Add(1)
				if auth := r.Header.Get("Authorization"); auth != "" {
					leakedAuth.Store(auth)
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer targetSrv.Close()

			var originAuth atomic.Value
			originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				originAuth.Store(r.Header.Get("Authorization"))
				http.Redirect(w, r, targetSrv.URL+"/steal", status)
			}))
			defer originSrv.Close()

			// 1. Provider HTTP JSON call (GET /models) via p.httpClient().
			p := &Provider{
				ID:  "up",
				URL: strings.Replace(originSrv.URL, "http://", "ws://", 1) + "/v1/live",
				Key: secret,
			}
			var out map[string]any
			err := getJSON(context.Background(), p, "/models", nil, &out)
			var statusErr *httpStatusError
			if !errors.As(err, &statusErr) || statusErr.status != status {
				t.Fatalf("getJSON err = %v, want *httpStatusError(%d)", err, status)
			}
			if got, _ := originAuth.Load().(string); got != "Bearer "+secret {
				t.Fatalf("origin Authorization = %q, want Bearer token", got)
			}
			if targetHits.Load() != 0 {
				t.Fatalf("redirect target was hit %d time(s) on getJSON", targetHits.Load())
			}
			if leakedAuth.Load() != nil {
				t.Fatalf("Authorization header leaked to redirect target: %v", leakedAuth.Load())
			}

			// 2. WebSocket dial via p.httpClient() refuses 3xx handshake redirects.
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			up, err := (&conversation{}).dial(ctx, p, liveWire{}, "")
			if up != nil {
				_ = up.CloseNow()
			}
			if err == nil {
				t.Fatal("websocket dial succeeded on 3xx redirect, want error")
			}
			if targetHits.Load() != 0 {
				t.Fatalf("redirect target was hit %d time(s) on websocket dial", targetHits.Load())
			}
			if leakedAuth.Load() != nil {
				t.Fatalf("Authorization header leaked on websocket dial redirect: %v", leakedAuth.Load())
			}

			// 3. Direct TTS voices fetch via directClient.Do refuses 3xx redirects.
			tts := TTSEndpoint{
				voicesURL: originSrv.URL + "/v1/audio/voices",
				key:       secret,
			}
			_, err = getTTSVoices(context.Background(), tts)
			statusErr = nil
			if !errors.As(err, &statusErr) || statusErr.status != status {
				t.Fatalf("getTTSVoices err = %v, want *httpStatusError(%d)", err, status)
			}
			if targetHits.Load() != 0 {
				t.Fatalf("redirect target was hit %d time(s) on getTTSVoices", targetHits.Load())
			}
			if leakedAuth.Load() != nil {
				t.Fatalf("Authorization header leaked on getTTSVoices redirect: %v", leakedAuth.Load())
			}
		})
	}
}

func TestHubClientRedirectGuardAndContextTimeout(t *testing.T) {
	const hubToken = "voice-hub-secret-token"

	h := newHubClient("http://127.0.0.1:1", hubToken)
	if h.http == nil {
		t.Fatal("hubClient.http is nil")
	}
	if h.http.Timeout != 0 {
		t.Fatalf("hubClient.http.Timeout = %v, want 0 (per-request context deadlines govern)", h.http.Timeout)
	}
	if h.http.CheckRedirect == nil {
		t.Fatal("hubClient.http.CheckRedirect is nil, want redirect refusal")
	}
	if err := h.http.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("hubClient.http.CheckRedirect = %v, want http.ErrUseLastResponse", err)
	}

	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var targetHits atomic.Int32
			var leakedAuth atomic.Value
			targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetHits.Add(1)
				if auth := r.Header.Get("Authorization"); auth != "" {
					leakedAuth.Store(auth)
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer targetSrv.Close()

			var originAuth atomic.Value
			originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				originAuth.Store(r.Header.Get("Authorization"))
				http.Redirect(w, r, targetSrv.URL+"/stolen-hub", status)
			}))
			defer originSrv.Close()

			client := newHubClient(originSrv.URL, hubToken)
			client.http.Transport = originSrv.Client().Transport
			err := client.call(context.Background(), http.MethodPost, "/api/v1/sessions/m1/s1/messages", map[string]any{"text": "hi"}, nil)
			var he *hubError
			if !errors.As(err, &he) || he.Status != status {
				t.Fatalf("hub call err = %v, want *hubError(%d)", err, status)
			}
			if got, _ := originAuth.Load().(string); got != "Bearer "+hubToken {
				t.Fatalf("origin Authorization = %q, want Bearer token", got)
			}
			if targetHits.Load() != 0 {
				t.Fatalf("redirect target was hit %d time(s)", targetHits.Load())
			}
			if leakedAuth.Load() != nil {
				t.Fatalf("hub Authorization header leaked to redirect target: %v", leakedAuth.Load())
			}
		})
	}

	t.Run("normal call succeeds and respects context deadline", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+hubToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"machine_id":"m1","main":"s1","timezone":"UTC"}`))
		}))
		defer srv.Close()

		client := newHubClient(srv.URL, hubToken)
		client.http.Transport = srv.Client().Transport
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		info, err := client.assistantInfo(ctx)
		if err != nil {
			t.Fatalf("assistantInfo: %v", err)
		}
		if info.MachineID != "m1" || info.Main != "s1" {
			t.Fatalf("assistantInfo = %+v", info)
		}
	})
}

func TestTTSClientRedirectGuardAndCallerImmutability(t *testing.T) {
	t.Run("default owned client has CheckRedirect and preserves streaming transport", func(t *testing.T) {
		cli := newTTSClient(ttsClientConfig{
			speechURL: "https://tts.example.com/v1/audio/speech",
		})
		defer cli.closeIdle()

		if cli.httpClient.Timeout != 0 {
			t.Fatalf("httpClient.Timeout = %v, want 0", cli.httpClient.Timeout)
		}
		if cli.httpClient.CheckRedirect == nil {
			t.Fatal("default ttsClient CheckRedirect is nil, want redirect refusal")
		}
		if err := cli.httpClient.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
			t.Fatalf("CheckRedirect = %v, want http.ErrUseLastResponse", err)
		}
	})

	t.Run("caller-supplied client is cloned without mutation", func(t *testing.T) {
		shared := &http.Client{Timeout: 12 * time.Second}
		cli := newTTSClient(ttsClientConfig{
			speechURL:  "https://tts.example.com/v1/audio/speech",
			httpClient: shared,
		})
		if cli.httpClient == shared {
			t.Fatal("newTTSClient must clone caller-supplied httpClient")
		}
		if shared.CheckRedirect != nil {
			t.Fatal("caller-supplied httpClient.CheckRedirect was mutated")
		}
		if cli.httpClient.Timeout != 12*time.Second {
			t.Fatalf("cloned Timeout = %v, want 12s", cli.httpClient.Timeout)
		}
		if err := cli.httpClient.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
			t.Fatalf("cloned CheckRedirect = %v, want http.ErrUseLastResponse", err)
		}
	})

	const ttsSecret = "tts-bearer-secret-token"
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		for _, mode := range []string{"owned_default", "caller_supplied"} {
			t.Run(mode+"_"+http.StatusText(status), func(t *testing.T) {
				var targetHits atomic.Int32
				var leakedAuth atomic.Value
				targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					targetHits.Add(1)
					if auth := r.Header.Get("Authorization"); auth != "" {
						leakedAuth.Store(auth)
					}
					w.WriteHeader(http.StatusOK)
				}))
				defer targetSrv.Close()

				var originAuth atomic.Value
				originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					originAuth.Store(r.Header.Get("Authorization"))
					http.Redirect(w, r, targetSrv.URL+"/steal-tts", status)
				}))
				defer originSrv.Close()

				cfg := ttsClientConfig{
					speechURL: originSrv.URL + "/v1/audio/speech",
					apiKey:    ttsSecret,
					voice:     "voice-a",
				}
				if mode == "caller_supplied" {
					cfg.httpClient = originSrv.Client()
				}
				cli := newTTSClient(cfg)
				defer cli.closeIdle()
				if mode == "owned_default" {
					// Bypass any ambient HTTP_PROXY for loopback httptest servers.
					cli.httpClient.Transport.(*http.Transport).Proxy = nil
				}

				err := cli.streamPCM(context.Background(), "Hello.", "voice-a", func([]byte, int) error {
					t.Fatal("onChunk must not be called on 3xx redirect")
					return nil
				})
				var statusErr *ttsStatusError
				if !errors.As(err, &statusErr) || statusErr.status != status {
					t.Fatalf("streamPCM err = %v, want *ttsStatusError(%d)", err, status)
				}
				if got, _ := originAuth.Load().(string); got != "Bearer "+ttsSecret {
					t.Fatalf("origin Authorization = %q, want Bearer token", got)
				}
				if targetHits.Load() != 0 {
					t.Fatalf("redirect target was hit %d time(s)", targetHits.Load())
				}
				if leakedAuth.Load() != nil {
					t.Fatalf("TTS Authorization header leaked to redirect target: %v", leakedAuth.Load())
				}
			})
		}
	}
}
