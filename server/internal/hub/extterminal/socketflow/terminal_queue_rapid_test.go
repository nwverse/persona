package socketflow

import (
	"bytes"
	"testing"

	"pgregory.net/rapid"
)

func TestRapidTerminalQueueModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		maxFrames := rapid.IntRange(1, 8).Draw(rt, "frames")
		maxBytes := rapid.IntRange(32, 128).Draw(rt, "bytes")
		var counters Counters
		q := NewTerminalQueue(maxFrames, maxBytes, &counters)
		views := []string{"a", "b", "c"}
		states := map[string]bool{}
		var model []terminalFrame
		var drops, aborts uint64
		seq := 0
		purge := func(view string) int {
			kept := model[:0]
			n := 0
			for _, f := range model {
				if f.view == view {
					n++
					continue
				}
				kept = append(kept, f)
			}
			model = kept
			return n
		}
		for range rapid.IntRange(1, 120).Draw(rt, "operations") {
			view := views[rapid.IntRange(0, len(views)-1).Draw(rt, "view")]
			switch rapid.IntRange(0, 4).Draw(rt, "operation") {
			case 0:
				q.Open(view)
				purge(view)
				states[view] = true
			case 1:
				seq++
				data := encodedFrame(seq, rapid.IntRange(4, 16).Draw(rt, "size"))
				got := q.Push(view, data)
				want := FrameAdmitted
				if !states[view] {
					want = FrameRejected
				} else if len(model) > 0 && (len(model) >= maxFrames || modelBytes(model)+len(data) > maxBytes) {
					want = FrameOverflow
					drops += uint64(purge(view) + 1)
					aborts++
					states[view] = false
				} else {
					model = append(model, terminalFrame{view: view, data: data})
				}
				if got != want {
					rt.Fatalf("admission = %v, want %v", got, want)
				}
			case 2:
				got, ok := q.Pop()
				if len(model) == 0 {
					if ok {
						rt.Fatalf("empty queue returned %q", got)
					}
				} else {
					if !ok || !bytes.Equal(got, model[0].data) {
						rt.Fatalf("FIFO frame = %q, %v; want %q", got, ok, model[0].data)
					}
					if model[0].end {
						delete(states, model[0].view)
					}
					model = model[1:]
				}
			case 3:
				q.CloseView(view)
				purge(view)
				delete(states, view)
			case 4:
				seq++
				end := encodedFrame(seq, 4)
				got := q.EndView(view, end)
				want := states[view]
				if want {
					states[view] = false
					model = append(model, terminalFrame{view: view, data: end, end: true})
				}
				if got != want {
					rt.Fatalf("end admission = %v, want %v", got, want)
				}
			}
			dataFrames, dataBytes := modelDataUsage(model)
			if dataFrames > maxFrames || dataFrames > 1 && dataBytes > maxBytes {
				rt.Fatalf("model exceeded data bounds: %d frames, %d bytes", dataFrames, dataBytes)
			}
			q.mu.Lock()
			if len(q.frames) != len(model) || q.bytes != modelBytes(model) {
				rt.Fatalf("queue depth = %d/%d, model = %d/%d", len(q.frames), q.bytes, len(model), modelBytes(model))
			}
			for i := range model {
				if q.frames[i].view != model[i].view || q.frames[i].end != model[i].end || !bytes.Equal(q.frames[i].data, model[i].data) {
					rt.Fatalf("frame %d differs", i)
				}
			}
			q.mu.Unlock()
			if q.ViewCount() != len(states) {
				rt.Fatalf("view count = %d, model = %d", q.ViewCount(), len(states))
			}
			got := counters.Snapshot()
			if got.TerminalFramesDroppedTotal != drops || got.TerminalViewAbortsTotal != aborts {
				rt.Fatalf("counters = %+v, want drops=%d aborts=%d", got, drops, aborts)
			}
		}
	})
}

func modelBytes(frames []terminalFrame) int {
	total := 0
	for _, f := range frames {
		total += len(f.data)
	}
	return total
}

func modelDataUsage(frames []terminalFrame) (int, int) {
	count, bytes := 0, 0
	for _, f := range frames {
		if !f.end {
			count++
			bytes += len(f.data)
		}
	}
	return count, bytes
}
