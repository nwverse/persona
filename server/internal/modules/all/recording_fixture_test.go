//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	matwire "github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// The recordings the module gates start their hubs on (scripts/ci/core-only-smoke.py, scripts/ci/module-e2e.py):
// written through the recording extension's document/summary writers and KB audio range store so the gates can check
// that a core-only or module-off hub still lists, opens, and searches them byte for byte unchanged.
const (
	fixtureRecording         = "6f1c2a3b-0000-4000-8000-00000000c0de"
	fixturePendingRecording  = "6f1c2a3b-0000-4000-8000-00000000beef"
	fixtureAudioRecording    = "6f1c2a3b-0000-4000-8000-00000000a0d1"
	fixtureSpeakersRecording = "6f1c2a3b-0000-4000-8000-000000005bea"
)

type fixtureMinutesModel struct{}

func (fixtureMinutesModel) CompleteJSON(_ context.Context, _, _, user string, _ int) ([]byte, error) {
	if strings.Contains(user, "Ada proposed keeping speaker timelines") {
		return []byte(`{"title": "Kept recording, speakers",
			"points": [{"text": "Speaker timelines stay readable without the module", "line": 1}],
			"decisions": [{"text": "Stored speaker names survive module switches", "line": 3}],
			"debates": [{"question": "Keep timelines in the knowledge base or only in memory?", "status": "settled",
				"positions": [
					{"stance": "Keep timelines in the knowledge base", "line": 1, "who": "Ada", "speaker": "s1"},
					{"stance": "Keep names readable without the module", "line": 2, "who": "Grace", "speaker": "s2"}
				],
				"outcome": {"text": "Stored speaker names survive module switches", "line": 3}}]}`), nil
	}
	return []byte(`{"title": "Kept recording review", "points": [{"text": "The wombat checklist stays readable without the module", "line": 2}],
		"decisions": [{"text": "Stored recordings are never hidden by a switch", "line": 3}]}`), nil
}

