package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const roundConversation = "main-conv"

// roundFixture is a supervising conversation and n tasks it supervises. Tests run it in a synctest bubble.
type roundFixture struct {
	t    *testing.T
	st   *backlogStore
	svc  *assistant.Service
	hub  *backlogHub
	n    int
	base time.Time
}

func newRoundFixture(t *testing.T, n int, status string) *roundFixture {
	t.Helper()
	r := &roundFixture{t: t, st: newBacklogStore(false), n: n, base: time.Now().UTC().Add(-time.Hour)}
	r.st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": roundConversation})
	for i := range n {
		r.st.todos = append(r.st.todos, db.TodoRow{ID: roundTask(i), Title: "Check " + roundTask(i), CreatedAt: r.base, UpdatedAt: r.base})
		r.st.supervision = append(r.st.supervision, db.TodoSupervisionRow{TodoID: roundTask(i), Supervisor: roundConversation, UpdatedAt: r.base})
	}
	r.start(status)
	return r
}

// outboxStore also keeps the tracked deliveries of to-dos.
type outboxStore struct{ *backlogStore }

func (s outboxStore) SettingsPrefix(_ context.Context, prefix string) (map[string]json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := map[string]json.RawMessage{}
	for key, raw := range s.settings {
		if strings.HasPrefix(key, prefix) {
			found[key] = raw
		}
	}
	return found, nil
}

func (s outboxStore) UpdateSetting(_ context.Context, key string, update func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := update(s.settings[key])
	if err != nil {
		return nil, err
	}
	s.settings[key] = raw
	s.revs[key]++
	return raw, nil
}

func roundTask(i int) string { return fmt.Sprintf("todo_%03d", i) }

// start is another manager process on the same store.
func (r *roundFixture) start(status string) {
	r.svc, r.hub = newBacklogService(outboxStore{r.st}, r.session(roundConversation, status), r.session("side-conv", proto.StatusIdle))
}

func (r *roundFixture) session(id string, status string) proto.Session {
	return proto.Session{SessionID: id, MachineID: "server", Assistant: true, Status: status}
}

// interrupted is the signal that task i was cut off; the first task was the first.
func (r *roundFixture) interrupted(i int, detail string) map[string]any {
	return map[string]any{"Todo": roundTask(i), "Kind": supervisequeue.SigInterrupted, "Key": "cut-off", "At": r.base.Add(time.Duration(i) * time.Second), "Detail": detail}
}

func (r *roundFixture) question(i int, detail string) map[string]any {
	return map[string]any{"Todo": roundTask(i), "Kind": supervisequeue.SigReport, "Report": supervisequeue.UpReportQuestion, "Key": detail, "At": r.base.Add(time.Duration(i) * time.Second), "Detail": detail}
}

// queue has signals wait for the conversation, which is in a turn.
func (r *roundFixture) queue(signals ...map[string]any) {
	r.t.Helper()
	if _, err := r.svc.QueueWake(r.t.Context(), roundConversation, "supervise", "", "supervise", "", "digest", time.Now().UTC(), mustMarshalSignals(r.t, signals)); err != nil {
		r.t.Fatal(err)
	}
	synctest.Wait()
}

// turnOver ends the conversation's turn and answers what it is told then. It is in a turn again afterwards.
func (r *roundFixture) turnOver(id string) string {
	r.t.Helper()
	before := len(r.hub.snapshotSends())
	r.show(id, proto.StatusIdle)
	text := r.sentTo(id, before)
	r.show(id, proto.StatusWorking)
	return text
}

// sentTo is the one message conversation id got after the first before sends, or nothing.
func (r *roundFixture) sentTo(id string, before int) (text string) {
	r.t.Helper()
	for _, send := range r.hub.snapshotSends()[before:] {
		if send.SessionID == id {
			if text != "" {
				r.t.Fatalf("%s got two messages at once", id)
			}
			text = send.Text
		}
	}
	return text
}

func (r *roundFixture) show(id string, status string) {
	r.hub.mu.Lock()
	for i := range r.hub.sessions {
		if r.hub.sessions[i].SessionID == id {
			r.hub.sessions[i].Status = status
		}
	}
	list := slices.Clone(r.hub.sessions)
	r.hub.mu.Unlock()
	r.svc.SessionsChanged(r.t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: list})
	synctest.Wait()
}

func (r *roundFixture) told(text string) (tasks []int) {
	for i := range r.n {
		if strings.Contains(text, "Check "+roundTask(i)) {
			tasks = append(tasks, i)
		}
	}
	return tasks
}

