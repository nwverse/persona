package platform

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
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

// Outside a check nothing is bounded, and in one only the questions to the task's computer about how it is set up: a
// question to the hub or a real request to a model keeps its own limit, also when the check's time is over.
func TestAskLeavesOtherQuestionsAlone(t *testing.T) {
	var c computers
	var q Questions
	check := WithQuestions(t.Context(), &q, 0, 0)
	for _, tc := range []struct {
		ctx    context.Context
		method string
	}{{t.Context(), listed}, {check, "devices.list"}, {check, assistantwire.DeviceSessionGet}, {check, assistantwire.DeviceLaunchersCheck}, {check, "hub.info"}} {
		if asked, err := Ask(tc.ctx, "box", tc.method, nil, nil, c.ask); asked || err != nil || c.asked.Load() != 0 {
			t.Errorf("%s: asked %t, %v", tc.method, asked, err)
		}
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
		synctest.Sleep(time.Second)
		if got, err := c.question(ctx, "box", listed); got != "box "+listed || err != nil || <-first != got || time.Since(start) != 4*time.Second || c.asked.Load() != 1 {
			t.Fatalf("%q, %v after %s, asked %d times", got, err, time.Since(start), c.asked.Load())
		}
		if len(Unanswered(ctx)) != 0 {
			t.Errorf("unanswered: %v", Unanswered(ctx))
		}
		synctest.Sleep(answerKept - time.Second)
		next := WithQuestions(t.Context(), &q, 10*time.Second, time.Second)
		if got, err := c.question(next, "box", listed); got != "box "+listed || err != nil || c.asked.Load() != 1 {
			t.Fatalf("kept: %q, %v, asked %d times", got, err, c.asked.Load())
		}
		synctest.Sleep(time.Second)
		if _, err := c.question(WithQuestions(t.Context(), &q, 10*time.Second, 0), "box", listed); err != nil || c.asked.Load() != 2 {
			t.Fatalf("after a minute: %v, asked %d times", err, c.asked.Load())
		}
	})
}

// Some answers serve one check only: whoever asks again in it, or in what follows it in the same request, has the one that came,
// also when no time is left. The next check asks again.
func TestAnAnswerServesOneCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const accounts = assistantwire.AgyProfilesListRPC
		var c computers
		var q Questions
		check := WithQuestions(t.Context(), &q, 10*time.Second, time.Second)
		ask := func(ctx context.Context, asked int64) {
			t.Helper()
			ctx, cancel := Extra(ctx, time.Minute)
			defer cancel()
			if got, err := c.question(ctx, "box", accounts); err != nil || got != "box "+accounts || int64(c.asked.Load()) != asked {
				t.Errorf("%q, %v, asked %d times, want %d", got, err, c.asked.Load(), asked)
			}
		}
		ask(check, 1)
		synctest.Sleep(time.Second)
		ask(check, 1)
		Owe(check)
		ask(NextStep(check, time.Second, time.Second), 1)
		ask(WithQuestions(t.Context(), &q, 10*time.Second, time.Second), 2)
	})
}

