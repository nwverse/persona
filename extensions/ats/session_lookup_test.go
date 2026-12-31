package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Exercise the real session list decoder. All operations on sessions and to-dos stay in the fake Hub.
type sessionListHub struct {
	*fakeHub
	client *hubClient
}

func (h sessionListHub) Session(ctx context.Context, machine, session string) (*hubSession, error) {
	return h.client.Session(ctx, machine, session)
}

func TestWatchUnconfirmedSession(t *testing.T) {
	const empty = `{"sessions":[],"total":0,"has_more":false,"revision":"same","remove":[]}`
	const finished = `{"sessions":[{"machine_id":"machine-1","session_id":"session-1","state":"unread","updated_at":"u1"}]}`
	for _, budget := range []int{0, 1} {
		for _, first := range []int{http.StatusOK, http.StatusBadGateway} {
			t.Run(fmt.Sprintf("first=%d/retries=%d", first, budget), func(t *testing.T) {
				r := newRigWithTodoServer(t, nil)
				task := r.enqueue(EnqueueInput{MaxRetries: &budget, PermissionProfile: PermissionDefault})
				r.tick()
				initial := r.task(task.ID)
				e := initial.Exec
				draft := filepath.Join(e.Worktree, "draft.txt")
				if err := os.WriteFile(draft, []byte("in progress"), 0o600); err != nil {
					t.Fatal(err)
				}

				client := newHubClient("http://hub.example", "test-token")
				r.d.api = sessionListHub{r.hub, client}
				poll := func(status int, body string) *Task {
					t.Helper()
					reads := 0
					client.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
						q := req.URL.Query()
						if req.Method != http.MethodGet || req.URL.Path != "/api/v1/sessions" ||
							q.Get("machine_id") != e.MachineID || q.Get("session_id") != e.SessionID || len(q) != 2 {
							t.Fatalf("unexpected lookup: %s %s", req.Method, req.URL)
						}
						reads++
						return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
					})
					r.tick()
					if reads != 1 {
						t.Fatalf("got %d session reads in one tick", reads)
					}
					return r.task(task.ID)
				}
				// Every prefix before two consecutive matching end states must retain this exact attempt.
				keep := func(status int, body string) {
					t.Helper()
					got := poll(status, body)
					if got.State != StateRunning || got.AttemptNo != 1 || got.FenceToken != initial.FenceToken ||
						got.RetriesLeft != budget || len(got.Reports) != 0 || got.Exec == nil ||
						got.Exec.Worktree != e.Worktree || got.Exec.MachineID != e.MachineID || got.Exec.SessionID != e.SessionID ||
						!got.Exec.PhaseSince.Equal(e.PhaseSince) || got.Exec.OfflineSince != nil ||
						len(r.hub.created) != 1 || len(r.hub.attached) != 1 || len(r.hub.detached) != 0 ||
						len(r.hub.interrupts) != 0 || slices.Contains(r.nodes.calls, "ats.release") {
						t.Fatalf("HTTP %d: state=%s reason=%s retries=%d calls=%v detach=%v interrupts=%v",
							status, got.State, got.FailureReason, got.RetriesLeft, r.nodes.calls, r.hub.detached, r.hub.interrupts)
					}
				}

				r.now = e.PhaseSince.Add(2 * time.Minute)
				keep(first, empty)
				t.Logf("first HTTP %d retained the original attempt and %d retries", first, budget)
				keep(200, empty)
				keep(200, empty)
				keep(404, `{"code":"not_found"}`)
				keep(403, `{"code":"bot_blocked"}`)
				keep(404, `{"code":"session_hidden"}`)
				keep(200, `{"sessions":[{"session_id":"session-1","start_error":"wrong computer"}],"has_more":true}`)
				keep(200, `{"sessions":[{"machine_id":"other","session_id":"session-1","start_error":"wrong computer"}]}`)
				keep(200, `{"sessions":[{"machine_id":"machine-1","session_id":"other","start_error":"wrong session"}]}`)
				keep(200, `{"sessions":[{"machine_id":"machine-1","session_id":"session-1","state":"unknown"}]}`)
				keep(200, `{"sessions":[{"machine_id":"machine-1","session_id":"session-1","state":"working"}]}`)
				r.hub.turnEnds(e.SessionID, "u1", "Finished the work.")
				keep(200, finished)
				keep(200, empty)
				keep(200, finished)
				if data, err := os.ReadFile(draft); err != nil || string(data) != "in progress" || runGit(t, e.Worktree, "rev-parse", "HEAD") != e.BaseSHA {
					t.Fatalf("uncommitted work changed before completion: %q, %v", data, err)
				}
				if got := poll(200, finished); got.State != StateSucceeded || got.AttemptNo != 1 ||
					!slices.Contains(r.nodes.calls, "ats.release") || len(r.hub.interrupts) != 0 {
					t.Fatalf("matching completion: state=%s attempts=%d calls=%v", got.State, got.AttemptNo, r.nodes.calls)
				}
			})
		}
	}
}

