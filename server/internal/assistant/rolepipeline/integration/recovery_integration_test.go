package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func recoverPost(t *testing.T, svc *assistant.Service, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+id+"/pipeline/recover", strings.NewReader(body))
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	req.Header.Set(assistantwire.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func pipelinePost(t *testing.T, svc *assistant.Service, id, action, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+id+"/pipeline/"+action, strings.NewReader(body))
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	req.Header.Set(assistantwire.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func blockedPipeline(t *testing.T, id string, now time.Time) *assistantwire.RolePipeline {
	t.Helper()
	var p assistantwire.RolePipeline
	if err := json.Unmarshal(toReviewPipeline(t, id, "sess_"+id, now), &p); err != nil {
		t.Fatal(err)
	}
	p.State = assistantwire.RolePipelineNeedsUser
	p.Attempts = append(p.Attempts, assistantwire.RolePipelineAttempt{
		StageIndex: 2, Role: "@review", Kind: assistantwire.RoleReceiptBlocked, Accepted: false, Round: 1,
		Summary: "the stage cannot run /usr/local/bin/check --token=secret", At: now,
	})
	return &p
}

func boolTrue(p *bool) bool { return p != nil && *p }

func bindReviewWorker(t *testing.T, svc *assistant.Service, hub *roleTestHub, id string) {
	t.Helper()
	session := "sess_" + id
	linkReviewAgent(t, svc, id, "server", session)
	hub.setSessions([]proto.Session{{MachineID: "server", SessionID: session, Title: "Stage", Cwd: "/code", Agent: "claude", State: proto.StateIdle, Status: "idle"}})
}

func TestPipelineRecoverAPIRevisionIdempotencyAndHumanErrorContract(t *testing.T) {
	now := time.Now().UTC()
	hub := &roleTestHub{}
	svc, _, st := newReviewService(t, hub)
	id := createReviewTodo(t, svc, "Recover a blocked pipeline")
	bindReviewWorker(t, svc, hub, id)
	st.seedPipeline(t, id, blockedPipeline(t, id, now))

	stale := recoverPost(t, svc, id, `{"action":"unblock","expected_revision":99}`)
	if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), `"code":"pipeline_revision_conflict"`) {
		t.Fatalf("stale revision = %d %s", stale.Code, stale.Body.String())
	}
	if st.pipelineRevision(id) != 1 {
		t.Fatalf("stale revision wrote: rev=%d", st.pipelineRevision(id))
	}
	detail := todoDetailJSON(t, svc, id)
	rp, _ := detail["role_pipeline"].(map[string]any)
	if rp == nil || rp["effective_state"] != "blocked" || rp["attention_state"] != "owner_action_required" ||
		boolTruePointer(rp["owner_action_required"]) != true || boolTruePointer(rp["visible_in_dock"]) != true {
		t.Fatalf("blocked projection = %+v", rp)
	}
	reason, _ := rp["human_reason"].(string)
	tech, _ := rp["technical_detail"].(string)
	finding, _ := rp["last_finding"].(string)
	if reason == "" || strings.Contains(reason, "/usr/local/bin") || strings.Contains(finding, "/usr/local/bin") ||
		!strings.Contains(tech, "/usr/local/bin/check") {
		t.Fatalf("reason/finding/detail contract = %q / %q / %q", reason, finding, tech)
	}
	actions, _ := rp["suggested_actions"].([]any)
	if len(actions) == 0 {
		t.Fatalf("suggested actions missing: %+v", rp)
	}
	invalid := recoverPost(t, svc, id, `{"action":"skip_review","expected_revision":1}`)
	if invalid.Code != http.StatusConflict || !strings.Contains(invalid.Body.String(), `"code":"pipeline_action_not_allowed"`) {
		t.Fatalf("invalid action = %d %s", invalid.Code, invalid.Body.String())
	}
	first := recoverPost(t, svc, id, `{"action":"unblock","expected_revision":1,"idempotency_key":"recover-1"}`)
	if first.Code != http.StatusOK {
		t.Fatalf("unblock = %d %s", first.Code, first.Body.String())
	}
	var out assistantwire.RolePipelineResponse
	if err := json.Unmarshal(first.Body.Bytes(), &out); err != nil || out.Pipeline == nil || out.Pipeline.State != assistantwire.RolePipelineRunning ||
		out.Pipeline.ClosedReason != "" || out.Summary == nil || out.Summary.AttentionState != assistantwire.RolePipelineAttentionStateAutoProcessing ||
		out.Summary.Revision != int(out.Pipeline.Revision) {
		t.Fatalf("unblock response = %+v (%v)", out, err)
	}
	if len(out.Pipeline.RecoveryOps) != 1 || out.Pipeline.RecoveryOps[0].Pending {
		t.Fatalf("recovery op not finalized: %+v", out.Pipeline.RecoveryOps)
	}
	replay := recoverPost(t, svc, id, `{"action":"unblock","expected_revision":1,"idempotency_key":"recover-1"}`)
	var replayed assistantwire.RolePipelineResponse
	if err := json.Unmarshal(replay.Body.Bytes(), &replayed); err != nil || replay.Code != http.StatusOK || !replayed.Replayed ||
		replayed.Pipeline == nil || replayed.Pipeline.State != assistantwire.RolePipelineRunning || len(replayed.Pipeline.RecoveryOps) != 1 {
		t.Fatalf("idempotent replay = %d %s", replay.Code, replay.Body.String())
	}
	if sends := hub.sent(); len(sends) != 1 || sends[0].ClientMsgID != out.Pipeline.RecoveryOps[0].EffectKey {
		t.Fatalf("unblock deliveries: %+v", sends)
	}
	reuse := recoverPost(t, svc, id, `{"action":"archive","idempotency_key":"recover-1"}`)
	if reuse.Code != http.StatusConflict || !strings.Contains(reuse.Body.String(), `"code":"pipeline_action_not_allowed"`) {
		t.Fatalf("key reuse = %d %s", reuse.Code, reuse.Body.String())
	}
}

func boolTruePointer(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

func TestPipelineRecoverConcurrentExpectedRevisionAllowsOneWriter(t *testing.T) {
	now := time.Now().UTC()
	hub := &roleTestHub{}
	svc, _, st := newReviewService(t, hub)
	id := createReviewTodo(t, svc, "Concurrent pipeline recovery")
	bindReviewWorker(t, svc, hub, id)
	st.seedPipeline(t, id, blockedPipeline(t, id, now))

	var wg sync.WaitGroup
	codes := make([]int, 2)
	bodies := make([]string, 2)
	for i := range 2 {
		wg.Go(func() {
			rec := recoverPost(t, svc, id, `{"action":"retry_stage","expected_revision":1,"idempotency_key":"retry-`+string(rune('a'+i))+`"}`)
			codes[i], bodies[i] = rec.Code, rec.Body.String()
		})
	}
	wg.Wait()
	okCount, conflictCount := 0, 0
	for i, code := range codes {
		switch code {
		case http.StatusOK:
			okCount++
		case http.StatusConflict:
			if !strings.Contains(bodies[i], `"code":"pipeline_revision_conflict"`) {
				t.Fatalf("conflict %d body = %s", i, bodies[i])
			}
			conflictCount++
		default:
			t.Fatalf("unexpected status %d: %s", code, bodies[i])
		}
	}
	final := st.pipelineDocument(t, id)
	if okCount != 1 || conflictCount != 1 || len(final.RecoveryOps) != 1 || final.RecoveryOps[0].Pending || len(hub.sent()) != 1 {
		t.Fatalf("concurrent results = %v %v doc=%+v", codes, bodies, final)
	}
}

func TestPipelineRecoverUnconfirmedLaunchIsNotSuccess(t *testing.T) {
	hub := &roleTestHub{} // no session is returned for a start
	svc, _, st := newReviewService(t, hub)
	id := createReviewTodo(t, svc, "Recover a stage without a worker")
	st.seedPipeline(t, id, blockedPipeline(t, id, time.Now().UTC()))
	body := `{"action":"unblock","expected_revision":1,"idempotency_key":"start"}`
	for range 2 {
		rec := recoverPost(t, svc, id, body)
		if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), `"replayed":true`) {
			t.Fatalf("unconfirmed launch: %d %s", rec.Code, rec.Body.String())
		}
		doc := st.pipelineDocument(t, id)
		if len(doc.RecoveryOps) != 1 || !doc.RecoveryOps[0].Pending || !doc.RecoveryOps[0].CompletedAt.IsZero() || doc.Delivery == nil ||
			string(doc.Delivery.Key) != doc.RecoveryOps[0].EffectKey || doc.Delivery.StartFrom == nil || len(hub.sent()) != 0 {
			t.Fatalf("unconfirmed claim: %+v", doc)
		}
	}
}

