package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/deployverify/deploymentwake"
	"github.com/nwverse/persona/server/internal/assistant/reconcile/relayrows"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

func deploymentFixture(t *testing.T) (*Service, *memStore, assistantwire.DeploymentFailure) {
	t.Helper()
	st := &memStore{}
	s, f := deploymentManager(t, st)
	return s, st, f
}

// deploymentManager is a manager on st with a supervised deployment task whose Agent runs on box, and a report of it.
func deploymentManager(t *testing.T, st Store) (*Service, assistantwire.DeploymentFailure) {
	t.Helper()
	s, hub := newQuietServiceOn(t, st)
	hub.setSessions("server")
	task := supervisedTodo(t, s, "Deployment")
	if err := s.linkTodoAgent(context.Background(), task.ID, "box", "worker", "Deployment", "/work/app", "codex"); err != nil {
		t.Fatal(err)
	}
	// No live supervisor session: admission is observable before the normal relay drain.
	return s, assistantwire.DeploymentFailure{TodoID: wireids.TodoID(task.ID), Batch: "batch-1", Stage: "verify", Log: "/tmp/deploy.log", PRs: []string{"https://github.com/example/app/pull/42"}, Fingerprint: "verify-exit-1", Summary: "Verification exited 1"}
}

func TestDeploymentFailureWakesRegisteredSupervisorAndDeduplicates(t *testing.T) {
	s, st, f := deploymentFixture(t)
	ctx, now := context.Background(), time.Now().UTC()
	raw, _ := json.Marshal(f)
	reply, handled, err := s.nodeAnswer(ctx, "box", assistantwire.MethodDeploymentFailure, raw)
	if err != nil || !handled || reply.(map[string]string)["status"] != "queued" {
		t.Fatalf("reply=%v handled=%v err=%v", reply, handled, err)
	}
	s.relays.mu.Lock()
	q := append([]relayMsg(nil), s.relays.st.Queue["conv1"]...)
	s.relays.mu.Unlock()
	if len(q) != 1 {
		t.Fatalf("queued=%d", len(q))
	}
	for _, want := range []string{string(f.TodoID), f.Batch, f.Stage, f.Log, f.PRs[0], f.Summary} {
		if !strings.Contains(q[0].Text, want) {
			t.Errorf("wake missing %q: %s", want, q[0].Text)
		}
	}
	if q[0].OnceID == "" {
		t.Fatal("missing once-only delivery ID")
	}
	f.Batch, f.Log = "batch-2", "/tmp/new.log"
	// Reload the durable relay state, as on a manager restart. Batch and log changes do not defeat fingerprint dedup.
	s.relays.mu.Lock()
	s.relays.loaded = false
	s.relays.mu.Unlock()
	if status, err := s.reportDeploymentFailure(ctx, "box", f, now.Add(time.Hour)); err != nil || status != "duplicate" {
		t.Fatalf("restart duplicate=%s %v", status, err)
	}
	_, durable := st.Raw(relayKey)
	if !durable {
		t.Fatal("relay admission was not persisted")
	}
	if status, err := s.reportDeploymentFailure(ctx, "box", f, now.Add(25*time.Hour)); err != nil || status != "queued" {
		t.Fatalf("expired duplicate=%s %v", status, err)
	}
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	q = s.relays.st.Queue["conv1"]
	if len(q) != 2 || q[0].OnceID == q[1].OnceID {
		t.Fatalf("new occurrence not independently deliverable: %+v", q)
	}
}

func TestDeploymentFailureUnownedDoesNotWake(t *testing.T) {
	for _, mode := range []string{"missing", "other-machine", "released", "done"} {
		t.Run(mode, func(t *testing.T) {
			s, _, f := deploymentFixture(t)
			machine := "box"
			switch mode {
			case "missing":
				f.TodoID = "todo_missing"
			case "other-machine":
				machine = "other"
			case "released":
				s.todos.mu.Lock()
				at := time.Now()
				s.todos.todos[string(f.TodoID)].Agents[0].ReleasedAt = &at
				s.todos.mu.Unlock()
			case "done":
				s.todos.mu.Lock()
				at := time.Now()
				s.todos.todos[string(f.TodoID)].DoneAt = &at
				s.todos.mu.Unlock()
			}
			if status, err := s.reportDeploymentFailure(context.Background(), machine, f, time.Now()); err != nil || status != "unowned" {
				t.Fatalf("%s %v", status, err)
			}
			if s.queuedFor("conv1") != 0 {
				t.Fatal("unowned failure woke supervisor")
			}
		})
	}
}

