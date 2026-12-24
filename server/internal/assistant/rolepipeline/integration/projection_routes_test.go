package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func pipelineRequest(svc *assistant.Service, path, role, language, body string) *httptest.ResponseRecorder {
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	req := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	req.Header.Set(assistantwire.RoleHeader, role)
	req.Header.Set("Accept-Language", language)
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func pipelineResult(t *testing.T, rec *httptest.ResponseRecorder) assistantwire.RolePipelineResponse {
	t.Helper()
	var out assistantwire.RolePipelineResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Summary == nil || out.Pipeline == nil ||
		out.Summary.Revision != int(out.Pipeline.Revision) || out.Summary.State != out.Pipeline.State || out.Summary.Current != out.Pipeline.Current ||
		!out.Summary.UpdatedAt.Equal(out.Pipeline.UpdatedAt) {
		t.Fatalf("inconsistent pipeline response: %d %s", rec.Code, rec.Body.String())
	}
	return out
}

func TestRecoverAliasesRejectRestrictedRolesBeforeEffects(t *testing.T) {
	for _, alias := range []string{"todos", "tasks"} {
		t.Run(alias, func(t *testing.T) {
			hub := &roleTestHub{}
			svc, _, st := newReviewService(t, hub)
			id := createReviewTodo(t, svc, "Recover stage")
			sid := "sess_" + id
			linkReviewAgent(t, svc, id, "server", sid)
			hub.setSessions([]proto.Session{{MachineID: "server", SessionID: sid, Cwd: "/code", Agent: "claude", State: proto.StateIdle}})
			st.seedPipeline(t, id, blockedPipeline(t, id, time.Now().UTC()))
			path := alias + "/" + id + "/pipeline/recover"
			const body = `{"action":"retry_stage","expected_revision":1,"idempotency_key":"retry"}`
			for _, role := range []string{"answer", "readonly"} {
				for _, input := range []string{body, "invalid body"} {
					rec := pipelineRequest(svc, path, role, "en", input)
					if rec.Code != http.StatusForbidden {
						t.Fatalf("role %s: %d %s", role, rec.Code, rec.Body.String())
					}
				}
			}
			st.mu.Lock()
			reads, writes := st.reads[id], st.putCalls[id]
			st.mu.Unlock()
			if reads != 0 || writes != 0 || st.pipelineRevision(id) != 1 || len(hub.sent()) != 0 {
				t.Fatalf("denial reached the pipeline: reads=%d writes=%d sends=%v", reads, writes, hub.sent())
			}
			out := pipelineResult(t, pipelineRequest(svc, path, "full", "en", body))
			if len(hub.sent()) != 1 || hub.sent()[0].SessionID != sid || len(out.Pipeline.RecoveryOps) != 1 || out.Pipeline.RecoveryOps[0].Pending {
				t.Fatalf("full role did not dispatch exactly once: %+v / %+v", out.Pipeline, hub.sent())
			}
			direct := pipelineResult(t, pipelineRequest(svc, alias+"/"+id+"/pipeline", "full", "en", ""))
			if !reflect.DeepEqual(out.Summary, direct.Summary) {
				t.Fatalf("recovery and detail disagree: %+v / %+v", out.Summary, direct.Summary)
			}
		})
	}
}

func TestPipelineHTTPUsesRequestLanguageAndHidesStorageFailures(t *testing.T) {
	svc, _, st := newReviewService(t, &roleTestHub{}) // The account locale is English.
	id := createReviewTodo(t, svc, "Request language")
	st.seedPipeline(t, id, blockedPipeline(t, id, time.Now().UTC()))
	path := "tasks/" + id + "/pipeline/recover"
	assertError := func(rec *httptest.ResponseRecorder, status int, lang i18n.Lang, key string) {
		t.Helper()
		var value struct {
			Error string `json:"error"`
		}
		if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &value) != nil || value.Error != i18n.T(lang, key) || strings.Contains(rec.Body.String(), "storage-private") {
			t.Fatalf("language %s: %d %s", lang, rec.Code, rec.Body.String())
		}
	}
	assertError(pipelineRequest(svc, path, "answer", "ja", "invalid"), http.StatusForbidden, i18n.Ja, "inbox-errors.answer_only")
	assertError(pipelineRequest(svc, path, "full", "ja", "invalid"), http.StatusBadRequest, i18n.Ja, "http-status.bad_request")
	assertError(pipelineRequest(svc, path, "full", "ja", `{"action":"unblock","expected_revision":42}`),
		http.StatusConflict, i18n.Ja, "assistant-role_pipeline.err_revision_conflict")
	st.failPut(errors.New("storage-private"))
	assertError(pipelineRequest(svc, path, "full", "zh-Hans", `{"action":"unblock","expected_revision":1}`),
		http.StatusServiceUnavailable, i18n.ZhHans, "assistant-role_pipeline.err_recovery_failed")
	if st.pipelineRevision(id) != 1 {
		t.Fatal("a failed write changed the document")
	}
	for _, passed := range []bool{false, true} {
		id := createReviewTodo(t, svc, "Review evidence")
		now := time.Now().UTC()
		doc := unpassedPendingReviewPipeline(t, id, now)
		want := "assistant-role_pipeline.reason_pending_review_unconfirmed"
		if passed {
			doc = pendingReviewPipeline(t, id, now, false)
			want = "assistant-role_pipeline.reason_pending_review"
		}
		st.seedPipeline(t, id, doc)
		out := pipelineResult(t, pipelineRequest(svc, "todos/"+id+"/pipeline", "full", "ja", ""))
		if listed := listedPipelineIn(t, svc, "todos", id, "ja"); !reflect.DeepEqual(out.Summary, listed) {
			t.Fatalf("Japanese detail and list differ: %+v / %+v", out.Summary, listed)
		}
		if out.Summary.HumanReason != i18n.T(i18n.Ja, want) {
			t.Fatalf("passed=%t reason=%q", passed, out.Summary.HumanReason)
		}
	}
}