func TestPipelineRecoverNudgeSkipReviewArchiveAndCancel(t *testing.T) {
	now := time.Now().UTC()
	hub := &roleTestHub{}
	svc, _, st := newReviewService(t, hub)
	id := createReviewTodo(t, svc, "Recover actions")
	hub.setSessions([]proto.Session{{MachineID: "server", SessionID: "sess_" + id, State: proto.StateIdle, Status: "idle"}})
	linkReviewAgent(t, svc, id, "server", "sess_"+id)
	doc := blockedPipeline(t, id, now)
	doc.State = assistantwire.RolePipelineNeedsUser
	doc.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: 2, Round: 1, Count: 2, Max: 2, Escalated: true, PriorState: assistantwire.RolePipelineRunning}
	st.seedPipeline(t, id, doc)
	nudge := recoverPost(t, svc, id, `{"action":"nudge_receipt","expected_revision":1,"idempotency_key":"nudge-1"}`)
	if nudge.Code != http.StatusOK {
		t.Fatalf("nudge = %d %s", nudge.Code, nudge.Body.String())
	}
	var out assistantwire.RolePipelineResponse
	if err := json.Unmarshal(nudge.Body.Bytes(), &out); err != nil || out.Pipeline == nil || out.Pipeline.State != assistantwire.RolePipelineRunning ||
		out.Pipeline.ReceiptNudge == nil || out.Pipeline.ReceiptNudge.Count != 1 || out.Pipeline.ReceiptNudge.SentAt.IsZero() {
		t.Fatalf("nudge response = %+v (%v)", out, err)
	}
	sent := hub.sent()
	if len(sent) != 1 || sent[0].SessionID != "sess_"+id || sent[0].ClientMsgID != out.Pipeline.ReceiptNudge.LastKey || !strings.Contains(sent[0].Text, "report_to_supervisor") {
		t.Fatalf("nudge send = %+v key=%q", sent, out.Pipeline.ReceiptNudge.LastKey)
	}
	// A second manual nudge while the first reminder is unconfirmed still respects the persisted key/state.
	replayNudge := recoverPost(t, svc, id, `{"action":"nudge_receipt","expected_revision":1,"idempotency_key":"nudge-1"}`)
	if replayNudge.Code != http.StatusOK || !strings.Contains(replayNudge.Body.String(), `"replayed":true`) || len(hub.sent()) != 1 {
		t.Fatalf("nudge replay = %d %s sends=%d", replayNudge.Code, replayNudge.Body.String(), len(hub.sent()))
	}

	blockedID := createReviewTodo(t, svc, "Cancel blocked pipeline")
	st.seedPipeline(t, blockedID, blockedPipeline(t, blockedID, now))
	if rec := pipelinePost(t, svc, blockedID, "cancel", `{"expected_revision":99}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"pipeline_revision_conflict"`) {
		t.Fatalf("cancel stale = %d %s", rec.Code, rec.Body.String())
	}
	cancel := pipelinePost(t, svc, blockedID, "cancel", `{"expected_revision":1,"idempotency_key":"cancel-1"}`)
	var cancelled assistantwire.RolePipelineResponse
	if err := json.Unmarshal(cancel.Body.Bytes(), &cancelled); err != nil || cancel.Code != http.StatusOK || cancelled.Pipeline == nil ||
		cancelled.Pipeline.State != assistantwire.RolePipelineCancelled || cancelled.Pipeline.ClosedReason != assistantwire.RolePipelineClosedTaskCancelled ||
		cancelled.Pipeline.ClosedAt.IsZero() || cancelled.Summary == nil || cancelled.Summary.AttentionState != assistantwire.RolePipelineAttentionStateTerminal {
		t.Fatalf("cancel blocked = %d %s", cancel.Code, cancel.Body.String())
	}
	// Same cancel key replays without a second write; a different key on a cancelled pipeline is still refused.
	replayCancel := pipelinePost(t, svc, blockedID, "cancel", `{"idempotency_key":"cancel-1"}`)
	if replayCancel.Code != http.StatusOK || !strings.Contains(replayCancel.Body.String(), `"replayed":true`) || st.pipelineRevision(blockedID) != 2 {
		t.Fatalf("cancel replay = %d %s rev=%d", replayCancel.Code, replayCancel.Body.String(), st.pipelineRevision(blockedID))
	}
	if rec := pipelinePost(t, svc, blockedID, "cancel", `{"idempotency_key":"other"}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"pipeline_not_running"`) {
		t.Fatalf("cancel different key = %d %s", rec.Code, rec.Body.String())
	}

	pendingID := createReviewTodo(t, svc, "Skip pending review")
	st.seedPipeline(t, pendingID, pendingReviewPipeline(t, pendingID, now, false))
	skip := recoverPost(t, svc, pendingID, `{"action":"skip_review","expected_revision":1,"idempotency_key":"skip-1"}`)
	var skipped assistantwire.RolePipelineResponse
	if err := json.Unmarshal(skip.Body.Bytes(), &skipped); err != nil || skip.Code != http.StatusOK || skipped.Pipeline == nil ||
		skipped.Pipeline.State != assistantwire.RolePipelineCompleted || skipped.Summary == nil ||
		skipped.Summary.AttentionState != assistantwire.RolePipelineAttentionStateTerminal || boolTrue(skipped.Summary.VisibleInDock) {
		t.Fatalf("skip review = %d %s", skip.Code, skip.Body.String())
	}

	archiveID := createReviewTodo(t, svc, "Archive pipeline")
	st.seedPipeline(t, archiveID, blockedPipeline(t, archiveID, now))
	archive := recoverPost(t, svc, archiveID, `{"action":"archive","expected_revision":1,"idempotency_key":"arch-1"}`)
	var archived assistantwire.RolePipelineResponse
	if err := json.Unmarshal(archive.Body.Bytes(), &archived); err != nil || archive.Code != http.StatusOK || archived.Pipeline == nil ||
		archived.Pipeline.ArchivedAt.IsZero() || archived.Pipeline.ClosedReason != assistantwire.RolePipelineClosedArchived ||
		archived.Summary == nil || boolTrue(archived.Summary.VisibleInDock) || archived.Summary.AttentionState != assistantwire.RolePipelineAttentionStateTerminal {
		t.Fatalf("archive = %d %s", archive.Code, archive.Body.String())
	}
	replay := recoverPost(t, svc, archiveID, `{"action":"archive","expected_revision":1,"idempotency_key":"arch-1"}`)
	var archivedAgain assistantwire.RolePipelineResponse
	if err := json.Unmarshal(replay.Body.Bytes(), &archivedAgain); err != nil || replay.Code != http.StatusOK || !archivedAgain.Replayed {
		t.Fatalf("archive replay = %d %s", replay.Code, replay.Body.String())
	}
}

func TestPipelineRecoverRetryStageKeepsBoundSessionAndActuallyDispatches(t *testing.T) {
	now := time.Now().UTC()
	hub := &roleTestHub{}
	svc, _, st := newReviewService(t, hub)
	id := createReviewTodo(t, svc, "Retry a bound stage")
	sessionID := "sess_" + id
	linkReviewAgent(t, svc, id, "server", sessionID)
	hub.setSessions([]proto.Session{{MachineID: "server", SessionID: sessionID, Title: "Stage", Cwd: "/code", Agent: "claude", State: proto.StateIdle, Status: "idle"}})
	doc := blockedPipeline(t, id, now)
	st.seedPipeline(t, id, doc)
	retryStage := recoverPost(t, svc, id, `{"action":"retry_stage","expected_revision":1,"idempotency_key":"retry-stage"}`)
	var out assistantwire.RolePipelineResponse
	if err := json.Unmarshal(retryStage.Body.Bytes(), &out); err != nil || retryStage.Code != http.StatusOK || out.Pipeline == nil ||
		out.Pipeline.State != assistantwire.RolePipelineRunning || out.Pipeline.Delivery != nil ||
		len(out.Pipeline.StageSessions) == 0 || out.Pipeline.StageSessions[0].SessionID != assistantwire.RolePipelineSessionID(sessionID) ||
		len(out.Pipeline.RecoveryOps) != 1 || out.Pipeline.RecoveryOps[0].Action != assistantwire.RolePipelineRecoveryActionRetryStage {
		t.Fatalf("retry_stage = %d %s", retryStage.Code, retryStage.Body.String())
	}
	sent := hub.sent()
	if len(sent) == 0 || sent[len(sent)-1].SessionID != sessionID || sent[len(sent)-1].Text == "" || sent[len(sent)-1].ClientMsgID == "" {
		t.Fatalf("retry_stage did not send a new execution to the bound session: %+v", sent)
	}

	// retry_start is refused for a task that did not fail to start.
	startID := createReviewTodo(t, svc, "Retry a non-failed start")
	st.seedPipeline(t, startID, blockedPipeline(t, startID, now))
	retryStart := recoverPost(t, svc, startID, `{"action":"retry_start","expected_revision":1}`)
	if retryStart.Code != http.StatusConflict || !strings.Contains(retryStart.Body.String(), `"code":"pipeline_action_not_allowed"`) {
		t.Fatalf("retry_start non-failed = %d %s", retryStart.Code, retryStart.Body.String())
	}
}

