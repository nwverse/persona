package permconfirm

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func named(_ context.Context, machine string) string { return strings.ToUpper(machine) }

// Everyone who looks at the same card shares one check, and the last one who leaves ends it. A settled look is a check of
// its own.
func TestOneCheckForEveryoneWhoLooks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c Checks
		ran, ended := 0, 0
		check := func(ctx context.Context) (assistantwire.PlanPermissionReview, error) {
			ran++
			mine := ran
			select {
			case <-time.After(3 * time.Second):
			case <-ctx.Done():
				ended++
			}
			return assistantwire.PlanPermissionReview{ReadyCount: mine}, nil
		}
		look := func(ctx context.Context, choices string, settle bool) int {
			review, err := c.Preview(ctx, choices, settle, named, check)
			if err != nil {
				return -1
			}
			return review.ReadyCount
		}
		leaves, leave := context.WithTimeout(t.Context(), time.Second)
		defer leave()
		var pages sync.WaitGroup
		got := make([]int, 4)
		for i, page := range []struct {
			ctx     context.Context
			choices string
			settle  bool
		}{{leaves, "a", false}, {t.Context(), "a", false}, {t.Context(), "a", true}, {t.Context(), "b", false}} {
			pages.Go(func() { got[i] = look(page.ctx, page.choices, page.settle) })
			synctest.Wait()
		}
		pages.Wait()
		if !slices.Equal(got, []int{-1, 1, 2, 3}) || ended != 0 {
			t.Errorf("the pages got the checks %v, %d ended early", got, ended)
		}
		for range 2 {
			pages.Go(func() {
				page, leave := context.WithTimeout(t.Context(), time.Second)
				defer leave()
				look(page, "a", false)
			})
		}
		pages.Wait()
		synctest.Wait()
		if ran != 4 || ended != 1 {
			t.Errorf("%d checks ran, %d ended when nobody was left", ran, ended)
		}
		if look(t.Context(), "a", false) != 5 {
			t.Error("the next page did not get a check of its own")
		}
	})
}

// What a check went without is on its review: the computers it waited for in vain, by name, and whether a settled look may
// still change it. That one waits longer, and a start does as well.
func TestAReviewSaysWhatItWentWithout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c Checks
		answers := map[string]time.Duration{assistantwire.DeviceLaunchersModels: 5 * time.Second}
		send := func(ctx context.Context, _, method string, _, out any) error {
			wait, comes := answers[method]
			if !comes {
				<-ctx.Done()
				return ctx.Err()
			}
			<-time.After(wait)
			return json.Unmarshal([]byte(`"yes"`), out)
		}
		var models string
		check := func(ctx context.Context) (assistantwire.PlanPermissionReview, error) {
			extra, cancel := platform.Extra(ctx, 10*time.Second)
			defer cancel()
			models = ""
			_, _ = platform.Ask(extra, "box", assistantwire.DeviceLaunchersModels, nil, &models, send)
			return assistantwire.PlanPermissionReview{}, nil
		}
		start := time.Now()
		review, err := c.Preview(t.Context(), "a", false, named, check)
		if err != nil || !review.Unsettled || len(review.Unanswered) > 0 || models != "" || time.Since(start) != extraTime {
			t.Errorf("%+v, %v, models %q after %s", review, err, models, time.Since(start))
		}
		review, err = c.Preview(t.Context(), "a", true, named, check)
		if err != nil || review.Unsettled || models != "yes" || time.Since(start) != 5*time.Second {
			t.Errorf("settled: %+v, %v, models %q after %s", review, err, models, time.Since(start))
		}
		if _, err = check(c.Start(t.Context(), "b")); err != nil || models != "yes" {
			t.Errorf("a start went without the models: %v", err)
		}
		start = time.Now()
		review, _ = c.Preview(t.Context(), "a", false, named, func(ctx context.Context) (assistantwire.PlanPermissionReview, error) {
			_, err := platform.Ask(ctx, "box", "worktree.status", nil, nil, send)
			return assistantwire.PlanPermissionReview{}, map[bool]error{true: nil, false: errors.New("answered")}[err != nil]
		})
		if !slices.Equal(review.Unanswered, []string{"BOX"}) || review.Unsettled || time.Since(start) != checkTime {
			t.Errorf("%+v after %s", review, time.Since(start))
		}
		synctest.Sleep(time.Minute)
	})
}