func TestDeploymentFailureStoreFailureAllowsRetry(t *testing.T) {
	s, st, f := deploymentFixture(t)
	st.FailPuts(errors.New("unavailable"))
	if _, err := s.reportDeploymentFailure(context.Background(), "box", f, time.Now()); err == nil {
		t.Fatal("storage failure acknowledged")
	}
	st.FailPuts(nil)
	if status, err := s.reportDeploymentFailure(context.Background(), "box", f, time.Now()); err != nil || status != "queued" {
		t.Fatalf("retry=%s %v", status, err)
	}
}

func TestDeploymentFailureStartsSupervisorTurnThroughExistingRelay(t *testing.T) {
	s, hub := newQuietService(t)
	task := supervisedTodo(t, s, "Deployment")
	if err := s.linkTodoAgent(t.Context(), task.ID, "box", "worker", "Deployment", "/work/app", "codex"); err != nil {
		t.Fatal(err)
	}
	tries := relayTries(hub, "conv1")
	f := assistantwire.DeploymentFailure{TodoID: wireids.TodoID(task.ID), Batch: "batch-live", Stage: "verify", Log: "/tmp/deploy.log", Fingerprint: "verify-1", Summary: "Checks exited 1"}
	if status, err := s.reportDeploymentFailure(t.Context(), "box", f, time.Now()); err != nil || status != "queued" {
		t.Fatalf("%s %v", status, err)
	}
	waitFor(t, "supervisor receives failure", func() bool { return len(triesOf(hub, tries)) == 1 })
	if status, err := s.reportDeploymentFailure(t.Context(), "box", f, time.Now()); err != nil || status != "duplicate" {
		t.Fatalf("%s %v", status, err)
	}
	if len(triesOf(hub, tries)) != 1 {
		t.Fatal("duplicate started another turn")
	}
}

func TestDeploymentFailureCASMergeKeepsFingerprintWithWake(t *testing.T) {
	at := time.Now().UTC()
	base := relayState{}
	target := relayState{DeploymentFailures: map[string]time.Time{"failure": at}, Queue: map[string][]relayMsg{"supervisor": {{OnceID: "deployment-failure", At: at}}}}
	fresh := relayState{DeploymentFailures: map[string]time.Time{"other": at}, Queue: map[string][]relayMsg{"other": {{OnceID: "other", At: at}}}}
	merged := mergeRelayStateDelta(base, target, fresh, nil)
	if len(merged.DeploymentFailures) != 2 || len(merged.Queue["supervisor"]) != 1 || len(merged.Queue["other"]) != 1 {
		t.Fatalf("lost concurrent admission: %+v", merged)
	}
}

// deploymentStore is one manager process's connection to a casTestStore that can also hold the relay in rows.
type deploymentStore struct{ *casTestClient }

func deploymentClient(st *casTestStore) deploymentStore { return deploymentStore{st.client()} }

// DeleteSetting completes relayrows.Store. Only a row left empty is deleted, and these tests empty none.
func (deploymentStore) DeleteSetting(context.Context, string) error { return errors.ErrUnsupported }

// deploymentLayouts runs test on a store of its own for each stored shape of the relay: one document, and a row per
// conversation.
func deploymentLayouts(t *testing.T, test func(t *testing.T, st *casTestStore)) {
	for _, layout := range []struct{ name, rowWrites string }{{"document", ""}, {"rows", "1"}} {
		t.Run(layout.name, func(t *testing.T) {
			t.Setenv("PERSONA_RELAY_ROW_WRITES", layout.rowWrites)
			st := newCASTestStore()
			test(t, st)
			if rows := len(st.RawPrefix(relayKey + ".conv:")); (rows > 0) != (layout.rowWrites == "1") {
				t.Fatalf("the relay is stored in %d conversation rows", rows)
			}
		})
	}
}

// nextDeploymentManager is another manager process on st. The relay is what st holds; f's task, which these stores do
// not keep, is copied from s. No conversation is live.
func nextDeploymentManager(t *testing.T, st Store, s *Service, f assistantwire.DeploymentFailure) *Service {
	t.Helper()
	next, task := newServiceOn(t, newFakeHub(), st), todoNow(s, string(f.TodoID))
	next.todos.mu.Lock()
	defer next.todos.mu.Unlock()
	next.todos.loaded, next.todos.todos = true, map[string]*Todo{task.ID: &task}
	return next
}