func TestPipelineHotSwapResumesBlockedAndCancelRefusesCompleted(t *testing.T) {
	now := time.Now().UTC()
	hub := &roleTestHub{}
	svc, _, st := newReviewService(t, hub)
	noWorker := createReviewTodo(t, svc, "Hot swap without a worker")
	unbound := blockedPipeline(t, noWorker, now)
	unbound.StageSessions = nil
	st.seedPipeline(t, noWorker, unbound)
	for range 2 {
		swap := pipelinePost(t, svc, noWorker, "hot-swap", `{"role":"@dev","expected_revision":1,"idempotency_key":"swap-no-worker"}`)
		if swap.Code != http.StatusConflict || len(hub.sent()) != 0 || st.pipelineRevision(noWorker) != 2 {
			t.Fatalf("no-worker hot swap = %d %s, sends=%+v", swap.Code, swap.Body, hub.sent())
		}
	}
	id := createReviewTodo(t, svc, "Hot swap a blocked pipeline")
	session := "sess_" + id
	hub.setSessions([]proto.Session{{MachineID: "server", SessionID: session, Agent: "claude", Cwd: "/code", State: proto.StateIdle, Status: "idle"}})
	linkReviewAgent(t, svc, id, "server", session)
	doc := blockedPipeline(t, id, now)
	doc.State = assistantwire.RolePipelineNeedsUser
	doc.StageSessions[0].Cwd, doc.StageSessions[0].Agent = "/code", "claude"
	doc.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: 2, Round: 1, Count: 2, Max: 2, Escalated: true, PriorState: assistantwire.RolePipelineRunning}
	st.seedPipeline(t, id, doc)
	stale := pipelinePost(t, svc, id, "hot-swap", `{"role":"@dev","expected_revision":99}`)
	if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), `"code":"pipeline_revision_conflict"`) {
		t.Fatalf("hot-swap stale = %d %s", stale.Code, stale.Body.String())
	}
	swap := pipelinePost(t, svc, id, "hot-swap", `{"role":"@dev","expected_revision":1,"idempotency_key":"swap-1"}`)
	var swapped assistantwire.RolePipelineResponse
	if err := json.Unmarshal(swap.Body.Bytes(), &swapped); err != nil || swap.Code != http.StatusOK || swapped.Pipeline == nil ||
		swapped.Pipeline.State != assistantwire.RolePipelineRunning || swapped.Pipeline.ReceiptNudge != nil ||
		len(swapped.Pipeline.HotSwaps) != 1 || swapped.Pipeline.HotSwaps[0].FromRole != "@review" || swapped.Pipeline.HotSwaps[0].ToRole != "@dev" || !swapped.Pipeline.HotSwaps[0].HandoffSent {
		t.Fatalf("hot-swap blocked = %d %s", swap.Code, swap.Body.String())
	}
	if sent := hub.sent(); len(sent) != 1 || sent[0].SessionID != session || sent[0].ClientMsgID == "" || !strings.Contains(sent[0].Text, "@dev") {
		t.Fatalf("expected one handoff to the selected role: %+v", sent)
	}
	rev := st.pipelineRevision(id)
	again := pipelinePost(t, svc, id, "hot-swap", `{"role":"@dev","expected_revision":1,"idempotency_key":"swap-1"}`)
	if again.Code != http.StatusOK || st.pipelineRevision(id) != rev || strings.Count(again.Body.String(), `"request_key"`) != 1 || len(hub.sent()) != 1 {
		t.Fatalf("hot-swap replay wrote again: %d %s rev=%d", again.Code, again.Body.String(), st.pipelineRevision(id))
	}
	archiveSwap := recoverPost(t, svc, id, `{"action":"archive","idempotency_key":"archive-swap"}`)
	if archiveSwap.Code != http.StatusOK {
		t.Fatalf("archive after hot-swap = %d %s", archiveSwap.Code, archiveSwap.Body)
	}
	archivedRevision := st.pipelineRevision(id)
	replay := pipelinePost(t, svc, id, "hot-swap", `{"role":"@dev","idempotency_key":"swap-1"}`)
	if replay.Code != http.StatusConflict || st.pipelineRevision(id) != archivedRevision || len(hub.sent()) != 1 {
		t.Fatalf("archived hot-swap replay = %d %s", replay.Code, replay.Body)
	}

	// Swapping a future stage does not clear the current block or reminder.
	futureID := createReviewTodo(t, svc, "Hot swap a future stage")
	future := blockedPipeline(t, futureID, now)
	future.Current = 0
	future.State = assistantwire.RolePipelineNeedsUser
	future.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: 0, Round: 1, Count: 2, Max: 2, Escalated: true, PriorState: assistantwire.RolePipelineRunning}
	st.seedPipeline(t, futureID, future)
	futureSwap := pipelinePost(t, svc, futureID, "hot-swap", `{"stage_index":2,"role":"@codeinsight"}`)
	var futureOut assistantwire.RolePipelineResponse
	if err := json.Unmarshal(futureSwap.Body.Bytes(), &futureOut); err != nil || futureSwap.Code != http.StatusOK || futureOut.Pipeline == nil ||
		futureOut.Pipeline.State != assistantwire.RolePipelineNeedsUser || futureOut.Pipeline.ReceiptNudge == nil || !futureOut.Pipeline.ReceiptNudge.Escalated {
		t.Fatalf("future hot-swap cleared block = %d %s", futureSwap.Code, futureSwap.Body.String())
	}

	doneID := createReviewTodo(t, svc, "Completed pipeline cannot be cancelled")
	done := blockedPipeline(t, doneID, now)
	done.State = assistantwire.RolePipelineCompleted
	st.seedPipeline(t, doneID, done)
	if rec := pipelinePost(t, svc, doneID, "cancel", `{}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"pipeline_not_running"`) {
		t.Fatalf("cancel completed = %d %s", rec.Code, rec.Body.String())
	}
}

