package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupervisorReviewOptionalPRHeadOID(t *testing.T) {
	const prURL = "https://github.com/example/demo/pull/42"
	observedSHA := strings.Repeat("a", 40)
	otherSHA := strings.Repeat("b", 40)

	t.Run("omitted head_oid without observation accepts and marks version_unverified", func(t *testing.T) {
		fx := newDispositionFixture(t)
		fx.seedTodo(db.TodoRow{ID: "todo_unobs", Title: "Review PR", Origin: "conv1"}, &db.TodoSupervisionRow{
			TodoID: "todo_unobs", Supervisor: "conv1", SupervisorSource: "manual", State: "pending_review",
			DoneWhen: []string{"PR reviewed"},
		})
		res := fx.tool("conv1", "task_review", map[string]any{
			"todo_id": "todo_unobs",
			"verdict": "accepted",
			"note":    "Looks good",
			"checks": []map[string]any{{
				"criterion": "PR reviewed",
				"met":       true,
				"artifacts": []map[string]any{{"kind": "pr", "url": prURL}},
			}},
		})
		if res.IsError {
			t.Fatalf("accepted without head_oid refused: %+v", res)
		}
		if strings.Contains(res.Content[0].Text, "ignored invalid PR head_oid") {
			t.Fatalf("omitted head_oid should not emit malformed warning: %s", res.Content[0].Text)
		}
		fx.store.mu.Lock()
		sup := fx.store.sups["todo_unobs"]
		fx.store.mu.Unlock()
		if len(sup.Criteria) != 1 || len(sup.Criteria[0].Artifacts) != 1 {
			t.Fatalf("saved criteria = %+v", sup.Criteria)
		}
		art := sup.Criteria[0].Artifacts[0]
		if art.HeadOid != "" || !art.VersionUnverified {
			t.Fatalf("saved artifact = %+v, want empty HeadOid and VersionUnverified=true", art)
		}
		// Downstream verification must never classify an unverified-version PR artifact as verified.
		listCrit := records.ListCriteria(sup.Criteria)
		if len(listCrit) != 1 || listCrit[0].Verification != assistantwire.TodoStoryVerificationUnknown {
			t.Fatalf("ListCriteria verification = %+v, want unknown", listCrit)
		}
		if prog := records.StoryProgress(sup.Criteria, sup.DoneWhen, nil); prog != nil {
			t.Fatalf("StoryProgress must not treat unverified artifact as verified progress: %+v", prog)
		}
		// todo_get shows version_unverified and never projects observed_state=merged.
		getRes := fx.tool("conv1", "todo_get", map[string]any{"id": "todo_unobs"})
		if getRes.IsError || !strings.Contains(getRes.Content[0].Text, `"version_unverified":true`) {
			t.Fatalf("todo_get missing version_unverified: %+v", getRes)
		}
		if strings.Contains(getRes.Content[0].Text, `"observed_state":"merged"`) {
			t.Fatalf("todo_get projected merged on unverified artifact: %s", getRes.Content[0].Text)
		}
	})

	t.Run("omitted head_oid fills from existing observed PR state", func(t *testing.T) {
		fx := newDispositionFixture(t)
		now := time.Now().UTC()
		mustSeedSetting(t, fx.store.PutSetting(t.Context(), db.TodoStagesKey, map[string]any{
			"todo_obs": map[string]any{"pr_status": stages.TodoPRStatus{URL: prURL, State: "open", HeadOID: observedSHA, CheckedAt: now}},
		}))
		fx.seedTodo(db.TodoRow{ID: "todo_obs", Title: "Review PR", Origin: "conv1"}, &db.TodoSupervisionRow{
			TodoID: "todo_obs", Supervisor: "conv1", SupervisorSource: "manual", State: "pending_review",
			DoneWhen: []string{"PR reviewed"},
		})
		res := fx.tool("conv1", "task_review", map[string]any{
			"todo_id": "todo_obs",
			"verdict": "accepted",
			"note":    "Looks good",
			"checks": []map[string]any{{
				"criterion": "PR reviewed",
				"met":       true,
				"artifacts": []map[string]any{{"kind": "pr", "url": prURL}},
			}},
		})
		if res.IsError {
			t.Fatalf("accepted with observed head refused: %+v", res)
		}
		fx.store.mu.Lock()
		art := fx.store.sups["todo_obs"].Criteria[0].Artifacts[0]
		fx.store.mu.Unlock()
		if art.HeadOid != observedSHA || art.VersionUnverified {
			t.Fatalf("saved artifact = %+v, want observed HeadOid %q and VersionUnverified=false", art, observedSHA)
		}
	})

	t.Run("malformed head_oid is ignored with receipt reminder and falls back to omitted handling", func(t *testing.T) {
		fx := newDispositionFixture(t)
		fx.seedTodo(db.TodoRow{ID: "todo_bad_sha", Title: "Review PR", Origin: "conv1"}, &db.TodoSupervisionRow{
			TodoID: "todo_bad_sha", Supervisor: "conv1", SupervisorSource: "manual", State: "pending_review",
			DoneWhen: []string{"PR reviewed"},
		})
		res := fx.tool("conv1", "task_review", map[string]any{
			"todo_id": "todo_bad_sha",
			"verdict": "accepted",
			"note":    "Looks good",
			"checks": []map[string]any{{
				"criterion": "PR reviewed",
				"met":       true,
				"artifacts": []map[string]any{{"kind": "pr", "url": prURL, "head_oid": "not-a-sha"}},
			}},
		})
		if res.IsError {
			t.Fatalf("malformed head_oid should be ignored rather than refused: %+v", res)
		}
		if !strings.Contains(res.Content[0].Text, "ignored invalid PR head_oid") {
			t.Fatalf("receipt missing invalid head_oid reminder: %s", res.Content[0].Text)
		}
		fx.store.mu.Lock()
		art := fx.store.sups["todo_bad_sha"].Criteria[0].Artifacts[0]
		fx.store.mu.Unlock()
		if art.HeadOid != "" || !art.VersionUnverified {
			t.Fatalf("saved artifact = %+v, want empty HeadOid and VersionUnverified=true", art)
		}
	})

	t.Run("valid head_oid disagreeing with observed open PR preserves mismatch detection", func(t *testing.T) {
		fx := newDispositionFixture(t)
		now := time.Now().UTC()
		mustSeedSetting(t, fx.store.PutSetting(t.Context(), db.TodoStagesKey, map[string]any{
			"todo_mismatch": map[string]any{"pr_status": stages.TodoPRStatus{URL: prURL, State: "open", HeadOID: observedSHA, CheckedAt: now}},
		}))
		fx.seedTodo(db.TodoRow{ID: "todo_mismatch", Title: "Review PR", Origin: "conv1"}, &db.TodoSupervisionRow{
			TodoID: "todo_mismatch", Supervisor: "conv1", SupervisorSource: "manual", State: "pending_review",
			DoneWhen: []string{"PR reviewed"},
		})
		res := fx.tool("conv1", "task_review", map[string]any{
			"todo_id": "todo_mismatch",
			"verdict": "accepted",
			"note":    "Checked older commit",
			"checks": []map[string]any{{
				"criterion": "PR reviewed",
				"met":       true,
				"artifacts": []map[string]any{{"kind": "pr", "url": prURL, "head_oid": otherSHA}},
			}},
		})
		if res.IsError {
			t.Fatalf("valid differing head_oid refused: %+v", res)
		}
		fx.store.mu.Lock()
		art := fx.store.sups["todo_mismatch"].Criteria[0].Artifacts[0]
		fx.store.mu.Unlock()
		if art.HeadOid != otherSHA || art.VersionUnverified {
			t.Fatalf("saved artifact = %+v, want preserved %q and VersionUnverified=false", art, otherSHA)
		}
		getRes := fx.tool("conv1", "todo_get", map[string]any{"id": "todo_mismatch"})
		if getRes.IsError || !strings.Contains(getRes.Content[0].Text, `"stale":true`) {
			t.Fatalf("mismatched valid head_oid should project stale: %+v", getRes)
		}
	})
}

