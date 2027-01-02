package push

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
	"github.com/nwverse/persona/server/internal/webpush"
	"github.com/nwverse/persona/server/internal/webpush/webpushtest"
)

// A subscription is its credential's: another may replace or drop it only by presenting its endpoint (the same
// browser, signed in again). Revoking the credential drops it; one endpoint is one row; the hub keeps pushapp.WebPushMax.
func TestWebPushSubscriptionsBelongToTheirCredential(t *testing.T) {
	w := newWebPusher(nil, t.Logf)
	sub := func(device, credential, endpoint string) Subscription {
		return Subscription{Device: device, Credential: credential, Endpoint: endpoint, Browser: device}
	}
	if err := w.Subscribe(sub("web-1", "cred-a", "https://fcm.googleapis.com/a")); err != nil {
		t.Fatal(err)
	}
	if err := w.Subscribe(sub("web-1", "cred-b", "https://fcm.googleapis.com/b")); !errors.Is(err, pushapp.ErrWebPushOwned) {
		t.Fatalf("another credential replaced it: %v", err)
	}
	if _, err := w.Unsubscribe("web-1", "cred-b", ""); !errors.Is(err, pushapp.ErrWebPushOwned) {
		t.Fatalf("another credential dropped it: %v", err)
	}
	if err := w.Subscribe(sub("web-1", "cred-b", "https://fcm.googleapis.com/a")); err != nil {
		t.Fatalf("the same browser signed in again: %v", err)
	}
	if s, _ := w.Get("web-1"); s.Credential != "cred-b" {
		t.Fatalf("kept %+v", s)
	}
	if ok, err := w.Unsubscribe("web-1", "cred-a", "https://fcm.googleapis.com/a"); !ok || err != nil {
		t.Fatalf("drop with its endpoint: %v %v", ok, err)
	}

	// The same endpoint under a new device id (the browser's storage was cleared) replaces the old row.
	_ = w.Subscribe(sub("web-2", "cred-a", "https://fcm.googleapis.com/two"))
	_ = w.Subscribe(sub("web-3", "cred-a", "https://fcm.googleapis.com/two"))
	if _, ok := w.Get("web-2"); ok || len(w.List()) != 1 {
		t.Fatalf("one endpoint, two rows: %v", w.List())
	}
	w.SignedOut("cred-a")
	if len(w.List()) != 0 {
		t.Fatalf("signed out, kept %v", w.List())
	}

	// at the cap, the one renewed longest ago goes.
	at := time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)
	for i := range pushapp.WebPushMax + 1 {
		w.SetClock(func() time.Time { return at.Add(time.Duration(i) * time.Minute) })
		if err := w.Subscribe(sub(fmt.Sprintf("web-%02d", i), "", fmt.Sprintf("https://fcm.googleapis.com/%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := w.Get("web-00"); ok || len(w.List()) != pushapp.WebPushMax {
		t.Fatalf("%d kept, oldest there: %v", len(w.List()), ok)
	}
}

// webPushStore keeps settings as JSON, as Postgres does; failWrite fails the next write.
type webPushStore struct {
	mu        sync.Mutex
	values    map[string]json.RawMessage
	failWrite bool
}

func (s *webPushStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.values[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(v, out)
}

func (s *webPushStore) PutSetting(_ context.Context, key string, v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failWrite {
		s.failWrite = false
		return errors.New("synthetic write failure")
	}
	b, err := json.Marshal(v)
	if err == nil {
		s.values[key] = b
	}
	return err
}

// The key is made once and kept; the subscriptions are kept whole and read back at the next start; a write that
// fails changes nothing.
func TestWebPushKeepsItsKeyAndSubscriptionsInTheHubsSettings(t *testing.T) {
	store := &webPushStore{values: map[string]json.RawMessage{}}
	w := newWebPusher(store, t.Logf)
	k1, err := w.Key(context.Background())
	if err != nil || !k1.Valid() {
		t.Fatal(k1, err)
	}
	if _, ok := store.values[pushapp.WebPushKeysSetting]; !ok {
		t.Fatal("key not stored")
	}
	if err := w.Subscribe(Subscription{Device: "web-1", Credential: "c", Endpoint: "https://fcm.googleapis.com/1", Key: k1.Public}); err != nil {
		t.Fatal(err)
	}
	store.failWrite = true
	if err := w.Subscribe(Subscription{Device: "web-2", Endpoint: "https://fcm.googleapis.com/2", Key: k1.Public}); err == nil {
		t.Fatal("a failed write was taken")
	}
	if _, ok := w.Get("web-2"); ok {
		t.Fatal("a failed write changed the list")
	}

	again := newWebPusher(store, t.Logf)
	k2, _ := again.Key(context.Background())
	if k2 != k1 {
		t.Fatal("a second start made another key")
	}
	if s, ok := again.Get("web-1"); !ok || s.Credential != "c" || s.Key != k1.Public {
		t.Fatalf("read back %+v %v", s, ok)
	}
	if _, ok := again.Get("web-2"); ok {
		t.Fatal("read back the failed one")
	}
}

type webPushRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn webPushRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestWebPushCancelDuringRetryBackoffSkipsPostOnceAndPreservesStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWebPusher(nil, func(string, ...any) {})
		w.SetRetryWaits([]time.Duration{5 * time.Second})

		var checkCalls, rtCalls atomic.Int32
		w.SetEndpointChecker(func(endpoint string) (string, error) {
			checkCalls.Add(1)
			return "push.example.test", nil
		})
		w.SetHTTPClient(&http.Client{
			Transport: webPushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if err := r.Context().Err(); err != nil {
					return nil, err
				}
				rtCalls.Add(1)
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Body:       io.NopCloser(strings.NewReader("refused for the test")),
					Header:     http.Header{},
					Request:    r,
				}, nil
			}),
		})

		keys, err := w.Key(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		b, err := webpushtest.NewBrowser("https://push.example.test/cancel-backoff")
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Subscribe(Subscription{
			Device: "web-cancel", Endpoint: b.Sub.Endpoint, P256DH: b.Sub.P256DH, Auth: b.Sub.Auth, Key: keys.Public,
		}); err != nil {
			t.Fatal(err)
		}
		sub, ok := w.Get("web-cancel")
		if !ok {
			t.Fatal("subscription missing")
		}
		checkCalls.Store(0)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		type res struct {
			status int
			err    error
		}
		done := make(chan res, 1)
		go func() {
			st, err := w.Push(ctx, sub, []byte(`{"v":1,"kind":"test"}`), webpush.Message{TTL: AwayFor})
			done <- res{st, err}
		}()

		// Wait until attempt 1 has returned 503 and deliver is durably blocked in the 5s retry backoff select.
		synctest.Wait()
		if calls := rtCalls.Load(); calls != 1 {
			t.Fatalf("attempt count before cancel = %d, want 1", calls)
		}
		cancel()
		synctest.Wait()

		select {
		case got := <-done:
			if got.status != http.StatusServiceUnavailable || got.err == nil || !strings.Contains(got.err.Error(), "503") {
				t.Fatalf("push after backoff cancel = (%d, %v), want (503, 503 error)", got.status, got.err)
			}
		default:
			t.Fatal("push did not return promptly after context cancellation during retry backoff")
		}
		if calls := checkCalls.Load(); calls != 1 {
			t.Fatalf("postOnce check calls = %d, want 1 (must not retry with canceled ctx)", calls)
		}
		if calls := rtCalls.Load(); calls != 1 {
			t.Fatalf("HTTP round trips = %d, want 1", calls)
		}
		if del := w.Delivery("web-cancel"); del.Status != http.StatusServiceUnavailable {
			t.Fatalf("recorded delivery status = %d (err=%q), want 503", del.Status, del.Error)
		}
	})
}

func newWebPusher(store pushapp.WebPushStore, logf func(string, ...any)) *pushapp.WebPusher {
	return NewPusher(Config{WebStore: store, Logf: logf}).web
}
