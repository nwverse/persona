package controller

import (
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	skydive "github.com/nwverse/persona/server/internal/skydive/contract"
)

// TestRapidVideoInputBoundedDropOldestAndRefusalInvariants drives random frame sequences through the bounded video
// channel and checks its queue invariants: accepted frames stay FIFO, a full queue drops the oldest frame, refusals
// never enter the queue, the adaptive rate stays inside its bounds, and Clear/Pop drain exactly the model's queue.
func TestRapidVideoInputBoundedDropOldestAndRefusalInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		limits := skydive.VideoLimits{
			MaxWidth:  rapid.IntRange(1, 16).Draw(rt, "maxWidth"),
			MaxHeight: rapid.IntRange(1, 16).Draw(rt, "maxHeight"),
			MaxBytes:  rapid.IntRange(1, 32).Draw(rt, "maxBytes"),
			MaxFPS:    rapid.IntRange(1, 8).Draw(rt, "maxFPS"),
			MinFPS:    1,
			Queue:     rapid.IntRange(1, 5).Draw(rt, "queue"),
		}
		v := NewVideoInput(limits)
		lim := v.Limits()
		now := time.Unix(1000, 0)
		var model []skydive.ScreenFrame
		var accepted, dropped, refused int
		steps := rapid.IntRange(1, 60).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			if rapid.Bool().Draw(rt, "advance") {
				now = now.Add(time.Duration(rapid.IntRange(1, 1500).Draw(rt, "deltaMS")) * time.Millisecond)
			}
			k := rapid.IntRange(0, 5).Draw(rt, "kind")
			var frame skydive.ScreenFrame
			wantInvalid := false
			switch k {
			case 0:
				frame = skydive.ScreenFrame{Data: make([]byte, lim.MaxBytes+1), Width: 1, Height: 1, Format: skydive.VideoFormatJPEG, Seq: uint64(i + 1)}
				wantInvalid = true
			case 1:
				frame = skydive.ScreenFrame{Data: []byte{1}, Width: lim.MaxWidth + 1, Height: 1, Format: skydive.VideoFormatJPEG, Seq: uint64(i + 1)}
				wantInvalid = true
			case 2:
				frame = skydive.ScreenFrame{Data: []byte{1}, Width: 1, Height: 1, Format: skydive.VideoFormat("gif"), Seq: uint64(i + 1)}
				wantInvalid = true
			default:
				size := rapid.IntRange(1, lim.MaxBytes).Draw(rt, "size")
				data := make([]byte, size)
				data[0] = byte(i)
				frame = skydive.ScreenFrame{
					Data:   data,
					Width:  rapid.IntRange(1, lim.MaxWidth).Draw(rt, "width"),
					Height: rapid.IntRange(1, lim.MaxHeight).Draw(rt, "height"),
					Format: skydive.VideoFormat(rapid.SampledFrom([]string{"jpeg", "png"}).Draw(rt, "format")),
					Seq:    uint64(i + 1),
				}
			}
			beforeLen := len(model)
			res := v.SubmitAt(frame, now)
			switch res.Status {
			case skydive.VideoRefusedSize, skydive.VideoRefusedFormat, skydive.VideoRefusedRate:
				if !wantInvalid && res.Status == skydive.VideoRefusedRate {
					// Rate refusal is legal for a valid frame too.
				} else if wantInvalid && res.Status == skydive.VideoRefusedRate {
					rt.Fatalf("invalid frame %d got rate refusal instead of size/format: %+v", i, frame)
				}
				refused++
				if len(model) != beforeLen {
					rt.Fatalf("refusal changed queue len from %d to %d (status %s)", beforeLen, len(model), res.Status)
				}
			case skydive.VideoAccepted, skydive.VideoDroppedOldest:
				if wantInvalid {
					rt.Fatalf("invalid frame %d accepted: %+v status=%s", i, frame, res.Status)
				}
				accepted++
				if len(model) >= lim.Queue {
					if res.Status != skydive.VideoDroppedOldest || res.DroppedFrame == nil || res.DroppedFrame.Seq != model[0].Seq {
						rt.Fatalf("full queue result = %+v want dropped seq %d", res, model[0].Seq)
					}
					model = model[1:]
					dropped++
				} else if res.Status != skydive.VideoAccepted || res.DroppedFrame != nil {
					rt.Fatalf("non-full queue result = %+v len=%d", res, len(model))
				}
				model = append(model, frame)
			default:
				rt.Fatalf("unknown submit status %q", res.Status)
			}
			st := v.Stats()
			if st.Queued != len(model) || st.Queued > lim.Queue {
				rt.Fatalf("stats queued = %d model = %d limit = %d", st.Queued, len(model), lim.Queue)
			}
			if st.Accepted != accepted || st.DroppedOldest != dropped || st.RefusedSize+st.RefusedFormat+st.RefusedRate != refused {
				rt.Fatalf("stats = %+v, model accepted=%d dropped=%d refused=%d", st, accepted, dropped, refused)
			}
			if res.CurrentFPS < lim.MinFPS || res.CurrentFPS > lim.MaxFPS {
				rt.Fatalf("current fps %d outside [%d,%d]", res.CurrentFPS, lim.MinFPS, lim.MaxFPS)
			}
			if rapid.Bool().Draw(rt, "popOrClear") {
				if rapid.Bool().Draw(rt, "clear") {
					removed := v.Clear()
					if removed != len(model) {
						rt.Fatalf("clear removed %d, model had %d", removed, len(model))
					}
					model = nil
				} else if len(model) > 0 {
					got, ok := v.Pop()
					if !ok || got.Seq != model[0].Seq || !slices.Equal(got.Data, model[0].Data) {
						rt.Fatalf("pop = %+v ok=%v, want seq %d", got, ok, model[0].Seq)
					}
					model = model[1:]
				} else if _, ok := v.Pop(); ok {
					rt.Fatal("pop on empty queue returned a frame")
				}
			}
		}
		if got := v.Stats().Queued; got != len(model) {
			rt.Fatalf("final queued = %d, model = %d", got, len(model))
		}
	})
}
