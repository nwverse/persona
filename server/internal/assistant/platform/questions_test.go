package platform

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	listed  = assistantwire.DeviceLaunchersList
	offered = assistantwire.DeviceLaunchersModels
	folder  = "worktree.status"
)

// computers answer each question after a while, or never.
type computers struct {
	after map[string]time.Duration // by machine; negative: never
	fail  map[string]error
	asked atomic.Int64
}

func (c *computers) ask(ctx context.Context, machine, method string, params, out any) error {
	c.asked.Add(1)
	wait := c.after[machine]
	if wait < 0 {
		<-ctx.Done()
		return ctx.Err()
	}
	select {
	case <-time.After(wait):
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := c.fail[machine]; err != nil {
		return err
	}
	raw, _ := json.Marshal(machine + " " + method)
	return json.Unmarshal(raw, out)
}

func (c *computers) question(ctx context.Context, machine, method string) (string, error) {
	var got string
	asked, err := Ask(ctx, machine, method, map[string]any{"a": 1}, &got, c.ask)
	if !asked {
		return "", errors.New("not asked in a check")
	}
	return got, err
}

func TestAskOutsideACheckAsksNothing(t *testing.T) {
	var c computers
	if asked, err := Ask(t.Context(), "box", listed, nil, nil, c.ask); asked || err != nil || c.asked.Load() != 0 {
		t.Fatalf("asked %t, %v", asked, err)
	}
}

// One question goes out once, whoever needs it, and its answer serves the card's next check, but not for ever.
func TestAQuestionIsAskedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &computers{after: map[string]time.Duration{"box": 4 * time.Second}}
		var q Questions
		ctx := WithQuestions(t.Context(), &q, 10*time.Second, time.Second)
		start := time.Now()
		first := make(chan string, 1)
		go func() { got, _ := c.question(ctx, "box", listed); first <- got }()
		time.Sleep(time.Second)
		if got, err := c.question(ctx, "box", listed); got != "box "+listed || err != nil || <-first != got || time.Since(start) != 4*time.Second || c.asked.Load() != 1 {
			t.Fatalf("%q, %v after %s, asked %d times", got, err, time.Since(start), c.asked.Load())
		}
		if len(q.Unanswered()) != 0 {
			t.Errorf("unanswered: %v", q.Unanswered())
		}
		time.Sleep(answerKept - time.Second)
		next := WithQuestions(t.Context(), &q, 10*time.Second, time.Second)
		if got, err := c.question(next, "box", listed); got != "box "+listed || err != nil || c.asked.Load() != 1 {
			t.Fatalf("kept: %q, %v, asked %d times", got, err, c.asked.Load())
		}
		time.Sleep(time.Second)
		if _, err := c.question(WithQuestions(t.Context(), &q, 10*time.Second, 0), "box", listed); err != nil || c.asked.Load() != 2 {
			t.Fatalf("after a minute: %v, asked %d times", err, c.asked.Load())
		}
	})
}

// A computer that does not answer takes the check's time and no more, whatever is asked, and is named. What it answers
// after that is there for the next check.
func TestTheCheckEndsInItsTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &computers{after: map[string]time.Duration{"slow": 12 * time.Second, "dead": -1, "box": 0}}
		var q Questions
		ctx := WithQuestions(t.Context(), &q, 10*time.Second, time.Second)
		start := time.Now()
		for _, machine := range []string{"slow", "dead", "slow", "box"} {
			for _, method := range []string{listed, folder} {
				if _, err := c.question(ctx, machine, method); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("%s %s: %v", machine, method, err)
				}
			}
		}
		if time.Since(start) != 10*time.Second || c.asked.Load() != 1 {
			t.Errorf("took %s, asked %d questions", time.Since(start), c.asked.Load())
		}
		if got := q.Unanswered(); !slices.Equal(got, []string{"slow"}) {
			t.Errorf("unanswered: %v", got)
		}
		if ctx.Err() != nil {
			t.Error("the check itself ended too: what it reads from the database would fail")
		}
		time.Sleep(3 * time.Second)
		if got, err := c.question(WithQuestions(t.Context(), &q, 10*time.Second, time.Second), "slow", listed); got != "slow "+listed || err != nil || c.asked.Load() != 1 {
			t.Errorf("the late answer: %q, %v, asked %d questions", got, err, c.asked.Load())
		}
	})
}