func (r *roundFixture) want(what, text string, tasks []int) {
	r.t.Helper()
	if got := r.told(text); !slices.Equal(got, tasks) {
		r.t.Fatalf("%s tells of %v, want %v", what, got, tasks)
	}
	if strings.HasSuffix(strings.TrimSpace(text), "…") {
		r.t.Fatalf("%s is cut", what)
	}
}

func span(from, to int) (list []int) {
	for i := from; i < to; i++ {
		list = append(list, i)
	}
	return list
}

func TestBacklogOfOneRoundIsOneRound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRoundFixture(t, 20, proto.StatusWorking)
		for pass := range 5 { // 100 signals for 20 tasks while one round runs
			var signals []map[string]any
			for i := range r.n {
				if pass == 0 {
					signals = append(signals, r.interrupted(i, "Capacity unavailable"))
				} else {
					signals = append(signals, r.question(i, fmt.Sprintf("Question %d of task %d.", pass, i)))
				}
			}
			r.queue(signals...)
		}
		text := r.turnOver(roundConversation)
		r.want("the round", text, span(0, 20))
		if n := strings.Count(text, "Check todo_"); n != 20 {
			t.Fatalf("the round has %d entries, want 20", n)
		}
		for i := range r.n {
			if !strings.Contains(text, fmt.Sprintf("Question 4 of task %d.", i)) {
				t.Fatalf("the last question of task %d is lost", i)
			}
		}
		if n := queueLenFor(r.st, roundConversation); n != 0 {
			t.Fatalf("%d rounds still wait", n)
		}
	})
}

// The rest of a round is saved with it, so another manager process goes on with it, and it follows its tasks.
func TestLargeBacklogGoesOutInBoundedRounds(t *testing.T) {
	const bound = supervisequeue.RoundTasks
	for name, tc := range map[string]struct {
		between func(r *roundFixture)
		second  []int
		side    []int
	}{
		"one manager":     {func(*roundFixture) {}, span(bound, 2*bound), nil},
		"another manager": {func(r *roundFixture) { r.start(proto.StatusWorking) }, span(bound, 2*bound), nil},
		"another supervisor of a task": {func(r *roundFixture) {
			r.st.supervision[bound].Supervisor = "side-conv"
			r.start(proto.StatusWorking)
		}, span(bound+1, 2*bound+1), []int{bound}},
		"a task done meanwhile": {func(r *roundFixture) {
			done := time.Now().UTC()
			r.st.todos[bound].DoneAt = &done
			r.start(proto.StatusWorking)
		}, span(bound+1, 2*bound+1), nil},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRoundFixture(t, 2*bound+5, proto.StatusWorking)
				var signals []map[string]any
				for _, i := range slices.Backward(span(0, r.n)) { // the newest first, so that the order is not the list's
					signals = append(signals, r.interrupted(i, "Capacity unavailable"))
				}
				r.queue(signals...)
				r.want("the first round", r.turnOver(roundConversation), span(0, bound))
				tc.between(r)
				r.want("the second round", r.turnOver(roundConversation), tc.second)
				r.want("the last round", r.turnOver(roundConversation), span(tc.second[len(tc.second)-1]+1, r.n))
				if text := r.turnOver(roundConversation); text != "" {
					t.Fatalf("a fourth round went out: %v", r.told(text))
				}
				if tc.side != nil {
					r.want("the other supervisor", r.sentTo("side-conv", 0), tc.side)
				}
			})
		})
	}
}

// What is raised while the rest of a backlog waits joins it, and a decision does not wait a round longer for its age.
func TestADecisionGoesBeforeOlderWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const n = 2 * supervisequeue.RoundTasks
		r := newRoundFixture(t, n+1, proto.StatusWorking)
		var signals []map[string]any
		for i := range n {
			signals = append(signals, r.interrupted(i, "Capacity unavailable"))
		}
		r.queue(signals...)
		r.want("the first round", r.turnOver(roundConversation), span(0, n/2))
		r.queue(r.question(n, "Which one?"))
		r.want("the second round", r.turnOver(roundConversation), append(span(n/2, n-1), n))
		r.want("the third round", r.turnOver(roundConversation), []int{n - 1})
	})
}