type projectionGateStore struct{ *roleStore }

func (s projectionGateStore) ListTodoStates(_ context.Context, ids []string) (map[string]db.TodoStateRow, error) {
	states := map[string]db.TodoStateRow{}
	for _, id := range ids {
		if id == "task_canonical_pr" || id == "task_dep" {
			states[id] = db.TodoStateRow{State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "idle"}}
		}
	}
	return states, nil
}

func (s projectionGateStore) ListTodoRepositories(_ context.Context, ids []string) (map[string][]repository.TaskRepository, error) {
	bound := make(map[string][]repository.TaskRepository)
	for _, id := range ids {
		if id == "task_pr" || id == "task_canonical_pr" {
			bound[id] = []repository.TaskRepository{{
				RepoID: "repository",
				Links:  []repository.TaskLink{{Kind: "pull_request", Role: repository.LinkRoleDelivery, CanonicalURL: "https://github.com/example/project/pull/1"}},
			}}
		}
	}
	return bound, nil
}

func TestPipelineActionsReadProjectedGatesAndBlockedAnswers(t *testing.T) {
	now := time.Now().UTC()
	var rows []db.TodoRow
	pipelines := map[string][]byte{}
	for _, id := range []string{"task_pr", "task_canonical_pr", "task_parent", "task_dep", "task_first", "task_ask"} {
		row := db.TodoRow{ID: id, Title: id, Origin: "conv1", ItemType: "task", CreatedAt: now.Add(-time.Hour), UpdatedAt: now}
		if id == "task_dep" || id == "task_first" {
			row.PartOf = "task_parent"
		}
		if id == "task_dep" {
			row.After = []string{"task_first"}
		}
		if id == "task_parent" {
			row.RequireAcceptedAfter = true
		}
		rows = append(rows, row)
		var doc assistantwire.RolePipeline
		if err := json.Unmarshal(needsUserPipeline(t, id, "sess_"+id, now), &doc); err != nil {
			t.Fatal(err)
		}
		doc.RecoveryOps = []assistantwire.RolePipelineRecoveryOp{{
			Key: "previous", Action: assistantwire.RolePipelineRecoveryActionRetryStage, Revision: doc.Revision, At: now, DocCreatedAt: doc.CreatedAt,
		}}
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		pipelines[id] = raw
	}
	st := projectionGateStore{newRoleStore(rows, nil, pipelines)}
	on, off := true, false
	if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), "assistant.acceptance", map[string]any{
		"task_ask": map[string]any{"outcome": "decide", "conclusion": true, "asked_at": now.Add(-time.Minute), "accepted_at": now, "chosen": "Continue",
			"answer_receipt": map[string]string{"delivery": "blocked", "choice": "Continue"}},
	}); err != nil {
		t.Fatal(err)
	}
	hub := &roleTestHub{}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant"})
	for _, alias := range []string{"todos", "tasks"} {
		for _, id := range []string{"task_pr", "task_canonical_pr", "task_dep", "task_ask"} {
			want := assistantwire.RolePipelineEffectiveStateTaskWaiting
			if id == "task_ask" {
				want = assistantwire.RolePipelineEffectiveStateNeedsUser
			}
			path := alias + "/" + id + "/pipeline"
			listed := listedPipeline(t, svc, alias, id)
			out := pipelineResult(t, pipelineRequest(svc, path, "full", "en", ""))
			if out.Summary.EffectiveState != want || !reflect.DeepEqual(listed, out.Summary) {
				t.Fatalf("%s want %s, list=%+v direct=%+v", path, want, listed, out.Summary)
			}
			replay := pipelineResult(t, pipelineRequest(svc, path+"/recover", "full", "en", `{"action":"retry_stage","idempotency_key":"previous"}`))
			if !replay.Replayed || !reflect.DeepEqual(replay.Summary, listed) {
				t.Fatalf("%s replay differs from list: %+v / %+v", path, replay.Summary, listed)
			}
			for _, action := range []struct{ route, body string }{
				{"/recover", `{"action":"retry_stage","expected_revision":1}`},
				{"/recover", `{"action":"unblock","expected_revision":1}`},
				{"/hot-swap", `{"role":"@dev","expected_revision":1}`},
			} {
				rec := pipelineRequest(svc, path+action.route, "full", "en", action.body)
				if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "pipeline_action_not_allowed") || st.pipeRevForTest(id) != 1 || len(hub.sent()) != 0 {
					t.Fatalf("%s%s: %d %s", path, action.route, rec.Code, rec.Body.String())
				}
			}
		}
	}
}