// A computer that does not answer takes the check's time, whatever is asked, and is named. After that every other
// computer still gets a moment, so one that is well does not look silent. What comes later is there for the next check.
func TestTheCheckEndsInItsTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &computers{after: map[string]time.Duration{"slow": 12 * time.Second, "dead": -1, "box": 0}}
		var q Questions
		ctx := WithQuestions(t.Context(), &q, 10*time.Second, time.Second)
		start := time.Now()
		for _, machine := range []string{"slow", "dead", "slow", "box"} {
			for _, method := range []string{listed, folder} {
				if _, err := c.question(ctx, machine, method); (err == nil) != (machine == "box") || err != nil && !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("%s %s: %v", machine, method, err)
				}
			}
		}
		if time.Since(start) != 10*time.Second+2*lastMoment || c.asked.Load() != 5 { // each silent one gets one last moment
			t.Errorf("took %s, asked %d questions", time.Since(start), c.asked.Load())
		}
		if got := Unanswered(ctx); !slices.Equal(got, []string{"dead", "slow"}) {
			t.Errorf("unanswered: %v", got)
		}
		if ctx.Err() != nil {
			t.Error("the check itself ended too: what it reads from the database would fail")
		}
		synctest.Sleep(3 * time.Second)
		if got, err := c.question(WithQuestions(t.Context(), &q, 10*time.Second, time.Second), "slow", listed); got != "slow "+listed || err != nil || c.asked.Load() != 5 {
			t.Errorf("the late answer: %q, %v, asked %d questions", got, err, c.asked.Load())
		}
		synctest.Sleep(questionLimit) // nobody waits for the dead one, and it ends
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
		if a, b := extra("slow", offered), extra("slow", assistantwire.DeviceClaudeSettings); !errors.Is(a, context.DeadlineExceeded) || !errors.Is(b, context.DeadlineExceeded) {
			t.Errorf("%v, %v", a, b)
		}
		if time.Since(start) != 2*time.Second || len(Unanswered(ctx)) != 0 {
			t.Errorf("took %s, unanswered %v", time.Since(start), Unanswered(ctx))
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
	in, cancel := InTime(ctx, "box")
	defer cancel()
	if at, ok := in.Deadline(); !ok || time.Until(at) > lastMoment || !InCheck(ctx) {
		t.Error("the check's time is not up")
	}
	calm := Unhurried(ctx)
	if in, cancel := InTime(calm, "box"); in != calm || InCheck(calm) {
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
			if _, err := c.question(ctx, "box", assistantwire.DeviceClaudeSettings); err != nil {
				t.Error(err)
			}
		}
		if c.asked.Load() != 2 || time.Since(start) != 2*time.Second {
			t.Errorf("asked %d times in %s", c.asked.Load(), time.Since(start))
		}
		if _, err := c.question(ctx, "dead", assistantwire.DeviceClaudeSettings); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 10*time.Second || !slices.Equal(Unanswered(ctx), []string{"dead"}) {
			t.Errorf("%v after %s, unanswered %v", err, time.Since(start), Unanswered(ctx))
		}
		synctest.Sleep(questionLimit) // nobody waits for it, and it ends
	})
}

// What a check may take from an answer that is some time old: how a computer is set up and which repository a folder is in,
// for a minute. What decides about a worktree, and the settings of Claude Code, are asked for each time: a commit, another
// branch or another checkout made meanwhile is seen.
func TestHowLongAnAnswerServes(t *testing.T) {
	for method, kept := range map[string]time.Duration{
		listed: time.Minute, offered: time.Minute, nodeproto.MethodWorkspaceScratchPrepare: time.Minute,
		folder: time.Minute, "workspace.resolve": time.Minute,
		proto.MethodGitStatus: 0, assistantwire.DeviceWorktreePrepare: 0, "workspace.naming.resolve": 0, "workspaces.list": 0, "task.workspace.capabilities": 0,
		assistantwire.DeviceClaudeSettings: 0,
	} {
		synctest.Test(t, func(t *testing.T) {
			c := &computers{after: map[string]time.Duration{"box": 0}}
			var q Questions
			ask := func() { // each time in a check of its own
				if _, err := c.question(WithQuestions(t.Context(), &q, time.Second, 0), "box", method); err != nil {
					t.Errorf("%s: %v", method, err)
				}
			}
			ask()
			if kept > 0 {
				synctest.Sleep(kept - time.Millisecond)
				if ask(); c.asked.Load() != 1 {
					t.Errorf("%s was asked %d times within %s", method, c.asked.Load(), kept)
				}
				synctest.Sleep(time.Millisecond)
			}
			if ask(); c.asked.Load() != 2 {
				t.Errorf("%s was asked %d times after %s", method, c.asked.Load(), kept)
			}
		})
	}
}

