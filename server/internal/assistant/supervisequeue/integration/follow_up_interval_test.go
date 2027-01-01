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
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

const intervalConversation = "main-conv"

// intervalFixture is a supervising conversation whose tasks have something to tell at set times. Each step is a minute.
type intervalFixture struct {
	t     *testing.T
	st    *backlogStore
	svc   *assistant.Service
	hub   *backlogHub
	start time.Time
	seen  int   // the messages noted in sent and texts
	sent  []int // the minute each round went out
	texts []string
}

func newIntervalFixture(t *testing.T, tasks int) *intervalFixture {
	t.Helper()
	f := &intervalFixture{t: t, st: newBacklogStore(false), start: time.Now().UTC()}
	f.st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": intervalConversation})
	for i := range tasks {
		id := intervalTask(i)
		f.st.todos = append(f.st.todos, db.TodoRow{ID: id, Title: "Check " + id, CreatedAt: f.start, UpdatedAt: f.start})
		f.st.supervision = append(f.st.supervision, db.TodoSupervisionRow{TodoID: id, Supervisor: intervalConversation, State: "pending_review", UpdatedAt: f.start})
	}
	return f
}

func intervalTask(i int) string { return fmt.Sprintf("todo_%03d", i) }

// finished is the signal that task i was finished, told from minute on.
func (f *intervalFixture) finished(i, minute int) map[string]any {
	return map[string]any{"Todo": intervalTask(i), "Kind": supervisequeue.SigReview, "Key": "done", "At": f.start, "NotBefore": f.start.Add(time.Duration(minute) * time.Minute)}
}

// failed is the signal that task i was cut off, told from minute on.
func (f *intervalFixture) failed(i, minute int) map[string]any {
	g := f.finished(i, minute)
	g["Kind"], g["Detail"] = supervisequeue.SigInterrupted, "Capacity unavailable"
	return g
}

func (f *intervalFixture) manager(signals ...map[string]any) {
	pending := map[string]any{}
	for _, g := range signals {
		pending[fmt.Sprintf("%v|%v", g["Todo"], g["Kind"])] = g
	}
	if len(signals) > 0 {
		f.st.seedSetting(relaySettingKey, map[string]any{"supervise_pending": pending})
	}
	if f.hub == nil {
		f.hub = &backlogHub{sessions: []proto.Session{{SessionID: intervalConversation, MachineID: "server", Assistant: true, Status: proto.StatusIdle}}}
	}
	f.svc = assistant.New(assistant.Options{Hub: f.hub, Store: func() assistant.Store { return f.st }, Modules: []modapi.Module{}})
}

func (f *intervalFixture) choose(choice string) {
	f.t.Helper()
	view := putAssistantSettingsAPI(f.t, f.svc, `{"supervision_frequency":"`+choice+`"}`)
	if view["supervision_frequency"] != choice {
		f.t.Fatalf("the choice is %v, want %s", view["supervision_frequency"], choice)
	}
}

// until goes on to minute with the conversation in status, and notes the rounds that go out.
func (f *intervalFixture) until(minute int, status string) {
	f.t.Helper()
	for {
		now := int(time.Since(f.start) / time.Minute)
		if now > minute {
			return
		}
		session := proto.Session{SessionID: intervalConversation, MachineID: "server", Assistant: true, Status: status}
		f.hub.mu.Lock()
		f.hub.sessions[0] = session
		f.hub.mu.Unlock()
		f.svc.SessionsChanged(f.t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: []proto.Session{session}})
		<-time.After(time.Minute)
		synctest.Wait()
		for _, send := range f.hub.snapshotSends()[f.seen:] {
			f.seen, f.sent, f.texts = f.seen+1, append(f.sent, now), append(f.texts, send.Text)
		}
	}
}

// want checks when the rounds went out and which tasks each told, and that no task was told twice.
func (f *intervalFixture) want(minutes []int, tasks ...[]int) {
	f.t.Helper()
	var told [][]int
	for _, text := range f.texts {
		var of []int
		for i := range f.st.todos {
			if strings.Contains(text, "Check "+intervalTask(i)) {
				of = append(of, i)
			}
		}
		told = append(told, of)
	}
	if !slices.Equal(f.sent, minutes) || !slices.EqualFunc(told, tasks, slices.Equal) {
		f.t.Fatalf("rounds at %v tell of %v, want %v and %v", f.sent, told, minutes, tasks)
	}
}

func TestFollowUpFrequencySetting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newIntervalFixture(t, 0)
		f.manager()
		shows := func(view map[string]any, frequency string, minutes float64) {
			t.Helper()
			if view["supervision_frequency"] != frequency || view["supervision_interval_minutes"] != minutes {
				t.Fatalf("the view shows %v and %v minutes, want %s and %v", view["supervision_frequency"], view["supervision_interval_minutes"], frequency, minutes)
			}
		}
		put := func(body string) map[string]any { t.Helper(); return putAssistantSettingsAPI(t, f.svc, body) }
		shows(getAssistantSettingsAPI(t, f.svc), "immediate", 0)
		shows(put(`{"supervision_digest_enabled":true}`), "custom", 0)
		view := put(`{"supervision_frequency":"every_30"}`)
		shows(view, "every_30", 30)
		if view["supervision_digest_enabled"] != false {
			t.Fatal("the older digest is still on beside the choice")
		}
		shows(put(`{"notes":"unrelated"}`), "every_30", 30)
		shows(put(`{"supervision_interval_minutes":45}`), "custom", 45)
		shows(put(`{"supervision_frequency":"immediate"}`), "immediate", 0)
		for _, body := range []string{
			`{"supervision_interval_minutes":-1}`, `{"supervision_interval_minutes":1441}`, `{"supervision_interval_minutes":2.5}`,
			`{"supervision_frequency":"custom"}`, `{"supervision_frequency":"hourly"}`, `{"supervision_frequency":"every_10","supervision_interval_minutes":10}`,
		} {
			rec := httptest.NewRecorder()
			f.svc.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body)))
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s: %d", body, rec.Code)
			}
		}
		shows(getAssistantSettingsAPI(t, f.svc), "immediate", 0)
	})
}

