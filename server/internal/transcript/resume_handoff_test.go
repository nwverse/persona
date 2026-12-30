package transcript_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

func handoffPreview(text string) proto.Item {
	return transcript.LightItem(proto.Item{Role: "user", Kind: proto.KindText, Text: text})
}

func TestPossibleRepeatHandoffOnly(t *testing.T) {
	for _, lang := range []string{"zh-Hans", "en"} {
		t.Run(lang, func(t *testing.T) {
			body := strings.Repeat("x", 50000)
			summary := strings.Repeat("摘", 8000)
			full := segmentrotate.RenderBoundedHandoff(lang, "", "", summary, nil, "", false, body)
			clip := handoffPreview(full)
			if clip.FullSize == 0 || strings.TrimSpace(transcript.DisplayUserPrompt(clip)) != strings.TrimSpace(transcript.ClipNote(len(full))) {
				t.Fatal("expected only the clipping note after the handoff")
			}
			if !transcript.PossibleRepeatForTest(clip, body) {
				t.Fatal("a preview without visible user text cannot rule out a repeat")
			}
		})
	}
}

func TestRapidHandoffPreview(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		body := "A-visible-" + strings.Repeat("x", rapid.IntRange(25000, 50000).Draw(t, "body bytes"))
		full := body
		count := rapid.IntRange(0, 3).Draw(t, "handoffs")
		for range count {
			lang := rapid.SampledFrom([]string{"zh-Hans", "en"}).Draw(t, "language")
			n := rapid.OneOf(rapid.Just(24000), rapid.IntRange(1, 24576)).Draw(t, "summary bytes")
			full = segmentrotate.RenderBoundedHandoff(lang, "", "", strings.Repeat("s", n), nil, "", false, full)
		}
		clip := handoffPreview(full)
		if clip.FullSize == 0 {
			t.Fatal("expected a clipped prompt")
		}
		if !transcript.PossibleRepeatForTest(clip, body) || !transcript.PossibleRepeatForTest(clip, full) {
			t.Fatal("the same prompt must remain a possible repeat with or without handoffs")
		}
		if strings.Contains(clip.Text, "A-visible-") && transcript.PossibleRepeatForTest(clip, "B"+body[1:]) {
			t.Fatal("a visible difference must rule out a repeat")
		}
	})
}
