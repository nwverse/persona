package voice

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// A clear's late words (docs/assistant/voice.md "Avatar", "Reply generations"): what the avatar said of the replies it
// cleared before the clear reached it is matched to them, never to the next reply, and a clear never holds the next
// reply back beyond that.

// interrupt has the user talk over the avatar's speech and returns the clear's generation.
func (ac *avatarCall) interrupt(t *testing.T) float64 {
	t.Helper()
	ac.a.speak(700*time.Millisecond, true)
	f := ac.a.within(5*time.Second, "clear")
	if f == nil {
		t.Fatal("no clear")
	}
	gen, _ := f["gen"].(float64)
	return gen
}

// replyStarts waits for the app's reply{start} within d (false when none came).
func (ac *avatarCall) replyStarts(d time.Duration) bool {
	f := ac.a.within(d, "reply")
	return f != nil && f["state"] == replyStart
}

// relayOne relays one Opus packet and returns its generation at the app.
func (ac *avatarCall) relayOne(t *testing.T, s *fakeAvatarSession, pts time.Duration) uint32 {
	t.Helper()
	s.ev.audio(opusPacket(7), pts, 20*time.Millisecond)
	gen, _, _ := opusOf(t, ac.binary())
	return gen
}

// pushed has the upstream say text as reply id and waits for its stream at the avatar to open.
func (ac *avatarCall) pushed(t *testing.T, s *fakeAvatarSession, id, text string) {
	t.Helper()
	ac.reply(id, text)
	s.next(t, "open")
}

func TestAvatarClearLateWords(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	// A reply cut before its start was seen: its start may still come. It is the cut reply's: it opens no window, and
	// its tail goes nowhere; the next reply's own start, even before the clear's acknowledgement, opens that one.
	t.Run("a start on its way", func(t *testing.T) {
		ac, s := liveAvatarCall(t, 480*200)
		ac.pushed(t, s, "r1", "A long answer.")
		if gen := ac.interrupt(t); gen != 1 {
			t.Fatalf("clear gen %v", gen)
		}
		s.next(t, "clear")
		ac.pushed(t, s, "r2", "Next answer.")
		s.ev.started() // r1's, late
		for i := range 3 {
			s.ev.audio(opusPacket(byte(i)), time.Duration(i)*20*time.Millisecond, 20*time.Millisecond)
		}
		ac.noBinary(150 * time.Millisecond)
		if ac.replyStarts(50 * time.Millisecond) {
			t.Fatal("the cut reply's start opened the next reply")
		}
		s.ev.started() // r2's own, before any acknowledgement
		if !ac.replyStarts(time.Second) {
			t.Fatal("the next reply's start was taken for the cut one's")
		}
		if gen := ac.relayOne(t, s, time.Second); gen != 2 {
			t.Fatalf("gen %d", gen)
		}
	})
	// A reply cut while it played: its natural end may still come; it does not end the next reply.
	t.Run("an end on its way", func(t *testing.T) {
		ac, s := liveAvatarCall(t, 480*200)
		ac.pushed(t, s, "r1", "A long answer.")
		s.ev.started()
		ac.replyStarts(time.Second)
		ac.relayOne(t, s, 0)
		ac.interrupt(t)
		ac.a.within(time.Second, "reply") // its end
		s.next(t, "clear")
		ac.pushed(t, s, "r2", "Next answer.")
		s.ev.finished(time.Second, false) // r1's, late
		s.ev.started()
		if !ac.replyStarts(time.Second) {
			t.Fatal("no start for the next reply")
		}
		if gen := ac.relayOne(t, s, time.Second); gen != 2 {
			t.Fatalf("gen %d", gen)
		}
		s.ev.finished(500*time.Millisecond, false)
		if f := ac.a.within(time.Second, "reply"); f == nil || f["state"] != replyEnd {
			t.Fatalf("got %v, want the next reply's end", f)
		}
	})
}