func TestWatchUnknownSessionDoesNotFailOver(t *testing.T) {
	for _, budget := range []int{0, 1} {
		t.Run(fmt.Sprintf("retries=%d", budget), func(t *testing.T) {
			r := newRigWithTodoServer(t, nil)
			r.cfg.TaskTimeoutMinutes = 6
			r.cfg.OfflineFailoverMinutes = 1
			task := r.enqueue(EnqueueInput{MaxRetries: &budget})
			r.tick()
			e := r.task(task.ID).Exec
			r.cfg.Machines = append(r.cfg.Machines, "alternate")
			r.hub.machines = append(r.hub.machines, hubMachine{ID: "alternate", Online: true})
			r.hub.set(e.SessionID, func(s *hubSession) { s.State = "unknown" })
			r.tick()
			// The Hub can mark a cached row unknown without clearing its startup flag.
			r.hub.set(e.SessionID, func(s *hubSession) { s.Starting = true })
			deadline := e.PhaseSince.Add(r.cfg.taskTimeout())
			r.now = deadline.Add(-2 * dispatchInterval)
			r.tick()
			if got := r.task(task.ID); got.State != StateRunning || got.AttemptNo != 1 || got.RetriesLeft != budget ||
				got.Exec == nil || got.Exec.OfflineSince != nil || len(r.hub.interrupts) != 0 ||
				len(r.hub.detached) != 0 || slices.Contains(r.nodes.calls, "ats.release") {
				t.Fatalf("unknown state caused failover before deadline: %+v", got)
			}
			r.tick()
			want := StateFailed
			if budget > 0 {
				want = StateQueued
			}
			if got := r.task(task.ID); got.State != want || got.FailureReason != "timeout" || got.RetriesLeft != 0 ||
				got.AttemptNo != 1 || !slices.Equal(r.hub.interrupts, []string{e.SessionID}) ||
				!slices.Equal(r.hub.detached, []string{"todo_1/" + e.SessionID}) || !slices.Contains(r.nodes.calls, "ats.release") {
				t.Fatalf("unexpected deadline outcome: %+v", got)
			}
		})
	}
}

func TestWatchOfflineGraceRestartsAfterEmptyOnlinePage(t *testing.T) {
	r := newRigWithTodoServer(t, nil)
	task := r.enqueue(EnqueueInput{})
	r.tick()
	e := r.task(task.ID).Exec
	r.cfg.Machines = append(r.cfg.Machines, "alternate")
	r.hub.machines = append(r.hub.machines, hubMachine{ID: "alternate", Online: true})
	delete(r.hub.sessions, e.SessionID)
	tickWithMachine := func(online bool, after time.Duration) {
		r.hub.machines[0].Online = online
		r.now = r.now.Add(after - dispatchInterval)
		r.tick()
	}
	tickWithMachine(false, refreshInterval)
	if got := r.task(task.ID); got.Exec == nil || got.Exec.OfflineSince == nil {
		t.Fatal("first outage did not start the grace period")
	}
	tickWithMachine(true, refreshInterval)
	tickWithMachine(false, r.cfg.offlineFailover())
	if got := r.task(task.ID); got.AttemptNo != 1 || got.Exec == nil || got.Exec.OfflineSince == nil ||
		!got.Exec.OfflineSince.Equal(r.now) || !got.Exec.PhaseSince.Equal(e.PhaseSince) ||
		len(r.hub.interrupts) != 0 || len(r.hub.detached) != 0 || slices.Contains(r.nodes.calls, "ats.release") {
		t.Fatalf("the second outage inherited the first outage's grace period: %+v", got)
	}
	tickWithMachine(false, r.cfg.offlineFailover())
	if got := r.task(task.ID); got.AttemptNo != 2 || got.Exec == nil || got.Exec.MachineID != "alternate" ||
		got.Attempts[0].ErrorClass != "machine_offline" {
		t.Fatalf("continuous offline evidence did not trigger failover: %+v", got)
	}
}
