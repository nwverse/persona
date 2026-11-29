package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

func concernTodo(t *testing.T, s *Service, title, origin string) Todo {
	t.Helper()
	td := createRequestAndPiece(t, s, origin, title, "", "", nil)
	s.todos.mu.Lock()
	cur := s.todos.todos[td.ID]
	cur.Kind = db.KindConcern
	out := copyTodoLocked(cur)
	s.todos.mu.Unlock()
	return out
}

func TestConcernParentCloseoutWakesMainAndNeedsConcernReport(t *testing.T) {
	s, f := newTodoReadyService(t, &memStore{})
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	setSettings(t, s, func(v *Settings) { v.Main, v.Leaders = "conv1", []string{"lead1"} })
	ctx := context.Background()

	parent := concernTodo(t, s, "Will the release be delayed?", "lead1")
	child := createRequestAndPiece(t, s, "lead1", "Check the release gate", "", parent.ID, nil)
	if _, err := s.editTodo(ctx, child.ID, dbTodoDoneEdit(true)); err != nil {
		t.Fatal(err)
	}
	if _, ok := pendingParentCloseout(s, parent.ID); !ok {
		t.Fatal("completed concern child did not queue parent_closeout")
	}
	if got := todoNow(s, parent.ID); got.DoneAt != nil {
		t.Fatal("concern was auto-closed by the child completion")
	}

	sendPendingPRConflicts(s)
	toMain := sendsToConversation(f, "conv1")
	if len(toMain) != 1 || strings.Contains(strings.Join(toMain, "\n"), "todo_complete") {
		t.Fatalf("concern closeout to main = %q", toMain)
	}
	if got := sendsToConversation(f, "lead1"); len(got) != 0 {
		t.Fatalf("concern closeout routed to a leader: %q", got)
	}
	for _, want := range []string{"signal=" + sigParentCloseout, "concern_report"} {
		if !strings.Contains(toMain[0], want) {
			t.Errorf("concern closeout missing %q:\n%s", want, toMain[0])
		}
	}
	s.maybeEmitParentCloseout(ctx, todoNow(s, parent.ID))
	if _, ok := pendingParentCloseout(s, parent.ID); ok {
		t.Fatal("the same concern closeout was queued twice")
	}

	// The reopen generation is a new idempotence key; the same completed child set can wake again.
	reopened := time.Now().UTC()
	s.todos.mu.Lock()
	s.todos.todos[parent.ID].ReopenedAt = &reopened
	s.todos.mu.Unlock()
	s.resetParentCloseoutWake(ctx, parent.ID)
	s.maybeEmitParentCloseout(ctx, todoNow(s, parent.ID))
	if _, ok := pendingParentCloseout(s, parent.ID); !ok {
		t.Fatal("reopened concern did not get a new closeout generation")
	}
}

func TestConcernWakeCopyNeverUsesOrdinaryCompletion(t *testing.T) {
	children := []prompts.ParentCloseoutChild{{ID: "todo_child", Title: "Check the gate", PRs: []string{"https://github.com/example/app/pull/42"}}}
	for _, locale := range []string{"zh-Hans", "en", "ja"} {
		parent := prompts.RenderParentCloseoutWake(prompts.ParentCloseoutWake{
			Language: answerLanguage(locale), Concern: true, Children: children,
		})
		merged := prompts.RenderPRMergedWake(prompts.PRMergedWake{
			Language: answerLanguage(locale), Concern: true, PRURL: "https://github.com/example/app/pull/42",
		})
		for _, text := range []string{parent, merged} {
			if !strings.Contains(text, "concern_report") || strings.Contains(text, "todo_complete") || strings.Contains(text, "task_review(accepted)") {
				t.Fatalf("%s concern copy has the wrong closeout contract:\n%s", locale, text)
			}
		}
	}
}

