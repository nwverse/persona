package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRuntimeRejectionKeepsActualErrorAfterPRBinding(t *testing.T) {
	for _, reason := range []string{"time", "permission", "CI"} {
		t.Run(reason, func(t *testing.T) {
			s, f := newQuietServiceOn(t, repositorystore.New(todoTestDB(t)))
			todo := artifactTask(t, s, f)
			s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
			a := todo.Agents[0]
			nodeError := "permission denied by repository provider"
			if reason == "CI" {
				nodeError = "CI status service unavailable"
			}
			f.answerNode("git.pr", func(string, json.RawMessage) (any, error) { return nil, errors.New(nodeError) })
			args := map[string]any{"kind": "progress", "text": "Waiting for checks", "delivery_pr": artifactPR}
			want := nodeError
			if reason == "time" {
				want = "external wait requires an explicit until"
				args["phase"] = "waiting"
				args["wait_state"] = map[string]any{"waiting_on": "external", "wait_target": map[string]string{"ref": "Publisher"}, "reason": "Publisher is processing"}
			}
			raw, _ := json.Marshal(args)
			if _, err := s.reportToSupervisor(t.Context(), a.MachineID, a.SessionID, raw, time.Now()); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("actual rejection: %v", err)
			}
			pending := storedSupervisePending(t, s)
			var report superviseSignal
			for _, g := range pending {
				if g.Kind == sigReport {
					report = g
				}
			}
			if !strings.Contains(report.Detail, want) || strings.Contains(report.Detail, "todo_repository_links_add") || report.DeliveryAssociationPR != "" {
				t.Fatalf("misclassified rejection: %+v", report)
			}
			s.todos.mu.Lock()
			s.todos.todos[todo.ID].PRURL = artifactPR
			s.todos.mu.Unlock()
			s.superviseTimes = superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond}
			s.sendDigest(t.Context())
			if notice := strings.Join(f.noticesTo("conv1"), "\n"); !strings.Contains(notice, want) {
				t.Fatalf("binding swallowed %s error: %s", reason, notice)
			}
		})
	}
}

func TestRuntimeAssociationRecheckedBeforeDelivery(t *testing.T) {
	for _, binding := range []string{"same", "different", "none"} {
		t.Run(binding, func(t *testing.T) {
			s, f := newQuietServiceOn(t, repositorystore.New(todoTestDB(t)))
			todo := artifactTask(t, s, f)
			s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
			a := todo.Agents[0]
			f.answerNode("git.pr", func(string, json.RawMessage) (any, error) { return map[string]any{}, nil })
			raw, _ := json.Marshal(map[string]any{"kind": "progress", "text": "Ready for review", "delivery_pr": artifactPR})
			if _, err := s.reportToSupervisor(t.Context(), a.MachineID, a.SessionID, raw, time.Now()); !errors.Is(err, errRuntimeDeliveryAssociation) {
				t.Fatalf("expected association rejection: %v", err)
			}
			var report superviseSignal
			for _, g := range storedSupervisePending(t, s) {
				if g.Kind == sigReport {
					report = g
				}
			}
			if report.DeliveryAssociationPR != artifactPR || !strings.Contains(report.Detail, "todo_repository_links_add") {
				t.Fatalf("no durable exact-PR condition: %+v", report)
			}
			s.todos.mu.Lock()
			if binding == "same" {
				s.todos.todos[todo.ID].PRURL = artifactPR
			}
			if binding == "different" {
				s.todos.todos[todo.ID].PRURL = "https://github.com/example/app/pull/999"
			}
			s.todos.mu.Unlock()
			decoded, ok := decodeDigestSignals(encodeDigestSignals([]superviseSignal{report}))
			if !ok || len(decoded) != 1 || decoded[0].DeliveryAssociationPR != artifactPR {
				t.Fatal("queue lost exact association condition")
			}
			report = decoded[0]
			if binding == "same" {
				_, stale, keep := s.recheckQueuedDigestAt(t.Context(), "conv1", relayMsg{Tool: superviseTool, Text: report.Detail, Signals: encodeDigestSignals([]superviseSignal{report})}, false, nil)
				if !stale || keep {
					t.Fatalf("resolved queued report: stale=%v keep=%v", stale, keep)
				}
			}
			// Queue retry and fresh digest rendering must agree, including after a previous send attempt.
			for _, tried := range []bool{false, true} {
				if _, ok := s.digestEntryRecheck(t.Context(), report, "", tried); ok != (binding != "same") {
					t.Fatalf("binding=%s tried=%v rendered=%v", binding, tried, ok)
				}
			}
			s.superviseTimes = superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond}
			s.sendDigest(t.Context())
			notice := strings.Join(f.noticesTo("conv1"), "\n")
			if strings.Contains(notice, "todo_repository_links_add") != (binding != "same") {
				t.Fatalf("final delivery binding=%s: %s", binding, notice)
			}
		})
	}
}