// A receiver that cannot open the rest of a long message gets less of it, never a cut one: what is cut counts as told.
func TestLongRoundIsSplitRatherThanCut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRoundFixture(t, supervisequeue.RoundTasks, proto.StatusWorking)
		var signals []map[string]any
		for i := range r.n {
			signals = append(signals, r.interrupted(i, strings.Repeat("Capacity unavailable. ", 60)))
		}
		r.queue(signals...)
		var told []int
		for len(told) < r.n {
			text := r.turnOver(roundConversation)
			tasks := r.told(text)
			if len(tasks) == 0 || len(tasks) == r.n {
				t.Fatalf("after %v a round tells of %v", told, tasks)
			}
			told = append(told, tasks...)
			r.want("a round", text, tasks)
		}
		if !slices.Equal(told, span(0, r.n)) {
			t.Fatalf("told %v", told)
		}
	})
}

// An idle supervisor gets no more at once than a busy one. Neither does one that is told with a delivery to account for,
// whose message the queue cannot split later.
func TestLargeGatherIsBounded(t *testing.T) {
	for _, status := range []string{proto.StatusIdle, proto.StatusWorking} {
		for _, tracked := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, tracked %v", status, tracked), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := newRoundFixture(t, 2*supervisequeue.RoundTasks+5, status)
					var signals []map[string]any
					for i := range r.n {
						signals = append(signals, r.interrupted(i, strings.Repeat("Capacity unavailable. ", 20)))
					}
					if tracked {
						key := todoruntime.NewKey(roundTask(3), "cut-off", todoruntime.PRStatusWake())
						if _, _, err := todoruntime.NewOutbox(outboxStore{r.st}).Enqueue(t.Context(), key, "example wake"); err != nil {
							t.Fatal(err)
						}
						signals[3]["todo_deliveries"] = []todoruntime.Key{key}
					}
					r.gather(status, nil, signals...)
					for range r.n {
						<-time.After(time.Minute)
						r.show(roundConversation, proto.StatusIdle)
						r.show(roundConversation, proto.StatusWorking)
					}
					var told []int
					for i, send := range r.hub.snapshotSends() {
						tasks := r.told(send.Text)
						r.want(fmt.Sprintf("round %d", i), send.Text, tasks)
						if len(tasks) > supervisequeue.RoundTasks {
							t.Fatalf("round %d tells of %d tasks", i, len(tasks))
						}
						told = append(told, tasks...)
					}
					if slices.Sort(told); !slices.Equal(told, span(0, r.n)) {
						t.Fatalf("told %v", told)
					}
				})
			})
		}
	}
}

// gather starts a manager that has signals still to tell, and queue waiting for the conversation.
func (r *roundFixture) gather(status string, queue []any, signals ...map[string]any) {
	pending := map[string]any{}
	for _, g := range signals {
		pending[fmt.Sprintf("%v|%v", g["Todo"], g["Kind"])] = g
	}
	r.st.seedSetting(relaySettingKey, map[string]any{"supervise_pending": pending, "queue": map[string]any{roundConversation: queue}})
	r.start(status)
	r.show(roundConversation, status)
	<-time.After(5 * time.Minute)
	synctest.Wait()
}

func (r *roundFixture) queued() (queue []any) {
	var doc struct {
		Queue map[string][]any `json:"queue"`
	}
	if err := json.Unmarshal(r.st.rawSetting(relaySettingKey), &doc); err != nil {
		r.t.Fatal(err)
	}
	return doc.Queue[roundConversation]
}

// A message with a delivery of its own keeps it. What is raised behind it waits as one round.
func TestBacklogBehindATrackedDeliveryIsOneRound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRoundFixture(t, 4, proto.StatusWorking)
		result := r.interrupted(0, "Capacity unavailable")
		result["task_result_id"] = "result-1"
		queue := []any{map[string]any{"tool": "supervise", "text": "the result", "at": r.base, "queued_at": r.base, "signals": mustMarshalSignals(t, []map[string]any{result})}}
		var signals []map[string]any
		for i := 1; i < r.n; i++ { // each comes with a gather of its own
			g := r.interrupted(i, "Capacity unavailable")
			g["NotBefore"] = time.Now().UTC().Add(time.Duration(i) * time.Minute)
			signals = append(signals, g)
		}
		r.gather(proto.StatusWorking, queue, signals...)
		queue = r.queued()
		if len(queue) != 2 {
			t.Fatalf("%d messages wait, want the result and one round", len(queue))
		}
		if got := r.told(fmt.Sprint(queue[1])); !slices.Equal(got, span(1, r.n)) {
			t.Fatalf("the round tells of %v", got)
		}
	})
}

