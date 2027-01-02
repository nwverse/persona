package push

import (
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestNotifyPushRecipientCounts(t *testing.T) {
	build := func(i18n.Lang) map[string]any {
		return pushburst.NotifyPayload(extwire.NotifyRequest{Title: "Build finished", Level: extwire.LevelActive}, "", "")
	}
	var absent *Pusher
	if selected, reachable := absent.sendFrom("", build, "", nil, QuietNone, nil); selected != 0 || reachable != 0 {
		t.Fatalf("nil pusher counts = %d, %d", selected, reachable)
	}
	for _, transport := range []string{"apns", "relay"} {
		t.Run(transport, func(t *testing.T) {
			var h *desk
			var wait func()
			if transport == "apns" {
				var f *fakeAPNs
				h, f = testLive(t)
				wait = func() { f.calls(t, 1) }
			} else {
				var f *relayAPNs
				h, f, _ = relayHub(t)
				wait = func() { f.wait(t, 1) }
			}
			disablePushGradingForTest(t, h.push)
			// Preferences alone do not make a device reachable on either push transport.
			requireNoError(t, h.push.setPrefs("unregistered", NotifyPrefs{Input: true}))
			selected, reachable := h.push.sendFrom("", build, "", Wants{Kind: "input"}.Takes(), QuietNone, nil)
			if selected != 1 || reachable != 1 {
				t.Fatalf("push counts = %d, %d; want 1, 1", selected, reachable)
			}
			wait()
			requireNoError(t, h.push.setPrefs("phone", NotifyPrefs{Input: false}))
			selected, reachable = h.push.sendFrom("", build, "", Wants{Kind: "input"}.Takes(), QuietNone, nil)
			if selected != 0 || reachable != 1 {
				t.Fatalf("filtered push counts = %d, %d; want 0, 1", selected, reachable)
			}
		})
	}
}

// An extension's notification id stays apart from every other caller's: the manager, the extension and the id are each
// their own part.
func TestExtensionNotifyIDsKeepTheirPartsApart(t *testing.T) {
	idOf := func(manager, extension, id string) string {
		ws, _ := extensionNotifyIDs(manager, extension, id)
		return ws
	}
	if idOf("ab", "c", "d") == idOf("a", "bc", "d") || idOf("a", "b", "cd") == idOf("a", "bc", "d") {
		t.Fatal("the manager, the extension and the id are not kept apart")
	}
}
