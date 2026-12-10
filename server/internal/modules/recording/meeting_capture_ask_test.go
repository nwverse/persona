package recording

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// A meeting bot that hears a meeting only through its captions asks about a caption that called Persona through the
// capture port (meetingbot captions_ask.go): the room gets it as a heard question with the lines before it, the
// answer comes back on the ask, and asking again with the same id gives the stored question, not a second one.
func TestCaptureAskHeard(t *testing.T) {
	r := newRoomFixture(t)
	r.roomUp(meetingRec, "participant")
	r.do("POST", livePath(meetingRec), "", `{"from":0,"segments":[{"start":10,"end":14,"text":"Sam: Persona, who owns the test?"}]}`, http.StatusOK)
	r.f.mu.Lock()
	r.f.items = []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "heard", ClientMsgID: askMsgID(askOne, 1)},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Bo owns the test."},
	}
	r.f.mu.Unlock()
	asker, ok := recordingwire.Capture(capturePort{s: r.s.Recordings}).(interface {
		AskHeard(ctx context.Context, id, askID string, at float64) (recordingwire.LiveAsk, error)
	})
	if !ok {
		t.Fatal("the capture port does not answer heard questions")
	}
	a, err := asker.AskHeard(context.Background(), meetingRec, askOne, 14.5)
	if err != nil || a.State != askAnswered || a.QuestionSource != askHeard || a.Answer != "Bo owns the test." || len(a.Heard) != 1 {
		t.Fatalf("AskHeard = %+v, %v", a, err)
	}
	once := r.sentOnce()
	if text, _ := once[len(once)-1]["text"].(string); !strings.Contains(text, `"kind":"meeting"`) || !strings.Contains(text, "Persona, who owns the test?") {
		t.Fatalf("the room got %v", once[len(once)-1])
	}
	again, err := asker.AskHeard(context.Background(), meetingRec, askOne, 14.5)
	if err != nil || again.Answer != a.Answer || len(r.sentOnce()) != len(once) {
		t.Fatalf("asked again: %+v, %v; sent %d, want %d", again, err, len(r.sentOnce()), len(once))
	}
}