// Whoever is about to go by a kept answer can see when it came, and put a new one in its place.
func TestRenewingAKeptAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &computers{after: map[string]time.Duration{"box": time.Second}}
		var q Questions
		ctx, params := WithQuestions(t.Context(), &q, time.Minute, 0), map[string]any{"a": 1}
		told := func(want time.Time) {
			t.Helper()
			if at, ok := Kept(ctx, "box", folder, params); !at.Equal(want) || ok == want.IsZero() {
				t.Errorf("kept from %s, want %s", at, want)
			}
			if _, ok := Kept(ctx, "box", folder, nil); ok {
				t.Error("another question")
			}
			if _, ok := Kept(t.Context(), "box", folder, params); ok {
				t.Error("in no check")
			}
		}
		told(time.Time{})
		go func() { _, _ = c.question(ctx, "box", folder) }()
		synctest.Wait()
		told(time.Time{}) // it is on its way
		synctest.Sleep(time.Second)
		came := time.Now()
		synctest.Sleep(time.Second)
		told(came)
		Renew(ctx, "box", folder, params, "another")
		told(time.Now())
		if got, err := c.question(ctx, "box", folder); err != nil || got != "another" || c.asked.Load() != 1 {
			t.Errorf("%q, %v, asked %d times", got, err, c.asked.Load())
		}
		Forget(ctx, "box", folder, params)
		told(time.Time{})
		if _, err := c.question(ctx, "box", folder); err != nil || c.asked.Load() != 2 {
			t.Errorf("%v, asked %d times", err, c.asked.Load())
		}
		told(time.Now())
		synctest.Sleep(answerKept)
		told(time.Time{})
		Renew(t.Context(), "box", folder, params, "in no check")
		Forget(t.Context(), "box", folder, params)
	})
}

// An AnswerCache does not make an answer younger that a check had kept: it goes when it is AnswerTTL old.
func TestAKeptAnswerDoesNotGetYounger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		computer := &computers{after: map[string]time.Duration{"box": 0}}
		var q Questions
		var cache AnswerCache[string]
		read := func(ctx context.Context) {
			if _, err := cache.GetOrFetch(ctx, time.Now, "box\x00/code", "box\x00/code", time.Minute, nil, nil, func(ctx context.Context) (string, error) {
				return computer.question(ctx, "box", folder)
			}); err != nil {
				t.Error(err)
			}
		}
		check := func() context.Context { return WithQuestions(t.Context(), &q, time.Minute, 0) }
		if _, err := computer.question(check(), "box", folder); err != nil { // not through the cache
			t.Fatal(err)
		}
		synctest.Sleep(AnswerTTL - time.Second)
		read(check())
		if _, kept := cache.Kept(time.Now(), "box\x00/code"); !kept {
			t.Error("it is nine seconds old and not kept")
		}
		synctest.Sleep(time.Second)
		if _, kept := cache.Kept(time.Now(), "box\x00/code"); kept {
			t.Error("it is kept longer than ten seconds")
		}
		if read(check()); computer.asked.Load() != 1 {
			t.Errorf("the card asked again within a minute: %d", computer.asked.Load())
		}
		if _, kept := cache.Kept(time.Now(), "box\x00/code"); kept {
			t.Error("everyone else gets an answer that is older than ten seconds")
		}
	})
}

// An answer from before a computer's launchers changed does not answer for the time after it.
func TestAnswersHoldForTheirRevision(t *testing.T) {
	var q Questions
	c := &computers{after: map[string]time.Duration{"box": 0}}
	ctx := WithQuestions(t.Context(), &q, time.Minute, time.Second)
	for i, revision := range []string{"1", "1", "2", "2", "1"} {
		if _, err := c.question(AsOf(ctx, func() string { return revision }), "box", listed); err != nil {
			t.Fatal(err)
		}
		if want := []int64{1, 1, 2, 2, 2}[i]; c.asked.Load() != want {
			t.Errorf("after %d questions: asked %d times, want %d", i+1, c.asked.Load(), want)
		}
	}
}

