package supervisequeue

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestReportRateAllowRetryAndRelease(t *testing.T) {
	var rate ReportRate
	base := time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC)
	const limit = 10
	const window = 10 * time.Minute

	for i := range limit {
		ok, retry := rate.AllowRetry("box", "s1", base.Add(time.Duration(i)*10*time.Second), limit, window)
		if !ok || retry != 0 {
			t.Fatalf("call %d: ok=%v retry=%v, want true 0", i, ok, retry)
		}
	}

	// 11th call within the window is rate-limited with retry duration until the oldest entry expires.
	at := base.Add(2 * time.Minute)
	ok, retry := rate.AllowRetry("box", "s1", at, limit, window)
	if ok {
		t.Fatal("expected 11th call to be rate-limited")
	}
	wantRetry := 8 * time.Minute
	if retry != wantRetry || RetryAfterSeconds(retry) != 480 {
		t.Fatalf("retry = %v (%ds), want %v (480s)", retry, RetryAfterSeconds(retry), wantRetry)
	}

	// Releasing a rejected reservation frees exactly one slot.
	rate.Release("box", "s1", base.Add(90*time.Second))
	if ok, _ := rate.AllowRetry("box", "s1", at, limit, window); !ok {
		t.Fatal("expected slot to be reusable after Release")
	}
	if ok, _ := rate.AllowRetry("box", "s1", at, limit, window); ok {
		t.Fatal("expected limit to hold again after refilling released slot")
	}

	// Once the oldest timestamp ages out of the window, a new report is allowed.
	if ok, retry := rate.AllowRetry("box", "s1", base.Add(window), limit, window); !ok || retry != 0 {
		t.Fatalf("after window expiry: ok=%v retry=%v, want true 0", ok, retry)
	}
}

func TestFormatReportArgsError(t *testing.T) {
	type waitTarget struct {
		Kind string `json:"kind"`
		Ref  string `json:"ref"`
	}
	type waitState struct {
		WaitingOn string     `json:"waiting_on"`
		Target    waitTarget `json:"wait_target"`
		Reason    string     `json:"reason"`
	}
	type payload struct {
		Kind     string     `json:"kind"`
		Text     string     `json:"text"`
		Evidence []string   `json:"evidence"`
		Step     int        `json:"step"`
		Urgent   *bool      `json:"urgent"`
		Wait     *waitState `json:"wait_state"`
	}

	cases := []struct {
		name      string
		raw       string
		wantParts []string
		forbid    []string
	}{
		{
			name:      "evidence string",
			raw:       `{"kind":"done","text":"ok","evidence":"tests passed"}`,
			wantParts: []string{`field "evidence"`, "JSON array of strings", "example:"},
			forbid:    []string{"[]string"},
		},
		{
			name:      "wait_target string",
			raw:       `{"kind":"done","text":"waiting","wait_state":{"waiting_on":"external","wait_target":"PR #1","reason":"CI"}}`,
			wantParts: []string{`field "wait_state.wait_target"`, `{"ref":"..."`, "example:"},
			forbid:    []string{"waitTarget"},
		},
		{
			name:      "wait_state string",
			raw:       `{"kind":"done","text":"waiting","wait_state":"waiting on CI"}`,
			wantParts: []string{`field "wait_state"`, `"waiting_on":"user|external|dependency|date"`, `"wait_target":{"ref":"..."}`},
			forbid:    []string{"waitState"},
		},
		{
			name:      "kind number",
			raw:       `{"kind":123,"text":"ok"}`,
			wantParts: []string{`field "kind"`, "progress, question, blocked or done", "example:"},
		},
		{
			name:      "syntax error",
			raw:       `{"kind":"done",`,
			wantParts: []string{"invalid JSON", `--json-file`, `"kind":"progress"`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var p payload
			err := json.Unmarshal([]byte(tc.raw), &p)
			if err == nil {
				t.Fatalf("expected unmarshal error for %s", tc.raw)
			}
			got := FormatReportArgsError(err).Error()
			for _, want := range tc.wantParts {
				if !strings.Contains(got, want) {
					t.Errorf("error %q missing %q", got, want)
				}
			}
			for _, bad := range tc.forbid {
				if strings.Contains(got, bad) {
					t.Errorf("error %q leaked Go type %q", got, bad)
				}
			}
		})
	}
}

func TestDigestWait(t *testing.T) {
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	gather := 10 * time.Second
	for _, tc := range []struct {
		name                     string
		at, cooldown, batchUntil time.Time
		immediate                bool
		want                     time.Duration
	}{
		{"first", now, time.Time{}, time.Time{}, false, gather},
		{"already gathered", now.Add(-time.Minute), time.Time{}, time.Time{}, false, 0},
		{"routine notice", now, now.Add(9 * time.Minute), time.Time{}, false, 9 * time.Minute},
		{"recipient cooldown", now, now.Add(9 * time.Minute), now.Add(10 * time.Minute), false, 10 * time.Minute},
		{"review and blocked report", now, now.Add(9 * time.Minute), now.Add(10 * time.Minute), true, gather},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var due DigestDue
			if _, ok := due.Wait(now); ok {
				t.Fatal("empty digest is due")
			}
			due.Add(tc.at.Add(gather), time.Time{}, tc.cooldown, tc.batchUntil, tc.immediate)
			if wait, ok := due.Wait(now); !ok || wait != tc.want {
				t.Fatalf("wait=%v, ok=%v, want %v", wait, ok, tc.want)
			}
		})
	}
}
