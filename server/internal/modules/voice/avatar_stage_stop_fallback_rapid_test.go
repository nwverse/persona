package voice

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestAvatarStopAndFallbackHeardProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Property 1: avatarStopLocked always cancels an active dial context regardless of reason/flush.
		reason := rapid.SampledFrom([]string{"", avatarPaused, avatarLost}).Draw(rt, "reason")
		flush := rapid.Bool().Draw(rt, "flush")

		dialCtx, dialCancel := context.WithCancel(context.Background())
		c := &conversation{
			ctx:     context.Background(),
			out:     make(chan outFrame, 64),
			version: 2,
			outRate: 24000,
			av: &avatarStage{
				session: 1,
				dialing: true,
				cancel:  dialCancel,
			},
		}
		c.mu.Lock()
		c.avatarStopLocked(reason, flush)
		stillCancel := c.av.cancel != nil
		stillDialing := c.av.dialing
		c.mu.Unlock()

		if dialCtx.Err() != context.Canceled {
			rt.Fatalf("avatarStopLocked(reason=%q, flush=%v) did not cancel dial context: err=%v", reason, flush, dialCtx.Err())
		}
		if stillCancel || stillDialing {
			rt.Fatalf("avatarStopLocked left dialing=%v cancelNonNil=%v", stillDialing, stillCancel)
		}

		// Property 2: avatarFallBack via speakDirectLocked tracks tt.sent/tt.playEnd accurately for tellHeardLocked.
		nChunks := rapid.IntRange(1, 5).Draw(rt, "nChunks")
		chunkMs := make([]int, nChunks)
		held := make([][]byte, nChunks)
		pieces := make([]ttsPieceEnd, nChunks)
		var totalDur time.Duration
		for i := range nChunks {
			ms := rapid.IntRange(2, 10).Draw(rt, fmt.Sprintf("chunk_%d", i)) * 20 // 40ms..200ms in 20ms steps
			chunkMs[i] = ms
			// 24 kHz mono PCM16: 48 bytes per ms.
			held[i] = make([]byte, ms*48)
			totalDur += time.Duration(ms) * time.Millisecond
			pieces[i] = ttsPieceEnd{text: fmt.Sprintf("p%d", i), end: totalDur}
		}
		cutMs := rapid.IntRange(0, int(totalDur/time.Millisecond)+40).Draw(rt, "cutMs")

		c2, up, _ := heardConversation(t, pipelineWire{})
		c2.av = &avatarStage{}
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		tt := &ttsCallTurn{
			gen:       1,
			replyID:   "pipe-prop",
			startedAt: base,
			avatar:    true,
			pieces:    pieces,
		}
		at := &avatarTurn{tts: 1, held: held}

		c2.mu.Lock()
		c2.ttsTurns = []*ttsCallTurn{tt}
		c2.avatarFallBack(base, at, "voice instead")
		gotSent, gotPlayEnd, paceEnd := tt.sent, tt.playEnd, c2.pace.playEnd
		c2.tellHeardLocked(base.Add(time.Duration(cutMs) * time.Millisecond))
		c2.mu.Unlock()

		if gotSent != totalDur {
			rt.Fatalf("tt.sent = %v, want %v", gotSent, totalDur)
		}
		if !gotPlayEnd.Equal(paceEnd) || !gotPlayEnd.Equal(base.Add(totalDur)) {
			rt.Fatalf("tt.playEnd = %v (pace=%v), want %v", gotPlayEnd, paceEnd, base.Add(totalDur))
		}

		// Compute expected heard text for elapsed cutMs.
		played := min(totalDur, time.Duration(cutMs)*time.Millisecond)
		var wantParts []string
		for _, p := range pieces {
			if p.end > played {
				break
			}
			wantParts = append(wantParts, p.text)
		}
		wantText := strings.Join(wantParts, " ")
		frames := up.ofType("pipeline.heard")
		if len(frames) != 1 || frames[0]["text"] != wantText {
			rt.Fatalf("cutMs=%d total=%v: pipeline.heard=%v, want text=%q", cutMs, totalDur, frames, wantText)
		}
	})
}
