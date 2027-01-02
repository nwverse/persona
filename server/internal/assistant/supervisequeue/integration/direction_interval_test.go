package integration_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// directionsFixture is the main conversation and two directions. A task of each is finished at the same set minutes.
type directionsFixture struct {
	t     *testing.T
	svc   *assistant.Service
	hub   *backlogHub
	start time.Time
	seen  int
	tasks int
	sent  map[string][]int // by which minute each round of a conversation went out
	told  map[string]int   // how often each task was told
}

func newDirectionsFixture(t *testing.T, finished ...int) *directionsFixture {
	t.Helper()
	f := &directionsFixture{t: t, hub: &backlogHub{}, start: time.Now().UTC(), sent: map[string][]int{}, told: map[string]int{}}
	st := newBacklogStore(false)
	st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": intervalConversation, "main_machine_id": "server",
		"leaders": []string{"lead-alpha", "lead-beta"}})
	pending := map[string]any{}
	for _, conversation := range []string{intervalConversation, "lead-alpha", "lead-beta"} {
		f.hub.sessions = append(f.hub.sessions, proto.Session{SessionID: conversation, MachineID: "server", Assistant: true, Status: proto.StatusIdle})
		for _, minute := range finished {
			id := fmt.Sprintf("todo_%s_%02d", strings.ReplaceAll(conversation, "-", "_"), minute)
			st.todos = append(st.todos, db.TodoRow{ID: id, Title: "Check " + id + ".", Origin: conversation, CreatedAt: f.start, UpdatedAt: f.start})
			st.supervision = append(st.supervision, db.TodoSupervisionRow{TodoID: id, Supervisor: conversation, State: "pending_review", UpdatedAt: f.start})
			pending[id+"|review"] = map[string]any{"Todo": id, "Kind": supervisequeue.SigReview, "Key": "done", "At": f.start, "To": conversation,
				"NotBefore": f.start.Add(time.Duration(minute) * time.Minute)}
			f.tasks++
		}
	}
	st.seedSetting(relaySettingKey, map[string]any{"supervise_pending": pending})
	f.svc = assistant.New(assistant.Options{Hub: f.hub, Store: func() assistant.Store { return st }})
	return f
}

func (f *directionsFixture) put(direction, minutes string) int {
	f.t.Helper()
	rec := httptest.NewRecorder()
	f.svc.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant/directions/"+direction+"/supervision-interval",
		strings.NewReader(`{"supervision_interval_minutes":`+minutes+`}`)))
	return rec.Code
}

// until goes on to minute with every conversation idle, and notes the rounds that go out.
func (f *directionsFixture) until(minute int) {
	f.t.Helper()
	for {
		now := int(time.Since(f.start) / time.Minute)
		if now > minute {
			return
		}
		f.svc.SessionsChanged(f.t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: slices.Clone(f.hub.sessions)})
		<-time.After(time.Minute)
		synctest.Wait()
		for _, send := range f.hub.snapshotSends()[f.seen:] {
			f.seen++
			f.sent[send.SessionID] = append(f.sent[send.SessionID], now+1)
			for _, line := range strings.Split(send.Text, "Check ")[1:] {
				id, _, _ := strings.Cut(line, ".")
				f.told[id]++
			}
		}
	}
}

func (f *directionsFixture) want(rounds map[string][]int) {
	f.t.Helper()
	for conversation, minutes := range rounds {
		if got := f.sent[conversation]; !slices.Equal(got, minutes) {
			f.t.Errorf("rounds of %s at %v, want %v", conversation, got, minutes)
		}
	}
}

func (f *directionsFixture) wantEachToldOnce() {
	f.t.Helper()
	if len(f.told) != f.tasks {
		f.t.Errorf("%d tasks were told, want %d", len(f.told), f.tasks)
	}
	for id, times := range f.told {
		if times != 1 {
			f.t.Errorf("%s was told %d times", id, times)
		}
	}
}

func TestDirectionsAreFollowedUpAtTheirOwnPace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newDirectionsFixture(t, 2, 7, 12, 17, 22, 27)
		putAssistantSettingsAPI(t, f.svc, `{"supervision_frequency":"every_30"}`)
		if a, b := f.put("lead-alpha", "10"), f.put("lead-beta", "0"); a != http.StatusOK || b != http.StatusOK {
			t.Fatal(a, b)
		}
		f.until(40)
		f.want(map[string][]int{
			intervalConversation: {2, 32},
			"lead-alpha":         {2, 12, 22, 32},
			"lead-beta":          {2, 7, 12, 17, 22, 27},
		})
		f.wantEachToldOnce()
	})
}

func TestChangingADirectionsIntervalAppliesToWhatWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newDirectionsFixture(t, 2, 7)
		if code := f.put("lead-alpha", "60"); code != http.StatusOK {
			t.Fatal(code)
		}
		f.until(15)
		f.want(map[string][]int{intervalConversation: {2, 7}, "lead-alpha": {2}, "lead-beta": {2, 7}})
		if code := f.put("lead-alpha", "null"); code != http.StatusOK {
			t.Fatal(code)
		}
		f.until(20)
		f.want(map[string][]int{"lead-alpha": {2, 17}})
		f.wantEachToldOnce()
	})
}

func TestDirectionIntervalRoute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newDirectionsFixture(t)
		for _, minutes := range []string{"-1", "1441", "2.5", `"10"`} {
			if code := f.put("lead-alpha", minutes); code != http.StatusBadRequest {
				t.Errorf("%s: %d", minutes, code)
			}
		}
		rec := httptest.NewRecorder()
		f.svc.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant/directions/lead-alpha/supervision-interval", strings.NewReader(`{}`)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("without the field: %d", rec.Code)
		}
		if code := f.put("no-direction", "10"); code != http.StatusNotFound {
			t.Errorf("no direction: %d", code)
		}
		shown := func() string {
			rec := httptest.NewRecorder()
			f.svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/directions/lead-alpha", nil))
			return rec.Body.String()
		}
		if code := f.put("lead-alpha", "0"); code != http.StatusOK || !strings.Contains(shown(), `"supervision_interval_minutes":0`) {
			t.Errorf("as it happens: %d %s", code, shown())
		}
		if code := f.put("lead-alpha", "null"); code != http.StatusOK || strings.Contains(shown(), "supervision_interval_minutes") {
			t.Errorf("as the assistant's: %d %s", code, shown())
		}
	})
}