// An interrupt in the last reply's drain (the avatar had finished it, so it acknowledges nothing): the next reply's
// start opens it at once.
func TestAvatarClearInTheDrain(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	setVar(t, &avatarDrain, 2*time.Second) // the interrupt comes in it
	ac, s := liveAvatarCall(t, 480*200)
	ac.pushed(t, s, "r1", "An answer.")
	s.ev.started()
	ac.replyStarts(time.Second)
	ac.relayOne(t, s, 0)
	s.ev.finished(200*time.Millisecond, false)
	ac.interrupt(t)
	ac.a.within(time.Second, "reply") // r1's end
	ac.pushed(t, s, "r2", "Next answer.")
	s.ev.started()
	if !ac.replyStarts(time.Second) {
		t.Fatal("the next reply waited for an acknowledgement that does not come")
	}
	if gen := ac.relayOne(t, s, time.Second); gen != 2 {
		t.Fatalf("gen %d", gen)
	}
}

// A reply the avatar did not answer is cleared and spoken as PCM; the avatar acknowledges nothing; the next reply it
// answers is relayed (no cascade of fallbacks).
func TestAvatarNextReplyAfterAFallback(t *testing.T) {
	setVar(t, &avatarAnswerMost, 200*time.Millisecond)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*10)
	ac.pushed(t, s, "r1", "Nobody answers this.")
	s.next(t, "clear")
	ac.replyStarts(time.Second)
	ac.a.within(time.Second, "reply") // its end, after its PCM
	for len(ac.a.audio) > 0 {
		<-ac.a.audio
	}
	ac.pushed(t, s, "r2", "This one it answers.")
	s.ev.started()
	if !ac.replyStarts(time.Second) {
		t.Fatal("the next reply's start was dropped after the fallback")
	}
	if gen := ac.relayOne(t, s, time.Second); gen != 2 {
		t.Fatalf("gen %d", gen)
	}
	s.none(t, "clear", 400*time.Millisecond)
}

// Two interrupts: the first clear's acknowledgement does not end the second's wait, so the second cut reply's late
// start does not open the third reply.
func TestAvatarDoubleInterrupt(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*200)
	ac.pushed(t, s, "r1", "A long answer.")
	s.ev.started()
	ac.replyStarts(time.Second)
	ac.relayOne(t, s, 0)
	ac.interrupt(t)
	ac.a.within(time.Second, "reply") // r1's end
	s.next(t, "clear")
	ac.pushed(t, s, "r2", "Another long answer.")
	if gen := ac.interrupt(t); gen != 2 {
		t.Fatalf("second clear gen %v", gen)
	}
	s.next(t, "clear")
	ac.pushed(t, s, "r3", "The third.")
	s.ev.finished(100*time.Millisecond, true) // the first clear's acknowledgement
	s.ev.started()                            // r2's, late
	s.ev.audio(opusPacket(1), time.Second, 20*time.Millisecond)
	ac.noBinary(150 * time.Millisecond)
	if ac.replyStarts(50 * time.Millisecond) {
		t.Fatal("the second cut reply's start opened the third reply")
	}
	s.ev.finished(100*time.Millisecond, true) // the second's
	s.ev.started()                            // r3's
	if !ac.replyStarts(time.Second) {
		t.Fatal("no start for the third reply")
	}
	if gen := ac.relayOne(t, s, 2*time.Second); gen != 3 {
		t.Fatalf("gen %d", gen)
	}
}

// A pause ends the session with what its clears waited for: the woken session's first reply starts at once.
func TestAvatarPauseForgetsTheClears(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*200)
	ac.pushed(t, s, "r1", "A long answer.")
	ac.interrupt(t) // before its start was seen (one may still come), and never acknowledged
	ac.a.send(map[string]any{"type": "hold", "on": true})
	ac.a.until(func(f map[string]any) bool { return f["type"] == "avatar" && f["state"] == avatarOff })
	ac.a.send(map[string]any{"type": "hold", "on": false})
	s2 := ac.fake.session(t)
	s2.ev.video(keyAU(), true, 0)
	var avatarUp, linkUp bool // in either order: the wake and the new session run side by side
	ac.a.until(func(f map[string]any) bool {
		avatarUp = avatarUp || (f["type"] == "avatar" && f["state"] == avatarLive)
		linkUp = linkUp || (f["type"] == "link" && f["state"] == linkLive)
		return avatarUp && linkUp
	})
	ac.conn = <-ac.conns // the woken upstream session
	ac.pushed(t, s2, "r2", "After the wake.")
	s2.ev.started()
	if !ac.replyStarts(time.Second) {
		t.Fatal("the woken session's reply waited for the old session's clear")
	}
}