func TestMissingDeliverySourceAcknowledgmentAcrossRestart(t *testing.T) {
	for _, acknowledged := range []bool{false, true} {
		t.Run(map[bool]string{false: "unconfirmed retries", true: "confirmed stops"}[acknowledged], func(t *testing.T) {
			st := &memStore{}
			s, _ := newQuietServiceOn(t, st)
			ctx, now := context.Background(), time.Now()
			e := prompts.SuperviseEntry{ID: "todo_legacy", Kind: sigReport, Last: "No delivery PR"}
			g := superviseSignal{Todo: e.ID, Kind: sigReport, Report: upReportBlocked, Key: "missing-delivery-pr:review", At: now}
			stopSupervisionTimers(s)
			s.signal(g)
			out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now)
			if err != nil || len(out) != 1 {
				t.Fatalf("reserve: %v %v", out, err)
			}
			if acknowledged {
				s.ackSupervisePending([]superviseSignal{g})
				s.supervise.dedupMu.Lock()
				key, _ := digestFingerprint(e, g)
				s.ackSupervisionDedupLocked(ctx, []superviseSignal{g}, map[[2]string]string{{g.id(), g.Key}: key})
				s.supervise.dedupMu.Unlock()
				var history map[string]superviseFingerprint
				if _, err := st.Setting(ctx, superviseDedupKey, &history); err != nil || history[key].Key != "" {
					t.Fatalf("ACK did not clear legacy reservation: %+v %v", history, err)
				}
			}
			simulateSupervisionRestart(t, s)
			// Another watch recreates the same source; without ACK it remains a real retry.
			s.signal(g)
			out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(time.Hour))
			want := 1
			if acknowledged {
				want = 0
			}
			if err != nil || len(out) != want {
				t.Fatalf("after restart: got %d want %d err %v", len(out), want, err)
			}
		})
	}
}

func TestDeliveryAssociationResolutionUsesExactDeliveryRole(t *testing.T) {
	for _, role := range []string{repository.LinkRoleDelivery, repository.LinkRoleReference} {
		t.Run(role, func(t *testing.T) {
			st := newContainerWorkspaceMemStore()
			s, _ := newQuietServiceOn(t, st)
			_, link, err := repository.ParseTaskLink(artifactPR)
			if err != nil {
				t.Fatal(err)
			}
			link.Role = role
			st.memRepoStore.mu.Lock()
			st.memRepoStore.sets["todo_example"] = repository.TaskSet{TodoID: "todo_example", Repositories: []repository.TaskRepository{{RepoID: "repo_example", Links: []repository.TaskLink{link}}}}
			st.memRepoStore.mu.Unlock()
			task := Todo{ID: "todo_example"}
			if resolved := s.deliveryAssociationResolved(t.Context(), task, artifactPR); resolved != (role == repository.LinkRoleDelivery) {
				t.Fatalf("role=%s resolved=%v", role, resolved)
			}
			if s.deliveryAssociationResolved(t.Context(), task, "https://github.com/example/project/pull/8") {
				t.Fatal("another PR resolved the rejection")
			}
		})
	}
}

func TestReportingAssociationNoticeRecheckedBeforeDrain(t *testing.T) {
	for _, bound := range []bool{false, true} {
		t.Run(map[bool]string{false: "unresolved delivers", true: "resolved withdraws"}[bound], func(t *testing.T) {
			s, f := reportingWithTask(t)
			agentTasksOn(t, s)
			task := onlyTodo(s)
			task.Supervision = &Supervision{Supervisor: task.Origin}
			g := superviseSignal{Todo: task.ID, Kind: sigReport, Report: upReportBlocked, Key: "association-rejected", At: time.Now(), DeliveryAssociationPR: artifactPR, Detail: "Association repair required"}
			if !s.deliverReportingReport(t.Context(), task, g) {
				t.Fatal("reporting route not used")
			}
			s.relays.mu.Lock()
			queue := append([]relayMsg(nil), s.relays.st.Queue[task.Origin]...)
			s.relays.mu.Unlock()
			if len(queue) != 1 || queue[0].Signals == "" {
				t.Fatal("reporting queue lost association condition")
			}
			if bound {
				s.todos.mu.Lock()
				s.todos.todos[task.ID].PRURL = artifactPR
				s.todos.mu.Unlock()
			}
			idle := proto.Session{SessionID: task.Origin, MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			f.setSessions("server", idle)
			drainRelayTest(t, s, idle)
			stopRelayTimer(s, task.Origin)
			notices := strings.Join(f.noticesTo(task.Origin), "\n")
			if strings.Contains(notices, g.Detail) == bound {
				t.Fatalf("bound=%v notices=%s", bound, notices)
			}
			if n := s.queuedFor(task.Origin); n != 0 {
				t.Fatalf("association notice left queued: %d", n)
			}
		})
	}
}
