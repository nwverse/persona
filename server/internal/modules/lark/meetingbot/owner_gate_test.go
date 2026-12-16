package meetingbot

import (
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// The gate every word to a meeting's owner passes (toOwner) fails closed: only the meeting's own owner, known and
// paired now, with joining on, an owner bot (not a member hub) connected, and the pick that joined it holding.
func TestTheOwnerGateFailsClosed(t *testing.T) {
	yes := func() bool { return true }
	no := func() bool { return false }
	for _, c := range []struct {
		name    string
		owner   string
		admit   func() bool
		setUp   func(h *joinHost)
		allowed bool
	}{
		{name: "the meeting's owner, paired, joining on", owner: "ou_owner", allowed: true},
		{name: "its pick holding", owner: "ou_owner", admit: yes, allowed: true},
		{name: "its pick revoked", owner: "ou_owner", admit: no},
		{name: "whom it is for not known", owner: ""},
		{name: "another owner paired since", owner: "ou_owner", setUp: func(h *joinHost) { h.setOwner("ou_bob") }},
		{name: "joining switched off", owner: "ou_owner", setUp: func(h *joinHost) { h.setOff(true) }},
		{name: "a member hub", owner: "ou_owner", setUp: func(h *joinHost) { h.member = true }},
		{name: "the bot not connected", owner: "ou_owner", setUp: func(h *joinHost) { h.client = nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			feishu := newJoinFeishu(t)
			host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
			if c.setUp != nil {
				c.setUp(host)
			}
			svc := NewService(host)
			client, ownerOpenID, _, ok := svc.toOwner(c.owner, c.admit)
			if ok != c.allowed || (ok && (client == nil || ownerOpenID != c.owner)) {
				t.Fatalf("toOwner(%q) = %v, %q, %v; want allowed %v", c.owner, client != nil, ownerOpenID, ok, c.allowed)
			}
		})
	}
}

// An answer to a caption and the card asking the owner to authorize go to the meeting's own owner only while joining
// is on and the pick that joined it holds: switched off, or a pick revoked before the bot was let in for good, nothing
// is sent (the same session sends both once they may go).
func TestNoCaptionAnswerOrGrantCardWhileJoiningIsOffOrThePickIsRevoked(t *testing.T) {
	type word struct {
		name string
		send func(sess *session, capPort *askingCapture, id string)
	}
	for _, w := range []word{
		{"the answer to a caption", func(sess *session, capPort *askingCapture, id string) {
			sess.askCaption(t.Context(), capPort, id, addressedCaption{key: "k-" + id, speaker: "Sam", text: "Persona, sum it up?", at: 1})
		}},
		{"the card asking the owner to authorize", func(sess *session, _ *askingCapture, id string) {
			sess.sendOwnerGrantCard(t.Context(), id, "https://example.test/grant")
		}},
	} {
		t.Run(w.name, func(t *testing.T) {
			feishu := newJoinFeishu(t)
			capPort := &askingCapture{fakeCapturePort: newFakeCapturePort(true)}
			host := newJoinHost(t, feishu.fakeFeishuServer, capPort.fakeCapturePort, t.Context())
			svc := NewService(host)
			var holds atomic.Bool
			sent := func(sess *session, id string) int {
				before := len(feishu.sentCardsSnapshot())
				w.send(sess, capPort, id)
				return len(feishu.sentCardsSnapshot()) - before
			}

			off := newSession(svc, feishu.client(), capPort, "111222333", "m_off", "Board")
			off.recordingID = "rec-off"
			off.forOwner("ou_owner", nil)
			host.setOff(true)
			if n := sent(off, "rec-off"); n != 0 {
				t.Errorf("joining off: %d sent", n)
			}
			host.setOff(false)
			if n := sent(off, "rec-off-on"); n != 1 {
				t.Errorf("joining on again: %d sent, want 1", n)
			}

			revoked := newSession(svc, feishu.client(), capPort, "111222334", "m_revoked", "Board")
			revoked.recordingID = "rec-revoked"
			revoked.forOwner("ou_owner", holds.Load) // a pick not let in for good yet, revoked
			if n := sent(revoked, "rec-revoked"); n != 0 {
				t.Errorf("its pick revoked: %d sent", n)
			}
			holds.Store(true)
			if n := sent(revoked, "rec-revoked-holding"); n != 1 {
				t.Errorf("its pick holding: %d sent, want 1", n)
			}

			another := newSession(svc, feishu.client(), capPort, "111222335", "m_alice", "Board")
			another.recordingID = "rec-alice"
			another.forOwner("ou_alice", nil) // Alice's meeting; the owner paired now is ou_owner
			if n := sent(another, "rec-alice"); n != 0 {
				t.Errorf("another owner's meeting: %d sent", n)
			}
			unknown := newSession(svc, feishu.client(), capPort, "111222336", "m_unknown", "Board")
			unknown.recordingID = "rec-unknown"
			if n := sent(unknown, "rec-unknown"); n != 0 {
				t.Errorf("a meeting whose owner is not known: %d sent", n)
			}
		})
	}
}

// The minutes card goes to the owner the meeting's capture keeps, read with the recording (or its snapshot), never to
// the owner paired now for a recording whose owner is not known or is another; the generic minutes notice stays
// suppressed either way.
func TestTheMinutesGoOnlyToTheOwnerTheCaptureKeeps(t *testing.T) {
	for _, c := range []struct {
		name     string
		conv     recordingwire.CaptureOwnerID // the recording's capture, as read with it
		snapshot recordingwire.CaptureOwnerID // the capture as its snapshot reads it
		sent     bool
	}{
		{name: "kept with the recording", conv: "ou_owner", sent: true},
		{name: "kept, read from the snapshot", snapshot: "ou_owner", sent: true},
		{name: "not known", sent: false},
		{name: "another owner's", conv: "ou_alice", snapshot: "ou_alice", sent: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			feishu := newJoinFeishu(t)
			capPort := newFakeCapturePort(true)
			const id = "77777777-7777-4777-8777-777777777777"
			if c.snapshot != "" {
				capPort.owners[id] = c.snapshot
			}
			host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
			svc := NewService(host)
			rec := recordingwire.Recording{ID: id, Device: recordingwire.DeviceLark, Title: "Planning",
				Conv: &recordingwire.Meeting{Capture: &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, Owner: c.conv}}}
			if !svc.OnMinutesReady(t.Context(), rec, recordingwire.Minutes{Version: 1, Title: "Planning"}) {
				t.Fatal("OnMinutesReady did not take a meeting's minutes: the generic notice would go out")
			}
			if got := len(feishu.sentCardsSnapshot()); (got == 1) != c.sent || got > 1 {
				t.Fatalf("minutes cards sent %d, want sent %v", got, c.sent)
			}
		})
	}
}