// A send nobody confirmed is tried again as it was, whatever the bound is: its receiver may have all of it.
func TestUncertainLargeRoundIsNotSplit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRoundFixture(t, supervisequeue.RoundTasks+3, proto.StatusWorking)
		var signals []map[string]any
		for i := range r.n {
			signals = append(signals, r.interrupted(i, "Capacity unavailable"))
		}
		r.queue(signals...)
		before := r.queued()[0].(map[string]any)
		before["tried_at"] = time.Now().UTC()
		r.gather(proto.StatusWorking, []any{before})
		for range 10 {
			for _, waiting := range r.queued() {
				if signals, _ := waiting.(map[string]any)["signals"].(string); strings.Count(signals, `"Todo"`) != r.n {
					t.Fatalf("a part of the message waits: %s", signals)
				}
			}
			r.show(roundConversation, proto.StatusIdle)
			r.show(roundConversation, proto.StatusWorking)
			<-time.After(time.Minute)
		}
		for _, send := range r.hub.snapshotSends() {
			r.want("the retry", send.Text, span(0, r.n))
		}
	})
}

// tracked is signal g with a delivery in the to-do outbox, which is settled only once a message told it.
func (r *roundFixture) tracked(g map[string]any, source string) (map[string]any, todoruntime.Key) {
	r.t.Helper()
	key := todoruntime.NewKey(fmt.Sprint(g["Todo"]), source, todoruntime.PRStatusWake())
	if _, _, err := todoruntime.NewOutbox(outboxStore{r.st}).Enqueue(r.t.Context(), key, "example wake"); err != nil {
		r.t.Fatal(err)
	}
	g["todo_deliveries"] = []todoruntime.Key{key}
	return g, key
}

// waiting is a supervision message that waits since minute and tells g.
func (r *roundFixture) waiting(minute int, g map[string]any, deliveryID string) any {
	at := r.base.Add(time.Duration(minute) * time.Minute)
	return map[string]any{"tool": "supervise", "text": fmt.Sprintf("message %d", minute), "at": at, "queued_at": at, "todo_delivery_id": deliveryID, "signals": mustMarshalSignals(r.t, []map[string]any{g})}
}

// settled says which of keys the outbox holds as told.
func (r *roundFixture) settled(keys []todoruntime.Key) (told int) {
	r.t.Helper()
	for _, key := range keys {
		e, found, err := todoruntime.NewOutbox(outboxStore{r.st}).Lookup(r.t.Context(), key)
		if err != nil || !found {
			r.t.Fatalf("delivery %v: %v, %v", key, found, err)
		}
		if e.State() == todoruntime.Acked() {
			told++
		}
	}
	return told
}

// turns ends turns until nothing more is told, and returns what each told.
func (r *roundFixture) turns(most int) (rounds [][]int) {
	r.t.Helper()
	for range most {
		if text := r.turnOver(roundConversation); text != "" {
			r.want("a round", text, r.told(text))
			rounds = append(rounds, r.told(text))
		}
		<-time.After(time.Minute)
	}
	return rounds
}

// Messages that each have a to-do delivery to account for wait in the queue, others between them (#52088). They go out as
// bounded rounds, every delivery is settled, and nothing is told twice, also when another manager goes on with them.
func TestTrackedBacklogIsOneRound(t *testing.T) {
	for name, tc := range map[string]struct {
		tasks   int
		restart bool
		want    [][]int
	}{
		"one round":                    {6, false, [][]int{span(0, 6)}},
		"more than one round":          {supervisequeue.RoundTasks + 4, false, [][]int{span(0, supervisequeue.RoundTasks), span(supervisequeue.RoundTasks, supervisequeue.RoundTasks+4)}},
		"another manager for the rest": {supervisequeue.RoundTasks + 4, true, [][]int{span(supervisequeue.RoundTasks, supervisequeue.RoundTasks+4)}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRoundFixture(t, tc.tasks, proto.StatusWorking)
				var queue []any
				var keys []todoruntime.Key
				for i := range r.n {
					g := r.question(i, "Which one?")
					if i%3 == 1 { // some have nothing to account for
						queue = append(queue, r.waiting(i, g, ""))
						continue
					}
					g, key := r.tracked(g, "question")
					keys = append(keys, key)
					queue = append(queue, r.waiting(i, g, fmt.Sprintf("delivery-%d", i)))
				}
				r.gather(proto.StatusWorking, queue)
				if tc.restart {
					r.want("the first round", r.turnOver(roundConversation), span(0, supervisequeue.RoundTasks))
					r.start(proto.StatusWorking)
				}
				if got := r.turns(5); !slices.EqualFunc(got, tc.want, slices.Equal) {
					t.Errorf("rounds tell of %v, want %v", got, tc.want)
				}
				if n := r.settled(keys); n != len(keys) {
					t.Errorf("%d of %d deliveries are settled", n, len(keys))
				}
				if n := len(r.queued()); n != 0 {
					t.Errorf("%d messages still wait", n)
				}
			})
		})
	}
}

