//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/summarywriter"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// finalMeeting is one meeting transcribed on the hub, in a real knowledge base, with the extension's writers.
type finalMeeting struct {
	t         *testing.T
	e         *kb.Engine
	now       time.Time
	model     *readingModel
	docs      *docwriter.Service
	summaries *summarywriter.Service
	told      int
}

func newFinalMeeting(t *testing.T) *finalMeeting {
	f := &finalMeeting{t: t, e: openCutoverEngine(t, t.TempDir()), now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), model: &readingModel{}}
	start := recordingProgram(t, f.e, f.model, func() time.Time { return f.now })
	f.docs, f.summaries = start(summarywriter.WithNotifier(summarywriter.Notifier{
		OnMinutesWritten: func(context.Context, summarywriter.MinutesWrittenEvent) { f.told++ },
	}))
	return f
}

func (f *finalMeeting) phoneSends(revision int64, complete bool, lines ...string) {
	f.t.Helper()
	u := cutoverUpload(revision, f.now, lines...)
	u.Title = ""
	if _, err := f.docs.PutRecording(f.t.Context(), docwriter.PutRecordingRequest{
		ID: cutoverReplayID, Upload: candidateUpload(u), Duration: 60, Complete: complete, Transcription: "hub",
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *finalMeeting) passEnds(state string, lines ...string) {
	f.t.Helper()
	if len(lines) > 0 {
		var segs []docwriter.HubSegment
		for i, text := range lines {
			segs = append(segs, docwriter.HubSegment{Start: float64(10 * i), End: float64(10*i + 9), Text: text})
		}
		if _, err := f.docs.WriteHubTranscriptFinal(f.t.Context(), cutoverReplayID, "exact", segs); err != nil {
			f.t.Fatal(err)
		}
	}
	if err := f.docs.FinishTranscription(f.t.Context(), cutoverReplayID, func(tr *docwriter.TranscriptionInfo) {
		tr.State, tr.FinalAt = state, f.now
	}); err != nil {
		f.t.Fatal(err)
	}
}

// round is one round of the minutes; it returns how often it asked the model.
func (f *finalMeeting) round() int {
	f.t.Helper()
	before := f.model.calls
	if _, err := f.summaries.WriteMinutes(f.t.Context(), 2); err != nil {
		f.t.Fatal(err)
	}
	return f.model.calls - before
}

func (f *finalMeeting) recording() *recordingwire.Recording {
	f.t.Helper()
	r, ok := f.e.Store.Recording(cutoverReplayID)
	if !ok {
		f.t.Fatal("no recording")
	}
	return r
}

// searched checks what search finds, and what it reads: transcript.md.
func (f *finalMeeting) searched(when, word string, want bool) {
	f.t.Helper()
	raw, err := os.ReadFile(f.e.Store.Path(kb.KindRecording, cutoverReplayID, "transcript.md"))
	if err != nil {
		f.t.Fatal(err)
	}
	if got := strings.Contains(string(raw), word); got != want {
		f.t.Fatalf("%s: transcript.md has %q: %t, want %t\n%s", when, word, got, want, raw)
	}
	if got := len(f.e.Search(word, true, 5)) > 0; got != want {
		f.t.Fatalf("%s: search finds %q: %t, want %t", when, word, got, want)
	}
}

// The minutes wait for the final transcript, are made of it, and search and the character count follow it, also after
// later saves of the record.
func TestMinutesAndSearchReadTheFinalTranscript(t *testing.T) {
	f := newFinalMeeting(t)
	f.phoneSends(1, true, "phone guessed wombat", "phone guessed teapot")
	f.now = f.now.Add(44 * time.Minute)
	if n := f.round(); n != 0 {
		t.Fatalf("%d model calls while the final transcript is awaited", n)
	}
	f.passEnds("final", "server heard walrus", "server heard teacup")
	f.searched("after the pass", "walrus", true)
	f.searched("after the pass", "wombat", false)
	if n := f.round(); n != 1 || !strings.Contains(f.model.read, "walrus") || strings.Contains(f.model.read, "wombat") {
		t.Fatalf("%d calls; the model read:\n%s", n, f.model.read)
	}
	if want := len("server heard walrus") + len("server heard teacup"); f.recording().Chars != want {
		t.Fatalf("chars = %d, want the final transcript's %d", f.recording().Chars, want)
	}
	if f.told != 1 || f.round() != 0 {
		t.Fatalf("told %d times, want once and no further round", f.told)
	}
	if _, err := f.docs.Rename(t.Context(), docwriter.RenameRequest{ID: cutoverReplayID, Title: "Renamed"}); err != nil {
		t.Fatal(err)
	}
	f.searched("after the minutes and a new name", "walrus", true)
	f.phoneSends(2, true, "phone guessed wombat", "phone guessed teapot")
	f.searched("after the phone sent its text again", "walrus", true)
	if want := len("server heard walrus") + len("server heard teacup"); f.recording().Chars != want {
		t.Fatalf("chars after an upload = %d, want %d", f.recording().Chars, want)
	}
}

// After 45 minutes the minutes are made of the phone's text and told. The final transcript that comes late has them
// made again once, without a notice.
func TestALateFinalTranscriptRemakesTheMinutesOnceQuietly(t *testing.T) {
	f := newFinalMeeting(t)
	f.phoneSends(1, true, "phone guessed wombat")
	f.now = f.now.Add(45 * time.Minute)
	if n := f.round(); n != 1 || f.told != 1 || !strings.Contains(f.model.read, "wombat") {
		t.Fatalf("at 45 minutes: %d calls, told %d times", n, f.told)
	}
	f.passEnds("final", "server heard walrus")
	f.passEnds("final") // a save whose answer was lost is sent again
	if n := f.round(); n != 1 || !strings.Contains(f.model.read, "walrus") {
		t.Fatalf("after the final transcript: %d calls, read:\n%s", n, f.model.read)
	}
	f.passEnds("final") // and once more, late
	for range 3 {
		if n := f.round(); n != 0 {
			t.Fatal("made again a second time")
		}
	}
	if r := f.recording(); f.told != 1 || r.MinutesVersion != 2 || r.MinutesState != recordingwire.MinutesReady {
		t.Fatalf("told %d times, version %d, %s; want once, 2, ready", f.told, r.MinutesVersion, r.MinutesState)
	}
}

// The final transcript that comes while the first minutes are written has them made again, and told once, then.
func TestAFinalTranscriptDuringTheMinutesIsNotMissed(t *testing.T) {
	f := newFinalMeeting(t)
	f.phoneSends(1, true, "phone guessed wombat")
	f.now = f.now.Add(time.Hour)
	f.model.during = func() { f.passEnds("final", "server heard walrus") }
	if n := f.round(); n != 1 || f.told != 0 {
		t.Fatalf("%d calls, told %d times; want 1 and not yet", n, f.told)
	}
	if n := f.round(); n != 1 || f.told != 1 || !strings.Contains(f.model.read, "walrus") {
		t.Fatalf("%d calls, told %d times", n, f.told)
	}
}

// A meeting the phone wrote nothing of gets its minutes from the final transcript; a pass that made nothing leaves the
// phone's, which are not paid for again.
func TestMinutesWithOnlyOneOfTheTwoTexts(t *testing.T) {
	f := newFinalMeeting(t)
	f.phoneSends(1, true)
	if f.round() != 0 {
		t.Fatal("minutes of nothing")
	}
	f.passEnds("final", "server heard walrus")
	if n := f.round(); n != 1 || f.told != 1 {
		t.Fatalf("no phone text: %d calls, told %d times", n, f.told)
	}

	f = newFinalMeeting(t)
	f.phoneSends(1, true, "phone guessed wombat")
	f.passEnds("failed")
	if n := f.round(); n != 1 || !strings.Contains(f.model.read, "wombat") {
		t.Fatalf("after a failed pass: %d calls", n)
	}
	f = newFinalMeeting(t)
	f.phoneSends(1, true, "phone guessed wombat")
	f.now = f.now.Add(time.Hour)
	f.round()
	f.passEnds("failed")
	if n := f.round(); n != 0 {
		t.Fatalf("%d calls for the same text once more", n)
	}
}

// A meeting stopped from another device waits for its final transcript too.
func TestAMeetingStoppedOnTheHubWaitsForItsFinalTranscript(t *testing.T) {
	f := newFinalMeeting(t)
	f.phoneSends(1, false, "phone guessed wombat")
	if _, err := f.docs.Stop(t.Context(), docwriter.StopRequest{ID: cutoverReplayID, At: f.now}); err != nil {
		t.Fatal(err)
	}
	if n := f.round(); n != 0 {
		t.Fatalf("%d calls right after the stop", n)
	}
	f.now = f.now.Add(45 * time.Minute)
	if n := f.round(); n != 1 {
		t.Fatalf("%d calls 45 minutes after the stop, want 1", n)
	}
}

// A recording whose phone was lost is named by the hub's sentences, not by the little the phone sent.
func TestATitleReadsTheHubsSentences(t *testing.T) {
	f := newFinalMeeting(t)
	f.phoneSends(1, false, "phone guessed wombat")
	f.passEnds("final", strings.Repeat("server heard walrus ", 30))
	if n, err := f.summaries.TitleRecordings(t.Context(), 1); err != nil || n != 1 || !strings.Contains(f.model.read, "walrus") {
		t.Fatalf("%d titles, %v; the model read:\n%s", n, err, f.model.read)
	}
}

// A recording finished before the upgrade, its minutes made of the phone's text, is neither made again nor rewritten.
func TestAnUpgradeLeavesFinishedRecordingsAlone(t *testing.T) {
	f := newFinalMeeting(t)
	f.phoneSends(1, true, "phone guessed wombat")
	f.now = f.now.Add(time.Hour)
	f.round()
	// As the version before stored the end of a pass.
	if _, err := f.docs.WriteHubTranscriptFinal(t.Context(), cutoverReplayID, "exact", []docwriter.HubSegment{{End: 9, Text: "server heard walrus"}}); err != nil {
		t.Fatal(err)
	}
	if err := f.docs.UpdateTranscription(t.Context(), cutoverReplayID, func(tr *docwriter.TranscriptionInfo) (bool, error) {
		tr.State, tr.FinalAt = "final", f.now
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	before := *f.recording()
	for range 3 {
		if n := f.round(); n != 0 {
			t.Fatal("an older recording's minutes were paid for again")
		}
		f.now = f.now.Add(time.Hour)
	}
	if after := f.recording(); after.MinutesVersion != before.MinutesVersion || after.Chars != before.Chars || after.DocCommits != before.DocCommits {
		t.Fatalf("the record changed: %+v, was %+v", after, before)
	}
}

// The extension repeats two rules of recordingwire, which it cannot import. They give the same answers.
func TestRecordingExtensionKeepsTheHostsMinutesRules(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		kind := rapid.SampledFrom([]string{"", "note", "meeting", "day"}).Draw(t, "kind")
		asked, matched := rapid.Bool().Draw(t, "asked"), rapid.Bool().Draw(t, "matched")
		seconds := rapid.SampledFrom([]float64{0, 299, 299.9, 300, 301, 5000}).Draw(t, "seconds")
		mode := rapid.SampledFrom([]string{"", "device", "hub"}).Draw(t, "mode")
		state := rapid.SampledFrom([]string{"", "live", "finishing", "final", "failed"}).Draw(t, "state")
		var completeAt time.Time
		if ago := rapid.SampledFrom([]int{-1, 0, 2699, 2700, 2701, 90000}).Draw(t, "complete seconds ago"); ago >= 0 {
			completeAt = now.Add(-time.Duration(ago) * time.Second)
		}

		host := &recordingwire.Recording{Kind: recordingwire.RecordingKind(kind), MinutesAsked: asked, Duration: seconds,
			Conv: &recordingwire.Meeting{Transcription: &recordingwire.MeetingTranscription{Mode: mode, State: state, CompleteAt: completeAt}}}
		meta := &docwriter.Meta{Kind: docwriter.Kind(kind), MinutesAsked: asked, Duration: seconds}
		if matched {
			host.Meeting, meta.Meeting = &recordingwire.MeetingRef{Name: "Sync"}, &docwriter.MeetingRef{Name: "Sync"}
		}
		ours := &docwriter.RecordingState{Meta: meta, Transcription: &docwriter.TranscriptionInfo{Mode: mode, State: state, CompleteAt: completeAt}}
		if got, want := docwriter.GetsMinutes(meta), recordingwire.GetsMinutes(host); got != want {
			t.Fatalf("GetsMinutes = %t, the host says %t", got, want)
		}
		if got, want := docwriter.MinutesHeld(ours, now), recordingwire.TranscriptionHolds(host, now); got != want {
			t.Fatalf("MinutesHeld = %t, the host says %t", got, want)
		}
	})
}
