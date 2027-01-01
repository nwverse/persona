package taskapp

import (
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestReportedWaitClockIsConservative(t *testing.T) {
	loc := time.FixedZone("local", 8*3600)
	now := time.Date(2026, 12, 1, 21, 0, 0, 0, loc)
	for _, tc := range []struct {
		text string
		ok   bool
	}{
		{"需主对话在 21:50 后读回完整 1 小时窗口", true}, // i18n-ignore: reproduces Agent input.
		{"Wait until 21:50 for the supervisor to verify", true}, {"Waiting for a reply", false},
		{"Wait until 20:50", false}, {"Wait between 21:10 and 21:50", false}, {"Wait 21:10,21:50", false}, {"Build finished at 21:50", false}, {"Wait 1 hour", false},
		{"Wait until 21:50:30", false}, {"Wait until 2026-12-02 21:50", false},
	} {
		at, ok := ReportedWaitDeadline(tc.text, now, loc)
		if ok != tc.ok || ok && at.In(loc).Format("15:04") != "21:50" {
			t.Errorf("%q: %v %v", tc.text, at, ok)
		}
	}
}

func TestReportedWaitDeadlineFractionalSecondsAndMalformedDates(t *testing.T) {
	now := time.Date(2026, 12, 1, 21, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		text string
		want time.Time
		ok   bool
	}{
		{
			name: "zero milliseconds UTC",
			text: "Wait until 2026-12-02T18:21:30.000Z for the observation window",
			want: time.Date(2026, 12, 2, 18, 21, 30, 0, time.UTC),
			ok:   true,
		},
		{
			name: "non-zero milliseconds UTC",
			text: "Wait until 2026-12-02T18:21:30.123Z for the observation window",
			want: time.Date(2026, 12, 2, 18, 21, 30, 123_000_000, time.UTC),
			ok:   true,
		},
		{
			name: "nanoseconds with positive offset",
			text: "Wait until 2026-12-02T18:21:30.123456789+08:00 for the observation window",
			want: time.Date(2026, 12, 2, 10, 21, 30, 123_456_789, time.UTC),
			ok:   true,
		},
		{
			name: "fractional seconds with negative offset",
			text: "Wait until 2026-12-02T18:21:30.5-05:00 for check",
			want: time.Date(2026, 12, 2, 23, 21, 30, 500_000_000, time.UTC),
			ok:   true,
		},
		{
			name: "trailing sentence period",
			text: "Wait until 2026-12-02T18:21:30.000Z.",
			want: time.Date(2026, 12, 2, 18, 21, 30, 0, time.UTC),
			ok:   true,
		},
		{
			name: "CJK surrounding text",
			text: "等到 2026-12-02T18:21:30.000Z 后检查", // i18n-ignore: reproduces Agent input.
			want: time.Date(2026, 12, 2, 18, 21, 30, 0, time.UTC),
			ok:   true,
		},
		{
			name: "date only without clock",
			text: "Wait until 2026-12-02",
			want: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
			ok:   true,
		},
		{
			name: "standalone bare clock still accepted",
			text: "Wait until 21:30.",
			want: time.Date(2026, 12, 1, 21, 30, 0, 0, time.UTC),
			ok:   true,
		},
		{
			name: "bare clock after non-digit label colon",
			text: "Wait until:21:30",
			want: time.Date(2026, 12, 1, 21, 30, 0, 0, time.UTC),
			ok:   true,
		},
		{
			name: "more than nine fractional digits parsed per RFC3339",
			text: "Wait until 2026-12-02T18:21:30.1234567890Z",
			want: time.Date(2026, 12, 2, 18, 21, 30, 123_456_789, time.UTC),
			ok:   true,
		},
		{name: "invalid month and day", text: "Wait until 2026-13-45T18:21:30.000Z"},
		{name: "invalid calendar day", text: "Wait until 2026-02-30T18:21:30.000Z"},
		{name: "invalid hour", text: "Wait until 2026-12-02T25:21:30.000Z"},
		{name: "missing timezone", text: "Wait until 2026-12-02T18:21:30"},
		{name: "fractional seconds missing timezone", text: "Wait until 2026-12-02T18:21:30.000"},
		{name: "compact offset without colon", text: "Wait until 2026-12-02T18:21:30+0800"},
		{name: "dot without fractional digits", text: "Wait until 2026-12-02T18:21:30.Z"},
		{name: "non-digit fractional characters", text: "Wait until 2026-12-02T18:21:30.123abcZ"},
		{name: "trailing identifier after Z", text: "Wait until 2026-12-02T18:21:30.000Zfoo"},
		{name: "double timezone", text: "Wait until 2026-12-02T18:21:30.000Z+08:00"},
		{name: "double timezone whole second", text: "Wait until 2026-12-02T18:21:30Z+08:00"},
		{name: "lowercase t and z", text: "Wait until 2026-12-02t18:21:30.000z"},
		{name: "comma fractional separator", text: "Wait until 2026-12-02T18:21:30,000Z"},
		{name: "single-digit hour", text: "Wait until 2026-12-02T9:21:30Z"},
		{name: "leading colon at start of string", text: ":21:30 wait"},
		{name: "colon-preceded minutes seconds", text: "Wait until 25:21:30"},
		{name: "bare clock with seconds and millis", text: "Wait until 18:21:30.000"},
		{name: "multiple RFC3339 timestamps", text: "Wait until 2026-12-02T18:21:30.000Z or 2026-12-03T18:21:30.000Z"},
		{name: "date plus separate bare clock", text: "Wait until 2026-12-02 21:30"},
		{name: "multiple bare clocks", text: "Wait between 21:10 and 21:30"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at, ok := ReportedWaitDeadline(tc.text, now, time.UTC)
			if ok != tc.ok {
				t.Fatalf("ReportedWaitDeadline(%q) = (%v, %v), want ok=%v (want=%v)", tc.text, at, ok, tc.ok, tc.want)
			}
			if tc.ok && !at.Equal(tc.want) {
				t.Fatalf("ReportedWaitDeadline(%q) = %v, want %v", tc.text, at.UTC(), tc.want.UTC())
			}
		})
	}
}

