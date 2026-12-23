package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func autoReviewAcceptWorker(now time.Time) proto.Session {
	return proto.Session{
		SessionID: arWorkerSess, MachineID: "box", Cwd: arWorktree, WorkspaceCwd: arWorktree,
		RepoRoot: arRepoRoot, Worktree: arWorktree, Launcher: "claude", Agent: "claude",
		Model: "claude-opus-5-5", Status: proto.StatusIdle, UpdatedAt: now,
	}
}

func autoReviewSeed(t *testing.T, id, state string, started, deadline, ended time.Time, outcome assistantwire.AutoReviewOutcome, errText string, round int) json.RawMessage {
	t.Helper()
	doc := map[string]any{
		"id": id, "state": state, "work": started.Format(time.RFC3339Nano), "round": round,
		"machine_id": "box", "cwd": arWorktree, "launcher": "codex", "model": "gpt-5",
		"started_at": started, "outcome": outcome, "error": errText,
	}
	if !deadline.IsZero() {
		doc["deadline_at"] = deadline
	}
	if !ended.IsZero() {
		doc["ended_at"] = ended
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func acceptAutoReview(t *testing.T, svc *assistant.Service, args map[string]any) (string, bool) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	res := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: arMainConv, Name: "task_review", Arguments: raw})
	var parts []string
	for _, c := range res.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n"), res.IsError
}

func autoReviewAcceptChecks() []map[string]any {
	return []map[string]any{{"criterion": "Unit tests pass", "met": true, "evidence": "go test ./... passed"}}
}

func TestAutoReviewAcceptGateRefusesSilentAcceptance(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name     string
		state    string
		started  time.Time
		deadline time.Time
		ended    time.Time
		outcome  assistantwire.AutoReviewOutcome
		errText  string
		want     string
	}{
		{"running active", "running", now.Add(-time.Minute), now.Add(29 * time.Minute), time.Time{}, "", "", "independent auto-review is still running"},
		{"running expired", "running", now.Add(-2 * time.Hour), now.Add(-time.Hour), time.Time{}, "", "", "independent auto-review is still running"},
		{"failed current round", "failed", now.Add(-5 * time.Minute), time.Time{}, now.Add(-4 * time.Minute), assistantwire.AutoReviewOutcomeTimedOut, "review timeout", "independent auto-review is failed"},
		{"blocking current round", "blocking", now.Add(-5 * time.Minute), time.Time{}, now.Add(-4 * time.Minute), assistantwire.AutoReviewOutcomeBlocking, "", "independent auto-review is blocking"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := autoReviewSeed(t, "rv_"+strings.ReplaceAll(tc.name, " ", "_"), tc.state, tc.started, tc.deadline, tc.ended, tc.outcome, tc.errText, 0)
			svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, raw)
			text, failed := acceptAutoReview(t, svc, map[string]any{
				"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks(),
			})
			if !failed || !strings.Contains(text, tc.want) {
				t.Fatalf("bare accepted was not refused with %q: isErr=%v text=%s", tc.want, failed, text)
			}
			ar, ok := st.persistedAutoReview(arTodoID)
			if !ok || ar["state"] != tc.state {
				t.Fatalf("refused acceptance mutated auto-review: %+v", ar)
			}
		})
	}
}

func TestAutoReviewAcceptGateAllowsExplicitDispositions(t *testing.T) {
	now := time.Now().UTC()
	failed := autoReviewSeed(t, "rv_failed", "failed", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute), assistantwire.AutoReviewOutcomeTimedOut, "timeout", 0)
	blocking := autoReviewSeed(t, "rv_blocking", "blocking", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute), assistantwire.AutoReviewOutcomeBlocking, "", 0)
	clean := autoReviewSeed(t, "rv_clean", "clean", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute), assistantwire.AutoReviewOutcomeClean, "", 0)

	t.Run("failed review with user_check", func(t *testing.T) {
		svc, _, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, failed)
		if text, isErr := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "user_check": true, "note": "owner verifies", "checks": autoReviewAcceptChecks(),
		}); isErr {
			t.Fatalf("user_check disposition refused: %s", text)
		}
	})
	t.Run("failed review with explicit reason rationale", func(t *testing.T) {
		svc, _, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, failed)
		if text, isErr := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "reason": "reviewer timed out; manually verified the diff", "note": "ok", "checks": autoReviewAcceptChecks(),
		}); isErr {
			t.Fatalf("explicit rationale disposition refused: %s", text)
		}
	})
	t.Run("blocking review with linked follow-up and deferred scope", func(t *testing.T) {
		svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, blocking)
		st.mu.Lock()
		st.todos = append(st.todos, db.TodoRow{
			ID: "todo_ar_follow", Title: "Follow up validation", PartOf: arTodoID, Origin: arMainConv,
			CreatedAt: now, UpdatedAt: now,
		})
		st.mu.Unlock()
		if text, isErr := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "split remaining validation",
			"deferred_scope": "Validate production release", "follow_up_todo_id": "todo_ar_follow", "checks": autoReviewAcceptChecks(),
		}); isErr {
			t.Fatalf("linked follow-up disposition refused: %s", text)
		}
	})
	t.Run("clean review normal path", func(t *testing.T) {
		svc, _, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, clean)
		if text, isErr := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "verified clean review", "checks": autoReviewAcceptChecks(),
		}); isErr {
			t.Fatalf("clean review normal path refused: %s", text)
		}
	})
	t.Run("cannot outcome normal path", func(t *testing.T) {
		svc, _, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, failed)
		if text, isErr := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "outcome": "cannot", "reason": "not possible", "note": "cannot complete",
		}); isErr {
			t.Fatalf("cannot outcome normal path refused: %s", text)
		}
	})
}
