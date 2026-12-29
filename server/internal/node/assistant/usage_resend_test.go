package assistant

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/transcript"
)

type fakeUsageTurnDeps struct {
	path        string
	checked     int64
	busy        bool
	stopIdleOK  bool
	mine        bool
	lastRetry   time.Time
	stoppedIdle int
	stoppedHard int
	waited      int
	sent        []string
	repaired    int
	repairErrs  int
	resendErrs  int
	resentLogs  int
}

func (f *fakeUsageTurnDeps) TranscriptPath() string       { return f.path }
func (f *fakeUsageTurnDeps) UsageChecked() int64          { return f.checked }
func (f *fakeUsageTurnDeps) SetUsageChecked(end int64)    { f.checked = end }
func (f *fakeUsageTurnDeps) LogRepairError(error)         { f.repairErrs++ }
func (f *fakeUsageTurnDeps) LogRepaired(int, int, string) { f.repaired++ }
func (f *fakeUsageTurnDeps) IsBusy() bool                 { return f.busy }
func (f *fakeUsageTurnDeps) TryStopIdleAndCleanup() bool  { f.stoppedIdle++; return f.stopIdleOK }
func (f *fakeUsageTurnDeps) WaitExited(time.Duration)     { f.waited++ }
func (f *fakeUsageTurnDeps) StopProcess()                 { f.stoppedHard++ }
func (f *fakeUsageTurnDeps) LogResendError(error)         { f.resendErrs++ }
func (f *fakeUsageTurnDeps) LogResent()                   { f.resentLogs++ }
func (f *fakeUsageTurnDeps) ClaimTooLongRetry(now time.Time) (bool, bool) {
	retry := f.mine && UsageRetryCooldownDue(f.lastRetry, now)
	if retry {
		f.lastRetry = now
	}
	return f.mine, retry
}
func (f *fakeUsageTurnDeps) SendRetry(_ context.Context, text string) error {
	f.sent = append(f.sent, text)
	return nil
}

func writeImpossibleUsageTranscript(t *testing.T, path string) {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"type": "assistant", "isSidechain": false, "uuid": "a1",
		"message": map[string]any{
			"id": "msg_a1", "role": "assistant", "model": "claude-opus-5-5",
			"content": []map[string]any{{"type": "text", "text": "done"}},
			"usage": map[string]any{
				"input_tokens": 1_700_000, "output_tokens": 25,
				"iterations": []map[string]any{{"input_tokens": 1_700_000}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUsageRetryCooldownDue(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	if !UsageRetryCooldownDue(time.Time{}, now) {
		t.Fatal("zero lastRetry must allow retry")
	}
	if UsageRetryCooldownDue(now.Add(-UsageRetryEvery), now) {
		t.Fatal("retry at exact UsageRetryEvery boundary must still be suppressed")
	}
	if !UsageRetryCooldownDue(now.Add(-UsageRetryEvery-time.Second), now) {
		t.Fatal("retry after UsageRetryEvery must be allowed")
	}
}

func TestCheckTurnUsageOrchestration(t *testing.T) {
	t.Run("tooLong repairs stops and retries once per cooldown", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s1.jsonl")
		writeImpossibleUsageTranscript(t, path)
		now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
		d := &fakeUsageTurnDeps{path: path, mine: true}
		CheckTurnUsageAt(d, true, func() time.Time { return now })
		if d.repaired != 1 || d.stoppedHard != 1 || d.waited != 1 || len(d.sent) != 1 || d.resentLogs != 1 {
			t.Fatalf("first tooLong state = %+v", d)
		}

		// Second impossible line within cooldown repairs and stops, but suppresses resend.
		writeImpossibleUsageTranscript(t, path)
		d.checked = 0
		now = now.Add(5 * time.Minute)
		CheckTurnUsageAt(d, true, func() time.Time { return now })
		if d.repaired != 2 || d.stoppedHard != 2 || len(d.sent) != 1 {
			t.Fatalf("second tooLong within cooldown state = %+v", d)
		}
	})

	t.Run("finished turn stops idle and skips resend", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s2.jsonl")
		writeImpossibleUsageTranscript(t, path)
		d := &fakeUsageTurnDeps{path: path, stopIdleOK: true}
		CheckTurnUsageAt(d, false, time.Now)
		if d.repaired != 1 || d.stoppedIdle != 1 || d.waited != 1 || len(d.sent) != 0 {
			t.Fatalf("finished turn state = %+v", d)
		}
	})

	t.Run("busy process on tooLong is repaired but never stopped or resent", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s3.jsonl")
		writeImpossibleUsageTranscript(t, path)
		d := &fakeUsageTurnDeps{path: path, busy: true, mine: true}
		CheckTurnUsageAt(d, true, time.Now)
		if d.repaired != 1 || d.stoppedHard != 0 || len(d.sent) != 0 {
			t.Fatalf("busy tooLong state = %+v", d)
		}
	})
}

// The message sent again shows no bubble in the apps: it is only a <persona-context> block.
func TestUsageRetryShowsNoBubble(t *testing.T) {
	line, _ := json.Marshal(map[string]any{"type": "user", "uuid": "u1",
		"message": map[string]any{"role": "user", "content": []map[string]any{{"type": "text", "text": prompts.RenderUsageRetry()}}}})
	var meta transcript.Meta
	if items := transcript.ParseLine(1, line, &meta); len(items) != 0 {
		t.Errorf("items %+v", items)
	}
}