func TestFollowUpIntervalSpacesRounds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newIntervalFixture(t, 12)
		var signals []map[string]any
		for i := range 12 { // a task finishes every 5 minutes
			signals = append(signals, f.finished(i, 5*i))
		}
		f.manager(signals...)
		f.choose("every_30")
		f.until(70, proto.StatusIdle)
		if len(f.sent) != 3 {
			t.Fatalf("rounds at %v, want 3", f.sent)
		}
		for i := 1; i < len(f.sent); i++ {
			if gap := f.sent[i] - f.sent[i-1]; gap < 29 || gap > 32 {
				t.Fatalf("rounds at %v are not 30 minutes apart", f.sent)
			}
		}
		for i := range 12 {
			if n := strings.Count(strings.Join(f.texts, "\n"), "Check "+intervalTask(i)); n != 1 {
				t.Fatalf("task %d is told %d times", i, n)
			}
		}
	})
}

// A round that waits for a busy conversation counts from when it got there. What came meanwhile went with it.
func TestFollowUpIntervalCountsFromTheDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newIntervalFixture(t, 3)
		f.manager(f.finished(0, 1), f.finished(1, 10), f.finished(2, 22))
		f.choose("every_30")
		f.until(19, proto.StatusWorking)
		f.until(60, proto.StatusIdle)
		if len(f.sent) != 2 || f.sent[0] != 20 || f.sent[1] < 49 || f.sent[1] > 52 {
			t.Fatalf("rounds at %v, want one at 20 and one 30 minutes later", f.sent)
		}
		f.want(f.sent, []int{0, 1}, []int{2})
	})
}

func TestUrgentWorkTakesAlongWhatWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newIntervalFixture(t, 3)
		f.manager(f.finished(0, 1), f.finished(1, 5), f.failed(2, 10))
		f.choose("every_60")
		f.until(70, proto.StatusIdle)
		f.want(f.sent, []int{0}, []int{1, 2})
		if f.sent[1] < 9 || f.sent[1] > 11 {
			t.Fatalf("the failure was told at minute %d, want about 10", f.sent[1])
		}
	})
}

// A priority, a deadline before the next round, or a wait on the owner ends the wait, also when it comes later.
func TestPressingWorkDoesNotWait(t *testing.T) {
	for name, tc := range map[string]struct {
		press func(f *intervalFixture)
		goes  bool
	}{
		"nothing":                         {func(*intervalFixture) {}, false},
		"a high priority":                 {func(f *intervalFixture) { f.st.todos[1].Priority = "high" }, true},
		"a deadline before the next":      {func(f *intervalFixture) { f.due(20) }, true},
		"a deadline after the next round": {func(f *intervalFixture) { f.due(300) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newIntervalFixture(t, 2)
				tc.press(f)
				f.manager(f.finished(0, 1), f.finished(1, 5))
				f.choose("every_60")
				f.until(70, proto.StatusIdle)
				f.want(f.sent, []int{0}, []int{1})
				if goes := f.sent[1] < 10; goes != tc.goes {
					t.Fatalf("the second round went at minute %d", f.sent[1])
				}
			})
		})
	}
}

func (f *intervalFixture) due(minute int) {
	at := f.start.Add(time.Duration(minute) * time.Minute)
	f.st.todos[1].DueAt = &at
}

// Another choice applies at once to what is gathered and to a round in the queue, and nothing is told twice. So does a
// restart of the manager, which loses nothing.
func TestAnotherFrequencyAppliesAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newIntervalFixture(t, 4)
		f.manager(f.finished(0, 1), f.finished(1, 5), f.finished(2, 20), f.finished(3, 21))
		f.choose("every_60")
		f.until(9, proto.StatusIdle)
		f.choose("immediate")
		f.until(18, proto.StatusIdle) // task 1 was held
		f.until(23, proto.StatusWorking)
		f.choose("every_60")
		f.until(29, proto.StatusIdle) // tasks 2 and 3 wait in the queue of a conversation that is free
		f.choose("immediate")
		f.until(100, proto.StatusIdle)
		f.want(f.sent, []int{0}, []int{1}, []int{2, 3})
		if f.sent[1] != 10 || f.sent[2] != 30 {
			t.Fatalf("rounds at %v, want the second at 10 and the third at 30", f.sent)
		}
	})
}

func TestHeldWorkOutlivesTheManager(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newIntervalFixture(t, 2)
		f.manager(f.finished(0, 1), f.finished(1, 5))
		f.choose("every_60")
		f.until(9, proto.StatusIdle)
		f.manager()
		f.until(100, proto.StatusIdle)
		f.want(f.sent, []int{0}, []int{1})
	})
}