func listedPipeline(t *testing.T, svc *assistant.Service, alias, id string) *assistantwire.RolePipelineSummary {
	t.Helper()
	return listedPipelineIn(t, svc, alias, id, "en")
}

func listedPipelineIn(t *testing.T, svc *assistant.Service, alias, id, lang string) *assistantwire.RolePipelineSummary {
	t.Helper()
	rec := pipelineRequest(svc, alias, "full", lang, "")
	var list map[string]json.RawMessage
	var rows []struct {
		ID       string                             `json:"id"`
		Pipeline *assistantwire.RolePipelineSummary `json:"role_pipeline"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil || json.Unmarshal(list[alias], &rows) != nil {
		t.Fatalf("%s list: %d %s", alias, rec.Code, rec.Body.String())
	}
	for _, row := range rows {
		if row.ID == id && row.Pipeline != nil {
			return row.Pipeline
		}
	}
	t.Fatalf("missing %s in %s: %s", id, alias, rec.Body.String())
	return nil
}

type failedProjectionStore struct {
	*roleStore
	source string
}

func (s failedProjectionStore) Setting(ctx context.Context, key string, v any) (bool, error) {
	if key == "assistant.acceptance" && s.source == "decisions" {
		return false, errors.New("private decision read error")
	}
	return s.roleStore.Setting(ctx, key, v)
}

func (s failedProjectionStore) ListTodoStates(context.Context, []string) (map[string]db.TodoStateRow, error) {
	if s.source == "state" {
		return nil, errors.New("private state read error")
	}
	return nil, nil
}

func (s failedProjectionStore) ListTodoRepositories(context.Context, []string) (map[string][]repository.TaskRepository, error) {
	if s.source == "repositories" {
		return nil, errors.New("private repository read error")
	}
	return nil, nil
}

func TestPipelineProjectionReadFailuresRejectActionsBeforeEffects(t *testing.T) {
	for _, source := range []string{"state", "repositories", "decisions"} {
		t.Run(source, func(t *testing.T) {
			const id = "task_unreadable"
			now := time.Now().UTC()
			rows := []db.TodoRow{{ID: id, Title: id, Origin: "conv1", ItemType: "task", CreatedAt: now, UpdatedAt: now}}
			st := failedProjectionStore{newRoleStore(rows, nil, map[string][]byte{id: needsUserPipeline(t, id, "session", now)}), source}
			on, off := true, false
			if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off}); err != nil {
				t.Fatal(err)
			}
			hub := &roleTestHub{}
			svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant"})
			for _, alias := range []string{"todos", "tasks"} {
				path := alias + "/" + id + "/pipeline"
				check := func(route, body string) {
					t.Helper()
					res := pipelineRequest(svc, path+route, "full", "ja", body)
					if res.Code != http.StatusServiceUnavailable || !strings.Contains(res.Body.String(), "pipeline_projection_unavailable") ||
						!strings.Contains(res.Body.String(), i18n.T(i18n.Ja, "assistant-role_pipeline.err_projection_unavailable")) || strings.Contains(res.Body.String(), "private") {
						t.Fatalf("%s%s %s: %d %s", path, route, body, res.Code, res.Body.String())
					}
					if st.pipeRevForTest(id) != 1 || len(hub.sent()) != 0 {
						t.Fatalf("unavailable facts allowed changes: %s%s %s", path, route, body)
					}
				}
				check("", "")
				for _, action := range assistantwire.RolePipelineRecoveryKinds {
					check("/recover", `{"action":"`+string(action)+`","expected_revision":1}`)
				}
				check("/hot-swap", `{"role":"@dev","expected_revision":1}`)
			}
		})
	}
}
