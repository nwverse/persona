package tuisubmit

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakeDriver scripts observations and records side effects.
type fakeDriver struct {
	mu sync.Mutex

	pastes int
	enters int

	// obsByEnter gives the state observed during the confirmation window after
	// each Enter (index 0 = after the first Enter). Reads inside one window
	// repeat that state; the last entry repeats for later Enters.
	obsByEnter []obs

	pasteErr   error
	enterErr   error
	observeErr error
}

func (f *fakeDriver) Paste(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pastes++
	return f.pasteErr
}

func (f *fakeDriver) Enter(context.Context) error {
	f.mu.Lock()
	n := f.enters + 1
	f.enters = n
	f.mu.Unlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.enterErr
}

func (f *fakeDriver) Observe(context.Context) (obs, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.observeErr != nil {
		return obs{}, f.observeErr
	}
	// Before the first Enter the paste-wait reads the freshly pasted box.
	if f.enters == 0 {
		return obs{box: BoxMine, transcriptKnown: true}, nil
	}
	if len(f.obsByEnter) == 0 {
		return obs{box: BoxEmpty, transcriptKnown: true}, nil
	}
	i := f.enters - 1
	if i >= len(f.obsByEnter) {
		i = len(f.obsByEnter) - 1
	}
	return f.obsByEnter[i], nil
}

func (f *fakeDriver) Sleep(context.Context, time.Duration) error { return nil }

func (f *fakeDriver) counts() (paste, enter int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pastes, f.enters
}

func fastConfig() config {
	c := defaultConfig()
	c.pasteWait = time.Millisecond
	c.settle = time.Millisecond
	c.poll = time.Millisecond
	c.window = 2 * time.Millisecond
	return c
}

// The first Enter is lost: the box stays Mine and the transcript lacks the
// prompt once, then a follow-up Enter clears both. It must recover.
func TestRunRetriesEnterAndSucceedsWithoutRepaste(t *testing.T) {
	d := &fakeDriver{obsByEnter: []obs{
		{box: BoxMine, transcriptKnown: true},
		{box: BoxEmpty, transcript: true, transcriptKnown: true},
	}}
	var alerted Reason
	alertCalls := 0
	res := run(context.Background(), d, fastConfig(), func(r Reason, _ int) {
		alerted, alertCalls = r, alertCalls+1
	})
	if !res.delivered || res.reason != ReasonNone {
		t.Fatalf("result %+v, want delivered", res)
	}
	if p, e := d.counts(); p != 1 {
		t.Fatalf("paste calls = %d, want exactly 1 (no duplicate paste)", p)
	} else if e != 2 {
		t.Fatalf("enter calls = %d, want first + one follow-up", e)
	}
	if alertCalls != 0 {
		t.Fatalf("alert called %d times on success", alertCalls)
	}
	_ = alerted
}

// The message stays in the box through the first Enter and all three
// Enter-only follow-ups: exactly one paste, four Enters total, one alert, stop.
func TestRunThreeFollowupsThenAlertAndStop(t *testing.T) {
	d := &fakeDriver{obsByEnter: []obs{{box: BoxMine, transcriptKnown: true}}}
	var alerts []Reason
	res := run(context.Background(), d, fastConfig(), func(r Reason, _ int) {
		alerts = append(alerts, r)
	})
	if res.delivered {
		t.Fatal("stuck message must not be reported delivered")
	}
	if res.reason != ReasonStuck {
		t.Fatalf("reason = %v, want Stuck", res.reason)
	}
	if p, e := d.counts(); p != 1 {
		t.Fatalf("paste calls = %d, want 1", p)
	} else if e != 1+3 {
		t.Fatalf("enter calls = %d, want first plus 3 follow-ups (4)", e)
	}
	if len(alerts) != 1 || alerts[0] != ReasonStuck {
		t.Fatalf("alerts = %v, want exactly one Stuck alert", alerts)
	}
}

