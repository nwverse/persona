package controller

import (
	"testing"
	"time"

	skydive "github.com/nwverse/persona/server/internal/skydive/contract"
)

func TestVideoInputDropOldestLimitsAndAdaptiveRate(t *testing.T) {
	v := NewVideoInput(skydive.VideoLimits{MaxWidth: 100, MaxHeight: 100, MaxBytes: 16, MaxFPS: 4, MinFPS: 1, Queue: 3})
	base := time.Unix(1000, 0)
	frame := func(seq uint64) skydive.ScreenFrame {
		return skydive.ScreenFrame{Data: []byte{byte(seq)}, Width: 10, Height: 10, Format: skydive.VideoFormatJPEG, Seq: seq}
	}
	// Size, dimension and format caps refuse without touching the queue.
	if r := v.SubmitAt(skydive.ScreenFrame{Data: make([]byte, 17), Width: 10, Height: 10, Format: skydive.VideoFormatJPEG}, base); r.Status != skydive.VideoRefusedSize {
		t.Fatalf("oversize = %+v", r)
	}
	if r := v.SubmitAt(skydive.ScreenFrame{Data: []byte{1}, Width: 101, Height: 10, Format: skydive.VideoFormatJPEG}, base); r.Status != skydive.VideoRefusedSize {
		t.Fatalf("over-width = %+v", r)
	}
	if r := v.SubmitAt(skydive.ScreenFrame{Data: []byte{1}, Width: 10, Height: 10, Format: skydive.VideoFormat("gif")}, base); r.Status != skydive.VideoRefusedFormat {
		t.Fatalf("bad format = %+v", r)
	}
	// Rate cap refuses two frames inside one interval.
	if r := v.SubmitAt(frame(1), base); r.Status != skydive.VideoAccepted {
		t.Fatalf("first = %+v", r)
	}
	if r := v.SubmitAt(frame(2), base.Add(10*time.Millisecond)); r.Status != skydive.VideoRefusedRate {
		t.Fatalf("rate cap = %+v", r)
	}
	// Fill the queue with 250 ms gaps (4 fps), then the fourth drops the oldest and lowers the adaptive rate.
	now := base.Add(250 * time.Millisecond)
	for seq := uint64(2); seq <= 3; seq++ {
		if r := v.SubmitAt(frame(seq), now); r.Status != skydive.VideoAccepted {
			t.Fatalf("fill %d = %+v", seq, r)
		}
		now = now.Add(250 * time.Millisecond)
	}
	r := v.SubmitAt(frame(4), now)
	if r.Status != skydive.VideoDroppedOldest || r.DroppedFrame == nil || r.DroppedFrame.Seq != 1 {
		t.Fatalf("drop-oldest = %+v", r)
	}
	if r.CurrentFPS != 3 {
		t.Fatalf("adaptive fps after drop = %d, want 3", r.CurrentFPS)
	}
	stats := v.Stats()
	if stats.Accepted != 4 || stats.DroppedOldest != 1 || stats.RefusedSize != 2 || stats.RefusedFormat != 1 || stats.RefusedRate != 1 || stats.Queued != 3 {
		t.Fatalf("stats = %+v", stats)
	}
	// Drain the queue, then a quiet second steps the adaptive rate back up.
	if n := v.Clear(); n != 3 {
		t.Fatalf("clear = %d, want 3 queued frames", n)
	}
	r = v.SubmitAt(frame(5), now.Add(time.Second))
	if r.Status != skydive.VideoAccepted || r.CurrentFPS != 4 {
		t.Fatalf("adaptive recovery = %+v", r)
	}
	v.Clear()
	if _, ok := v.Pop(); ok {
		t.Fatal("pop after clear returned a frame")
	}
}
