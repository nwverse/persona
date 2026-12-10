package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

type weeklyReviewJobKey struct{}

type reviewJobRead struct {
	cancelled <-chan struct{}
	release   chan struct{}
}

type weeklyReviewJobsStore struct {
	memStore
	indexReads chan reviewJobRead
}

func (st *weeklyReviewJobsStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == weeklyReviewKeys+modapi.WeeklyReviewIndexKey && ctx.Value(weeklyReviewJobKey{}) != nil {
		read := reviewJobRead{cancelled: ctx.Done(), release: make(chan struct{})}
		select {
		case st.indexReads <- read:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		<-read.release
	}
	return st.memStore.Setting(ctx, key, out)
}

func TestHotWeeklyReviewJoinsBothJobsAndKeepsHistory(t *testing.T) {
	const moduleID = "weekly-review"
	mods := kernel.Builtin()
	idx := slices.IndexFunc(mods, func(m modapi.Module) bool { return m.Info().ID == moduleID })
	if idx < 0 {
		t.Skip("weekly review is outside this build")
	}
	synctest.Test(t, func(t *testing.T) {
		st := &weeklyReviewJobsStore{indexReads: make(chan reviewJobRead)}
		s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return st }, Modules: mods[idx : idx+1], Logf: testLogf(t)})
		staticReview := seedWeeklyReviewHistory(t, st)
		path := "/api/v1/weekly-reviews/" + string(staticReview.ID)
		assertHistory := func(on bool) {
			t.Helper()
			want := http.StatusNotFound
			if on {
				want = http.StatusOK
			}
			if w := weeklyRequest(t, s, http.MethodGet, "/api/v1/weekly-review/settings"); w.Code != want {
				t.Fatalf("weekly review settings = %d %s, want %d", w.Code, w.Body, want)
			}
			var details assistantwire.WeeklyReview
			w := weeklyRequest(t, s, http.MethodGet, path)
			mustDo(t, json.Unmarshal(w.Body.Bytes(), &details))
			if w.Code != http.StatusOK || details.Title != staticReview.Title || len(details.Pages) != 1 || (details.Meeting != nil) != on {
				t.Fatalf("historic review while enabled=%v: %d %s", on, w.Code, w.Body)
			}
			w = weeklyRequest(t, s, http.MethodGet, "/api/v1/weekly-reviews")
			var list assistantwire.WeeklyReviewList
			mustDo(t, json.Unmarshal(w.Body.Bytes(), &list))
			if w.Code != http.StatusOK || len(list.Reviews) != 1 || list.Reviews[0].ID != staticReview.ID {
				t.Fatalf("historic list: %d %s", w.Code, w.Body)
			}
		}
		ctx := context.WithValue(t.Context(), weeklyReviewJobKey{}, true)
		stop := s.moduleRuntime.StartJobs(ctx, make(chan struct{}), func(context.Context) {})
		readJobs := func() []reviewJobRead {
			t.Helper()
			return []reviewJobRead{<-st.indexReads, <-st.indexReads}
		}
		assertHistory(true)
		old := readJobs()
		off := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			_, w := putTestModule(t, s, moduleID, assistantwire.ModuleSwitchStateDisabled)
			off <- w
		}()
		for _, job := range old {
			<-job.cancelled
		}
		synctest.Wait()
		if len(off) != 0 {
			t.Error("switch returned before either job exited")
		}
		assertHistory(false)
		if w := weeklyRequest(t, s, http.MethodPost, path+"/meeting"); w.Code != http.StatusNotFound {
			t.Errorf("disabled meeting action = %d, want 404", w.Code)
		}
		if w := weeklyRequest(t, s, http.MethodPost, "/api/v1/weekly-reviews"); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("disabled preparation = %d, want 405", w.Code)
		}
		close(old[0].release)
		synctest.Wait()
		if len(off) != 0 {
			t.Error("switch returned while a job was still exiting")
		}
		close(old[1].release)
		if w := <-off; w.Code != http.StatusOK {
			t.Fatalf("disable = %d %s", w.Code, w.Body)
		}
		switchTestModule(t, s, moduleID, true)
		assertHistory(true)
		last := readJobs()
		stopped := make(chan struct{})
		go func() { stop(); close(stopped) }()
		for _, job := range last {
			<-job.cancelled
			close(job.release)
		}
		<-stopped
	})
}

func seedWeeklyReviewHistory(t *testing.T, st Store) assistantwire.WeeklyReview {
	t.Helper()
	review := assistantwire.WeeklyReview{ID: "2026-W40", Title: "Earlier review", State: assistantwire.WeeklyReviewStateReady,
		Pages: []assistantwire.WeeklyReviewPage{{Title: "Earlier notes"}},
	}
	mustDo(t, st.PutSetting(t.Context(), weeklyReviewKeys+modapi.WeeklyReviewRecordKey(review.ID), review))
	mustDo(t, st.PutSetting(t.Context(), weeklyReviewKeys+modapi.WeeklyReviewIndexKey, assistantwire.WeeklyReviewList{
		Reviews: []assistantwire.WeeklyReviewSummary{{ID: review.ID, Title: review.Title, State: review.State}},
	}))
	return review
}

func weeklyRequest(t *testing.T, s *Service, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, path, nil))
	return w
}

func TestWeeklyReviewArchiveWorksWithoutAnyModules(t *testing.T) {
	st := &memStore{}
	s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return st }, Modules: []modapi.Module{}, Logf: testLogf(t)})
	w := weeklyRequest(t, s, http.MethodGet, "/api/v1/weekly-reviews")
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"reviews":[]}` {
		t.Fatalf("empty archive: %d %s", w.Code, w.Body)
	}
	review := seedWeeklyReviewHistory(t, st)
	w = weeklyRequest(t, s, http.MethodGet, "/api/v1/weekly-reviews/"+string(review.ID))
	var stored assistantwire.WeeklyReview
	mustDo(t, json.Unmarshal(w.Body.Bytes(), &stored))
	if w.Code != http.StatusOK || stored.ID != review.ID || len(stored.Pages) != 1 || stored.Pages[0].Title != review.Pages[0].Title {
		t.Fatalf("archive without weekly review module: %d %s", w.Code, w.Body)
	}
}