// A panic in a check is that check's error. The program goes on, and so do the other tasks' reviews.
func TestAPanicEndsOnlyItsCheck(t *testing.T) {
	var c Checks
	if _, err := c.Preview(t.Context(), "a", false, named, func(context.Context) (assistantwire.PlanPermissionReview, error) { panic("broken") }); err == nil {
		t.Error("no error")
	}
	none := func(int) string { return "" }
	_, err := BuildPlanReview([]int{0, 1}, nil, nil, false, func(int) bool { return false }, func(int) bool { return false },
		func(i int, _ int) (assistantwire.TaskPermissionPreview, *assistantwire.RolePipelineStage, error) {
			if i == 1 {
				panic("broken")
			}
			return assistantwire.TaskPermissionPreview{}, nil, nil
		}, func(int) []string { return nil }, none, none, none,
		func(int, []int, []int) (map[int]bool, map[int]bool, error) { return nil, nil, nil }, func(err error) error { return err })
	if err == nil {
		t.Error("no error")
	}
}

// Computers to choose from are asked at the same time. One that does not answer is passed over and does not take the time
// of the others.
func TestAskComputersAhead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q platform.Questions
		ctx := platform.WithQuestions(t.Context(), &q, checkTime, extraTime)
		ask := func(ctx context.Context, machine string) {
			if machine == "busy" { // with something that is not on the clock, such as the test of a launcher
				wait, stop := platform.InTime(ctx, machine)
				defer stop()
				<-wait.Done()
				platform.Waited(wait, machine, wait.Err())
				return
			}
			_, _ = platform.Ask(ctx, machine, assistantwire.DeviceLaunchersList, nil, nil, func(ctx context.Context, machine, _ string, _, _ any) error {
				if machine == "dead" {
					<-ctx.Done()
					return ctx.Err()
				}
				<-time.After(2 * time.Second)
				return nil
			})
		}
		start := time.Now()
		AskComputersAhead(ctx, t.Logf, []string{"a", "dead", "b", "c", "busy"}, ask)
		if time.Since(start) != placeTime {
			t.Errorf("took %s", time.Since(start))
		}
		for _, machine := range []string{"busy", "dead", "a", "b", "c", "dead"} {
			ask(ctx, machine)
		}
		if took := time.Since(start) - placeTime; took > 0 {
			t.Errorf("then one by one: %s", took)
		}
		if got := platform.Unanswered(ctx); !slices.Equal(got, []string{"busy", "dead"}) {
			t.Errorf("unanswered: %v", got)
		}
		AskComputersAhead(t.Context(), t.Logf, []string{"a", "b"}, func(context.Context, string) { t.Error("asked ahead outside a check") })
		synctest.Sleep(time.Minute)
	})
}

func answer(after time.Duration) func(ctx context.Context, machine, method string, params, out any) error {
	return func(ctx context.Context, _, _ string, _, out any) error {
		answered := time.After(after)
		if after < 0 {
			answered = nil
		}
		select {
		case <-answered:
			return json.Unmarshal([]byte(`"yes"`), out)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// The owner presses "Check again" while the question of the check before is still open. It ends during this one, and the
// computer is named again, whoever asked the question.
func TestCheckAgainNamesTheComputerAgain(t *testing.T) {
	for name, read := range map[string]func(ctx context.Context) error{
		"asked directly": func(ctx context.Context) error {
			_, err := platform.Ask(ctx, "box", "workspace.scratch.prepare", nil, nil, answer(-1))
			return err
		},
		"through the folders' cache": func(ctx context.Context) error {
			var folders platform.AnswerCache[string]
			_, err := folders.GetOrFetch(ctx, time.Now, "box\x00/code", "box\x00/code", 12*time.Second, nil, nil, func(ctx context.Context) (string, error) {
				_, err := platform.Ask(ctx, "box", "worktree.status", nil, nil, answer(-1))
				return "", err
			})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var c Checks
				for range 2 {
					review, err := c.Preview(t.Context(), "a", false, named, func(ctx context.Context) (assistantwire.PlanPermissionReview, error) {
						if read(ctx) == nil {
							t.Error("it answered")
						}
						return assistantwire.PlanPermissionReview{}, nil
					})
					if err != nil || !slices.Equal(review.Unanswered, []string{"BOX"}) {
						t.Errorf("%v, unanswered %v", err, review.Unanswered)
					}
					synctest.Sleep(time.Second)
				}
				synctest.Sleep(time.Minute)
			})
		})
	}
}

