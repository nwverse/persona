package push

import (
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// sentPushes fails unless the hub started exactly want pushes, and returns them once APNs got them all.
func sentPushes(t *testing.T, f *fakeAPNs, attempts *atomic.Int64, want int) []apnsCall {
	t.Helper()
	if n := attempts.Load(); n != int64(want) {
		t.Fatalf("the hub started %d pushes, want %d", n, want)
	}
	f.mu.Lock()
	got := append([]apnsCall{}, f.got...)
	f.mu.Unlock()
	if want > 0 {
		got = f.calls(t, want)
	}
	if len(got) != want {
		t.Fatalf("APNs got %d pushes, want %d: %+v", len(got), want, got)
	}
	return got
}

func TestSendFromSkipsALanguageWithoutPayload(t *testing.T) {
	h, f, attempts := localizedHub(t)
	// A second Japanese device: the language's payload is already known to be missing when sendBuiltWith reaches it.
	for _, d := range []Device{
		{DeviceID: "watch", Name: "watch", APNSToken: "tok-watch", Topic: "app.example", Locale: "ja"},
		{DeviceID: "tablet", Name: "tablet", APNSToken: "tok-tablet", Topic: "app.example", Locale: "en"},
	} {
		if err := h.push.register(d); err != nil {
			t.Fatal(err)
		}
	}
	build := func(l i18n.Lang) map[string]any {
		if l != i18n.En {
			return nil
		}
		return map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "only en"}}}
	}
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("sendFrom with a nil payload panicked: %v", r)
			}
		}()
		h.push.sendFrom("", build, "", nil, QuietNone, nil)
	}()
	if got := sentPushes(t, f, attempts, 1); got[0].Token != "tok-tablet" {
		t.Fatalf("the push went to %s, want only the English tablet", got[0].Token)
	}

	// Nothing in any language: no push at all.
	h, f, attempts = localizedHub(t)
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("sendFrom with no payload panicked: %v", r)
			}
		}()
		h.push.sendFrom("", func(i18n.Lang) map[string]any { return nil }, "", nil, QuietNone, nil)
	}()
	sentPushes(t, f, attempts, 0)
}

// Each device's push reads in its language; one without falls back to the user's.
func TestPushLanguagePerDevice(t *testing.T) {
	p := &Pusher{userLang: func() i18n.Lang { return i18n.Ja }}
	if p.langOf(Device{Locale: "en"}) != i18n.En || p.langOf(Device{}) != i18n.Ja {
		t.Fatal("langOf")
	}
	ix := proto.Interaction{Kind: proto.IxPermission, Agent: "codex"}
	title := func(l i18n.Lang) any {
		return pushburst.InteractionPayloadIn(l, ix, "box")["aps"].(map[string]any)["alert"].(map[string]any)["title"]
	}
	if title(i18n.ZhHans) != "Codex 需要你授权" || title(i18n.En) != "Codex needs your permission" {
		t.Fatalf("titles %v / %v", title(i18n.ZhHans), title(i18n.En))
	}
	if pushburst.InteractionPayloadIn(i18n.Default, ix, "box")["aps"].(map[string]any)["alert"].(map[string]any)["title"] != "Codex 需要你授权" {
		t.Fatal("the default payload must stay Chinese")
	}
	done := donePayloadIn(i18n.En, "m", "box", "s", "title", "")
	if done["aps"].(map[string]any)["alert"].(map[string]any)["body"] != "Done" {
		t.Fatal("done body")
	}
	if done["aps"].(map[string]any)["category"] != "SESSION_DONE" {
		t.Fatal("a done push carries the category iOS replies from")
	}
}