func TestReportedWaitIntentRejectsEmptyAndKeywordSubstrings(t *testing.T) {
	for _, text := range []string{"", "a", "it", "ai", "un", "er", "对话", "主对话", "で"} { // i18n-ignore: multilingual test inputs
		if ReportedWaitIntent(text) {
			t.Errorf("ReportedWaitIntent(%q) = true, want false", text)
		}
	}
	for _, text := range []string{"Wait for CI", "recheck after 10:00", "until tomorrow", "需主对话处理", "等通知"} { // i18n-ignore: multilingual test inputs
		if !ReportedWaitIntent(text) {
			t.Errorf("ReportedWaitIntent(%q) = false, want true", text)
		}
	}
}

func TestRapidReportedWaitIntentMatchesOnlyFullKeywords(t *testing.T) {
	keywords := []string{"wait", "until", "after", "等", "待", "需主对话", "まで", "以降"} // i18n-ignore: wait keywords
	substrings := []string{"", "w", "ai", "it", "un", "til", "af", "er", "主", "对话", "主对话", "ま", "で", "以", "降", "done"}

	rapid.Check(t, func(rt *rapid.T) {
		var sample string
		if rapid.Bool().Draw(rt, "pick_substring") {
			sample = rapid.SampledFrom(substrings).Draw(rt, "sub")
		} else {
			sample = rapid.String().Draw(rt, "arbitrary")
		}
		lower := strings.ToLower(sample)
		want := false
		for _, kw := range keywords {
			if strings.Contains(lower, kw) {
				want = true
				break
			}
		}
		if got := ReportedWaitIntent(sample); got != want {
			rt.Fatalf("ReportedWaitIntent(%q) = %v, want %v", sample, got, want)
		}
	})
}