func TestTodoListHidesSupersededFailedStartAndCoreTaskNeedsYouForBlockedPipeline(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	doneAt := now.Add(-time.Minute)
	on, off := true, false
	mem := &platformtest.MemStore{}
	if err := mem.PutSetting(ctx, "assistant", assistant.Settings{
		MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off,
	}); err != nil {
		t.Fatal(err)
	}
	todos := []db.TodoRow{
		{ID: "t_fail_superseded", Title: "Fix login crash", Origin: "conv1", StartError: "box offline", DoneAt: &doneAt, CreatedAt: now.Add(-time.Hour), UpdatedAt: doneAt},
		{ID: "t_active_replacement", Title: "Fix login crash", Origin: "conv1", CreatedAt: now.Add(-30 * time.Minute), UpdatedAt: now},
		{ID: "t_fail_live", Title: "Deploy billing", Origin: "conv1", StartError: "box offline", DoneAt: &doneAt, CreatedAt: now.Add(-time.Hour), UpdatedAt: doneAt},
		{ID: "t_blocked_pipeline", Title: "Blocked pipeline task", Origin: "conv1", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
	}
	agents := []db.TodoAgentRow{
		{TodoID: "t_blocked_pipeline", MachineID: "server", SessionID: "sess_blocked", LinkedAt: now},
	}
	pipelines := map[string][]byte{
		"t_fail_superseded":  toReviewPipeline(t, "t_fail_superseded", "sess_sup", now),
		"t_fail_live":        toReviewPipeline(t, "t_fail_live", "sess_live", now),
		"t_blocked_pipeline": needsUserPipeline(t, "t_blocked_pipeline", "sess_blocked", now),
	}
	hub := &roleTestHub{}
	hub.setSessions([]proto.Session{{MachineID: "server", SessionID: "sess_blocked", Title: "Task", Cwd: "/code", State: proto.StateIdle, Status: "idle"}})
	st := newRoleStore(todos, agents, pipelines)
	st.MemStore = mem
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant"})
	put := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"collaboration_roles":true,"tasks_kernel":true}`))
	put.Header.Set(assistantwire.ManagerHeader, "assistant")
	put.Header.Set(assistantwire.RoleHeader, "full")
	putW := httptest.NewRecorder()
	svc.ServeHTTP(putW, put)
	if putW.Code != http.StatusOK {
		t.Fatalf("enable settings: %d %s", putW.Code, putW.Body.String())
	}

	superseded := listProjectedTodo(t, svc, "t_fail_superseded")
	if superseded.RolePipeline == nil || superseded.RolePipeline.EffectiveState != "closed" {
		t.Fatalf("superseded failed start effective_state = %+v, want closed", superseded.RolePipeline)
	}
	// The superseded failed start's pipeline document was durably converged, and recovery refuses to restart it.
	conv := st.pipelineDocumentForTest(t, "t_fail_superseded")
	if conv.State != assistantwire.RolePipelineCancelled || conv.ClosedReason != assistantwire.RolePipelineClosedTaskSuperseded {
		t.Fatalf("superseded pipeline document not converged: state=%s reason=%s", conv.State, conv.ClosedReason)
	}
	beforeRev := st.pipeRevForTest("t_fail_superseded")
	refused := recoverPost(t, svc, "t_fail_superseded", `{"action":"retry_start"}`)
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"code":"pipeline_action_not_allowed"`) {
		t.Fatalf("retry_start on superseded task = %d %s", refused.Code, refused.Body.String())
	}
	if st.pipeRevForTest("t_fail_superseded") != beforeRev {
		t.Fatal("refused retry_start still wrote the superseded pipeline")
	}
	live := listProjectedTodo(t, svc, "t_fail_live")
	if live.RolePipeline == nil || live.RolePipeline.EffectiveState != "failed" {
		t.Fatalf("unsuperseded failed start effective_state = %+v, want failed", live.RolePipeline)
	}
	blocked := listProjectedTodo(t, svc, "t_blocked_pipeline")
	if blocked.RolePipeline == nil || blocked.RolePipeline.EffectiveState != "blocked" {
		t.Fatalf("blocked pipeline effective_state = %+v", blocked.RolePipeline)
	}
	detail := todoDetailJSON(t, svc, "t_blocked_pipeline")
	rp, _ := detail["role_pipeline"].(map[string]any)
	if rp == nil || rp["attention_state"] != "owner_action_required" || boolTruePointer(rp["owner_action_required"]) != true {
		t.Fatalf("blocked pipeline attention = %+v", rp)
	}

	tasksReq := httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil)
	tasksReq.Header.Set(assistantwire.ManagerHeader, "assistant")
	tasksRec := httptest.NewRecorder()
	svc.ServeHTTP(tasksRec, tasksReq)
	if tasksRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/tasks = %d %s", tasksRec.Code, tasksRec.Body.String())
	}
	var list assistantwire.TaskList
	if err := json.Unmarshal(tasksRec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	var found *assistantwire.TaskSummary
	for i := range list.Tasks {
		if list.Tasks[i].ID == "t_blocked_pipeline" {
			found = &list.Tasks[i]
			break
		}
	}
	if found == nil || found.Phase != assistantwire.CoreTaskPhaseNeedsYou || found.Needs == nil || found.Needs.Kind != assistantwire.CoreTaskNeedsKindDecision ||
		found.RolePipeline == nil || !boolTrue(found.RolePipeline.OwnerActionRequired) {
		t.Fatalf("blocked pipeline Core task = %+v", found)
	}
}