// The avatar going away after a reply's start but before its first audio: the reply is spoken as PCM inside the reply
// already begun.
func TestAvatarGoneBeforeTheFirstAudio(t *testing.T) {
	ac, s := liveAvatarCall(t, 480*10)
	ac.reply("r1", "Started, then gone.")
	s.next(t, "open")
	_, pushed := s.next(t, "end")
	s.ev.started()
	if !ac.replyStarts(time.Second) {
		t.Fatal("no reply start")
	}
	s.ev.gone("left")
	var played []byte
	for len(played) < len(pushed) {
		b := ac.binary()
		if b[0] != avatarFramePCM {
			t.Fatalf("frame %#x", b[0])
		}
		played = append(played, b[1:]...)
	}
	if !bytes.Equal(played, pushed) {
		t.Fatalf("played %d of %d bytes", len(played), len(pushed))
	}
	if f := ac.a.within(time.Second, "reply"); f == nil || f["state"] != replyEnd {
		t.Fatalf("got %v, want the same reply's end", f)
	}
}

// On a service that marks no replies, a reply the avatar started but never voiced is spoken as PCM and its reply ends
// there: nothing else would end it.
func TestAvatarUnmarkedReplyStartedButSilentEnds(t *testing.T) {
	setVar(t, &avatarAnswerMost, 200*time.Millisecond)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	uc := newUpAvatarCall(t, true, true)
	s := uc.live(t)
	uc.audio(3200)
	s.next(t, "open")
	s.ev.started()
	if f := uc.a.within(time.Second, "reply"); f == nil || f["state"] != replyStart {
		t.Fatalf("got %v", f)
	}
	s.next(t, "clear")
	uc.pcm(t, 3200)
	if f := uc.a.within(time.Second, "reply"); f == nil || f["state"] != replyEnd {
		t.Fatalf("got %v, want the reply's end", f)
	}
}

// A session that did not start is not tried again at every wake: only after avatarRetryAfter.
func TestAvatarWakeAfterAFailedStart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after time.Duration
		dials int
	}{{"soon", time.Hour, 1}, {"later", 0, 2}} {
		t.Run(tc.name, func(t *testing.T) {
			setVar(t, &avatarRetryAfter, tc.after)
			fake := newFakeAvatar()
			fake.fail = &avatarDialError{step: avatarStepCreate, err: avatarHTTPError{status: 503}}
			ac := newAvatarCall(t, true, true, 480*10, fake)
			ac.a.until(ofType("ready"))
			for fake.dialCount() < 1 {
				after(5 * time.Millisecond)
			}
			ac.a.send(map[string]any{"type": "hold", "on": true})
			ac.a.until(func(f map[string]any) bool { return f["type"] == "link" && f["state"] == linkPaused })
			ac.a.send(map[string]any{"type": "hold", "on": false})
			ac.a.until(func(f map[string]any) bool { return f["type"] == "link" && f["state"] == linkLive })
			deadline := time.After(time.Second)
			for fake.dialCount() < tc.dials {
				select {
				case <-deadline:
					t.Fatalf("%d dials, want %d", fake.dialCount(), tc.dials)
				case <-time.After(5 * time.Millisecond):
				}
			}
			after(100 * time.Millisecond)
			if n := fake.dialCount(); n != tc.dials {
				t.Fatalf("%d dials, want %d", n, tc.dials)
			}
		})
	}
}

// avatar_view off drops what waits for the video socket.
func TestAvatarViewOffDropsTheQueue(t *testing.T) {
	out := newAvatarVideoOut(nil)
	c := &conversation{av: &avatarStage{out: out, view: true}}
	out.offer(0, true, 0, []byte{1})
	out.offer(0, false, 40*time.Millisecond, []byte{2})
	c.avatarView(false)
	if len(out.q) != 0 || !out.needKey {
		t.Fatalf("%d frames still queued", len(out.q))
	}
}

// A request that cannot be made says so, not "HTTP 0".
func TestAvatarDialectBadAddress(t *testing.T) {
	d := genericDialect{url: "http://[::1", client: avatarHTTP}
	_, err := d.start(context.Background(), avatarStart{})
	var he avatarHTTPError
	if err == nil || errors.As(err, &he) || strings.Contains(err.Error(), "HTTP 0") {
		t.Fatalf("start: %v", err)
	}
}