func TestLeaderReviewOptionalPRHeadOID(t *testing.T) {
	const prURL = "https://github.com/example/demo/pull/77"
	fx := leaderReworkFixture(t, func(context.Context) error { return nil })
	fx.store.mu.Lock()
	sup := fx.store.sups["todo_worker"]
	sup.DoneWhen = []string{"PR ready"}
	fx.store.sups["todo_worker"] = sup
	fx.store.mu.Unlock()

	raw, _ := json.Marshal(map[string]any{
		"todo_id": "todo_worker",
		"verdict": "accepted",
		"note":    "Verified worker PR",
		"checks": []map[string]any{{
			"criterion": "PR ready",
			"met":       true,
			"artifacts": []map[string]any{{"kind": "pr", "url": prURL, "head_oid": "bad-sha"}},
		}},
	})
	res := callAgentTool(t, fx.s, "box", "lead_sess", "task_review", raw)
	if res.IsError {
		t.Fatalf("leader accept with malformed/optional head_oid refused: %+v", res)
	}
	if !strings.Contains(res.Content[0].Text, "ignored invalid PR head_oid") {
		t.Fatalf("leader receipt missing invalid head_oid reminder: %s", res.Content[0].Text)
	}
	fx.store.mu.Lock()
	saved := fx.store.sups["todo_worker"]
	fx.store.mu.Unlock()
	if len(saved.Criteria) != 1 || len(saved.Criteria[0].Artifacts) != 1 {
		t.Fatalf("leader saved criteria = %+v", saved.Criteria)
	}
	art := saved.Criteria[0].Artifacts[0]
	if art.HeadOid != "" || !art.VersionUnverified {
		t.Fatalf("leader saved artifact = %+v, want empty HeadOid and VersionUnverified=true", art)
	}
}