// Whom a meeting is for is fixed when its session is made and kept in its capture once the meeting is theirs for good:
// an invite's (or a recovery's) at once, a pick's once the bot was let in, never a pick's revoked before; a recording
// going on keeps its own (none known stays none), whoever joins it.
func TestACaptureKeepsWhomItsMeetingIsForOnceItIsTheirs(t *testing.T) {
	feishu := newJoinFeishu(t)
	capPort := newFakeCapturePort(true)
	svc := NewService(newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context()))
	upload := func(sess *session) recordingwire.CaptureOwnerID {
		sess.mu.Lock()
		defer sess.mu.Unlock()
		return sess.buildUploadLocked(svc.clock(), false).Capture.Owner
	}

	invite := newSession(svc, feishu.client(), capPort, "111", "m1", "Invite")
	invite.forOwner("ou_owner", nil)
	if got := upload(invite); got != "ou_owner" {
		t.Errorf("an invite's capture keeps %q, want ou_owner", got)
	}
	pick := newSession(svc, feishu.client(), capPort, "222", "m2", "Pick")
	pick.forOwner("ou_owner", func() bool { return true })
	if got := upload(pick); got != "" {
		t.Errorf("a pick not let in yet keeps %q, want none", got)
	}
	pick.letIn()
	if got := upload(pick); got != "ou_owner" {
		t.Errorf("a pick let in keeps %q, want ou_owner", got)
	}

	for _, kept := range []recordingwire.CaptureOwnerID{"ou_alice", ""} {
		going := newSession(svc, feishu.client(), capPort, "333", "m3", "Going on")
		going.forOwner("ou_owner", nil) // joined now by the owner paired now
		going.mu.Lock()
		going.seedFromActiveLocked(recordingwire.ActiveCapture{ID: "rec-going",
			Capture: recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, Owner: kept}}, "ou_bot_self", "", "")
		going.mu.Unlock()
		if owner, _ := going.cardOwner(); owner != string(kept) {
			t.Errorf("a recording going on that keeps %q is for %q", kept, owner)
		}
	}
}