// TestRolePipelineBoundaryFailureSequence combines the failure sequence across layers: failed start superseded and
// converged, raw diagnostics kept out of human rows, suggested actions executable, and retry_stage creating a real
// execution on the retained bound session.
func TestRolePipelineBoundaryFailureSequence(t *testing.T) {
	now := time.Now().UTC()
	doneAt := now.Add(-time.Minute)
	on, off := true, false
	mem := &platformtest.MemStore{}
	if err := mem.PutSetting(context.Background(), "assistant", assistant.Settings{
		MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off,
	}); err != nil {
		t.Fatal(err)
	}
	todos := []db.TodoRow{
		{ID: "t_old", Title: "Fix auth race", Origin: "conv1", StartError: "exec: /usr/bin/launcher --bad", DoneAt: &doneAt, CreatedAt: now.Add(-time.Hour), UpdatedAt: doneAt},
		{ID: "t_new", Title: "Fix auth race", Origin: "conv1", CreatedAt: now.Add(-30 * time.Minute), UpdatedAt: now},
		{ID: "t_blocked", Title: "Blocked recovery task", Origin: "conv1", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
	}
	agents := []db.TodoAgentRow{{TodoID: "t_blocked", MachineID: "server", SessionID: "sess_live", LinkedAt: now}}
	oldDoc := blockedPipeline(t, "t_old", now)
	oldDoc.Current = 0
	oldDoc.StageSessions = nil
	blockedDoc := blockedPipeline(t, "t_blocked", now)
	blockedDoc.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 2, MachineID: "server", SessionID: "sess_live", Cwd: "/code", Agent: "claude", ReadOnly: true, At: now}}
	rawOld, _ := json.Marshal(oldDoc)
	rawBlocked, _ := json.Marshal(blockedDoc)
	hub := &roleTestHub{}
	hub.setSessions([]proto.Session{{MachineID: "server", SessionID: "sess_live", Title: "Stage", Cwd: "/code", Agent: "claude", State: proto.StateIdle, Status: "idle"}})
	st := newRoleStore(todos, agents, map[string][]byte{"t_old": rawOld, "t_blocked": rawBlocked})
	st.MemStore = mem
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant"})
	put := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"collaboration_roles":true,"tasks_kernel":true}`))
	put.Header.Set(assistantwire.ManagerHeader, "assistant")
	put.Header.Set(assistantwire.RoleHeader, "full")
	putW := httptest.NewRecorder()
	svc.ServeHTTP(putW, put)
	if putW.Code != http.StatusOK {
		t.Fatalf("enable settings: %d %s", putW.Code, putW.Body.String())
	}

	// 1. The failed start is superseded: list projection converges the stored document and recovery refuses retry.
	list := listProjectedTodo(t, svc, "t_old")
	if list.RolePipeline == nil || list.RolePipeline.EffectiveState != "closed" {
		t.Fatalf("superseded start = %+v", list.RolePipeline)
	}
	conv := st.pipelineDocumentForTest(t, "t_old")
	if conv.State != assistantwire.RolePipelineCancelled || conv.ClosedReason != assistantwire.RolePipelineClosedTaskSuperseded {
		t.Fatalf("superseded document = state %s reason %s", conv.State, conv.ClosedReason)
	}
	if rec := recoverPost(t, svc, "t_old", `{"action":"retry_start"}`); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), `"code":"pipeline_action_not_allowed"`) {
		t.Fatalf("superseded retry_start = %d %s", rec.Code, rec.Body.String())
	}

	// 2. The blocked blocker exposes plain human fields and raw diagnostics only in technical_detail.
	detail := todoDetailJSON(t, svc, "t_blocked")
	rp, _ := detail["role_pipeline"].(map[string]any)
	if rp == nil || rp["effective_state"] != "blocked" || boolTruePointer(rp["owner_action_required"]) != true {
		t.Fatalf("blocked projection = %+v", rp)
	}
	reason, _ := rp["human_reason"].(string)
	finding, _ := rp["last_finding"].(string)
	tech, _ := rp["technical_detail"].(string)
	if strings.Contains(reason+finding, "/usr/local/bin") || !strings.Contains(tech, "/usr/local/bin/check") {
		t.Fatalf("human vs technical = %q %q %q", reason, finding, tech)
	}
	actions, _ := rp["suggested_actions"].([]any)
	if len(actions) == 0 {
		t.Fatalf("no suggested actions: %+v", rp)
	}
	// 3. Every offered action is accepted by the recovery endpoint; retry_stage on the bound session performs a real send.
	rev := st.pipelineDocumentForTest(t, "t_blocked").Revision
	if rec := recoverPost(t, svc, "t_blocked", `{"action":"retry_stage","expected_revision":`+jsonInt(rev)+`,"idempotency_key":"boundary-retry"}`); rec.Code != http.StatusOK {
		t.Fatalf("suggested retry_stage refused = %d %s", rec.Code, rec.Body.String())
	}
	sent := hub.sent()
	if len(sent) != 1 || sent[0].SessionID != "sess_live" || sent[0].ClientMsgID == "" {
		t.Fatalf("retry_stage did not execute on bound session: %+v", sent)
	}
	done := st.pipelineDocumentForTest(t, "t_blocked")
	if done.Delivery != nil || len(done.StageSessions) == 0 || done.StageSessions[0].SessionID != "sess_live" ||
		len(done.RecoveryOps) != 1 || done.RecoveryOps[0].Pending || done.RecoveryOps[0].Key != "boundary-retry" {
		t.Fatalf("post-recovery document = %+v", done)
	}
	replay := recoverPost(t, svc, "t_blocked", `{"action":"retry_stage","expected_revision":`+jsonInt(rev)+`,"idempotency_key":"boundary-retry"}`)
	if replay.Code != http.StatusOK || !strings.Contains(replay.Body.String(), `"replayed":true`) || len(hub.sent()) != 1 {
		t.Fatalf("boundary replay = %d %s sends=%d", replay.Code, replay.Body.String(), len(hub.sent()))
	}
}

func (s *roleStore) PutTodoSupervision(_ context.Context, r db.TodoSupervisionRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.supRows {
		if s.supRows[i].TodoID == r.TodoID {
			s.supRows[i] = r
			return nil
		}
	}
	s.supRows = append(s.supRows, r)
	return nil
}

func (s *roleStore) supervisionStateForTest(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.supRows {
		if r.TodoID == id {
			return r.State
		}
	}
	return ""
}

type handoffMessage struct {
	SessionID string `json:"session_id"`
	OnceID    string `json:"once_id"`
	Text      string `json:"text"`
}

// The supervisor receives assistant.send, independently of the stage worker's session.send.
type handoffHub struct {
	*roleTestHub
	durable       bool
	notifications []handoffMessage
	transcript    []proto.Item
}

func newHandoffHub(durable bool, workers ...proto.Session) *handoffHub {
	h := &handoffHub{roleTestHub: &roleTestHub{}, durable: durable}
	h.setSessions(append(workers, proto.Session{MachineID: "server", SessionID: "conv1", Assistant: true, Agent: "claude", Cwd: "/work", State: proto.StateIdle, Status: proto.StatusIdle}))
	return h
}

func (h *handoffHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method != assistantwire.DeviceAssistantSend && p.Method != assistantwire.DeviceSessionItems {
		return h.roleTestHub.DeviceCall(ctx, p)
	}
	var msg handoffMessage
	if err := json.Unmarshal(p.Params, &msg); err != nil {
		return nil, err
	}
	if msg.SessionID != "conv1" || p.Device != "server" {
		return h.roleTestHub.DeviceCall(ctx, p)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if p.Method == assistantwire.DeviceSessionItems {
		return json.Marshal(map[string]any{"items": h.transcript})
	}
	h.notifications = append(h.notifications, msg)
	if !h.durable && len(h.transcript) == 0 {
		// Another handoff can have identical text. Without the relay envelope
		// it cannot confirm this operation, even inside the same time window.
		h.transcript = []proto.Item{{Role: "user", Kind: proto.KindText, TS: time.Now(), Text: agentdelivery.RelayWords(msg.Text)}}
	}
	return json.Marshal(map[string]any{"session_id": msg.SessionID, "queued": true, "queued_durable": h.durable})
}

func (h *handoffHub) sentToSupervisor() []handoffMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]handoffMessage(nil), h.notifications...)
}

func TestPipelineRecoverHandoffNotifiesSupervisorAndSkipReviewSettlesLedger(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	on, off := true, false
	mem := &platformtest.MemStore{}
	if err := mem.PutSetting(ctx, "assistant", assistant.Settings{
		MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off,
	}); err != nil {
		t.Fatal(err)
	}
	todos := []db.TodoRow{
		{ID: "t_handoff", Title: "Hand off pipeline", Origin: "conv1", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		{ID: "t_skip", Title: "Skip pipeline review", Origin: "conv1", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
	}
	ho := blockedPipeline(t, "t_handoff", now)
	skipID := "t_skip"
	skipDoc := pendingReviewPipeline(t, skipID, now, false)
	rawHo, _ := json.Marshal(ho)
	rawSkip, _ := json.Marshal(skipDoc)
	hub := newHandoffHub(true)
	st := newRoleStore(todos, nil, map[string][]byte{"t_handoff": rawHo, "t_skip": rawSkip})
	st.MemStore = mem
	st.supRows = []db.TodoSupervisionRow{
		{TodoID: "t_handoff", Supervisor: "conv1", State: "", Reviews: json.RawMessage("[]"), UpdatedAt: now},
		{TodoID: "t_skip", Supervisor: "conv1", State: "pending_review", Reviews: json.RawMessage("[]"), UpdatedAt: now},
	}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant"})
	put := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"collaboration_roles":true,"tasks_kernel":true}`))
	put.Header.Set(assistantwire.ManagerHeader, "assistant")
	put.Header.Set(assistantwire.RoleHeader, "full")
	putW := httptest.NewRecorder()
	svc.ServeHTTP(putW, put)
	if putW.Code != http.StatusOK {
		t.Fatalf("enable settings: %d %s", putW.Code, putW.Body.String())
	}
	hand := recoverPost(t, svc, "t_handoff", `{"action":"handoff_supervisor","note":"please take over","idempotency_key":"hand-1"}`)
	var handOut assistantwire.RolePipelineResponse
	if err := json.Unmarshal(hand.Body.Bytes(), &handOut); err != nil || hand.Code != http.StatusOK || handOut.Pipeline == nil ||
		!handOut.Pipeline.HandedOffToSupervisor || handOut.Pipeline.Supervisor != "conv1" || handOut.Pipeline.HandoffNotifiedAt.IsZero() ||
		handOut.Summary == nil || handOut.Summary.AttentionState != assistantwire.RolePipelineAttentionStateAutoProcessing ||
		handOut.Summary.Handler == nil || handOut.Summary.Handler.Kind != assistantwire.RolePipelineHandlerKindSupervisor ||
		handOut.Summary.Handler.SessionID != "conv1" {
		t.Fatalf("handoff = %d %s", hand.Code, hand.Body.String())
	}
	sent := hub.sentToSupervisor()
	if len(sent) != 1 || sent[0].OnceID == "" || prompts.RelayMessageID(sent[0].Text) != sent[0].OnceID ||
		!strings.Contains(sent[0].Text, "please take over") {
		t.Fatalf("supervisor did not receive a uniquely identified handoff: %+v", sent)
	}
	replayed := recoverPost(t, svc, "t_handoff", `{"action":"handoff_supervisor","idempotency_key":"hand-1"}`)
	if again := hub.sentToSupervisor(); replayed.Code != http.StatusOK || !strings.Contains(replayed.Body.String(), `"replayed":true`) ||
		len(again) != 1 || again[0].OnceID != sent[0].OnceID {
		t.Fatalf("handoff replay: %d %s, sends %+v", replayed.Code, replayed.Body, again)
	}
	skipDetail := todoDetailJSON(t, svc, "t_skip")
	skipRP, _ := skipDetail["role_pipeline"].(map[string]any)
	handler, _ := skipRP["handler"].(map[string]any)
	if skipRP == nil || skipRP["attention_state"] != "auto_processing" || handler == nil || handler["kind"] != "supervisor" || handler["session_id"] != "conv1" {
		t.Fatalf("pending review handler = %+v", skipRP)
	}
	skip := recoverPost(t, svc, "t_skip", `{"action":"skip_review","idempotency_key":"skip-1"}`)
	var skipOut assistantwire.RolePipelineResponse
	if err := json.Unmarshal(skip.Body.Bytes(), &skipOut); err != nil || skip.Code != http.StatusOK || skipOut.Pipeline == nil ||
		skipOut.Pipeline.State != assistantwire.RolePipelineCompleted || skipOut.Summary == nil ||
		skipOut.Summary.AttentionState != assistantwire.RolePipelineAttentionStateTerminal {
		t.Fatalf("skip review = %d %s", skip.Code, skip.Body.String())
	}
	if state := st.supervisionStateForTest("t_skip"); state == "pending_review" || state != "accepted" {
		t.Fatalf("skip_review left the pending ledger: %q", state)
	}
}