func TestWorkerReportOptionalPRHeadOID(t *testing.T) {
	const prURL = "https://github.com/example/demo/pull/88"
	fx := newDispositionFixture(t)
	fx.s = assistant.New(assistant.Options{
		Hub:     fx.hub,
		Devices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: fx.hub},
		Store:   func() assistant.Store { return fx.store },
		Logf:    func(string, ...any) {},
	})
	now := time.Now().UTC()
	fx.hub.setSessions("box", proto.Session{SessionID: "worker_sess", MachineID: "box", Status: proto.StatusWorking, Agent: "claude", Cwd: "/code/app"})
	fx.seedTodo(db.TodoRow{ID: "todo_rep", Title: "Audit", Origin: "conv1"}, &db.TodoSupervisionRow{
		TodoID: "todo_rep", Supervisor: "conv1", SupervisorSource: "manual", DoneWhen: []string{"Check the PR"},
	})
	fx.store.mu.Lock()
	fx.store.agents = append(fx.store.agents, db.TodoAgentRow{TodoID: "todo_rep", MachineID: "box", SessionID: "worker_sess", Source: "worker", LinkedAt: now})
	fx.store.mu.Unlock()

	report := func(fields string) proto.ToolResult {
		t.Helper()
		return callAgentTool(t, fx.s, "box", "worker_sess", "report_to_supervisor", json.RawMessage(`{"text":"PR ready",`+fields+`}`))
	}

	// 1. Omitted head_oid without observation succeeds and marks version_unverified.
	res := report(`"kind":"progress","phase":"working","criteria":[{"number":1,"state":"met","artifacts":[{"kind":"pr","url":"` + prURL + `"}]}]`)
	checkWorkerReport(t, res, "")
	if strings.Contains(res.Content[0].Text, "ignored invalid PR head_oid") {
		t.Fatalf("omitted head_oid emitted unexpected warning: %s", res.Content[0].Text)
	}
	fx.store.mu.Lock()
	row := fx.store.sups["todo_rep"]
	fx.store.mu.Unlock()
	if len(row.Criteria) != 1 || len(row.Criteria[0].Artifacts) != 1 || !row.Criteria[0].Artifacts[0].VersionUnverified || row.Criteria[0].Artifacts[0].HeadOid != "" {
		t.Fatalf("worker saved criteria = %+v", row.Criteria)
	}

	// 2. Malformed head_oid is ignored with reminder in worker report receipt.
	res = report(`"kind":"progress","phase":"working","criteria":[{"number":1,"state":"met","artifacts":[{"kind":"pr","url":"` + prURL + `","head_oid":"not-hex"}]}]`)
	checkWorkerReport(t, res, "")
	if !strings.Contains(res.Content[0].Text, "ignored invalid PR head_oid") {
		t.Fatalf("worker receipt missing invalid head_oid reminder: %s", res.Content[0].Text)
	}
	fx.store.mu.Lock()
	row = fx.store.sups["todo_rep"]
	fx.store.mu.Unlock()
	if !row.Criteria[0].Artifacts[0].VersionUnverified || row.Criteria[0].Artifacts[0].HeadOid != "" {
		t.Fatalf("worker malformed head_oid artifact = %+v", row.Criteria[0].Artifacts[0])
	}
}
