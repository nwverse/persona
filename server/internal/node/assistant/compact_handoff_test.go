package assistant

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

func TestFileHandoffSummaryOnlySkipsTranscript(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	summary := strings.Repeat("checkpoint ", 3000) + "done"
	chat := newDiscussionChat(t)
	path := chat.transcript(t, id, `{"type":"user","isCompactSummary":true,"message":{"content":"older"}}`+"\n"+
		`{"type":"user","isCompactSummary":true,"message":{"content":"`+summary+`"}}`+"\n"+
		`{"type":"user","sessionId":"`+id+`","message":{"role":"user","content":"Recent question"}}`)
	want := textfmt.ClipHandoffSummaryBytes(summary, textfmt.HandoffSummaryMaxBytes)
	full, err := FileHandoff(chat, id, path, false, false)
	if err != nil || full.Summary != want || len(full.Recent) != 1 || full.Recent[0].Text != "Recent question" {
		t.Fatalf("full handoff: summary bytes = %d, recent = %+v, err = %v", len(full.Summary), full.Recent, err)
	}
	chat.file = ""
	if _, err := FileHandoff(chat, id, path, false, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("full handoff should need a transcript, got %v", err)
	}
	got, err := FileHandoff(chat, id, path, false, true)
	if err != nil || got.Summary != want || len(got.Recent) != 0 {
		t.Fatalf("summary handoff: summary bytes = %d, recent = %+v, err = %v", len(got.Summary), got.Recent, err)
	}
	_, err = FileHandoff(chat, id, "", false, true)
	if refusal, ok := errors.AsType[*rpc.Error](err); !ok || refusal.Code != "gone" {
		t.Fatalf("missing transcript path should still be gone, got %v", err)
	}
}

type summaryCheckpoint struct {
	test *testing.T
}

func (summaryCheckpoint) CheckpointSummary() string { return "  Local checkpoint  " }
func (history summaryCheckpoint) CheckpointSeq() int {
	history.test.Fatal("summary read requested the checkpoint sequence")
	return 0
}
func (history summaryCheckpoint) CheckpointSeqLatest() bool {
	history.test.Fatal("summary read requested the latest sequence")
	return false
}

func TestRuntimeHandoffSummaryOnlySkipsCheckpointSequence(t *testing.T) {
	items := []proto.Item{{Seq: 1, Kind: proto.KindText, Role: "user", Text: "Recent question"}}
	got := RuntimeHandoff(items, summaryCheckpoint{test: t}, false, true)
	if got.Summary != "Local checkpoint" || len(got.Recent) != 0 {
		t.Fatalf("summary handoff = %+v", got)
	}
}
