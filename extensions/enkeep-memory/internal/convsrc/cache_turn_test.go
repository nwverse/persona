package convsrc

import (
	"encoding/json"
	"testing"
	"time"
)

func TestCachedTurnPreservesOriginAndSenderKind(t *testing.T) {
	want := []Turn{{
		At:         time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC),
		User:       true,
		Text:       "Synthetic message",
		Origin:     "human_direct",
		SenderKind: "human",
	}}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got []Turn
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Origin != want[0].Origin || got[0].SenderKind != want[0].SenderKind || got[0].Text != want[0].Text {
		t.Fatalf("turn provenance changed through JSON: %+v", got)
	}
}
