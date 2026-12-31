//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// The recordings the module gates start their hubs on (scripts/ci/core-only-smoke.py, scripts/ci/module-e2e.py):
// written through the Core kbdoc / recordingwire storage contracts so the gates can check that a core-only or
// module-off hub still lists, opens, and searches them byte for byte unchanged.
const (
	fixtureRecording         = "6f1c2a3b-0000-4000-8000-00000000c0de"
	fixturePendingRecording  = "6f1c2a3b-0000-4000-8000-00000000beef"
	fixtureAudioRecording    = "6f1c2a3b-0000-4000-8000-00000000a0d1"
	fixtureSpeakersRecording = "6f1c2a3b-0000-4000-8000-000000005bea"
)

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
	docs := kbdocadapt.New(e)

	mustJSON := func(v any) []byte {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	commit := func(id string, meta recordingwire.Recording, segs []kbwire.RecordingSegment, extra ...kbdoc.DocPart) {
		t.Helper()
		parts := append([]kbdoc.DocPart{
			{Kind: kbdoc.DocMeta, Content: mustJSON(meta)},
			{Kind: kbdoc.DocSegments, Content: mustJSON(segs)},
		}, extra...)
		if _, err := docs.Commit(ctx, kbdoc.Commit{
			DomainID:       kbdoc.DomainID(id),
			BaseRevision:   0,
			IdempotencyKey: "fixture-create-" + id,
			Docs:           parts,
		}); err != nil {
			t.Fatalf("commit %s: %v", id, err)
		}
	}

	makeSegs := func(texts ...string) []kbwire.RecordingSegment {
		out := make([]kbwire.RecordingSegment, 0, len(texts))
		for i, text := range texts {
			out = append(out, kbwire.RecordingSegment{Start: float64(10 * i), End: float64(10*i + 9), Text: text})
		}
		return out
	}

	// 1. Complete meeting with minutes and one photo (both kbdoc asset and legacy attachments/p1.jpg).
	recSegs := makeSegs(
		"This made-up meeting is the module gate's fixture",
		"The quokka transcript stays readable without the module",
		"Stored recordings are never hidden by a switch",
	)
	recMinutes := recordingwire.Minutes{
		Version:  1,
		Title:    "Kept recording review",
		Language: "en-US",
		Points:   []recordingwire.MinutesPoint{{Text: "The wombat checklist stays readable without the module", At: 10}},
		Decisions: []recordingwire.MinutesPoint{
			{Text: "Stored recordings are never hidden by a switch", At: 20},
		},
		Markdown: "# Kept recording review\n\n- The wombat checklist stays readable without the module\n- Stored recordings are never hidden by a switch\n",
	}
	recStart := now.Add(-2 * time.Hour)
	commit(fixtureRecording, recordingwire.Recording{
		ID:             recordingwire.ID(fixtureRecording),
		Kind:           recordingwire.RecordingMeeting,
		Title:          "Kept recording",
		Name:           "Kept recording",
		Revision:       1,
		StartedAt:      recStart,
		Duration:       30,
		Language:       "en-US",
		Device:         "phone",
		Complete:       true,
		Segments:       len(recSegs),
		Chars:          recordingwire.RecordChars(recSegs),
		MinutesState:   recordingwire.MinutesReady,
		MinutesRev:     1,
		MinutesVersion: 1,
		Updated:        now,
	}, recSegs, kbdoc.DocPart{Kind: kbdoc.DocMinutes, Content: mustJSON(recMinutes)})

	photoBytes := []byte("\xff\xd8 the module gate's made-up photo \xff\xd9")
	if _, err := docs.PutAsset(ctx, kbdoc.DomainID(fixtureRecording), kbdoc.AssetPut{
		ID:   kbdoc.AssetID("p1.jpg"),
		Kind: kbdoc.AssetImage,
		MIME: "image/jpeg",
		Data: photoBytes,
	}); err != nil {
		t.Fatalf("PutAsset photo: %v", err)
	}
	photoBook := recordingwire.PhotoBook{
		Next: 2,
		Photos: []recordingwire.StoredPhoto{{
			N: 1, ID: "6f1c2a3b-0000-4000-8000-0000000000f1",
			At: 12, Mime: "image/jpeg", Width: 1600, Height: 1200,
			Text: "whiteboard", Caption: "Plan", AddedAt: now,
			Digest: "fixture-photo",
		}},
	}
	if _, err := docs.UpdateBook(ctx, kbdoc.DomainID(fixtureRecording), kbdoc.BookPatch{
		Book: kbdoc.BookPhotos, Revision: 0, Data: mustJSON(photoBook),
	}); err != nil {
		t.Fatalf("UpdateBook photos: %v", err)
	}
	photoDir := st.Path(kb.KindRecording, fixtureRecording, "attachments")
	if err := os.MkdirAll(photoDir, 0o700); err != nil {
		t.Fatalf("mkdir photo attachments: %v", err)
	}
	if err := os.WriteFile(st.Path(kb.KindRecording, fixtureRecording, "attachments", "p1.jpg"), photoBytes, 0o600); err != nil {
		t.Fatalf("write legacy photo copy: %v", err)
	}

	// 2. Hub-transcribed meeting with speaker timeline, synthetic names (Ada, Grace), and minutes.
	speakerSegs := []kbwire.RecordingSegment{
		{Start: 0, End: 28, Text: "Ada proposed keeping speaker timelines in the knowledge base.", Source: recordingwire.SourceHub},
		{Start: 29, End: 58, Text: "Grace agreed and noted that names stay readable without the module.", Source: recordingwire.SourceHub},
		{Start: 59, End: 86, Text: "Ada confirmed stored speaker names survive module switches.", Source: recordingwire.SourceHub},
	}
	speakerMinutes := recordingwire.Minutes{
		Version:  1,
		Title:    "Kept recording, speakers",
		Language: "en-US",
		Points:   []recordingwire.MinutesPoint{{Text: "Speaker timelines stay readable without the module", At: 0}},
		Decisions: []recordingwire.MinutesPoint{
			{Text: "Stored speaker names survive module switches", At: 59},
		},
		Debates: []recordingwire.MinutesDebate{{
			Question: "Keep timelines in the knowledge base or only in memory?",
			Status:   recordingwire.DebateSettled,
			Positions: []recordingwire.MinutesDebatePosition{
				{Stance: "Keep timelines in the knowledge base", At: 0, Who: "Ada", Speaker: "s1"},
				{Stance: "Keep names readable without the module", At: 29, Who: "Grace", Speaker: "s2"},
			},
			Outcome: &recordingwire.MinutesDebateOutcome{Text: "Stored speaker names survive module switches", At: 59},
		}},
		Markdown: "# Kept recording, speakers\n\n- Speaker timelines stay readable without the module\n- Stored speaker names survive module switches\n",
	}
	speakerMeeting := recordingwire.Meeting{
		Transcription: &recordingwire.MeetingTranscription{
			Mode: recordingwire.TranscriptionHub, State: recordingwire.TranscriptionFinal,
			FinalFrom: now, FinalAt: now,
		},
		Speakers: &recordingwire.MeetingSpeakers{
			State:   recordingwire.SpeakerStateReady,
			Since:   now,
			Tries:   1,
			Quality: recordingwire.SpeakerQualityOk,
			Next:    3,
			People: []recordingwire.SpeakerPerson{
				{ID: "s1", Name: "Ada"},
				{ID: "s2", Name: "Grace", Me: true},
			},
			Stats: map[recordingwire.SpeakerID]recordingwire.SpeakerStat{
				"s1": {Seconds: 55, Lines: 2},
				"s2": {Seconds: 29, Lines: 1},
			},
		},
		Revs: map[string]int64{recordingwire.PartTranscription: 1, recordingwire.PartSpeakers: 2},
	}
	speakerStart := now.Add(-90 * time.Minute)
	commit(fixtureSpeakersRecording, recordingwire.Recording{
		ID:             recordingwire.ID(fixtureSpeakersRecording),
		Kind:           recordingwire.RecordingMeeting,
		Title:          "Kept recording, speakers",
		Name:           "Kept recording, speakers",
		Revision:       1,
		StartedAt:      speakerStart,
		Duration:       90,
		Language:       "en-US",
		Device:         "phone",
		Complete:       true,
		Segments:       len(speakerSegs),
		Chars:          recordingwire.RecordChars(speakerSegs),
		MinutesState:   recordingwire.MinutesReady,
		MinutesRev:     1,
		MinutesVersion: 1,
		Updated:        now,
	}, speakerSegs,
		kbdoc.DocPart{Kind: kbdoc.DocMinutes, Content: mustJSON(speakerMinutes)},
		kbdoc.DocPart{Kind: kbdoc.DocMeeting, Content: mustJSON(speakerMeeting)},
	)
	hubTranscript := recordingwire.HubTranscript{
		Rev: 1, Pass: recordingwire.HubPassFinal, Timing: recordingwire.TimingTurn, Segments: speakerSegs,
	}
	if err := os.WriteFile(st.Path(kb.KindRecording, fixtureSpeakersRecording, string(recordingwire.FileHubSegments)),
		append(mustJSON(hubTranscript), '\n'), 0o600); err != nil {
		t.Fatalf("write hub_segments.json: %v", err)
	}
	speakerTurns := recordingwire.SpeakerTurnsFile{
		Run:     "fixture-run-1",
		Source:  recordingwire.SpeakerSourceHub,
		Engine:  "fixture-engine 1.0",
		Covered: []recordingwire.SpeakerSpan{{0, 90}},
		Turns: []recordingwire.SpeakerTurn{
			{Start: 0, End: 28, Speaker: "s1"},
			{Start: 29, End: 58, Speaker: "s2"},
			{Start: 59, End: 86, Speaker: "s1"},
		},
	}
	if err := os.WriteFile(st.Path(kb.KindRecording, fixtureSpeakersRecording, string(recordingwire.FileSpeakerTurns)),
		append(mustJSON(speakerTurns), '\n'), 0o600); err != nil {
		t.Fatalf("write speaker_turns.json: %v", err)
	}

	// 3. Complete meeting whose minutes are still pending.
	pendingSegs := makeSegs("A second made-up meeting", "Its minutes were never written")
	commit(fixturePendingRecording, recordingwire.Recording{
		ID:           recordingwire.ID(fixturePendingRecording),
		Kind:         recordingwire.RecordingMeeting,
		Title:        "Kept recording, minutes pending",
		Name:         "Kept recording, minutes pending",
		Revision:     1,
		StartedAt:    now.Add(-time.Hour),
		Duration:     20,
		Language:     "en-US",
		Device:       "phone",
		Complete:     true,
		Segments:     len(pendingSegs),
		Chars:        recordingwire.RecordChars(pendingSegs),
		MinutesState: recordingwire.MinutesPending,
		Updated:      now,
	}, pendingSegs)

	// 4. Hub-transcribed meeting in flight with 2 s of PCM audio held on disk.
	audioSegs := makeSegs("Audio is still held")
	commit(fixtureAudioRecording, recordingwire.Recording{
		ID:        recordingwire.ID(fixtureAudioRecording),
		Kind:      recordingwire.RecordingMeeting,
		Title:     "Kept recording, audio held",
		Name:      "Kept recording, audio held",
		Revision:  1,
		StartedAt: now.Add(-30 * time.Minute),
		Duration:  10,
		Language:  "en-US",
		Device:    "phone",
		Complete:  false,
		Segments:  len(audioSegs),
		Chars:     recordingwire.RecordChars(audioSegs),
		Updated:   now,
	}, audioSegs)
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
	detail, err := e.Get(kb.KindRecording, fixtureSpeakersRecording, 20000)
	if err != nil {
		t.Fatalf("Get speaker fixture: %v", err)
	}
	if detail.Speakers == nil || detail.Speakers.State != recordingwire.SpeakerStateReady || len(detail.Speakers.People) != 2 {
		t.Fatalf("speaker fixture detail.speakers = %+v", detail.Speakers)
	}
}
