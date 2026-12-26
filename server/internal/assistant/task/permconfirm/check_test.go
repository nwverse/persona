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
		if took := time.Since(start) - placeTime; took > time.Second {
			t.Errorf("then one by one: %s", took)
		}
		if got := platform.Unanswered(ctx); !slices.Equal(got, []string{"busy", "dead"}) {
			t.Errorf("unanswered: %v", got)
		}
		AskComputersAhead(t.Context(), t.Logf, []string{"a", "b"}, func(context.Context, string) { t.Error("asked ahead outside a check") })
		synctest.Sleep(time.Minute)
	})
}