// A dropped first Enter is recovered by the automatic follow-up.
func TestRunLostFirstEnterIsAutoRecovered(t *testing.T) {
	d := &fakeDriver{obsByEnter: []obs{
		{box: BoxMine, transcriptKnown: true},
		{box: BoxEmpty, transcript: true, transcriptKnown: true},
	}}
	res := run(context.Background(), d, fastConfig(), nil)
	if !res.delivered {
		t.Fatalf("lost Enter was not recovered: %+v", res)
	}
	if _, e := d.counts(); e != 2 {
		t.Fatalf("enters = %d, want 2", e)
	}
}

// An unreadable box must never trigger another Enter.
func TestRunUnknownBoxFailsWithoutExtraEnter(t *testing.T) {
	d := &fakeDriver{obsByEnter: []obs{{box: BoxUnknown, transcriptKnown: true}}}
	res := run(context.Background(), d, fastConfig(), nil)
	if res.delivered || res.reason != ReasonUnreadable {
		t.Fatalf("got %+v, want Unreadable", res)
	}
	if _, e := d.counts(); e != 1 {
		t.Fatalf("enter calls = %d, want only the first Enter", e)
	}
}

// The box emptied but the transcript never took the prompt: a mismatch.
func TestRunEmptyBoxWithoutTranscriptIsMismatch(t *testing.T) {
	d := &fakeDriver{obsByEnter: []obs{{box: BoxEmpty, transcriptKnown: true}}}
	res := run(context.Background(), d, fastConfig(), nil)
	if res.delivered || res.reason != ReasonMismatch {
		t.Fatalf("got %+v, want Mismatch", res)
	}
	if _, e := d.counts(); e != 1 {
		t.Fatalf("enter calls = %d, want 1", e)
	}
}

// No transcript is watchable (slash command): a deterministically empty box
// is sufficient evidence.
func TestRunNoTranscriptAcceptsEmptyBox(t *testing.T) {
	d := &fakeDriver{obsByEnter: []obs{{box: BoxEmpty, transcriptKnown: false}}}
	res := run(context.Background(), d, fastConfig(), nil)
	if !res.delivered {
		t.Fatalf("empty box without transcript should succeed: %+v", res)
	}
}

// The transcript taking the prompt is immediate success even if the box read
// is still stale.
func TestRunTranscriptHitWins(t *testing.T) {
	d := &fakeDriver{obsByEnter: []obs{{box: BoxMine, transcript: true, transcriptKnown: true}}}
	res := run(context.Background(), d, fastConfig(), nil)
	if !res.delivered {
		t.Fatalf("transcript hit must win: %+v", res)
	}
	if _, e := d.counts(); e != 1 {
		t.Fatalf("enter calls = %d, want 1", e)
	}
}

// A paste failure reports Paste and sends no Enter.
func TestRunPasteFailure(t *testing.T) {
	d := &fakeDriver{pasteErr: errors.New("tmux load-buffer failed")}
	res := run(context.Background(), d, fastConfig(), nil)
	if res.delivered || res.reason != ReasonPaste {
		t.Fatalf("got %+v, want Paste", res)
	}
	if _, e := d.counts(); e != 0 {
		t.Fatalf("enter calls = %d, want 0", e)
	}
}

// An Enter IO error stops immediately.
func TestRunEnterIOError(t *testing.T) {
	d := &fakeDriver{enterErr: errors.New("server gone")}
	res := run(context.Background(), d, fastConfig(), nil)
	if res.delivered || res.reason != ReasonIO {
		t.Fatalf("got %+v, want IO", res)
	}
}

// Legacy mode keeps the old semantics: an unreadable box counts as cleared.
func TestRunLegacyUnknownBoxCountsAsCleared(t *testing.T) {
	cfg := fastConfig()
	cfg.strict = false
	d := &fakeDriver{obsByEnter: []obs{{box: BoxUnknown}}}
	res := run(context.Background(), d, cfg, nil)
	if !res.delivered {
		t.Fatalf("legacy mode should treat unknown box as cleared: %+v", res)
	}
}

func TestReasonErrorStable(t *testing.T) {
	if ReasonError(ReasonStuck) == nil || ReasonError(ReasonNone) != nil {
		t.Fatal("reason error mapping wrong")
	}
}
