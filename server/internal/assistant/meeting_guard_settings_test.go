package assistant

import (
	"context"
	"testing"
	"time"
)

// The reminders while a meeting records (#22603): on by default (20 minutes quiet, 180 minutes long), the auto-end off;
// 0 turns a reminder off, minutes out of bounds are refused whole, full credentials only; the recording module reads
// them as durations (Host.MeetingGuard).
func TestMeetingGuardSettings(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	get := func() map[string]any { return transcriptionSettingsRequest(t, s, "GET", "", "", 200) }
	check := func(out map[string]any, quiet, limit float64, autoEnd bool) {
		t.Helper()
		if out["meeting_quiet_minutes"] != quiet || out["meeting_limit_minutes"] != limit || out["meeting_quiet_auto_end"] != autoEnd {
			t.Fatalf("reminders: quiet %v, limit %v, auto-end %v", out["meeting_quiet_minutes"], out["meeting_limit_minutes"], out["meeting_quiet_auto_end"])
		}
	}
	check(get(), 20, 180, false)
	for _, body := range []string{`{"meeting_quiet_minutes":4}`, `{"meeting_quiet_minutes":241}`, `{"meeting_quiet_minutes":-1}`,
		`{"meeting_limit_minutes":29}`, `{"meeting_limit_minutes":721}`, `{"meeting_quiet_minutes":30,"meeting_limit_minutes":10}`} {
		if out := transcriptionSettingsRequest(t, s, "PUT", "", body, 400); out["code"] != codeBadMeetingGuard {
			t.Fatalf("%s: %v", body, out)
		}
	}
	check(get(), 20, 180, false) // refused whole: the quiet minutes of the last one too
	if out := transcriptionSettingsRequest(t, s, "PUT", "answer", `{"meeting_quiet_auto_end":true}`, 403); out["code"] != "forbidden" {
		t.Fatalf("answer-only: %v", out)
	}
	transcriptionSettingsRequest(t, s, "PUT", "", `{"meeting_quiet_minutes":30,"meeting_limit_minutes":0,"meeting_quiet_auto_end":true}`, 200)
	check(get(), 30, 0, true)
	transcriptionSettingsRequest(t, s, "PUT", "", `{"recording_days":30}`, 200) // another setting leaves them as they are
	check(get(), 30, 0, true)
	quiet, limit, autoEnd := recordingHost{s: s}.MeetingGuard(context.Background())
	if quiet != 30*time.Minute || limit != 0 || !autoEnd {
		t.Fatalf("the module reads quiet %v, limit %v, auto-end %v", quiet, limit, autoEnd)
	}
	transcriptionSettingsRequest(t, s, "PUT", "", `{"meeting_quiet_minutes":0,"meeting_quiet_auto_end":false}`, 200)
	check(get(), 0, 0, false)
}
