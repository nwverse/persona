package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// A meeting's card goes only to the owner the bot joined it for, and none is posted for a pick revoked while the bot
// was let in: whatever changes while the card's snapshot is read (the call that takes time right before the card is
// sent), the card is asked for right before it is sent (real Postgres, the real meeting service).
func TestAMeetingsCardGoesOnlyToTheOwnerItWasJoinedFor(t *testing.T) {
	join := func(t *testing.T, p meetingwire.Provider, b meetingwire.Binding, id, title string) chan error {
		done := make(chan error, 1)
		go func() {
			_, err := p.Join(t.Context(), meetingwire.JoinOrder{Account: b.Account, Gen: b.Gen, JoinID: meetingwire.MeetingJoinID(id),
				Meeting: "123456789", Title: title, Background: true})
			done <- err
		}()
		return done
	}
	left := func(t *testing.T, world *joinE2EWorld, done chan error) {
		t.Helper()
		if err := <-done; !errors.Is(err, meetingwire.ErrAccountChanged) {
			t.Fatalf("the revoked join answered %v, want ErrAccountChanged", err)
		}
		eventually(t, 5*time.Second, "the bot leaves", func() bool { return callsTo(world.api, "POST /open-apis/vc/v1/bots/leave") >= 1 })
	}

	t.Run("joining switched off and on while the card's snapshot is read: no card", func(t *testing.T) {
		world := newJoinE2EWorld(t)
		layer := &snapshotsPaused{Layer: world.layer}
		snap := layer.pause(1)
		hub := newJoinE2EHub(t, world.database, world.dir, world.api, layer, true)
		p := hub.w.h.larkMeeting().MeetingProvider()
		before := len(sentToOwner(world.api))
		world.meetings.start("123456789")
		done := join(t, p, p.Binding(), "55555555-5555-4555-8555-555555555555", "Board")
		snap.reached()
		switchJoining(t, hub.w, false)
		switchJoining(t, hub.w, true)
		snap.release()
		left(t, world, done)
		if sent := sentToOwner(world.api)[before:]; len(sent) != 0 {
			t.Fatalf("cards posted for a revoked pick: %q", sent)
		}
	})

	t.Run("the owner changed while the card's snapshot is read: nothing to the new owner", func(t *testing.T) {
		world := newJoinE2EWorld(t)
		layer := &snapshotsPaused{Layer: world.layer}
		snap := layer.pause(1)
		hub := newJoinE2EHub(t, world.database, world.dir, world.api, layer, true)
		p := hub.w.h.larkMeeting().MeetingProvider()
		before := len(sentPayloads(world.api))
		world.meetings.start("123456789")
		done := join(t, p, p.Binding(), "66666666-6666-4666-8666-666666666666", "Private review")
		snap.reached()
		if err := hub.w.h.unpairBot(t.Context()); err != nil {
			t.Fatal(err)
		}
		pairAnother(t, hub.w, "ou_other")
		eventually(t, 5*time.Second, "the other owner paired", func() bool {
			b := p.Binding()
			return b.State == meetingwire.BindingReady && b.Account == "ou_other"
		})
		snap.release()
		left(t, world, done)
		for _, m := range sentPayloads(world.api)[before:] {
			if m["receive_id"] == "ou_other" && m["msg_type"] == "interactive" {
				t.Fatalf("the meeting's card went to the owner paired since: %v", m)
			}
		}
	})

	t.Run("switched off while the card is sent, on again before the session ends: no ended card", func(t *testing.T) {
		world := newJoinE2EWorld(t)
		layer := &snapshotsPaused{Layer: world.layer}
		first, ended := layer.pause(1), layer.pause(2)
		hub := newJoinE2EHub(t, world.database, world.dir, world.api, layer, true)
		p := hub.w.h.larkMeeting().MeetingProvider()
		before := len(sentToOwner(world.api))
		world.meetings.start("123456789")
		done := join(t, p, p.Binding(), "66666666-6666-4666-8666-666666666667", "Planning")
		first.reached()
		switchJoining(t, hub.w, false) // the recording card finds joining off: none is posted
		first.release()
		ended.reached() // the session ends for the revoked pick: its last card would say ended
		switchJoining(t, hub.w, true)
		ended.release()
		left(t, world, done)
		if sent := sentToOwner(world.api)[before:]; len(sent) != 0 {
			t.Fatalf("a card posted for a pick that never had one: %q", sent)
		}
	})
}

// pairAnother pairs the bot with owner (their open id) and turns joining meetings on for them.
func pairAnother(t *testing.T, w *botWorld, owner string) {
	t.Helper()
	code, out := w.do(t, "POST", "/api/v1/bots/feishu/pair", "")
	pairing, _ := out["pairing"].(map[string]any)
	if code != http.StatusOK || pairing == nil {
		t.Fatalf("pairing: %d %v", code, out)
	}
	if _, err := w.h.botEvent(w.ctx, botMessageEvent("om_pair_"+owner, owner, "text", textContent(pairing["code"].(string)), nil)); err != nil {
		t.Fatal(err)
	}
	handled(w)
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":true}}`); code != http.StatusOK {
		t.Fatalf("joining on for %s: %d %v", owner, code, out)
	}
}

// snapshotsPaused is the recordings layer whose nth live snapshot read waits (pause) until the test releases it.
type snapshotsPaused struct {
	recordinghost.Layer
	mu     sync.Mutex
	n      int
	pauses map[int]*snapshotPause
}

// snapshotPause is one paused snapshot read: reached once it waits, release lets it go on.
type snapshotPause struct {
	hit, go_ chan struct{}
}

func (p *snapshotPause) reached() { <-p.hit }
func (p *snapshotPause) release() { close(p.go_) }

func (l *snapshotsPaused) pause(nth int) *snapshotPause {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pauses == nil {
		l.pauses = map[int]*snapshotPause{}
	}
	p := &snapshotPause{hit: make(chan struct{}), go_: make(chan struct{})}
	l.pauses[nth] = p
	return p
}

func (l *snapshotsPaused) Capture() recordinghost.Capture {
	return snapshotPausedCapture{Capture: l.Layer.Capture(), l: l}
}

type snapshotPausedCapture struct {
	recordinghost.Capture
	l *snapshotsPaused
}

func (c snapshotPausedCapture) LiveSnapshot(ctx context.Context, id string) (recordingwire.CaptureLiveSnapshot, error) {
	c.l.mu.Lock()
	c.l.n++
	p := c.l.pauses[c.l.n]
	c.l.mu.Unlock()
	if p != nil {
		close(p.hit)
		<-p.go_
	}
	return c.Capture.LiveSnapshot(ctx, id)
}

// sentPayloads are the messages the bot sent anyone so far, as their bodies.
func sentPayloads(api *fakeOpenAPI) []map[string]any {
	var out []map[string]any
	for _, c := range sentToOwner(api) {
		m := map[string]any{}
		if i := strings.IndexByte(c, '{'); i >= 0 && json.Unmarshal([]byte(c[i:]), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}