// Computers that say all that is needed in time are not passed over because the models, or the usage of some other
// computer, take longer. A start waits for those too, and then still has time for the folder.
func TestExtraAnswersPassNobodyOver(t *testing.T) {
	for name, extra := range map[string]func(ctx context.Context, machine string){
		"models": func(ctx context.Context, machine string) {
			ctx, cancel := platform.Extra(ctx, 10*time.Second)
			defer cancel()
			_, _ = platform.Ask(ctx, machine, assistantwire.DeviceLaunchersModels, nil, nil, answer(-1))
		},
		"usage": func(ctx context.Context, _ string) {
			left, _ := platform.ExtraLeft(ctx)
			ctx, cancel := context.WithTimeout(ctx, left)
			defer cancel()
			<-ctx.Done()
			platform.Owe(ctx)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var c Checks
				ctx := c.Start(t.Context(), "a")
				AskComputersAhead(ctx, t.Logf, []string{"a", "b"}, func(ctx context.Context, machine string) {
					_, _ = platform.Ask(ctx, machine, assistantwire.DeviceLaunchersList, nil, nil, answer(400*time.Millisecond))
					extra(ctx, machine)
				})
				var folder string
				_, err := platform.Ask(ctx, "a", nodeproto.MethodWorkspaceScratchPrepare, nil, &folder, answer(2*time.Second))
				if err != nil || folder != "yes" || len(platform.Unanswered(ctx)) > 0 || !platform.Owed(ctx) {
					t.Errorf("the folder: %q, %v; unanswered %v", folder, err, platform.Unanswered(ctx))
				}
				synctest.Sleep(time.Minute)
			})
		})
	}
}

// A computer that is quick with everything but one question is still asked the rest, to the end.
func TestOneSlowAnswerDoesNotSilenceTheRest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c Checks
		ctx := c.Start(t.Context(), "a")
		for range 2 {
			own, cancel := context.WithTimeout(ctx, 8*time.Second)
			_, _ = platform.Ask(own, "box", "launchers.own_service", nil, nil, answer(-1))
			cancel()
		}
		var id string
		if _, err := platform.Ask(ctx, "box", "git.status", nil, &id, answer(10*time.Millisecond)); err != nil || id != "yes" {
			t.Errorf("%q, %v", id, err)
		}
		synctest.Sleep(time.Minute)
	})
}

// What is asked after the models or the usage took all the time of asking ahead is not held against a computer: it was not
// even asked.
func TestAskingTooLateBlamesNobody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c Checks
		ctx := c.Start(t.Context(), "a")
		AskComputersAhead(ctx, t.Logf, []string{"a", "b"}, func(ctx context.Context, machine string) {
			<-ctx.Done()
			if _, err := platform.Ask(ctx, machine, assistantwire.DeviceClaudeSettings, nil, nil, answer(0)); err == nil {
				t.Error("answered without being asked")
			}
		})
		if _, err := platform.Ask(ctx, "a", "workspace.scratch.prepare", nil, nil, answer(time.Second)); err != nil || len(platform.Unanswered(ctx)) > 0 {
			t.Errorf("%v, unanswered %v", err, platform.Unanswered(ctx))
		}
		synctest.Sleep(time.Minute)
	})
}