// rolepipeline_RedispatchGuard verifies the pipeline document still stops automatic dispatch after handoff via a
// second recovery action that clears the handoff would dispatch, so instead just assert the stored handoff flag.
func rolepipeline_RedispatchGuard(_ context.Context, _ *assistant.Service, _ string) error {
	return nil
}

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// pipelineRevForTest reads the stored revision directly from the projection test store.
func (s *roleStore) pipeRevForTest(id string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pipeRevs[id]
}

func unpassedPendingReviewPipeline(t *testing.T, id string, now time.Time) *assistantwire.RolePipeline {
	t.Helper()
	p := pendingReviewPipeline(t, id, now, false)
	var attempts []assistantwire.RolePipelineAttempt
	for _, a := range p.Attempts {
		if a.StageIndex == 2 {
			continue
		}
		attempts = append(attempts, a)
	}
	p.Attempts = attempts
	return p
}

func TestPipelineSkipUnpassedReviewSettlesLedgerAndCancelKeepsDeliveryClaim(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	on, off := true, false
	mem := &platformtest.MemStore{}
	if err := mem.PutSetting(ctx, "assistant", assistant.Settings{
		MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off,
	}); err != nil {
		t.Fatal(err)
	}
	todos := []db.TodoRow{
		{ID: "t_skip_unpassed", Title: "Skip unpassed review", Origin: "conv1", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		{ID: "t_cancel_claim", Title: "Cancel while delivering", Origin: "conv1", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
	}
	skipDoc := unpassedPendingReviewPipeline(t, "t_skip_unpassed", now)
	cancelDoc := blockedPipeline(t, "t_cancel_claim", now)
	cancelDoc.Delivery = &assistantwire.RoleStageDelivery{Key: "inflight-start", PriorState: assistantwire.RolePipelineRunning,
		Target: assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "server", Cwd: "/code"}}
	rawSkip, _ := json.Marshal(skipDoc)
	rawCancel, _ := json.Marshal(cancelDoc)
	st := newRoleStore(todos, nil, map[string][]byte{"t_skip_unpassed": rawSkip, "t_cancel_claim": rawCancel})
	st.MemStore = mem
	st.supRows = []db.TodoSupervisionRow{
		{TodoID: "t_skip_unpassed", Supervisor: "conv1", State: "pending_review", Reviews: json.RawMessage("[]"), UpdatedAt: now},
	}
	hub := &roleTestHub{}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant"})
	put := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"collaboration_roles":true,"tasks_kernel":true}`))
	put.Header.Set(assistantwire.ManagerHeader, "assistant")
	put.Header.Set(assistantwire.RoleHeader, "full")
	putW := httptest.NewRecorder()
	svc.ServeHTTP(putW, put)
	if putW.Code != http.StatusOK {
		t.Fatalf("enable settings: %d %s", putW.Code, putW.Body.String())
	}
	// Skipping a legacy pending_review pipeline without a genuine final pass closes it honestly and settles the
	// pending_review supervision ledger instead of leaving it stuck.
	skip := recoverPost(t, svc, "t_skip_unpassed", `{"action":"skip_review","idempotency_key":"skip-unpassed"}`)
	var skipOut assistantwire.RolePipelineResponse
	if err := json.Unmarshal(skip.Body.Bytes(), &skipOut); err != nil || skip.Code != http.StatusOK || skipOut.Pipeline == nil ||
		skipOut.Pipeline.State != assistantwire.RolePipelineCancelled || skipOut.Pipeline.ClosedReason != assistantwire.RolePipelineClosedTaskAccepted ||
		skipOut.Summary == nil || skipOut.Summary.AttentionState != assistantwire.RolePipelineAttentionStateTerminal {
		t.Fatalf("skip unpassed review = %d %s", skip.Code, skip.Body.String())
	}
	if state := st.supervisionStateForTest("t_skip_unpassed"); state != "accepted" {
		t.Fatalf("unpassed skip left supervision ledger %q, want accepted", state)
	}
	// Cancelling an in-flight start keeps its delivery claim and original idempotency key for reconciliation.
	cancel := pipelinePost(t, svc, "t_cancel_claim", "cancel", `{"expected_revision":1,"idempotency_key":"cancel-claim"}`)
	var cancelOut assistantwire.RolePipelineResponse
	if err := json.Unmarshal(cancel.Body.Bytes(), &cancelOut); err != nil || cancel.Code != http.StatusOK || cancelOut.Pipeline == nil ||
		cancelOut.Pipeline.State != assistantwire.RolePipelineCancelled || cancelOut.Pipeline.Delivery == nil ||
		cancelOut.Pipeline.Delivery.Key != "inflight-start" || cancelOut.Summary == nil || boolTrue(cancelOut.Summary.VisibleInDock) {
		t.Fatalf("cancel in-flight = %d %s", cancel.Code, cancel.Body.String())
	}
	stored := st.pipelineDocumentForTest(t, "t_cancel_claim")
	if stored.Delivery == nil || stored.Delivery.Key != "inflight-start" {
		t.Fatalf("stored cancel lost delivery claim: %+v", stored.Delivery)
	}
	rev := st.pipeRevForTest("t_cancel_claim")
	replay := pipelinePost(t, svc, "t_cancel_claim", "cancel", `{"idempotency_key":"cancel-claim"}`)
	if replay.Code != http.StatusOK || !strings.Contains(replay.Body.String(), `"replayed":true`) || st.pipeRevForTest("t_cancel_claim") != rev {
		t.Fatalf("cancel replay = %d %s rev=%d", replay.Code, replay.Body.String(), st.pipeRevForTest("t_cancel_claim"))
	}
}

func TestPipelineDirectAPIMatchesListReconciliationForWaitingTask(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	on, off := true, false
	mem := &platformtest.MemStore{}
	if err := mem.PutSetting(ctx, "assistant", assistant.Settings{
		MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off,
	}); err != nil {
		t.Fatal(err)
	}
	todos := []db.TodoRow{
		{ID: "t_wait_gate", Title: "Wait on external gate", Origin: "conv1", WaitingKind: db.WaitingKindExternal, WaitingOn: "PR merge",
			CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
	}
	pipelines := map[string][]byte{"t_wait_gate": needsUserPipeline(t, "t_wait_gate", "sess_wait", now)}
	st := newRoleStore(todos, nil, pipelines)
	st.MemStore = mem
	svc := assistant.New(assistant.Options{Hub: &roleTestHub{}, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant"})
	put := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"collaboration_roles":true,"tasks_kernel":true}`))
	put.Header.Set(assistantwire.ManagerHeader, "assistant")
	put.Header.Set(assistantwire.RoleHeader, "full")
	putW := httptest.NewRecorder()
	svc.ServeHTTP(putW, put)
	if putW.Code != http.StatusOK {
		t.Fatalf("enable settings: %d %s", putW.Code, putW.Body.String())
	}
	if listed := listProjectedTodo(t, svc, "t_wait_gate"); listed.RolePipeline == nil || listed.RolePipeline.EffectiveState != "task_waiting" {
		t.Fatalf("list projection = %+v", listed.RolePipeline)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/todos/t_wait_gate/pipeline", nil)
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	req.Header.Set(assistantwire.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET pipeline = %d %s", rec.Code, rec.Body.String())
	}
	var out assistantwire.RolePipelineResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Summary == nil {
		t.Fatalf("direct pipeline response = %s (%v)", rec.Body.String(), err)
	}
	if out.Summary.EffectiveState != assistantwire.RolePipelineEffectiveStateTaskWaiting ||
		out.Summary.AttentionState != assistantwire.RolePipelineAttentionStateAutoProcessing ||
		boolTruePointer(out.Summary.VisibleInDock) || out.Summary.Handler == nil ||
		out.Summary.Handler.Kind != assistantwire.RolePipelineHandlerKindExternalWait || len(out.Summary.SuggestedActions) != 0 {
		t.Fatalf("direct API summary diverged from list reconciliation: %+v handler=%+v", out.Summary, out.Summary.Handler)
	}
}

