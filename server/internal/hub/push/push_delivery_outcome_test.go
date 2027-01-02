package push

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestPushSentOutcomeWritebackInMemory(t *testing.T) {
	setup := func(t *testing.T, handler http.Handler, dead bool) (*desk, *gradingStore, chan assistantwire.PushDeliveryFailed) {
		t.Helper()
		srv := httptest.NewServer(handler)
		if dead {
			srv.Close()
		} else {
			t.Cleanup(srv.Close)
		}
		store := newGradingStore()
		p := newPusher(nil, t.Logf)
		t.Cleanup(p.sends.Wait)
		p.store = store
		p.retryWaits = nil
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		p.direct = apns.NewWithKey(apnsConfig{KeyID: "K", TeamID: "T", Topic: "app.example"}, key)
		p.direct.Base = srv.URL
		failures := make(chan assistantwire.PushDeliveryFailed, 4)
		p.onZeroAccepted = func(_ string, ev assistantwire.PushDeliveryFailed) {
			failures <- ev
		}
		h := deskOf(p)

		disablePushGradingForTest(t, h.push)
		return h, store, failures
	}

	t.Run("all accepted", func(t *testing.T) {
		h, store, failures := setup(t, &fakeAPNs{gone: map[string]bool{}}, false)
		_ = h.push.register(Device{DeviceID: "d1", Name: "d1", APNSToken: "tok-1", Topic: "app.example"})
		_ = h.push.register(Device{DeviceID: "d2", Name: "d2", APNSToken: "tok-2", Topic: "app.example"})
		h.push.SendFromPolicy(assistantwire.AssistantID, Policy{Level: assistantwire.LevelP1, RelatedKey: "mem:ok"},
			func(i18n.Lang) map[string]any {
				return map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "hi"}}}
			},
			"", nil, QuietNone, nil, nil)
		h.push.sends.Wait()
		if !h.push.waitInterceptsSaved(5 * time.Second) {
			t.Fatal("writer did not drain")
		}
		rows := store.sentTable()
		if len(rows) != 1 || rows[0].Outcome != db.PushOutcomeAccepted || rows[0].AcceptedCount != 2 || rows[0].RefusedCount != 0 || rows[0].UnknownCount != 0 || rows[0].LastErrorSummary != "" {
			t.Fatalf("rows = %+v, want accepted (2/0/0)", rows)
		}
		select {
		case ev := <-failures:
			t.Fatalf("unexpected zero-acceptance callback: %+v", ev)
		default:
		}
	})

	t.Run("partial refusal", func(t *testing.T) {
		h, store, failures := setup(t, &fakeAPNs{gone: map[string]bool{"tok-bad": true}}, false)
		_ = h.push.register(Device{DeviceID: "d1", Name: "d1", APNSToken: "tok-ok", Topic: "app.example"})
		_ = h.push.register(Device{DeviceID: "d2", Name: "d2", APNSToken: "tok-bad", Topic: "app.example"})
		h.push.SendFromPolicy(assistantwire.AssistantID, Policy{Level: assistantwire.LevelP1, RelatedKey: "mem:partial"},
			func(i18n.Lang) map[string]any {
				return map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "hi"}}}
			},
			"", nil, QuietNone, nil, nil)
		h.push.sends.Wait()
		if !h.push.waitInterceptsSaved(5 * time.Second) {
			t.Fatal("writer did not drain")
		}
		rows := store.sentTable()
		if len(rows) != 1 || rows[0].Outcome != db.PushOutcomeAccepted || rows[0].AcceptedCount != 1 || rows[0].RefusedCount != 1 || rows[0].UnknownCount != 0 || !strings.Contains(rows[0].LastErrorSummary, "410") {
			t.Fatalf("rows = %+v, want accepted (1/1/0, 410 summary)", rows)
		}
		select {
		case ev := <-failures:
			t.Fatalf("unexpected zero-acceptance callback on partial acceptance: %+v", ev)
		default:
		}
	})

	t.Run("all refused and all unknown", func(t *testing.T) {
		h, store, failures := setup(t, &fakeAPNs{gone: map[string]bool{"tok-1": true, "tok-2": true}}, false)
		_ = h.push.register(Device{DeviceID: "d1", Name: "d1", APNSToken: "tok-1", Topic: "app.example"})
		_ = h.push.register(Device{DeviceID: "d2", Name: "d2", APNSToken: "tok-2", Topic: "app.example"})
		h.push.SendFromPolicy(assistantwire.AssistantID, Policy{Level: assistantwire.LevelP0, RelatedKey: "mem:refused", NotificationID: "ntf_m1"},
			func(i18n.Lang) map[string]any {
				return map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "hi"}}}
			},
			"", nil, QuietNone, nil, nil)
		h.push.sends.Wait()
		if !h.push.waitInterceptsSaved(5 * time.Second) {
			t.Fatal("writer did not drain")
		}
		rows := store.sentTable()
		if len(rows) != 1 || rows[0].Outcome != db.PushOutcomeRefused || rows[0].AcceptedCount != 0 || rows[0].RefusedCount != 2 || rows[0].UnknownCount != 0 {
			t.Fatalf("rows = %+v, want refused (0/2/0)", rows)
		}
		ev := <-failures
		if string(ev.PushID) != rows[0].ID || ev.NotificationID != "ntf_m1" || ev.RelatedKey != "mem:refused" || ev.Outcome != assistantwire.PushDeliveryOutcomeRefused {
			t.Fatalf("callback event = %+v", ev)
		}

		h2, store2, failures2 := setup(t, http.NewServeMux(), true)
		_ = h2.push.register(Device{DeviceID: "d3", Name: "d3", APNSToken: "deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef", Topic: "app.example"})
		h2.push.SendFromPolicy(assistantwire.AssistantID, Policy{Level: assistantwire.LevelP0, RelatedKey: "mem:unknown", NotificationID: "ntf_m2"},
			func(i18n.Lang) map[string]any {
				return map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "hi"}}}
			},
			"", nil, QuietNone, nil, nil)
		h2.push.sends.Wait()
		if !h2.push.waitInterceptsSaved(5 * time.Second) {
			t.Fatal("writer did not drain")
		}
		rows2 := store2.sentTable()
		if len(rows2) != 1 || rows2[0].Outcome != db.PushOutcomeUnknown || rows2[0].AcceptedCount != 0 || rows2[0].RefusedCount != 0 || rows2[0].UnknownCount != 1 {
			t.Fatalf("rows2 = %+v, want unknown (0/0/1)", rows2)
		}
		if strings.Contains(rows2[0].LastErrorSummary, "deadbeef") || strings.Contains(rows2[0].LastErrorSummary, "http://") {
			t.Fatalf("last_error was not sanitized: %q", rows2[0].LastErrorSummary)
		}
		ev2 := <-failures2
		if string(ev2.PushID) != rows2[0].ID || ev2.NotificationID != "ntf_m2" || ev2.Outcome != assistantwire.PushDeliveryOutcomeUnknown {
			t.Fatalf("callback event2 = %+v", ev2)
		}
	})
}

func TestPusherDefaultRetryWaitsUnchanged(t *testing.T) {
	p := newPusher(nil, t.Logf)
	want := []time.Duration{time.Second, 4 * time.Second}
	if len(p.retryWaits) != len(want) || p.retryWaits[0] != want[0] || p.retryWaits[1] != want[1] {
		t.Fatalf("default retryWaits = %v, want %v", p.retryWaits, want)
	}
}