// A computer that was passed over gets no more of the check's time, and is named.
func TestAComputerPassedOverIsNotWaitedForAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &computers{after: map[string]time.Duration{"dead": -1, "box": time.Second}}
		var q Questions
		ctx := WithQuestions(t.Context(), &q, 10*time.Second, time.Second)
		short, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if _, err := c.question(short, "dead", listed); err == nil {
			t.Errorf("%v", err)
		}
		PassOver(ctx, "dead")
		start := time.Now()
		_, dead := c.question(ctx, "dead", listed)
		if _, err := c.question(ctx, "box", listed); dead == nil || err != nil || time.Since(start) != time.Second {
			t.Errorf("%v, %v after %s", dead, err, time.Since(start))
		}
		if got := Unanswered(ctx); !slices.Equal(got, []string{"dead"}) {
			t.Errorf("unanswered: %v", got)
		}
		synctest.Sleep(questionLimit)
	})
}

// A panic while asking is an error of that question, not the end of the program.
func TestAPanicIsAnAnswer(t *testing.T) {
	var q Questions
	ctx := WithQuestions(t.Context(), &q, time.Minute, time.Second)
	asked, err := Ask(ctx, "box", listed, nil, nil, func(context.Context, string, string, any, any) error { panic("broken") })
	if !asked || err == nil {
		t.Errorf("asked %t, %v", asked, err)
	}
}

// Every question to the task's computer about where it will run is on the check's clock.
func TestWhatIsOnTheClock(t *testing.T) {
	for _, method := range []string{listed, offered, folder, "workspace.resolve", "workspace.scratch.prepare", "workspaces.list", "worktree.prepare",
		"task.workspace.capabilities", "task.workspace.prepare", "git.status", "fs.stat", "claude.settings", "launchers.own_service", "agy.profiles.list"} {
		if !timed(method) {
			t.Errorf("%s may hold a check for as long as it likes", method)
		}
	}
	for _, method := range []string{"devices.list", "sessions.list", "session.get", "launchers.check", "launchers.model_check", "task.get"} {
		if timed(method) {
			t.Errorf("%s is cut short", method)
		}
	}
}

// Looking at how much of the extra time is left starts it, so what is waited for outside Extra counts too.
func TestExtraTimeStartsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q Questions
		ctx := WithQuestions(t.Context(), &q, 10*time.Second, 2*time.Second)
		for _, want := range []time.Duration{2 * time.Second, 500 * time.Millisecond, -time.Second} {
			if left, ok := ExtraLeft(ctx); !ok || left != want {
				t.Errorf("%s left, want %s", left, want)
			}
			synctest.Sleep(1500 * time.Millisecond)
		}
	})
}

// A question that an earlier check did not get an answer to does not name a computer that has told this one everything.
func TestOnlyThisChecksQuestionsNameAComputer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q Questions
		c := &computers{after: map[string]time.Duration{"box": -1}}
		first := WithQuestions(t.Context(), &q, time.Second, 0)
		if _, err := c.question(first, "box", folder); err == nil || len(Unanswered(first)) != 1 {
			t.Errorf("%v, unanswered %v", err, Unanswered(first))
		}
		c = &computers{after: map[string]time.Duration{"box": 0}}
		next := WithQuestions(t.Context(), &q, time.Second, 0)
		if _, err := c.question(next, "box", listed); err != nil || len(Unanswered(next)) != 0 {
			t.Errorf("%v, unanswered %v", err, Unanswered(next))
		}
		synctest.Sleep(questionLimit)
	})
}

// However many computers are silent, the check is over a second after its time.
func TestLastMomentsAreFew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q Questions
		c := &computers{after: map[string]time.Duration{}}
		for i := range 12 {
			c.after[strconv.Itoa(i)] = -1
		}
		ctx := WithQuestions(t.Context(), &q, 10*time.Second, time.Second)
		start := time.Now()
		for i := range 12 {
			machine := strconv.Itoa(i)
			if _, err := c.question(ctx, machine, listed); err == nil {
				t.Errorf("%s answered", machine)
			}
		}
		if time.Since(start) != 10*time.Second+lastMoments || len(Unanswered(ctx)) != 12 {
			t.Errorf("after %s, unanswered %v", time.Since(start), Unanswered(ctx))
		}
		synctest.Sleep(questionLimit)
	})
}
