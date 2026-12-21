package summarywriter

import (
	"testing"

	recapalgo "github.com/nwverse/persona/server/extensions/recording/recapalgo"
)

func TestRecapRenderOptionsEmptyGapReasonFallsBackToGapUnknown(t *testing.T) {
	cases := []struct {
		lang       string
		wantEmpty  string
		wantPaused string
		wantGap    string
	}{
		{lang: "en", wantEmpty: "reason unknown", wantPaused: "paused", wantGap: "08:00–08:30 (reason unknown)"},
		{lang: "en-US", wantEmpty: "reason unknown", wantPaused: "paused", wantGap: "08:00–08:30 (reason unknown)"},
		{lang: "zh-CN", wantEmpty: "原因不明", wantPaused: "暂停", wantGap: "08:00–08:30（原因不明）"},
		{lang: "ja-JP", wantEmpty: "原因不明", wantPaused: "一時停止", wantGap: "08:00–08:30（原因不明）"},
	}
	for _, tc := range cases {
		t.Run(tc.lang, func(t *testing.T) {
			opts := recapRenderOptions(tc.lang, func(float64) string { return "08:00" })
			if got := opts.Labels.GapReason(""); got != tc.wantEmpty {
				t.Errorf("GapReason(\"\") = %q, want %q", got, tc.wantEmpty)
			}
			if got := opts.Labels.Gap("08:00", "08:30", opts.Labels.GapReason("")); got != tc.wantGap {
				t.Errorf("Gap with empty reason = %q, want %q", got, tc.wantGap)
			}
			if got := opts.Labels.GapReason(recapalgo.GapPaused); got != tc.wantPaused {
				t.Errorf("GapReason(paused) = %q, want %q", got, tc.wantPaused)
			}
			if got := opts.Labels.GapReason(recapalgo.GapReason("battery_drain")); got != "battery_drain" {
				t.Errorf("GapReason(custom) = %q, want %q", got, "battery_drain")
			}
		})
	}
}

func TestMinutesRenderOptionsDebateStatusMatchesLocale(t *testing.T) {
	cases := []struct {
		lang        string
		wantOpen    string
		wantSettled string
	}{
		{lang: "en", wantOpen: " (still disagreed)", wantSettled: " (settled)"},
		{lang: "en-GB", wantOpen: " (still disagreed)", wantSettled: " (settled)"},
		{lang: "zh-CN", wantOpen: "（仍有分歧）", wantSettled: "（已谈拢）"},
		{lang: "ja", wantOpen: "（未合意）", wantSettled: "（合意済み）"},
	}
	for _, tc := range cases {
		t.Run(tc.lang, func(t *testing.T) {
			opts := minutesRenderOptions(tc.lang, nil, nil, nil)
			if got := opts.Debate.Labels.StatusOpen; got != tc.wantOpen {
				t.Errorf("StatusOpen = %q, want %q", got, tc.wantOpen)
			}
			if got := opts.Debate.Labels.StatusSettled; got != tc.wantSettled {
				t.Errorf("StatusSettled = %q, want %q", got, tc.wantSettled)
			}
		})
	}
}