// TestWriteRecordingFixture writes the gates' recordings into the knowledge base at PERSONA_RECORDING_FIXTURE_DIR;
// skipped without it.
func TestWriteRecordingFixture(t *testing.T) {
	dir := os.Getenv("PERSONA_RECORDING_FIXTURE_DIR")
	if dir == "" {
		t.Skip("PERSONA_RECORDING_FIXTURE_DIR is not set: only the module gates' scripts write this fixture")
	}
	ctx := context.Background()
	st, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	e := &kb.Engine{Store: st, Owner: "Owner", Logf: func(string, ...any) {}}
	docs, newSummaries := recordingWriters(t, e, fixtureMinutesModel{}, func() time.Time { return now })
	summaries := newSummaries()

	put := func(id, title string, start time.Time, complete bool, trans string, texts ...string) {
		t.Helper()
		segs := make([]materialalgo.Segment, 0, len(texts))
		for i, text := range texts {
			segs = append(segs, materialalgo.Segment{Start: float64(10 * i), End: float64(10*i + 9), Text: text})
		}
		req := docwriter.PutRecordingRequest{
			ID: docwriter.RecordID(id),
			Upload: materialalgo.Upload{
				Revision:  1,
				StartedAt: start,
				Language:  "en-US",
				Device:    "phone",
				Title:     title,
				Kind:      materialalgo.KindMeeting,
				Segments:  segs,
			},
			Duration:      float64(10 * len(texts)),
			Complete:      complete,
			Transcription: trans,
		}
		if _, err := docs.PutRecording(ctx, req); err != nil {
			t.Fatalf("put %s: %v", id, err)
		}
	}

	put(fixtureRecording, "Kept recording", now.Add(-2*time.Hour), true, "",
		"This made-up meeting is the module gate's fixture",
		"The quokka transcript stays readable without the module",
		"Stored recordings are never hidden by a switch")

	photoBytes := []byte("\xff\xd8 the module gate's made-up photo \xff\xd9")
	if _, err := docs.AddPhoto(ctx, fixtureRecording, docwriter.PhotoInput{
		ID:      matwire.PhotoID("6f1c2a3b-0000-4000-8000-0000000000f1"),
		At:      12,
		Mime:    matwire.MIME("image/jpeg"),
		Width:   1600,
		Height:  1200,
		Data:    photoBytes,
		Text:    "whiteboard",
		Caption: "Plan",
		Digest:  "fixture-photo",
	}, false); err != nil {
		t.Fatalf("add photo: %v", err)
	}
	// Mirror the legacy attachments/p1.jpg copy alongside kbdoc-assets so historical-layout smoke checks
	// (scripts/ci/core-only-smoke.py) verify both legacy attachment reads and kbdoc asset reads.
	photoDir := st.Path(kb.KindRecording, fixtureRecording, "attachments")
	if err := os.MkdirAll(photoDir, 0o700); err != nil {
		t.Fatalf("mkdir photo attachments: %v", err)
	}
	if err := os.WriteFile(st.Path(kb.KindRecording, fixtureRecording, "attachments", "p1.jpg"), photoBytes, 0o600); err != nil {
		t.Fatalf("write legacy photo copy: %v", err)
	}

	put(fixtureSpeakersRecording, "Kept recording, speakers", now.Add(-90*time.Minute), true, "hub",
		"Ada proposed keeping speaker timelines in the knowledge base.",
		"Grace agreed and noted that names stay readable without the module.",
		"Ada confirmed stored speaker names survive module switches.")
	if _, err := docs.WriteHubTranscriptFinal(ctx, fixtureSpeakersRecording, "turn", []docwriter.HubSegment{
		{Start: 0, End: 28, Text: "Ada proposed keeping speaker timelines in the knowledge base."},
		{Start: 29, End: 58, Text: "Grace agreed and noted that names stay readable without the module."},
		{Start: 59, End: 86, Text: "Ada confirmed stored speaker names survive module switches."},
	}); err != nil {
		t.Fatalf("WriteHubTranscriptFinal: %v", err)
	}
	if err := docs.UpdateTranscription(ctx, fixtureSpeakersRecording, func(tr *docwriter.TranscriptionInfo) (bool, error) {
		tr.Mode = "hub"
		tr.State = "final"
		tr.FinalFrom = now
		tr.FinalAt = now
		return true, nil
	}); err != nil {
		t.Fatalf("UpdateTranscription: %v", err)
	}
	if _, err := docs.ImportSpeakerTurns(ctx, fixtureSpeakersRecording, docwriter.SpeakerTurnsImportRequest{
		Run:     "fixture-run-1",
		Engine:  "fixture-engine 1.0",
		Source:  "hub",
		Covered: [][2]float64{{0, 90}},
		Turns: []docwriter.RawSpeakerTurn{
			{Start: 0, End: 28, Cluster: "c1"},
			{Start: 29, End: 58, Cluster: "c2"},
			{Start: 59, End: 86, Cluster: "c1"},
		},
	}); err != nil {
		t.Fatalf("ImportSpeakerTurns: %v", err)
	}
	if _, err := docs.EditSpeakers(ctx, fixtureSpeakersRecording, docwriter.SpeakerEditRequest{
		Rev: 1,
		Ops: []docwriter.SpeakerEditOp{
			{Op: "name", ID: matwire.SpeakerID("s1"), Name: "Ada"},
			{Op: "name", ID: matwire.SpeakerID("s2"), Name: "Grace", Me: true},
		},
	}, "Grace"); err != nil {
		t.Fatalf("EditSpeakers: %v", err)
	}

	if n, err := summaries.WriteMinutes(ctx, 2); err != nil || n != 2 {
		t.Fatalf("WriteMinutes = %d, %v; want 2", n, err)
	}

	put(fixturePendingRecording, "Kept recording, minutes pending", now.Add(-time.Hour), true, "",
		"A second made-up meeting", "Its minutes were never written")
	// Mark minutes_state pending on the fixture recording so core-only-smoke verifies it stays pending with module off.
	if r, ok := st.Recording(fixturePendingRecording); ok {
		r.MinutesState = recordingwire.MinutesPending
		raw, _ := json.MarshalIndent(r, "", "  ")
		_ = os.WriteFile(st.Path(kb.KindRecording, fixturePendingRecording, "meta.json"), append(raw, '\n'), 0o600)
	}

	put(fixtureAudioRecording, "Kept recording, audio held", now.Add(-30*time.Minute), false, "hub",
		"Audio is still held")
	pcm := make([]byte, 4*recordingwire.AudioRate)
	for i := range pcm {
		pcm[i] = byte(i*7 + 1)
	}
	if _, err := st.AudioPutRange(fixtureAudioRecording, 0, pcm); err != nil {
		t.Fatalf("AudioPutRange: %v", err)
	}
	if _, err := st.ReadMinutes(fixtureRecording); err != nil {
		t.Fatal(err)
	}
}
