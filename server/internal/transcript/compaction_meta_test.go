package transcript

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCompactionTailNoticeAt(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	closedItems := []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "fix bug", TS: now.Add(-2 * time.Minute)},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "done", TS: now.Add(-time.Minute)},
		{ID: "d1", Role: "system", Kind: "turn_duration", TS: now.Add(-50 * time.Second)},
	}
	if key, _, ok := CompactionTailNoticeAt(closedItems); ok || key != "" {
		t.Fatalf("plain closed turn without compaction should not match: key=%q ok=%v", key, ok)
	}

	idleCompactItems := append(append([]proto.Item(nil), closedItems...),
		proto.Item{ID: "c1", Role: "system", Kind: proto.KindNotice, Text: CompactedNotice, Compact: &proto.Compact{Trigger: "auto"}, TS: now},
		proto.Item{ID: "c2", Role: "system", Kind: proto.KindNotice, Text: CompactSummaryNotice, TS: now.Add(time.Second)},
	)
	key, at, ok := CompactionTailNoticeAt(idleCompactItems)
	if !ok || key != "d1" || !at.Equal(now.Add(time.Second)) {
		t.Fatalf("idle compaction tail = (key=%q, at=%v, ok=%v), want (d1, %v, true)", key, at, ok, now.Add(time.Second))
	}

	inTurnCompactItems := append(append([]proto.Item(nil), closedItems...),
		proto.Item{ID: "u2", Role: "user", Kind: proto.KindText, Text: "next real task", TS: now.Add(-10 * time.Second)},
		proto.Item{ID: "c3", Role: "system", Kind: proto.KindNotice, Text: CompactedNotice, Compact: &proto.Compact{Trigger: "auto"}, TS: now},
		proto.Item{ID: "c4", Role: "system", Kind: proto.KindNotice, Text: CompactSummaryNotice, TS: now.Add(time.Second)},
	)
	if key, _, ok := CompactionTailNoticeAt(inTurnCompactItems); ok || key != "" {
		t.Fatalf("compaction during an open real turn must not match: key=%q ok=%v", key, ok)
	}
}

func TestHasOpenTurn(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	closedItems := []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "fix bug", TS: now.Add(-2 * time.Minute)},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "done", TS: now.Add(-time.Minute)},
		{ID: "d1", Role: "system", Kind: "turn_duration", TS: now.Add(-50 * time.Second)},
	}
	if HasOpenTurn(nil) || HasOpenTurn(closedItems) {
		t.Fatalf("empty or closed items must not report an open turn")
	}
	idleCompact := append(append([]proto.Item(nil), closedItems...),
		proto.Item{ID: "c1", Role: "system", Kind: proto.KindNotice, Text: CompactedNotice, Compact: &proto.Compact{Trigger: "auto"}, TS: now},
	)
	if HasOpenTurn(idleCompact) {
		t.Fatalf("compaction notice after closed turn must not report an open turn")
	}
	openPrompt := append(append([]proto.Item(nil), closedItems...),
		proto.Item{ID: "u2", Role: "user", Kind: proto.KindText, Text: "Wait, redo the iPad layout", TS: now},
	)
	if !HasOpenTurn(openPrompt) {
		t.Fatalf("user prompt after closed turn must report an open turn")
	}
	if !HasOpenTurn([]proto.Item{{ID: "t1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", TS: now}}) {
		t.Fatalf("tool use without turn_duration must report an open turn")
	}
}

