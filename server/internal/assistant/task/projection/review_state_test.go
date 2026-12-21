package projection

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReviewStateOfSaysWhoReviewsAndWhatBlocksAcceptance(t *testing.T) {
	for _, tc := range []struct {
		name             string
		here, newRound   bool
		want, wantInNext string
	}{
		{name: "reviewable", here: true, want: `{"supervisor":"conv-a","here":true}`},
		{name: "elsewhere", want: `{"supervisor":"conv-a","here":false,"next":`, wantInNext: "conversation_send"},
		{name: "new round", here: true, newRound: true, want: `{"supervisor":"conv-a","here":true,"accepted_blocked_by":["new_round_pending"],"next":`, wantInNext: "judged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := ReviewStateOf("conv-a", tc.here, tc.newRound)
			raw, err := json.Marshal(st)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(raw); !strings.HasPrefix(got, tc.want) {
				t.Fatalf("ReviewStateOf = %s, want prefix %s", got, tc.want)
			}
			if tc.wantInNext != "" && !strings.Contains(st.Next, tc.wantInNext) {
				t.Fatalf("next %q lacks %q", st.Next, tc.wantInNext)
			}
		})
	}
}
