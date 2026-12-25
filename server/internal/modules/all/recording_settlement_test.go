//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/summarywriter"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// readingModel answers as countingModel does and keeps what it was given to read.
type readingModel struct {
	countingModel
	read string
}

func (m *readingModel) CompleteJSON(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
	m.read = user
	return m.countingModel.CompleteJSON(ctx, purpose, system, user, maxTokens)
}

// Any run of uploads, requests, photos, names, restarts and rounds, some of them while the model writes. The minutes
// count as finished exactly when they know every text, request and photo there was before the model read them; until then
// each round makes them once, and never after. Finished ones are told once, when a text or a request asked for them, and
// not when only photos did.
func TestRecordingMinutesSettleProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		clock := func() time.Time { return now }
		e, model, told := openCutoverEngine(t, t.TempDir()), &readingModel{}, 0
		docs, newSummaries := recordingWriters(t, e, model, clock)
		start := func() *summarywriter.Service {
			return newSummaries(summarywriter.WithNotifier(summarywriter.Notifier{
				OnMinutesWritten: func(context.Context, summarywriter.MinutesWrittenEvent) { told++ },
			}))
		}
		summaries := start()

		// wanted counts what the minutes have to know, made how much of it the stored ones do. loud: something they do not
		// know yet is to be told.
		wanted, made, loud := 0, 0, false
		var lines []string
		sent := int64(0)
		send := func() {
			sent++
			if got := phoneSends(t, docs, upload(sent), now, true, lines...); got != docwriter.StatusStored {
				rt.Fatalf("upload %d: %q", sent, got)
			}
		}
		happens := func(event string) {
			switch event {
			case "new text":
				lines = append(lines, fmt.Sprintf("entry %03d", len(lines)))
				send()
				wanted, loud = wanted+1, true
			case "same text":
				send()
				if made != wanted { // not finished: the new number has to be settled as well
					wanted, loud = wanted+1, true
				}
			case "request":
				if err := summaries.ArmRegeneration(t.Context(), cutoverReplayID, false); err != nil {
					rt.Fatal(err)
				}
				wanted, loud = wanted+1, true
			case "photo":
				if err := summaries.MaterialChanged(t.Context(), cutoverReplayID); err != nil {
					rt.Fatal(err)
				}
				wanted++
			case "name":
				if _, err := docs.Rename(t.Context(), docwriter.RenameRequest{ID: cutoverReplayID, Title: fmt.Sprintf("Name %d", sent)}); err != nil {
					rt.Fatal(err)
				}
			}
		}
		events := rapid.SampledFrom([]string{"new text", "same text", "request", "photo", "name"})
		round := func(during []string) {
			finished, known, newest, calls, toldBefore := made == wanted, wanted, lines[len(lines)-1], model.calls, told
			model.during = func() {
				for _, event := range during {
					happens(event)
				}
			}
			if _, err := summaries.WriteMinutes(t.Context(), 2); err != nil {
				rt.Fatal(err)
			}
			model.during = nil
			if finished {
				if model.calls != calls || told != toldBefore {
					rt.Fatalf("finished minutes: %d more calls, told %d more times", model.calls-calls, told-toldBefore)
				}
				return
			}
			if model.calls != calls+1 || !strings.Contains(model.read, newest) {
				rt.Fatalf("minutes that are due: %d calls, which read the newest line: %t", model.calls-calls, strings.Contains(model.read, newest))
			}
			made = known
			tell := 0
			if made == wanted && loud {
				tell, loud = 1, false
			}
			if told != toldBefore+tell {
				rt.Fatalf("told %d times after a round with %v, want %d", told-toldBefore, during, tell)
			}
		}
		happens("new text")
		for range rapid.IntRange(1, 16).Draw(rt, "steps") {
			now = now.Add(2 * time.Minute)
			switch step := rapid.SampledFrom([]string{"round", "round", "event", "event", "restart"}).Draw(rt, "step"); step {
			case "round":
				round(rapid.SliceOfN(events, 0, 3).Draw(rt, "while the model writes"))
			case "event":
				happens(events.Draw(rt, "event"))
			case "restart":
				summaries = start()
			}
			r, _ := e.Store.Recording(cutoverReplayID)
			if done := r.MinutesState == recordingwire.MinutesReady && r.MinutesRev >= r.Revision; done != (made == wanted) {
				rt.Fatalf("finished: %t, but the minutes know %d of %d (%q, of %d at %d)", done, made, wanted, r.MinutesState, r.MinutesRev, r.Revision)
			}
		}
		round(nil)
		round(nil) // nothing left to do
	})
}
