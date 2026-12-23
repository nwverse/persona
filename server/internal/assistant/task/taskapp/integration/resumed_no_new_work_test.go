package integration_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func closedAgyItems(at time.Time, turnKey, reply string) []proto.Item {
	return []proto.Item{
		{ID: "u-" + turnKey, Role: "user", Kind: proto.KindText, Text: "Upgrade session domain", TS: at.Add(-2 * time.Second)},
		{ID: "a-" + turnKey, Role: "assistant", Kind: proto.KindText, Text: reply, TS: at.Add(-time.Second)},
		{
			ID: turnKey + "#turn_duration", Role: "system", Kind: "turn_duration", TS: at,
			TurnDuration: &proto.TurnDuration{DurationMS: 1000, Source: "agy_turn_end", ParentUUID: "a-" + turnKey, UserItemID: "u-" + turnKey},
		},
	}
}

type stuckResumedSeedOpts struct {
	ledgerMode      string // "matched", "none", "unnamed", "old_failed", "new_unjudged", "interrupted_resumed"
	aliased         bool
	followedAfter   bool
	trailingCompact bool
	noJudgeModel    bool
	judgeFails      bool
	secondAgent     bool
	secondWorking   bool
	secondNewRound  bool
	agentWorking    bool
	openTurn        bool
	interruptedTurn bool
	newClosedRound  bool
	clockSkewNewKey bool
	offlineMachine  bool
	missingSession  bool
	unreadableItems bool
	userCheck       bool
}