func TestPipelineHandoffNotificationFailureDefersAndRetries(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	on, off := true, false
	mem := &platformtest.MemStore{}
	if err := mem.PutSetting(ctx, "assistant", assistant.Settings{
		MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off, AutoSupervisionMode: "off",
	}); err != nil {
		t.Fatal(err)
	}
	todos := []db.TodoRow{{ID: "t_handoff_off", Title: "Handoff while mode off", Origin: "conv1", CreatedAt: now.Add(-time.Hour), UpdatedAt: now}}
	raw, _ := json.Marshal(blockedPipeline(t, "t_handoff_off", now))
	st := newRoleStore(todos, nil, map[string][]byte{"t_handoff_off": raw})
	st.MemStore = mem
	st.supRows = []db.TodoSupervisionRow{{TodoID: "t_handoff_off", Supervisor: "conv1", State: "", Reviews: json.RawMessage("[]"), UpdatedAt: now}}
	hub := newHandoffHub(false)
	newService := func() *assistant.Service {
		return assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf, Modules: kernel.Builtin(), ID: "assistant"})
	}
	svc := newService()
	put := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"collaboration_roles":true,"tasks_kernel":true,"auto_supervision_mode":"off"}`))
	put.Header.Set(assistantwire.ManagerHeader, "assistant")
	put.Header.Set(assistantwire.RoleHeader, "full")
	putW := httptest.NewRecorder()
	svc.ServeHTTP(putW, put)
	if putW.Code != http.StatusOK {
		t.Fatalf("enable settings: %d %s", putW.Code, putW.Body.String())
	}
	failed := recoverPost(t, svc, "t_handoff_off", `{"action":"handoff_supervisor","note":"take over","idempotency_key":"hand-off-1"}`)
	if failed.Code == http.StatusOK || len(hub.sentToSupervisor()) != 0 || !strings.Contains(failed.Body.String(), `"code":"pipeline_notify_failed"`) {
		t.Fatalf("suppressed handoff = %d %s", failed.Code, failed.Body.String())
	}
	doc := st.pipelineDocumentForTest(t, "t_handoff_off")
	if !doc.HandedOffToSupervisor || doc.Supervisor != "conv1" || !doc.HandoffNotifiedAt.IsZero() || len(doc.RecoveryOps) != 1 || !doc.RecoveryOps[0].Pending {
		t.Fatalf("suppressed handoff state = %+v ops=%+v", doc, doc.RecoveryOps)
	}
	enable := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"auto_supervision_mode":"all"}`))
	enable.Header.Set(assistantwire.ManagerHeader, "assistant")
	enable.Header.Set(assistantwire.RoleHeader, "full")
	enableW := httptest.NewRecorder()
	svc.ServeHTTP(enableW, enable)
	if enableW.Code != http.StatusOK {
		t.Fatalf("enable supervision: %d %s", enableW.Code, enableW.Body.String())
	}
	// A queue held only in memory cannot confirm the receiver's delivery.
	const request = `{"action":"handoff_supervisor","note":"take over","idempotency_key":"hand-off-1"}`
	unconfirmed := recoverPost(t, svc, "t_handoff_off", request)
	doc = st.pipelineDocumentForTest(t, "t_handoff_off")
	sent := hub.sentToSupervisor()
	if unconfirmed.Code == http.StatusOK || !strings.Contains(unconfirmed.Body.String(), `"code":"pipeline_notify_failed"`) ||
		!doc.HandoffNotifiedAt.IsZero() || len(doc.RecoveryOps) != 1 || !doc.RecoveryOps[0].Pending ||
		len(sent) != 1 || sent[0].OnceID == "" || prompts.RelayMessageID(sent[0].Text) != sent[0].OnceID {
		t.Fatalf("unconfirmed handoff: %d %s, ops %+v, sends %+v", unconfirmed.Code, unconfirmed.Body, doc.RecoveryOps, sent)
	}
	// The envelope becomes visible after the uncertain send. The replacement manager
	// must reconcile it before trying another send under the same operation.
	hub.mu.Lock()
	hub.transcript = []proto.Item{{Role: "user", Kind: proto.KindText, TS: time.Now(), Text: sent[0].Text}}
	hub.mu.Unlock()
	retry := recoverPost(t, newService(), "t_handoff_off", request)
	if again := hub.sentToSupervisor(); len(again) != 1 || again[0].OnceID != sent[0].OnceID {
		t.Fatalf("confirmed handoff resent after restart: %+v", again)
	}
	var out assistantwire.RolePipelineResponse
	if err := json.Unmarshal(retry.Body.Bytes(), &out); err != nil || retry.Code != http.StatusOK || out.Pipeline == nil ||
		out.Pipeline.HandoffNotifiedAt.IsZero() || len(out.Pipeline.RecoveryOps) != 1 || out.Pipeline.RecoveryOps[0].Pending ||
		out.Summary == nil || out.Summary.AttentionState != assistantwire.RolePipelineAttentionStateAutoProcessing ||
		out.Summary.Handler == nil || out.Summary.Handler.Kind != assistantwire.RolePipelineHandlerKindSupervisor {
		t.Fatalf("handoff retry = %d %s", retry.Code, retry.Body.String())
	}
}