func reportFingerprint(t *testing.T, s *Service, f assistantwire.DeploymentFailure, fingerprint string, at time.Time, want string) {
	t.Helper()
	f.Fingerprint, f.Summary = fingerprint, "failure "+fingerprint
	if status, err := s.reportDeploymentFailure(t.Context(), "box", f, at); err != nil || status != want {
		t.Fatalf("report %s = %q, %v; want %q", fingerprint, status, err, want)
	}
}

func relayInMemory(s *Service) relayState {
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	return cloneRelayState(s.relays.st)
}

// wantStoredFailures checks that st holds one receipt per fingerprint kept, and one wake each, in order, for queued.
func wantStoredFailures(t *testing.T, st *casTestStore, kept int, queued ...string) {
	t.Helper()
	var book relayrows.Book
	var rs relayState
	if _, err := book.Load(t.Context(), deploymentClient(st), relayKey, &rs); err != nil {
		t.Fatal(err)
	}
	q, ids := rs.Queue["conv1"], map[string]bool{}
	if len(rs.DeploymentFailures) != kept || len(q) != len(queued) {
		t.Fatalf("stored %d fingerprints and %d wakes, want %d and %d", len(rs.DeploymentFailures), len(q), kept, len(queued))
	}
	for i, fingerprint := range queued {
		if ids[q[i].OnceID] = true; !strings.Contains(q[i].Text, "failure "+fingerprint) {
			t.Errorf("wake %d does not report %s: %s", i, fingerprint, q[i].Text)
		}
	}
	if len(ids) != len(queued) {
		t.Errorf("%d delivery identities for %d wakes", len(ids), len(queued))
	}
}

func TestDeploymentFailureMainTarget(t *testing.T) {
	s, _, f := deploymentFixture(t)
	setSettings(t, s, func(v *Settings) { v.MainMachineID = "server" })
	if err := s.linkTodoAgent(t.Context(), string(f.TodoID), "server", "worker-2", "Deployment", "/work/app", "codex"); err != nil {
		t.Fatal(err)
	}
	batch := f
	batch.TodoID, batch.Target = "", deploymentwake.TargetMain
	// The task route comes last, from the same machine with the same fingerprint: its identity is its own.
	for _, step := range []struct {
		machine string
		report  assistantwire.DeploymentFailure
		want    string
	}{{"box", batch, "unowned"}, {"server", batch, "queued"}, {"server", batch, "duplicate"}, {"server", f, "queued"}} {
		if status, err := s.reportDeploymentFailure(t.Context(), step.machine, step.report, time.Now()); err != nil || status != step.want {
			t.Fatalf("report from %s for %q = %q, %v; want %q", step.machine, step.report.Target, status, err, step.want)
		}
	}
	q := relayInMemory(s).Queue["conv1"]
	if len(q) != 2 || q[0].From != deploymentwake.FromMain || q[0].FromTitle != deploymentwake.FromTitleMain || q[1].From != string(f.TodoID) {
		t.Fatalf("main conversation's wakes = %+v", q)
	}
}

func TestDeploymentFailureExpiryAcrossRestart(t *testing.T) {
	deploymentLayouts(t, func(t *testing.T, st *casTestStore) {
		s, f := deploymentManager(t, deploymentClient(st))
		at := time.Now().UTC()
		reportFingerprint(t, s, f, "a", at, "queued")
		reportFingerprint(t, s, f, "b", at.Add(2*time.Hour), "queued")
		s = nextDeploymentManager(t, deploymentClient(st), s, f)
		reportFingerprint(t, s, f, "a", at.Add(24*time.Hour-time.Nanosecond), "duplicate")
		wantStoredFailures(t, st, 2, "a", "b")
		reportFingerprint(t, s, f, "c", at.Add(24*time.Hour), "queued") // a's receipt has expired and goes with this write
		wantStoredFailures(t, st, 2, "a", "b", "c")
		reportFingerprint(t, s, f, "a", at.Add(24*time.Hour), "queued")
		wantStoredFailures(t, st, 3, "a", "b", "c", "a")
	})
}