// What the check can do without takes a little time once, however much of it is asked, and nobody is named for it.
func TestExtraQuestionsShareALittleTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &computers{after: map[string]time.Duration{"slow": 4 * time.Second, "box": time.Second}}
		var q Questions
		ctx := WithQuestions(t.Context(), &q, 10*time.Second, 2*time.Second)
		start := time.Now()
		extra := func(machine, method string) error {
			ctx, cancel := Extra(ctx, 3*time.Second)
			defer cancel()
			_, err := c.question(ctx, machine, method)
			return err
		}
		if err := extra("box", offered); err != nil {
			t.Error(err)
		}
		if a, b := extra("slow", offered), extra("slow", "usage"); !errors.Is(a, context.DeadlineExceeded) || !errors.Is(b, context.DeadlineExceeded) {
			t.Errorf("%v, %v", a, b)
		}
		if time.Since(start) != 2*time.Second || len(q.Unanswered()) != 0 {
			t.Errorf("took %s, unanswered %v", time.Since(start), q.Unanswered())
		}
		// Something the check needs is waited for all the same, also when it asks what was extra before.
		if _, err := c.question(ctx, "slow", offered); err != nil || time.Since(start) != 5*time.Second {
			t.Errorf("%v after %s", err, time.Since(start))
		}
	})
	ctx, cancel := Extra(t.Context(), time.Hour) // outside a check only its own limit counts
	defer cancel()
	if at, ok := ctx.Deadline(); !ok || time.Until(at) < 59*time.Minute || InCheck(ctx) {
		t.Errorf("%v", at)
	}
}

// A check that nobody waits for sends nothing more. A failure is the answer to those who waited, not to the next one.
func TestACancelledCheckAsksNothingMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &computers{after: map[string]time.Duration{"box": time.Second}, fail: map[string]error{"box": errors.New("refused")}}
		var q Questions
		base, cancel := context.WithCancel(t.Context())
		ctx := WithQuestions(base, &q, 10*time.Second, time.Second)
		if _, err := c.question(ctx, "box", listed); err == nil || err.Error() != "refused" {
			t.Errorf("%v", err)
		}
		if _, err := c.question(ctx, "box", listed); err == nil || c.asked.Load() != 2 {
			t.Errorf("asked %d times after a failure", c.asked.Load())
		}
		cancel()
		if _, err := c.question(ctx, "box", folder); !errors.Is(err, context.Canceled) || c.asked.Load() != 2 {
			t.Errorf("%v, asked %d times", err, c.asked.Load())
		}
	})
}

// A read that others may join keeps its own limits: only the check's own waiting is short.
func TestUnhurriedHasNoClock(t *testing.T) {
	var q Questions
	ctx := WithQuestions(t.Context(), &q, 0, 0)
	in, cancel := InTime(ctx)
	defer cancel()
	if in.Err() == nil || !InCheck(ctx) {
		t.Error("the check's time is not up")
	}
	calm := Unhurried(ctx)
	if in, cancel := InTime(calm); in.Err() != nil || InCheck(calm) {
		t.Error("it still has the check's clock")
	} else {
		cancel()
	}
	c := &computers{after: map[string]time.Duration{"box": 0}}
	if got, err := c.question(calm, "box", listed); got != "box "+listed || err != nil {
		t.Errorf("it no longer shares the card's questions: %q, %v", got, err)
	}
}

// Only how a computer is set up is kept. What an agent does now is asked each time, within the check's time all the same.
func TestWhatChangesIsAskedEachTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &computers{after: map[string]time.Duration{"box": time.Second, "dead": -1}}
		var q Questions
		ctx := WithQuestions(t.Context(), &q, 10*time.Second, time.Second)
		start := time.Now()
		for range 2 {
			if _, err := c.question(ctx, "box", assistantwire.DeviceSessionGet); err != nil {
				t.Error(err)
			}
		}
		if c.asked.Load() != 2 || time.Since(start) != 2*time.Second {
			t.Errorf("asked %d times in %s", c.asked.Load(), time.Since(start))
		}
		if _, err := c.question(ctx, "dead", assistantwire.DeviceSessionGet); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 10*time.Second || !slices.Equal(q.Unanswered(), []string{"dead"}) {
			t.Errorf("%v after %s, unanswered %v", err, time.Since(start), q.Unanswered())
		}
		time.Sleep(questionLimit) // nobody waits for it, and it ends
		if left := q.Unanswered(); len(left) != 0 {
			t.Errorf("still waiting for %v", left)
		}
	})
}