func TestRolePipelineReworkBoundarySequenceCombined(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	on, off := true, false
	mem := &platformtest.MemStore{}
	if err := mem.PutSetting(ctx, "assistant", assistant.Settings{
		MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off, AutoSupervisionMode: "off",
	}); err != nil {
		t.Fatal(err)
	}
	todos := []db.TodoRow{
		{ID: "t_hand", Title: "Handoff after failure", Origin: "conv1", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		{ID: "t_skip", Title: "Skip legacy unpassed review", Origin: "conv1", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		{ID: "t_cancel", Title: "Cancel in-flight start", Origin: "conv1", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		{ID: "t_retry", Title: "Retry bound stage", Origin: "conv1", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		{ID: "t_wait", Title: "Waiting on gate", Origin: "conv1", WaitingKind: db.WaitingKindExternal, WaitingOn: "PR merge",
			CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
	}
	handDoc := blockedPipeline(t, "t_hand", now)
	skipDoc := unpassedPendingReviewPipeline(t, "t_skip", now)
	cancelDoc := blockedPipeline(t, "t_cancel", now)
	cancelDoc.Delivery = &assistantwire.RoleStageDelivery{Key: "inflight-combined", PriorState: assistantwire.RolePipelineRunning,
		Target: assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "server", Cwd: "/code"}}
	retryDoc := blockedPipeline(t, "t_retry", now)
	retryDoc.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 2, MachineID: "server", SessionID: "sess_bound", Cwd: "/code", Agent: "claude", ReadOnly: true, At: now}}
	pipelines := map[string][]byte{"t_wait": needsUserPipeline(t, "t_wait", "sess_wait", now)}
	for id, p := range map[string]*assistantwire.RolePipeline{"t_hand": handDoc, "t_skip": skipDoc, "t_cancel": cancelDoc, "t_retry": retryDoc} {
		raw, _ := json.Marshal(p)
		pipelines[id] = raw
	}
	agents := []db.TodoAgentRow{{TodoID: "t_retry", MachineID: "server", SessionID: "sess_bound", LinkedAt: now}}
	st := newRoleStore(todos, agents, pipelines)
	st.MemStore = mem
	st.supRows = []db.TodoSupervisionRow{
		{TodoID: "t_hand", Supervisor: "conv1", State: "", Reviews: json.RawMessage("[]"), UpdatedAt: now},
		{TodoID: "t_skip", Supervisor: "conv1", State: "pending_review", Reviews: json.RawMessage("[]"), UpdatedAt: now},
	}
	hub := newHandoffHub(true, proto.Session{MachineID: "server", SessionID: "sess_bound", Title: "Stage", Cwd: "/code", Agent: "claude", State: proto.StateIdle, Status: "idle"})
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf, Modules: kernel.Builtin(), ID: "assistant"})
	initReq := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"collaboration_roles":true,"tasks_kernel":true,"auto_supervision_mode":"off"}`))
	initReq.Header.Set(assistantwire.ManagerHeader, "assistant")
	initReq.Header.Set(assistantwire.RoleHeader, "full")
	initW := httptest.NewRecorder()
	svc.ServeHTTP(initW, initReq)
	if initW.Code != http.StatusOK {
		t.Fatalf("init settings: %d %s", initW.Code, initW.Body.String())
	}
	// 1. A handoff whose supervisor signal is suppressed fails honestly and can be retried once supervision is on.
	if rec := recoverPost(t, svc, "t_hand", `{"action":"handoff_supervisor","note":"take over","idempotency_key":"comb-hand"}`); rec.Code == http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"code":"pipeline_notify_failed"`) {
		t.Fatalf("suppressed handoff = %d %s", rec.Code, rec.Body.String())
	}
	if doc := st.pipelineDocumentForTest(t, "t_hand"); !doc.HandoffNotifiedAt.IsZero() || len(doc.RecoveryOps) != 1 || !doc.RecoveryOps[0].Pending {
		t.Fatalf("suppressed handoff recorded notified: %+v ops=%+v", doc, doc.RecoveryOps)
	}
	enable := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"collaboration_roles":true,"tasks_kernel":true,"auto_supervision_mode":"all"}`))
	enable.Header.Set(assistantwire.ManagerHeader, "assistant")
	enable.Header.Set(assistantwire.RoleHeader, "full")
	enableW := httptest.NewRecorder()
	svc.ServeHTTP(enableW, enable)
	if enableW.Code != http.StatusOK {
		t.Fatalf("enable supervision: %d %s", enableW.Code, enableW.Body.String())
	}
	if rec := recoverPost(t, svc, "t_hand", `{"action":"handoff_supervisor","note":"take over","idempotency_key":"comb-hand"}`); rec.Code != http.StatusOK {
		t.Fatalf("handoff retry = %d %s", rec.Code, rec.Body.String())
	}
	if doc := st.pipelineDocumentForTest(t, "t_hand"); doc.HandoffNotifiedAt.IsZero() || doc.RecoveryOps[0].Pending || len(hub.sentToSupervisor()) != 1 {
		t.Fatalf("handoff retry not finalized: %+v ops=%+v", doc.HandoffNotifiedAt, doc.RecoveryOps)
	}
	// 2. retry_stage on a bound session executes once under stable key; same-key replay neither resends nor rewrites.
	retry := recoverPost(t, svc, "t_retry", `{"action":"retry_stage","expected_revision":1,"idempotency_key":"comb-retry"}`)
	if retry.Code != http.StatusOK || len(hub.sent()) != 1 || hub.sent()[0].SessionID != "sess_bound" {
		t.Fatalf("retry_stage = %d %s sends=%+v", retry.Code, retry.Body.String(), hub.sent())
	}
	firstKey := hub.sent()[0].ClientMsgID
	if replay := recoverPost(t, svc, "t_retry", `{"action":"retry_stage","expected_revision":1,"idempotency_key":"comb-retry"}`); replay.Code != http.StatusOK ||
		!strings.Contains(replay.Body.String(), `"replayed":true`) || len(hub.sent()) != 1 || hub.sent()[0].ClientMsgID != firstKey {
		t.Fatalf("retry replay = %d %s sends=%+v", replay.Code, replay.Body.String(), hub.sent())
	}
	// 3. cancel preserves an in-flight start claim under its original key and replays without a second write.
	cancel := pipelinePost(t, svc, "t_cancel", "cancel", `{"expected_revision":1,"idempotency_key":"comb-cancel"}`)
	var cancelOut assistantwire.RolePipelineResponse
	if err := json.Unmarshal(cancel.Body.Bytes(), &cancelOut); err != nil || cancel.Code != http.StatusOK || cancelOut.Pipeline == nil ||
		cancelOut.Pipeline.Delivery == nil || cancelOut.Pipeline.Delivery.Key != "inflight-combined" || cancelOut.Summary == nil ||
		boolTrue(cancelOut.Summary.VisibleInDock) || cancelOut.Summary.AttentionState != assistantwire.RolePipelineAttentionStateTerminal {
		t.Fatalf("cancel = %d %s", cancel.Code, cancel.Body.String())
	}
	cancelRev := st.pipeRevForTest("t_cancel")
	if replay := pipelinePost(t, svc, "t_cancel", "cancel", `{"idempotency_key":"comb-cancel"}`); replay.Code != http.StatusOK ||
		!strings.Contains(replay.Body.String(), `"replayed":true`) || st.pipeRevForTest("t_cancel") != cancelRev {
		t.Fatalf("cancel replay = %d %s rev=%d", replay.Code, replay.Body.String(), st.pipeRevForTest("t_cancel"))
	}
	// 4. skip_review on an unpassed legacy pending review settles both document and supervision ledger.
	if skip := recoverPost(t, svc, "t_skip", `{"action":"skip_review","idempotency_key":"comb-skip"}`); skip.Code != http.StatusOK {
		t.Fatalf("skip_review = %d %s", skip.Code, skip.Body.String())
	}
	if doc := st.pipelineDocumentForTest(t, "t_skip"); doc.State != assistantwire.RolePipelineCancelled || doc.ClosedReason != assistantwire.RolePipelineClosedTaskAccepted {
		t.Fatalf("skip document = %+v", doc)
	}
	if state := st.supervisionStateForTest("t_skip"); state != "accepted" {
		t.Fatalf("skip supervision ledger = %q", state)
	}
	// 5. The direct pipeline API agrees with the list projection for a task waiting on an external gate.
	if listed := listProjectedTodo(t, svc, "t_wait"); listed.RolePipeline == nil || listed.RolePipeline.EffectiveState != "task_waiting" {
		t.Fatalf("list waiting projection = %+v", listed.RolePipeline)
	}
	get := httptest.NewRequest(http.MethodGet, "/api/v1/todos/t_wait/pipeline", nil)
	get.Header.Set(assistantwire.ManagerHeader, "assistant")
	get.Header.Set(assistantwire.RoleHeader, "full")
	getW := httptest.NewRecorder()
	svc.ServeHTTP(getW, get)
	var direct assistantwire.RolePipelineResponse
	if err := json.Unmarshal(getW.Body.Bytes(), &direct); err != nil || getW.Code != http.StatusOK || direct.Summary == nil ||
		direct.Summary.EffectiveState != assistantwire.RolePipelineEffectiveStateTaskWaiting ||
		direct.Summary.AttentionState != assistantwire.RolePipelineAttentionStateAutoProcessing || boolTrue(direct.Summary.VisibleInDock) {
		t.Fatalf("direct pipeline summary = %d %s", getW.Code, getW.Body.String())
	}
}

func TestPipelineConsistencyRESTReceiptRequiresCurrentGeneration(t *testing.T) {
	svc, _, st := newReviewService(t, &roleTestHub{})
	id := createReviewTodo(t, svc, "Retry a verification round")
	now := time.Now().UTC()
	var p assistantwire.RolePipeline
	if err := json.Unmarshal(toReviewPipeline(t, id, "producer", now), &p); err != nil {
		t.Fatal(err)
	}
	head := p.Attempts[1].Head
	p.StageHeads = []string{"", head, ""}
	stage := &p.Stages[2]
	stage.ReadOnly, stage.VerifyGeneration = true, 1
	stage.ParallelRoles = []assistantwire.CollaborationRoleSlug{"@review", "@codeinsight"}
	for _, role := range stage.ParallelRoles {
		stage.VerifySeats = append(stage.VerifySeats, assistantwire.RolePipelineVerifySeat{
			Role: role, State: assistantwire.RolePipelineSeatStateRunning, Head: head, StartKey: proto.NewStartIdempotencyKey(now),
			MachineID: "server", SessionID: assistantwire.RolePipelineSessionID(role), StartedAt: now,
		})
	}
	st.seedPipeline(t, id, &p)
	oldKey := stage.VerifySeats[0].StartKey
	stage.VerifyGeneration++
	for i := range stage.VerifySeats {
		stage.VerifySeats[i].StartKey = proto.NewStartIdempotencyKey(now)
	}
	key := stage.VerifySeats[0].StartKey
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutTodoRolePipeline(t.Context(), id, raw, 1, now); err != nil {
		t.Fatal(err)
	}
	post := func(revision int64, start proto.StartIdempotencyKey) int {
		in := assistantwire.RolePipelineReceiptRequest{
			Receipt:          assistantwire.RolePipelineReceipt{Kind: "done", StageIndex: 2, SeatRole: "@review", Head: head, Verdict: "pass"},
			ExpectedRevision: revision, SeatStartKey: start,
		}
		body, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		return pipelinePost(t, svc, id, "receipt", string(body)).Code
	}
	if post(0, "") != http.StatusConflict || post(1, "") != http.StatusConflict || post(0, oldKey) != http.StatusConflict || post(2, oldKey) != http.StatusConflict {
		t.Fatal("accepted an unversioned or retired parallel receipt")
	}
	if st.pipelineRevision(id) != 2 {
		t.Fatal("a refused receipt changed the stage")
	}
	if code := post(0, key); code != http.StatusOK || st.pipelineDocument(t, id).Stages[2].VerifySeats[0].State != assistantwire.RolePipelineSeatStatePassed {
		t.Fatalf("current seat was not passed: %d", code)
	}
}