func TestDeploymentFailureConcurrentReportsQueueOnce(t *testing.T) {
	deploymentLayouts(t, func(t *testing.T, st *casTestStore) {
		s, f := deploymentManager(t, deploymentClient(st))
		var reports sync.WaitGroup
		statuses := make([]string, 12)
		for i := range statuses {
			reports.Go(func() {
				f := f
				f.Fingerprint, f.Summary = strconv.Itoa(i%3), "failure "+strconv.Itoa(i%3)
				status, err := s.reportDeploymentFailure(t.Context(), "box", f, time.Now().UTC())
				if err != nil {
					t.Error(err)
				}
				statuses[i] = f.Fingerprint + " " + status
			})
		}
		reports.Wait()
		count := map[string]int{}
		for _, status := range statuses {
			count[status]++
		}
		want := map[string]int{"0 queued": 1, "1 queued": 1, "2 queued": 1, "0 duplicate": 3, "1 duplicate": 3, "2 duplicate": 3}
		if !reflect.DeepEqual(count, want) {
			t.Fatalf("statuses = %v, want %v", count, want)
		}
		wantStoredFailures(t, st, 3, "", "", "")
	})
}

func TestDeploymentFailureSaveFailureRestoresAdmission(t *testing.T) {
	deploymentLayouts(t, func(t *testing.T, st *casTestStore) {
		s, f := deploymentManager(t, deploymentClient(st))
		at := time.Now().UTC()
		reportFingerprint(t, s, f, "expired", at, "queued")
		reportFingerprint(t, s, f, "live", at.Add(2*time.Hour), "queued")
		before := relayInMemory(s)
		st.FailPuts(errors.New("unavailable"))
		f.Fingerprint = "c"
		if status, err := s.reportDeploymentFailure(t.Context(), "box", f, at.Add(24*time.Hour)); err == nil || status != "" {
			t.Fatalf("report with a failing store = %q, %v", status, err)
		}
		after := relayInMemory(s)
		if !reflect.DeepEqual(after.DeploymentFailures, before.DeploymentFailures) || !reflect.DeepEqual(after.Queue, before.Queue) {
			t.Fatalf("a failed save left fingerprints %v and queue %+v", after.DeploymentFailures, after.Queue)
		}
		st.FailPuts(nil)
		wantStoredFailures(t, st, 2, "expired", "live")
		reportFingerprint(t, s, f, "c", at.Add(24*time.Hour), "queued")
		wantStoredFailures(t, st, 2, "expired", "live", "c")
	})
}

func TestDeploymentFailureMergesAnotherWritersAdmission(t *testing.T) {
	deploymentLayouts(t, func(t *testing.T, st *casTestStore) {
		s, f := deploymentManager(t, deploymentClient(st))
		other, at := nextDeploymentManager(t, deploymentClient(st), s, f), time.Now().UTC()
		mustLoadRelay(t, s, other)
		reportFingerprint(t, other, f, "a", at, "queued")
		reportFingerprint(t, s, f, "b", at.Add(time.Second), "queued") // s has not seen a: its write conflicts, then merges
		wantStoredFailures(t, st, 2, "a", "b")
		reportFingerprint(t, s, f, "a", at.Add(2*time.Second), "duplicate")
	})
}

func TestDeploymentFailureWriterLeaseHandover(t *testing.T) {
	deploymentLayouts(t, func(t *testing.T, st *casTestStore) {
		old, next, at := deploymentClient(st), deploymentClient(st), time.Now().UTC()
		if _, err := acquireManagerWriterLease(t.Context(), old, "mgr-1", time.Hour, 0, nil); err != nil {
			t.Fatal(err)
		}
		s, f := deploymentManager(t, old)
		reportFingerprint(t, s, f, "a", at, "queued")
		before := relayInMemory(s)
		lease, err := next.TakeoverManagerWriterLease(t.Context(), "mgr-2", time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		next.SetWriterLease(lease)
		f.Fingerprint = "b"
		if status, err := s.reportDeploymentFailure(t.Context(), "box", f, at); !errors.Is(err, db.ErrWriterLeaseLost) || status != "" {
			t.Fatalf("report to the replaced manager = %q, %v", status, err)
		}
		after := relayInMemory(s)
		if !reflect.DeepEqual(after.DeploymentFailures, before.DeploymentFailures) || !reflect.DeepEqual(after.Queue, before.Queue) {
			t.Fatalf("the replaced manager kept fingerprints %v and queue %+v", after.DeploymentFailures, after.Queue)
		}
		wantStoredFailures(t, st, 1, "a")
		successor := nextDeploymentManager(t, next, s, f)
		reportFingerprint(t, successor, f, "a", at, "duplicate")
		reportFingerprint(t, successor, f, "b", at, "queued")
		wantStoredFailures(t, st, 2, "a", "b")
	})
}