func seedStuckResumedDeployTask(t *testing.T, opts stuckResumedSeedOpts) (*assistant.Service, *reopenDeadlockHub, *db.DB, string, string, string) {
	t.Helper()
	s, _, database, todoID, sid := setupReopenDeadlockEnv(t, `{"verdict":"done","reason":"done"}`)
	ctx := t.Context()
	// Stop the initial service before seeding pre-upgrade DB rows so background markRound writes cannot race the seed.
	s.Close()

	tDone := time.Now().UTC().Add(-72 * time.Hour).Truncate(time.Second)
	tReview := tDone.Add(2*time.Minute + 17*time.Second)
	tResumed := tDone.Add(11*time.Minute + 57*time.Second).Add(305049 * time.Microsecond)
	tToday := time.Now().UTC().Truncate(time.Second)

	if _, err := database.LinkTodoAgent(ctx, todoID, "box", sid, "Upgrade Session Domain To 2.1.353", "/code/app", "agy", "", tDone.Add(-10*time.Minute)); err != nil {
		t.Fatalf("backdate primary agent link: %v", err)
	}
	secondSID := "wrk-peer-0002"
	if opts.secondAgent {
		if _, err := database.LinkTodoAgent(ctx, todoID, "box", secondSID, "Helper worker", "/code/app", "claude", "", tDone.Add(-10*time.Minute)); err != nil {
			t.Fatalf("link second agent: %v", err)
		}
	}

	reviewsRaw, _ := json.Marshal([]map[string]any{{
		"at":         tReview,
		"verdict":    "parked",
		"reason":     "Waiting for deployment",
		"waiting_on": "external_event",
		"checks":     acceptChecks(),
		"evidence": map[string]any{
			"kind": "external_event", "target": "local_hub", "wake": "deployed",
			"deploy_contains": map[string]any{
				"environment": "local_hub", "repository": "nwverse/persona",
				"commit": "a1d9380ceabb388827c52b11a217bb785a1bfafe",
			},
		},
		"deploy_observation": map[string]any{
			"checked_at": tToday, "build": "a1d9380ceabb388827c52b11a217bb785a1bfafe", "pending_since": tToday,
		},
	}})
	rows, err := database.ListTodoSupervision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.TodoID == todoID {
			r.State = "pending_review"
			r.ResumedAt = &tResumed
			r.PendingSince = &tToday
			fAt := tReview
			if opts.followedAfter {
				fAt = tResumed.Add(200 * time.Millisecond)
			}
			r.FollowedUpAt = &fAt
			r.Reviews = reviewsRaw
			r.UpdatedAt = tToday
			if err := database.PutTodoSupervision(ctx, r); err != nil {
				t.Fatalf("seed supervision: %v", err)
			}
		}
	}

	if err := database.PutSetting(ctx, db.TodoStagesKey, map[string]any{
		todoID: map[string]any{
			"stage": "merge",
			"delivery": map[string]any{
				"state": "merged",
				"at":    tDone.Add(time.Minute),
			},
			"check": map[string]any{
				"verdict":    "",
				"at":         tToday,
				"work_since": time.Time{},
				"delivery_verification": assistantwire.DeliveryVerification{
					SchemaVersion: assistantwire.DeliveryVerificationSchemaVersion,
					CheckedAt:     tToday,
				},
			},
		},
	}); err != nil {
		t.Fatalf("seed todo_stages: %v", err)
	}

	if err := database.PutSetting(ctx, "assistant.task_rounds", map[string]any{}); err != nil {
		t.Fatalf("clear task_rounds: %v", err)
	}
	turnKey := "turn-1131#turn_duration"
	switch opts.ledgerMode {
	case "matched":
		if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{
			"since": tDone.Add(-time.Hour),
			"turns": map[string]any{
				todoID: map[string]any{
					"machine": "box", "session": sid, "key": turnKey, "rev": 20,
					"seen": tDone, "state": "done", "work": tDone.Add(-5 * time.Minute), "at": tDone,
					"judged": map[string]any{
						"check": map[string]any{"verdict": "done", "reason": "done"},
						"at":    tDone.Add(5 * time.Second),
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	case "unnamed":
		if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{
			"since": tDone.Add(-time.Hour),
			"turns": map[string]any{
				todoID: map[string]any{
					"machine": "box", "session": sid, "key": "", "open": "u-turn-1131", "rev": 20,
					"seen": tDone, "state": "done", "work": tDone.Add(-5 * time.Minute), "at": tDone,
					"judged": map[string]any{
						"check": map[string]any{"verdict": "done", "reason": "done"},
						"at":    tDone.Add(5 * time.Second),
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	case "old_failed":
		if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{
			"since": tDone.Add(-time.Hour),
			"turns": map[string]any{
				todoID: map[string]any{
					"machine": "box", "session": sid, "key": turnKey, "rev": 20,
					"seen": tDone, "state": "done", "work": tDone.Add(-5 * time.Minute), "at": tDone,
					"judge_failures": 1,
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	case "new_unjudged":
		if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{
			"since": tDone.Add(-time.Hour),
			"turns": map[string]any{
				todoID: map[string]any{
					"machine": "box", "session": sid, "key": "turn-new#turn_duration", "rev": 25,
					"seen": tResumed.Add(time.Minute), "state": "done", "work": tResumed, "at": tResumed.Add(time.Minute),
					"judge_failures": 1,
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	case "interrupted_resumed":
		if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{
			"since": tDone.Add(-time.Hour),
			"turns": map[string]any{
				todoID: map[string]any{
					"machine": "box", "session": sid, "key": "turn-abort#1", "rev": 25,
					"seen": tResumed.Add(time.Minute), "state": "interrupted", "work": tResumed, "at": tResumed.Add(time.Minute),
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	case "none":
		if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{
			"since": tDone.Add(-time.Hour),
			"turns": map[string]any{},
		}); err != nil {
			t.Fatal(err)
		}
	}

	hub2 := &reopenDeadlockHub{
		settleIntegrationHub: newSettleIntegrationHub(t, `{"verdict":"done","reason":"done"}`),
		failItems:            opts.unreadableItems || opts.missingSession,
	}
	if opts.noJudgeModel {
		hub2.setNoJudgeModel()
	}
	if opts.judgeFails {
		hub2.setJudge("", true)
	}
	hub2.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})

	items := closedAgyItems(tDone, "turn-1131", "Upgrade Session Domain To 2.1.353 complete.")
	if opts.trailingCompact {
		items = append(items, proto.Item{
			ID: "compact-1", Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice, TS: tResumed,
		})
	}
	if opts.openTurn {
		items = append(items, proto.Item{
			ID: "u-open", Role: "user", Kind: proto.KindText, Text: "Please check one more file", TS: tResumed.Add(time.Second),
		})
	}
	if opts.interruptedTurn {
		items = []proto.Item{
			{ID: "u-int", Role: "user", Kind: proto.KindText, Text: "Follow up", TS: tResumed.Add(time.Second)},
			{ID: "a-int", Role: "assistant", Kind: proto.KindText, Text: "Starting...", TS: tResumed.Add(2 * time.Second)},
			{ID: "turn-abort#1", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: tResumed.Add(3 * time.Second)},
		}
	}
	if opts.newClosedRound {
		items = closedAgyItems(tResumed.Add(time.Minute), "turn-new", "Finished follow-up round.")
	}
	if opts.clockSkewNewKey {
		items = closedAgyItems(tResumed.Add(-500*time.Millisecond), "turn-new-skew", "Finished follow-up round on slower clock.")
	}

	listedSID := sid
	if opts.aliased {
		listedSID = "agy-canonical-conv-1"
	}
	hub2.setItems(sid, items...)
	hub2.setItems(listedSID, items...)

	status, state := proto.StatusDone, proto.StateUnread
	if opts.agentWorking {
		status, state = proto.StatusWorking, proto.StateWorking
	}
	row := proto.Session{
		SessionID: listedSID, MachineID: "box", Agent: "agy",
		Title:  "Upgrade Session Domain To 2.1.353",
		Status: status, State: state, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		UpdatedAt:    tDone, Rev: 20,
	}
	if opts.aliased {
		row.SetAliases([]string{sid})
	}

	var boxRows []proto.Session
	if !opts.missingSession {
		boxRows = append(boxRows, row)
	}
	if opts.secondAgent {
		peerItems := closedClaudeItems(tDone.Add(-time.Minute), "turn-peer-1", "Helper work finished.")
		peerStatus, peerState := proto.StatusIdle, proto.StateIdle
		if opts.secondWorking {
			peerStatus, peerState = proto.StatusWorking, proto.StateWorking
		}
		if opts.secondNewRound {
			peerItems = closedClaudeItems(tResumed.Add(time.Minute), "turn-peer-2", "Helper new round.")
		}
		hub2.setItems(secondSID, peerItems...)
		boxRows = append(boxRows, proto.Session{
			SessionID: secondSID, MachineID: "box", Agent: "claude",
			Title: "Helper worker", Status: peerStatus, State: peerState, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
			UpdatedAt:    tDone.Add(-time.Minute), Rev: 12,
		})
	}
	if opts.offlineMachine {
		hub2.setMachineErr("box", errors.New("machine offline"))
	} else {
		hub2.setSessions("box", boxRows...)
	}

	devs2 := &reopenDeadlockDevices{
		settleIntegrationDevices: &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub2.settleIntegrationHub},
		hub2:                     hub2,
	}
	s2 := assistant.New(assistant.Options{
		Hub: hub2, Devices: devs2, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t),
	})
	t.Cleanup(s2.Close)
	return s2, hub2, database, todoID, sid, listedSID
}

// Verifies that pre-existing stuck tasks whose agents have all stopped and whose resumed round
// provably had no new work become unblocked in task_get and closable via task_review(accepted)
// after an upgrade without editing the database or running redundant judge calls.
func TestResumedNoNewWorkAcceptsAfterUpgrade(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts stuckResumedSeedOpts
	}{
		{
			name: "matched_ledger_unread_finished",
			opts: stuckResumedSeedOpts{ledgerMode: "matched"},
		},
		{
			name: "aliased_session_unread_finished",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", aliased: true},
		},
		{
			name: "no_ledger_zero_work_since_judge_unavailable",
			opts: stuckResumedSeedOpts{ledgerMode: "none", judgeFails: true},
		},
		{
			name: "unnamed_ledger_zero_work_since",
			opts: stuckResumedSeedOpts{ledgerMode: "unnamed", judgeFails: true},
		},
		{
			name: "prior_review_after_old_failed_judge",
			opts: stuckResumedSeedOpts{ledgerMode: "old_failed", judgeFails: true},
		},
		{
			name: "trailing_compaction_notice_at_resumed_at",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", trailingCompact: true},
		},
		{
			name: "multi_agent_all_stopped_no_new_work",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", secondAgent: true},
		},
		{
			name: "user_check_acceptance_clears_resumed_at",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", aliased: true, userCheck: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, _, todoID, _, _ := seedStuckResumedDeployTask(t, tc.opts)

			view, err := runToolOn(t, s, "server", "main0001", "task_get", map[string]any{"id": todoID})
			if err != nil {
				t.Fatalf("task_get: %v", err)
			}
			if strings.Contains(view, "new_round_pending") {
				t.Fatalf("task_get must not report new_round_pending when stopped agents had no new work: %s", view)
			}
			if readReopenTodo(t, s, todoID).Supervision.ResumedAt == nil {
				t.Fatal("task_get must not mutate persisted resumed_at before explicit review")
			}

			beforeJudge := hub.judgeCalls.Load()
			res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "user_check": tc.opts.userCheck,
				"note": "Deployment observed and verified", "checks": acceptChecks(),
			})
			if err != nil {
				t.Fatalf("task_review(accepted) failed: %v (%s)", err, res)
			}
			if got := hub.judgeCalls.Load() - beforeJudge; got != 0 {
				t.Fatalf("expected 0 redundant judge calls for no-new-work accept, got %d", got)
			}
			final := readReopenTodo(t, s, todoID)
			if final.Supervision == nil || final.Supervision.ResumedAt != nil {
				t.Fatalf("resumed_at must be cleared on accept: %+v", final.Supervision)
			}
			if (final.DoneAt == nil) != tc.opts.userCheck {
				t.Fatalf("unexpected done_at=%v for user_check=%v (sup=%+v)", final.DoneAt, tc.opts.userCheck, final.Supervision)
			}
		})
	}
}

// Verifies that acceptance remains refused (and task_get stays blocked on new_round_pending) when
// an agent is working, a real new round is waiting to be judged or open, the latest round was
// interrupted, a follow-up send was delivered after resumed_at, or session evidence cannot be read.
func TestResumedNoNewWorkStillRefusesUnsafeCases(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts stuckResumedSeedOpts
	}{
		{
			name: "agent_working",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", agentWorking: true},
		},
		{
			name: "real_new_round_waiting_to_be_judged",
			opts: stuckResumedSeedOpts{ledgerMode: "new_unjudged", newClosedRound: true, judgeFails: true},
		},
		{
			name: "real_new_round_open_turn",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", openTurn: true},
		},
		{
			name: "real_new_round_clock_skew_different_key",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", clockSkewNewKey: true, judgeFails: true},
		},
		{
			name: "latest_round_interrupted_transcript",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", interruptedTurn: true},
		},
		{
			name: "latest_round_interrupted_ledger",
			opts: stuckResumedSeedOpts{ledgerMode: "interrupted_resumed", interruptedTurn: true},
		},
		{
			name: "computer_offline",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", offlineMachine: true},
		},
		{
			name: "session_missing",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", missingSession: true},
		},
		{
			name: "transcript_unreadable",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", unreadableItems: true},
		},
		{
			name: "multi_agent_second_working",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", secondAgent: true, secondWorking: true},
		},
		{
			name: "multi_agent_second_new_round_unjudged",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", secondAgent: true, secondNewRound: true, judgeFails: true},
		},
		{
			name: "delivered_send_after_resumed_at",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", followedAfter: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _, todoID, _, _ := seedStuckResumedDeployTask(t, tc.opts)

			view, err := runToolOn(t, s, "server", "main0001", "task_get", map[string]any{"id": todoID})
			if err != nil {
				t.Fatalf("task_get: %v", err)
			}
			if !strings.Contains(view, "new_round_pending") {
				t.Fatalf("task_get must keep new_round_pending for %s: %s", tc.name, view)
			}

			res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "note": "Should be refused", "checks": acceptChecks(),
			})
			if err == nil || !strings.Contains(err.Error(), "new round of work") {
				t.Fatalf("expected refusal for %s, got res=%q err=%v", tc.name, res, err)
			}
			cur := readReopenTodo(t, s, todoID)
			if cur.DoneAt != nil || cur.Supervision == nil || cur.Supervision.ResumedAt == nil {
				t.Fatalf("refused accept for %s must keep task open and resumed_at set: done_at=%v sup=%+v", tc.name, cur.DoneAt, cur.Supervision)
			}
		})
	}
}

// Verifies that leader-supervised tasks also accept when stopped workers provably had no new work
// in a resumed round.
func TestResumedNoNewWorkLeaderReviewAccepts(t *testing.T) {
	ctx := t.Context()
	st := openIsolatedManagerDB(t)
	hub := &reopenDeadlockHub{settleIntegrationHub: newSettleIntegrationHub(t, `{"verdict":"done","reason":"worker done"}`)}
	now := time.Now().UTC()
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "main0001",
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	const leadSID = "lead-nw-01"
	hub.setSessions("box", proto.Session{
		SessionID: leadSID, MachineID: "box", Agent: "claude", Title: "Lead feature",
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app", PaneID: "%1", UpdatedAt: now,
	})
	devs := &reopenDeadlockDevices{
		settleIntegrationDevices: &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub},
		hub2:                     hub,
	}
	s := assistant.New(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
	t.Cleanup(s.Close)

	if res, err := runToolOn(t, s, "server", "main0001", "agent_supervise", map[string]any{
		"machine": "box", "session_id": leadSID, "role": "leader", "done_when": []string{"feature complete"},
	}); err != nil {
		t.Fatalf("agent_supervise leader: %v (%s)", err, res)
	}
	if res, err := runAgentToolOn(t, s, "box", leadSID, "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title": "Worker step", "role": "worker",
			"goal": "Implement helper", "prompt": "Implement helper", "done_when": []string{"tests pass"},
		}},
	}); err != nil {
		t.Fatalf("worker task_plan: %v (%s)", err, res)
	}
	var workerTodo staleTodoDetail
	waitUntil(t, "leader worker todo linked", func() bool {
		code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK {
			return false
		}
		var list struct{ Todos []staleTodoDetail }
		if json.Unmarshal(body, &list) != nil {
			return false
		}
		for _, td := range list.Todos {
			if td.Title == "Worker step" && len(td.Agents) > 0 {
				workerTodo = td
				return true
			}
		}
		return false
	})
	workerSID := workerTodo.Agents[0].SessionID
	tDone := now.Add(-2 * time.Hour).Truncate(time.Second)
	tReview := tDone.Add(2 * time.Minute)
	tResumed := tDone.Add(10 * time.Minute)

	// Seed prior review, resumed_at, and closed pre-resumed turn, then restart cleanly.
	s.Close()
	if _, err := st.LinkTodoAgent(ctx, workerTodo.ID, "box", workerSID, "Worker step", "/code/app", "agy", "", tDone.Add(-10*time.Minute)); err != nil {
		t.Fatalf("backdate leader worker link: %v", err)
	}
	reviewsRaw, _ := json.Marshal([]map[string]any{{
		"at": tReview, "verdict": "parked", "reason": "Waiting for deploy", "waiting_on": "external_event", "checks": acceptChecks(),
	}})
	rows, err := st.ListTodoSupervision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.TodoID == workerTodo.ID {
			r.State = "pending_review"
			r.ResumedAt = &tResumed
			r.FollowedUpAt = &tReview
			r.Reviews = reviewsRaw
			r.UpdatedAt = now
			if err := st.PutTodoSupervision(ctx, r); err != nil {
				t.Fatal(err)
			}
		}
	}
	hub.setItems(workerSID, closedAgyItems(tDone, "turn-lead-w1", "Worker done.")...)
	hub.setSessions("box",
		proto.Session{SessionID: leadSID, MachineID: "box", Agent: "claude", Title: "Lead feature",
			Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app", PaneID: "%1", UpdatedAt: now},
		proto.Session{SessionID: workerSID, MachineID: "box", Agent: "agy", Title: "Worker step",
			Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: tDone, Rev: 15},
	)
	s2 := assistant.New(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
	t.Cleanup(s2.Close)

	if res, err := runAgentToolOn(t, s2, "box", leadSID, "task_review", map[string]any{
		"todo_id": workerTodo.ID, "verdict": "accepted", "note": "Verified", "checks": acceptChecks(),
	}); err != nil {
		t.Fatalf("leader task_review(accepted) failed: %v (%s)", err, res)
	}
	if cur := readStaleTodo(t, s2, workerTodo.ID); cur.DoneAt == nil || cur.Supervision.ResumedAt != nil {
		t.Fatalf("leader accept did not close todo and clear resumed_at: done_at=%v sup=%+v", cur.DoneAt, cur.Supervision)
	}
}