func TestConcernDirectDeliveryPRMergeWakesMain(t *testing.T) {
	for _, role := range []string{repository.LinkRoleDelivery, ""} {
		t.Run("role="+role, func(t *testing.T) {
			st := &todoReadyRepoStore{memStore: &memStore{}}
			s, f := newTodoReadyService(t, st)
			s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
			setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
			ctx, now := context.Background(), time.Now()
			concern := concernTodo(t, s, "Will the release be delayed?", "conv1")
			const pr = "https://github.com/example/app/pull/77"
			st.setRepo(concern.ID, repository.TaskSet{TodoID: concern.ID, Repositories: []repository.TaskRepository{{
				Links: []repository.TaskLink{{Kind: "pull_request", CanonicalURL: pr, Role: role}},
			}}})
			forge := &prsForge{byNumber: map[int]TodoPRStatus{77: {State: "open", HeadOID: "h"}}}
			s.deploy.forge = forge
			s.sweepPRStatuses(ctx, now)
			if forge.calls[77] == 0 {
				t.Fatal("concern delivery PR was not followed")
			}
			forge.byNumber[77] = TodoPRStatus{State: "merged", HeadOID: "h"}
			s.sweepPRStatuses(ctx, now.Add(deployRecheck))
			if _, ok := pendingPRMerged(s, concern.ID, pr); !ok {
				t.Fatalf("merged concern PR did not queue sigPRMerged: %v", pendingKinds(s, concern.ID))
			}
			if got := todoNow(s, concern.ID); got.DoneAt != nil {
				t.Fatal("concern was auto-closed by its merged PR")
			}
			sendPendingPRConflicts(s)
			notices := sendsToConversation(f, "conv1")
			if len(notices) != 1 || !strings.Contains(notices[0], "concern_report") ||
				strings.Contains(notices[0], "task_review(accepted)") || strings.Contains(notices[0], "todo_complete") {
				t.Fatalf("concern PR wake = %q", notices)
			}
			s.sweepPRStatuses(ctx, now.Add(2*deployRecheck))
			if _, ok := pendingPRMerged(s, concern.ID, pr); ok {
				t.Fatal("the same concern PR merge was queued twice")
			}
			reopened := now.Add(2 * deployRecheck).UTC()
			s.todos.mu.Lock()
			s.todos.todos[concern.ID].ReopenedAt = &reopened
			s.todos.mu.Unlock()
			s.sweepPRStatuses(ctx, now.Add(3*deployRecheck))
			if _, ok := pendingPRMerged(s, concern.ID, pr); !ok {
				b := &s.supervise
				b.mu.Lock()
				t.Logf("pending after reopen: %+v", b.pending)
				b.mu.Unlock()
				t.Fatal("reopened concern PR merge did not produce a new generation wake")
			}
		})
	}
}

func TestConcernPRMergeSkipsReferenceAndUnfinishedChild(t *testing.T) {
	st := &todoReadyRepoStore{memStore: &memStore{}}
	s, _ := newTodoReadyService(t, st)
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	ctx, now := context.Background(), time.Now()
	concern := concernTodo(t, s, "Check the release", "conv1")
	const pr = "https://github.com/example/app/pull/78"
	st.setRepo(concern.ID, repository.TaskSet{TodoID: concern.ID, Repositories: []repository.TaskRepository{{
		Links: []repository.TaskLink{{Kind: "pull_request", CanonicalURL: pr, Role: repository.LinkRoleReference}},
	}}})
	s.deploy.forge = &prsForge{byNumber: map[int]TodoPRStatus{78: {State: "merged", HeadOID: "h"}}}
	s.sweepPRStatuses(ctx, now)
	if _, ok := pendingPRMerged(s, concern.ID, pr); ok {
		t.Fatal("reference PR merge woke the concern")
	}

	st.setRepo(concern.ID, repository.TaskSet{TodoID: concern.ID, Repositories: []repository.TaskRepository{{
		Links: []repository.TaskLink{{Kind: "pull_request", CanonicalURL: pr, Role: repository.LinkRoleDelivery}},
	}}})
	child := createRequestAndPiece(t, s, "conv1", "Finish the verification", "", concern.ID, nil)
	s.deploy.forge = &prsForge{byNumber: map[int]TodoPRStatus{78: {State: "merged", HeadOID: "h"}}}
	s.sweepPRStatuses(ctx, now.Add(2*deployRecheck))
	if _, ok := pendingPRMerged(s, concern.ID, pr); ok {
		t.Fatalf("unfinished concern child did not block the PR wake: %v (child %s)", pendingKinds(s, concern.ID), child.ID)
	}
}
