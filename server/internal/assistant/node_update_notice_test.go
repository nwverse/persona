package assistant

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// An automatic computer update that failed for good reaches the owner as a push that rings by default (an
// owner-subscribed alert), says which computer and which builds in the owner's language, and opens that computer.
func TestNodeUpdateFailedPushesTheOwner(t *testing.T) {
	for _, tc := range []struct {
		lang, from, want string
	}{
		{"zh-Hans", "0.10.1", "「书房的 Mac」没能从 0.10.1 更新到 0.10.2，点开看原因，可以重试"},
		{"en", "0.10.1", "“书房的 Mac” could not update from 0.10.1 to 0.10.2. Open it to see why and try again."},
		{"ja", "0.10.1", "「书房的 Mac」を0.10.1から0.10.2に更新できませんでした。開いて原因を確認し、もう一度お試しください"},
		{"en", "", "“书房的 Mac” could not update to 0.10.2. Open it to see why and try again."},
	} {
		t.Run(tc.lang+"/"+tc.from, func(t *testing.T) {
			f := newFakeHub()
			f.hello.Locale = tc.lang
			s := newTestService(t, f)
			s.nodeUpdateFailed("studio", "书房的 Mac", tc.from, "0.10.2") // i18n-ignore: a computer's name as the owner typed it
			got := f.pushedBy(time.Now().Add(5 * time.Second))
			if len(got) != 1 {
				t.Fatalf("pushes: %+v", got)
			}
			n := got[0]
			if n.Kind != NotifyPush || n.Body != tc.want || n.Title == "" || strings.Contains(n.Title, "auto_failed") {
				t.Fatalf("push text: %+v", n)
			}
			if n.Link != "/machines/studio" {
				t.Fatalf("the push must open the computer: link %q", n.Link)
			}
			if n.GateClass != assistantwire.PushGateSubscribed || n.Level != assistantwire.LevelP1 {
				t.Fatalf("a failed automatic update must ring by default as the owner's subscribed alert: %+v", n)
			}
			if n.ID == "" || n.RelatedKey != "node.update.studio" || n.SessionID != "" || n.DeviceID != "" {
				t.Fatalf("push identity: %+v", n)
			}
		})
	}
}

// The same computer and build always make the same push id (asked for again, it replaces the shown one); another
// build makes another. A computer id a push link cannot carry opens the computers instead.
func TestNodeUpdateFailedPushIdentityAndLink(t *testing.T) {
	f := newFakeHub()
	f.hello.Locale = "en"
	s := newTestService(t, f)
	s.nodeUpdateFailed("studio", "Studio", "1", "2")
	s.nodeUpdateFailed("studio", "Studio", "1", "2")
	s.nodeUpdateFailed("studio", "Studio", "1", "3")
	s.nodeUpdateFailed("my laptop", "My laptop", "1", "2")
	deadline := time.Now().Add(5 * time.Second)
	var got []Notification
	for len(got) < 4 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		got = f.pushed()
	}
	if len(got) != 4 {
		t.Fatalf("pushes: %+v", got)
	}
	ids := map[string]string{} // id -> link
	for _, n := range got {
		ids[n.ID] = n.Link
	}
	if len(ids) != 3 {
		t.Fatalf("one id per computer and build, got %d ids: %+v", len(ids), got)
	}
	for _, n := range got {
		if strings.HasPrefix(n.Body, "“My laptop”") && n.Link != "/machines" {
			t.Fatalf("a computer id with a space: link %q, want /machines", n.Link)
		}
	}
}
