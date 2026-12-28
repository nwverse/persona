package voice

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestAvatarStopCancelsInFlightDialOnPause(t *testing.T) {
	fake := newFakeAvatar()
	fake.block = make(chan struct{})
	t.Cleanup(func() { close(fake.block) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pl := &Plugin{avatarDial: fake.dial}
	c := &conversation{
		pl:      pl,
		ctx:     ctx,
		cancel:  cancel,
		out:     make(chan outFrame, 32),
		version: 2,
		outRate: 24000,
		av:      &avatarStage{},
	}

	c.mu.Lock()
	c.avatarBeginLocked()
	c.mu.Unlock()

	waitForWithin(t, 5*time.Second, "avatar dial started", func() bool {
		return fake.dialCount() == 1
	})

	// Pausing the call stops the avatar via avatarStopLocked(avatarPaused, false) without calling a.cancel beforehand.
	c.mu.Lock()
	c.avatarStopLocked(avatarPaused, false)
	c.mu.Unlock()

	waitForWithin(t, 2*time.Second, "avatarStopLocked cancelled in-flight dial", func() bool {
		return fake.cancelledCount() == 1
	})
}

func TestAvatarFallbackSpeakDirectUpdatesTTSSentAndPlayEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, up, _ := heardConversation(t, pipelineWire{})
		c.av = &avatarStage{}
		now := time.Now()

		// Two 500ms chunks at 24 kHz mono PCM16 (24000 samples * 2 bytes = 48000 bytes/s -> 24000 bytes per 500ms).
		halfSec := make([]byte, 24000)
		tt := &ttsCallTurn{
			gen:       1,
			replyID:   "pipe-fb-1",
			startedAt: now,
			avatar:    true,
			pieces: []ttsPieceEnd{
				{text: "First half.", end: 500 * time.Millisecond},
				{text: "Second half.", end: time.Second},
			},
		}
		at := &avatarTurn{
			tts:  1,
			held: [][]byte{halfSec, halfSec},
		}

		c.mu.Lock()
		c.ttsTurns = []*ttsCallTurn{tt}
		c.avatarFallBack(now, at, "voice instead")
		gotSent, gotPlayEnd, paceEnd := tt.sent, tt.playEnd, c.pace.playEnd
		c.mu.Unlock()

		if gotSent != time.Second {
			t.Fatalf("after fallback: tt.sent = %v, want 1s", gotSent)
		}
		if !gotPlayEnd.Equal(paceEnd) || !gotPlayEnd.Equal(now.Add(time.Second)) {
			t.Fatalf("after fallback: tt.playEnd = %v (pace=%v), want %v", gotPlayEnd, paceEnd, now.Add(time.Second))
		}

		// After 600ms of playback, interrupting must report the first 500ms piece as heard.
		<-time.After(600 * time.Millisecond)
		c.mu.Lock()
		c.tellHeardLocked(time.Now())
		c.mu.Unlock()

		heard := up.ofType("pipeline.heard")
		if len(heard) != 1 {
			t.Fatalf("pipeline.heard frames = %d, want 1 (%v)", len(heard), heard)
		}
		if heard[0]["id"] != "pipe-fb-1" || heard[0]["text"] != "First half." {
			t.Fatalf("pipeline.heard = %v, want id=pipe-fb-1 text=%q", heard[0], "First half.")
		}
	})
}