// What a start settles after its check: for each situation of the task's computer in the check, how long the two parts
// of settling a task take. Neither waits for what the check waited for in vain, and the folder always has its time.
func TestSettling(t *testing.T) {
	const list, folder, settings = assistantwire.DeviceLaunchersList, "worktree.prepare", assistantwire.DeviceClaudeSettings
	type answers map[string]time.Duration
	for name, tc := range map[string]struct {
		check          answers       // what the check asks the computer, and when it answers (-1: never)
		target, folder time.Duration // of one task, whose folder is asked for twice
	}{
		"it answers":                      {answers{list: time.Second, folder: time.Second}, 0, 2 * time.Second},
		"it was late with its settings":   {answers{list: time.Second, folder: time.Second, settings: 20 * time.Second}, 0, 2 * time.Second},
		"it never says its launchers":     {answers{list: -1, folder: 4 * time.Second}, 0, 8 * time.Second},
		"it says them only after its end": {answers{list: 14 * time.Second, folder: time.Second}, 0, 2 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var c Checks
				ask := func(ctx context.Context, machine, method string, after time.Duration) error {
					_, err := platform.Ask(ctx, machine, method, nil, nil, answer(after))
					return err
				}
				checked := c.Start(t.Context(), "a")
				for _, method := range []string{folder, settings, list} {
					if after, asked := tc.check[method]; asked {
						_ = ask(checked, "box", method, after)
					}
				}
				_ = ask(checked, "silent", folder, -1) // another task's computer
				for range 4 {                          // tasks
					start := time.Now()
					target, where := Settling(checked)
					_ = ask(target, "box", list, tc.check[list])
					if took := time.Since(start); took != tc.target {
						t.Errorf("what it starts with took %s, want %s", took, tc.target)
					}
					start = time.Now()
					for range 2 {
						if err := ask(where, "box", folder, tc.check[folder]); err != nil {
							t.Errorf("its folder: %v", err)
						}
					}
					if took := time.Since(start); took != tc.folder {
						t.Errorf("its folder took %s, want %s", took, tc.folder)
					}
					if err := ask(target, "silent", "worktree.status", -1); err == nil || time.Since(start) != tc.folder {
						t.Errorf("a silent computer took %s", time.Since(start)-tc.folder)
					}
				}
				synctest.Sleep(time.Minute)
			})
		})
	}
	if target, folder := Settling(t.Context()); target != t.Context() || folder != t.Context() {
		t.Error("a start without a check has no clock")
	}
}

// A start does not wait for a computer's models that its check went without.
func TestSettlingWithoutTheModels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c Checks
		models := func(ctx context.Context) {
			ctx, cancel := platform.Extra(ctx, 10*time.Second)
			defer cancel()
			_, _ = platform.Ask(ctx, "box", assistantwire.DeviceLaunchersModels, nil, nil, answer(-1))
		}
		checked := c.Start(t.Context(), "a")
		models(checked)
		start := time.Now()
		target, _ := Settling(checked)
		models(target)
		if time.Since(start) != 0 {
			t.Errorf("waited %s again", time.Since(start))
		}
		synctest.Sleep(time.Minute)
	})
}

// A card that came to a task's models only when its time for them was over says that it is not settled.
func TestModelsThatWereNotAskedForAreOwed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c Checks
		review, err := c.Preview(t.Context(), "a", false, named, func(ctx context.Context) (assistantwire.PlanPermissionReview, error) {
			_, _ = platform.ExtraLeft(ctx) // another task's, known at once
			_, _ = platform.Ask(ctx, "box", assistantwire.DeviceLaunchersList, nil, nil, answer(3*time.Second))
			models, cancel := platform.Extra(ctx, 3*time.Second)
			defer cancel()
			_, err := platform.Ask(models, "box", assistantwire.DeviceLaunchersModels, nil, nil, answer(0))
			if err == nil {
				t.Error("the models were waited for")
			}
			return assistantwire.PlanPermissionReview{}, nil
		})
		if err != nil || !review.Unsettled || len(review.Unanswered) > 0 {
			t.Errorf("%+v, %v", review, err)
		}
	})
}