func TestCompactionTailWithServerRestartNotice(t *testing.T) {
	tWork := time.Date(2026, 12, 20, 11, 31, 25, 0, time.UTC)
	tCompact := time.Date(2026, 12, 20, 11, 42, 41, 0, time.UTC)
	const endKey = "4@abcd1234#turn_duration"
	const convID = "11111111-2222-4333-8444-555555555555"
	const childID = "22222222-3333-4444-8555-666666666666"
	const fullRestartText = "All your subagents and background tasks have been stopped due to server restart. If you want a subagent to continue working, it needs to be revived."
	const bgOnlyRestartText = "All your background tasks have been stopped due to server restart. Interrupted subagents are being resumed automatically."

	mkRestartNotice := func(seq int, text string, ts time.Time) proto.Item {
		detail := text
		if !strings.HasPrefix(text, "[Notice]") {
			detail = "[Notice] " + text
		}
		return proto.Item{
			ID: "restart#0", Seq: seq, Role: "system", Kind: proto.KindNotice, Text: text, TS: ts,
			Task: &proto.TaskNote{Kind: "task", Status: "", Title: text, Detail: detail},
		}
	}

	closedBase := []proto.Item{
		{ID: "1@u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Update parser module.", TS: tWork.Add(-10 * time.Minute)},
		{ID: "2@t1#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "run_command", TS: tWork.Add(-10 * time.Second)},
		{ID: "3@r1#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, Text: "OK", TS: tWork.Add(-2 * time.Second)},
		{ID: "4@abcd1234#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Completed parser update.", TS: tWork},
		{ID: endKey, Seq: 4, Role: "system", Kind: "turn_duration", TS: tWork,
			TurnDuration: &proto.TurnDuration{Source: "agy_turn_end", ParentUUID: "4@abcd1234"}},
	}

	// 1. Finished session followed by server-restart notice (carrying map.js TaskNote), with and without /compact.
	for _, tc := range []struct {
		name string
		text string
	}{
		{"subagents_and_background", fullRestartText},
		{"background_only", bgOnlyRestartText},
		{"with_notice_prefix", "[Notice] All your subagents and background tasks have been stopped due to server restart."},
	} {
		t.Run("finished_"+tc.name, func(t *testing.T) {
			restartItem := mkRestartNotice(6, tc.text, tCompact)
			if !IsServerRestartNotice(restartItem) {
				t.Fatalf("IsServerRestartNotice = false, want true")
			}
			// Without /compact: turn is closed and not open, but CompactionTailNoticeAt must be false.
			withoutCompact := append(append([]proto.Item(nil), closedBase...), restartItem)
			if gotKey, gotAt := LastTurnEnd(withoutCompact); gotKey != endKey || !gotAt.Equal(tWork) {
				t.Fatalf("without /compact LastTurnEnd = (%q, %v), want (%q, %v)", gotKey, gotAt, endKey, tWork)
			}
			if HasOpenTurn(withoutCompact) {
				t.Fatal("without /compact HasOpenTurn = true, want false")
			}
			if key, _, ok := CompactionTailNoticeAt(withoutCompact); ok || key != "" {
				t.Fatalf("lone server-restart notice without compaction notice must not match: key=%q ok=%v", key, ok)
			}

			// With /compact + restart + checkpoint: closed, not open, and CompactionTailNoticeAt matches.
			withCompact := append(append([]proto.Item(nil), closedBase...),
				proto.Item{ID: "5@c1#0", Seq: 5, Role: "system", Kind: proto.KindNotice, Text: CompactNotice, TS: tCompact},
				restartItem,
				proto.Item{ID: "7@c1#0", Seq: 7, Role: "system", Kind: proto.KindNotice, Text: CompactedNotice, Compact: &proto.Compact{PreTokens: 300000}, TS: tCompact},
			)
			if gotKey, gotAt := LastTurnEnd(withCompact); gotKey != endKey || !gotAt.Equal(tWork) {
				t.Fatalf("with /compact LastTurnEnd = (%q, %v), want (%q, %v)", gotKey, gotAt, endKey, tWork)
			}
			if HasOpenTurn(withCompact) {
				t.Fatal("with /compact HasOpenTurn = true, want false")
			}
			gotKey, gotAt, ok := CompactionTailNoticeAt(withCompact)
			if !ok || gotKey != endKey || !gotAt.Equal(tCompact) {
				t.Fatalf("CompactionTailNoticeAt = (%q, %v, %v), want (%q, %v, true)", gotKey, gotAt, ok, endKey, tCompact)
			}
		})
	}

	// 2. Finished session where a background task was killed mid-turn (before turn_duration) and a sub-agent reported back idle.
	t.Run("finished_after_completed_task_and_subagent", func(t *testing.T) {
		midKillAt := tWork.Add(-5 * time.Minute)
		items := []proto.Item{
			{ID: "1@u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Build and audit.", TS: tWork.Add(-10 * time.Minute)},
			{ID: "2@t1#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c1", TS: tWork.Add(-9 * time.Minute)},
			{ID: "3@r1#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "Created At: 2026-12-20T11:22:25Z\nTool is running as a background task with task id: " + convID + "/task-1\nTask Description: build", TS: tWork.Add(-9 * time.Minute)},
			{ID: "4@n1#0", Seq: 4, Role: "system", Kind: proto.KindNotice, Text: "task-1", Task: &proto.TaskNote{Kind: "task", Status: "stopped", TaskID: convID + "/task-1"}, TS: midKillAt},
			{ID: "5@t2#0", Seq: 5, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Agent", ToolUseID: "c2", TS: tWork.Add(-4 * time.Minute)},
			{ID: "6@r2#0", Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c2", Text: "Created the following subagent:\n{\"conversationId\":\"" + childID + "\"}\nThe subagent will send you a message when it has completed.", TS: tWork.Add(-4 * time.Minute)},
			{ID: "7@n2#0", Seq: 7, Role: "system", Kind: proto.KindNotice, Text: "Subagent done", Task: &proto.TaskNote{Kind: "agent", Status: "completed", TaskID: childID}, TS: tWork.Add(-time.Minute)},
			{ID: "8@a1#0", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "All done.", TS: tWork},
			{ID: endKey, Seq: 8, Role: "system", Kind: "turn_duration", TS: tWork, TurnDuration: &proto.TurnDuration{Source: "agy_turn_end"}},
			{ID: "9@c1#0", Seq: 9, Role: "system", Kind: proto.KindNotice, Text: CompactNotice, TS: tCompact},
			mkRestartNotice(10, fullRestartText, tCompact),
			{ID: "11@c2#0", Seq: 11, Role: "system", Kind: proto.KindNotice, Text: CompactedNotice, TS: tCompact},
		}
		row := proto.Session{Status: proto.StatusDone, Agent: "agy"}
		row.SetBackgroundEnded([]proto.BackgroundTask{{
			ID: convID + "/task-1", Kind: proto.BackgroundTaskKindShell, Status: proto.BackgroundTaskStatusKilled, EndedAt: &midKillAt,
		}})
		if HasOpenTurnForSession(row, items) {
			t.Fatal("HasOpenTurnForSession = true, want false when prior killed task ended well before turn_duration and sub-agent reported back")
		}
		if gotKey, _ := LastTurnEndForSession(row, items); gotKey != endKey {
			t.Fatalf("LastTurnEndForSession = %q, want %q", gotKey, endKey)
		}
		if _, _, ok := CompactionTailNoticeAt(items); !ok {
			t.Fatal("CompactionTailNoticeAt = false, want true")
		}
	})

	// 3. Closed main turn + running background task killed by restart (without and with /compact, full and bg-only) MUST refuse.
	bgClosedBase := []proto.Item{
		{ID: "1@u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Run the build.", TS: tWork.Add(-2 * time.Minute)},
		{ID: "2@t1#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c1", TS: tWork.Add(-time.Minute)},
		{ID: "3@r1#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "Created At: 2026-12-20T11:30:25Z\nTool is running as a background task with task id: " + convID + "/task-1\nTask Description: npm run build", TS: tWork.Add(-time.Minute)},
		{ID: "4@a1#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Build is running in background.", TS: tWork},
		{ID: endKey, Seq: 4, Role: "system", Kind: "turn_duration", TS: tWork, TurnDuration: &proto.TurnDuration{Source: "agy_turn_end"}},
	}
	killedRow := proto.Session{Status: proto.StatusDone, Agent: "agy"}
	killedRow.SetBackgroundEnded([]proto.BackgroundTask{{
		ID: convID + "/task-1", Kind: proto.BackgroundTaskKindShell, Status: proto.BackgroundTaskStatusKilled, EndedAt: &tCompact,
	}})
	for _, tc := range []struct {
		name  string
		items []proto.Item
	}{
		{"bg_running_restart", append(append([]proto.Item(nil), bgClosedBase...), mkRestartNotice(5, fullRestartText, tCompact))},
		{"bg_running_compact_restart", append(append([]proto.Item(nil), bgClosedBase...),
			proto.Item{ID: "5@c1#0", Seq: 5, Role: "system", Kind: proto.KindNotice, Text: CompactNotice, TS: tCompact},
			mkRestartNotice(6, fullRestartText, tCompact),
			proto.Item{ID: "7@c2#0", Seq: 7, Role: "system", Kind: proto.KindNotice, Text: CompactedNotice, TS: tCompact})},
		{"bg_running_bgonly_compact", append(append([]proto.Item(nil), bgClosedBase...),
			proto.Item{ID: "5@c1#0", Seq: 5, Role: "system", Kind: proto.KindNotice, Text: CompactNotice, TS: tCompact},
			mkRestartNotice(6, bgOnlyRestartText, tCompact),
			proto.Item{ID: "7@c2#0", Seq: 7, Role: "system", Kind: proto.KindNotice, Text: CompactedNotice, TS: tCompact})},
	} {
		t.Run("refuse_"+tc.name, func(t *testing.T) {
			if !HasOpenTurn(tc.items) || !HasOpenTurnForSession(killedRow, tc.items) {
				t.Fatalf("%s must report HasOpenTurn=true", tc.name)
			}
			if key, _ := LastTurnEnd(tc.items); key != "" {
				t.Fatalf("%s LastTurnEnd = %q, want empty", tc.name, key)
			}
			if key, _ := LastTurnEndForSession(killedRow, tc.items); key != "" {
				t.Fatalf("%s LastTurnEndForSession = %q, want empty", tc.name, key)
			}
			if _, _, ok := CompactionTailNoticeAt(tc.items); ok {
				t.Fatalf("%s must refuse CompactionTailNoticeAt", tc.name)
			}
		})
	}

	// 4. Closed main turn + running sub-agent launched without report (without and with /compact, full and bg-only) MUST refuse.
	agentClosedBase := []proto.Item{
		{ID: "1@u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Delegate audit.", TS: tWork.Add(-2 * time.Minute)},
		{ID: "2@t1#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Agent", ToolUseID: "c1", TS: tWork.Add(-time.Minute)},
		{ID: "3@r1#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "Created the following subagent:\n{\"conversationId\":\"" + childID + "\"}\nThe subagent will send you a message when it has completed.", TS: tWork.Add(-time.Minute)},
		{ID: "4@a1#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Sub-agent is working.", TS: tWork},
		{ID: endKey, Seq: 4, Role: "system", Kind: "turn_duration", TS: tWork, TurnDuration: &proto.TurnDuration{Source: "agy_turn_end"}},
	}
	for _, tc := range []struct {
		name  string
		items []proto.Item
	}{
		{"subagent_running_restart", append(append([]proto.Item(nil), agentClosedBase...), mkRestartNotice(5, fullRestartText, tCompact))},
		{"subagent_running_compact_restart", append(append([]proto.Item(nil), agentClosedBase...),
			proto.Item{ID: "5@c1#0", Seq: 5, Role: "system", Kind: proto.KindNotice, Text: CompactNotice, TS: tCompact},
			mkRestartNotice(6, fullRestartText, tCompact),
			proto.Item{ID: "7@c2#0", Seq: 7, Role: "system", Kind: proto.KindNotice, Text: CompactedNotice, TS: tCompact})},
		{"subagent_running_bgonly_compact", append(append([]proto.Item(nil), agentClosedBase...),
			proto.Item{ID: "5@c1#0", Seq: 5, Role: "system", Kind: proto.KindNotice, Text: CompactNotice, TS: tCompact},
			mkRestartNotice(6, bgOnlyRestartText, tCompact),
			proto.Item{ID: "7@c2#0", Seq: 7, Role: "system", Kind: proto.KindNotice, Text: CompactedNotice, TS: tCompact})},
	} {
		t.Run("refuse_"+tc.name, func(t *testing.T) {
			if !HasOpenTurn(tc.items) {
				t.Fatalf("%s must report HasOpenTurn=true", tc.name)
			}
			if key, _ := LastTurnEnd(tc.items); key != "" {
				t.Fatalf("%s LastTurnEnd = %q, want empty", tc.name, key)
			}
			if _, _, ok := CompactionTailNoticeAt(tc.items); ok {
				t.Fatalf("%s must refuse CompactionTailNoticeAt", tc.name)
			}
		})
	}

	// 5. Row background_ended killed at/after turn_duration refuses even when items has no task-start line,
	// and a truncated page starting past seq 1 fails closed.
	t.Run("refuse_row_killed_without_start_in_items", func(t *testing.T) {
		items := append(append([]proto.Item(nil), closedBase...), mkRestartNotice(5, fullRestartText, tCompact))
		if !RowKilledByServerRestart(killedRow, items) || !HasOpenTurnForSession(killedRow, items) {
			t.Fatal("row background_ended killed at restart must block HasOpenTurnForSession")
		}
		if key, _ := LastTurnEndForSession(killedRow, items); key != "" {
			t.Fatalf("LastTurnEndForSession = %q, want empty when row shows killed task at restart", key)
		}
	})
	t.Run("refuse_truncated_page_window", func(t *testing.T) {
		paged := append([]proto.Item(nil), closedBase...)
		for i := range paged {
			paged[i].Seq += 20
		}
		paged = append(paged,
			proto.Item{ID: "25@c1#0", Seq: 25, Role: "system", Kind: proto.KindNotice, Text: CompactNotice, TS: tCompact},
			mkRestartNotice(26, fullRestartText, tCompact),
			proto.Item{ID: "27@c2#0", Seq: 27, Role: "system", Kind: proto.KindNotice, Text: CompactedNotice, TS: tCompact},
		)
		if !HasOpenTurn(paged) {
			t.Fatal("truncated transcript window (items[0].Seq > 1) must fail closed on restart notice")
		}
		if key, _ := LastTurnEnd(paged); key != "" {
			t.Fatalf("truncated window LastTurnEnd = %q, want empty", key)
		}
		if _, _, ok := CompactionTailNoticeAt(paged); ok {
			t.Fatal("truncated window must refuse CompactionTailNoticeAt")
		}
	})

	// 6. Restart interrupting an open turn (no turn_duration) stays open.
	runningTurn := []proto.Item{
		{ID: "1@u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Run build.", TS: tWork},
		{ID: "2@t1#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "run_command", TS: tWork.Add(time.Second)},
		{ID: "3@r1#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, Text: "Tool is running as a background task with task id: conv/task-1", TS: tWork.Add(2 * time.Second)},
		{ID: "4@c1#0", Seq: 4, Role: "system", Kind: proto.KindNotice, Text: CompactNotice, TS: tCompact},
		mkRestartNotice(5, fullRestartText, tCompact),
		{ID: "6@c1#0", Seq: 6, Role: "system", Kind: proto.KindNotice, Text: CompactedNotice, TS: tCompact},
	}
	if !HasOpenTurn(runningTurn) {
		t.Fatal("restart interrupting an open turn must report HasOpenTurn=true")
	}
	if key, _ := LastTurnEnd(runningTurn); key != "" {
		t.Fatalf("restart interrupting an open turn must have empty LastTurnEnd, got %q", key)
	}
	if _, _, ok := CompactionTailNoticeAt(runningTurn); ok {
		t.Fatal("restart interrupting an open turn must not match CompactionTailNoticeAt")
	}

	// 7. Non-restart sender=system notices, task/sub-agent receipts, wake/user/injected/spoofed items,
	// word-boundary mismatches, and post-restart activity must refuse.
	for _, tc := range []struct {
		name         string
		item         proto.Item
		wantOpenTurn bool
	}{
		{
			name:         "subagent_error_system_notice",
			item:         proto.Item{ID: "s1", Role: "system", Kind: proto.KindNotice, Text: "The subagent Auditor encountered an error.", Task: &proto.TaskNote{Kind: "task", Status: "", Title: "The subagent Auditor encountered an error."}, TS: tCompact},
			wantOpenTurn: true,
		},
		{
			name:         "idle_30m_system_notice",
			item:         proto.Item{ID: "s2", Role: "system", Kind: proto.KindNotice, Text: "The conversation has been idle for 30m with background tasks or subagents still running.", Task: &proto.TaskNote{Kind: "task", Status: "", Title: "The conversation has been idle for 30m"}, TS: tCompact},
			wantOpenTurn: true,
		},
		{
			name:         "user_force_cancellation_notice",
			item:         proto.Item{ID: "s3", Role: "system", Kind: proto.KindNotice, Text: "All your subagents and background tasks have been stopped due to user force cancellation.", Task: &proto.TaskNote{Kind: "task", Status: "", Title: "All your subagents and background tasks have been stopped due to user force cancellation."}, TS: tCompact},
			wantOpenTurn: true,
		},
		{
			name:         "task_receipt_with_restart_text",
			item:         proto.Item{ID: "x1", Role: "system", Kind: proto.KindNotice, Text: "All your subagents and background tasks have been stopped due to server restart.", Task: &proto.TaskNote{Kind: "task", TaskID: "conv/task-1", Status: "completed"}, TS: tCompact},
			wantOpenTurn: true,
		},
		{
			name:         "subagent_report_with_restart_text",
			item:         proto.Item{ID: "x2", Role: "system", Kind: proto.KindNotice, Text: "All your subagents and background tasks have been stopped due to server restart.", Task: &proto.TaskNote{Kind: "agent", TaskID: "child-1", Status: "completed"}, TS: tCompact},
			wantOpenTurn: true,
		},
		{
			name:         "wake_notice_with_restart_text",
			item:         proto.Item{ID: "x3", Role: "system", Kind: proto.KindNotice, Text: "All your subagents and background tasks have been stopped due to server restart.", Wake: true, TS: tCompact},
			wantOpenTurn: true,
		},
		{
			name:         "user_message_with_restart_text",
			item:         proto.Item{ID: "x4", Role: "user", Kind: proto.KindNotice, Text: "All your subagents and background tasks have been stopped due to server restart.", TS: tCompact},
			wantOpenTurn: true,
		},
		{
			name:         "injected_notice_with_restart_text",
			item:         proto.Item{ID: "x5", Role: "system", Kind: proto.KindNotice, Text: "All your subagents and background tasks have been stopped due to server restart.", Injected: &proto.Injected{Kind: "test"}, TS: tCompact},
			wantOpenTurn: true,
		},
		{
			name:         "word_boundary_mismatch",
			item:         proto.Item{ID: "x6", Role: "system", Kind: proto.KindNotice, Text: "All your subagents and background tasks have been stopped due to server restartx", Task: &proto.TaskNote{Kind: "task", Status: ""}, TS: tCompact},
			wantOpenTurn: true,
		},
		{
			name:         "spoofed_task_detail_mismatch",
			item:         proto.Item{ID: "x7", Role: "system", Kind: proto.KindNotice, Text: "All your subagents and background tasks have been stopped due to server restart.", Task: &proto.TaskNote{Kind: "task", Status: "", Title: "All your subagents and background tasks have been stopped due to server restart.", Detail: "Actual task output"}, TS: tCompact},
			wantOpenTurn: true,
		},
		{
			name:         "post_restart_assistant_activity",
			item:         proto.Item{ID: "x8", Role: "assistant", Kind: proto.KindText, Text: "Resuming work now.", TS: tCompact.Add(time.Second)},
			wantOpenTurn: true,
		},
	} {
		t.Run("refuse_"+tc.name, func(t *testing.T) {
			if IsServerRestartNotice(tc.item) {
				t.Fatalf("IsServerRestartNotice must be false for %s", tc.name)
			}
			tail := append(append([]proto.Item(nil), closedBase...),
				proto.Item{ID: "5@c1#0", Seq: 5, Role: "system", Kind: proto.KindNotice, Text: CompactNotice, TS: tCompact},
				tc.item,
				proto.Item{ID: "7@c1#0", Seq: 7, Role: "system", Kind: proto.KindNotice, Text: CompactedNotice, TS: tCompact},
			)
			if _, _, ok := CompactionTailNoticeAt(tail); ok {
				t.Fatalf("CompactionTailNoticeAt must refuse %s", tc.name)
			}
			if got := HasOpenTurn(tail); got != tc.wantOpenTurn {
				t.Fatalf("HasOpenTurn = %v, want %v", got, tc.wantOpenTurn)
			}
		})
	}
}