// Two deliveries of one task and kind say different things, so one round does not stand in for both.
func TestTwoDeliveriesOfOneTaskAreBothTold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRoundFixture(t, 2, proto.StatusWorking)
		first, one := r.tracked(r.question(0, "First question?"), "first")
		second, two := r.tracked(r.question(0, "Second question?"), "second")
		other, three := r.tracked(r.question(1, "Another task?"), "other")
		r.gather(proto.StatusWorking, []any{r.waiting(0, first, "delivery-1"), r.waiting(1, second, "delivery-2"), r.waiting(2, other, "delivery-3")})
		if got, want := r.turns(4), [][]int{{0, 1}, {0}}; !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("rounds tell of %v, want %v", got, want)
		}
		if n := r.settled([]todoruntime.Key{one, two, three}); n != 3 {
			t.Errorf("%d of 3 deliveries are settled", n)
		}
	})
}

// What is raised while tracked messages wait joins them: the queue does not grow by a message each time.
func TestTrackedWakesJoinTheWaitingRound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRoundFixture(t, 8, proto.StatusWorking)
		var signals []map[string]any
		var keys []todoruntime.Key
		for i := range r.n { // each comes with a gather of its own
			r.st.supervision[i].State = "pending_review"
			g, key := r.tracked(map[string]any{"Todo": roundTask(i), "Kind": supervisequeue.SigReview, "Key": "done", "At": r.base.Add(time.Duration(i) * time.Second)}, "review")
			g["NotBefore"] = time.Now().UTC().Add(time.Duration(i) * 30 * time.Second)
			signals, keys = append(signals, g), append(keys, key)
		}
		r.gather(proto.StatusWorking, nil, signals...)
		if n := len(r.queued()); n != 1 {
			t.Errorf("%d messages wait, want one", n)
		}
		if got := r.turns(3); !slices.EqualFunc(got, [][]int{span(0, r.n)}, slices.Equal) {
			t.Errorf("rounds tell of %v", got)
		}
		if n := r.settled(keys); n != len(keys) {
			t.Errorf("%d of %d deliveries are settled", n, len(keys))
		}
	})
}

// stopUnknownStore cannot say what a stopped task's Agents did.
type stopUnknownStore struct{ outboxStore }

func (s stopUnknownStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	return acceptanceUnavailableStore{s.backlogStore}.Setting(ctx, key, out)
}

// A stop that cannot be checked now waits by itself. It does not hold back the tracked review it waits with.
func TestUncheckedStopDoesNotHoldATrackedReview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRoundFixture(t, 2, proto.StatusWorking)
		r.st.supervision[0].State = "pending_review"
		review, key := r.tracked(map[string]any{"Todo": roundTask(0), "Kind": supervisequeue.SigReview, "Key": "done", "At": r.base}, "review")
		stop := map[string]any{"Todo": roundTask(1), "Kind": supervisequeue.SigAllStopped, "Key": "stopped", "At": r.base}
		r.st.seedSetting(relaySettingKey, map[string]any{"queue": map[string]any{roundConversation: []any{r.waiting(0, review, "delivery-1"), r.waiting(1, stop, "")}}})
		r.svc, r.hub = newBacklogService(stopUnknownStore{outboxStore{r.st}}, r.session(roundConversation, proto.StatusWorking))
		if got := r.turns(3); !slices.EqualFunc(got, [][]int{{0}}, slices.Equal) {
			t.Errorf("rounds tell of %v, want the review alone", got)
		}
		if r.settled([]todoruntime.Key{key}) != 1 {
			t.Error("the review's delivery is not settled")
		}
		if state := string(r.st.rawSetting(relaySettingKey)); !strings.Contains(state, "all_stopped") {
			t.Errorf("the stop is lost: %s", state)
		}
	})
}
