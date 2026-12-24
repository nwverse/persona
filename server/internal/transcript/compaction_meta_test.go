package transcript

import (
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

	closedBase := []proto.Item{
		{ID: "1@u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Update parser module.", TS: tWork.Add(-10 * time.Minute)},
		{ID: "2@t1#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "run_command", TS: tWork.Add(-10 * time.Second)},
		{ID: "3@r1#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, Text: "OK", TS: tWork.Add(-2 * time.Second)},
		{ID: "4@abcd1234#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Completed parser update.", TS: tWork},
		{ID: endKey, Seq: 4, Role: "system", Kind: "turn_duration", TS: tWork,
			TurnDuration: &proto.TurnDuration{Source: "agy_turn_end", ParentUUID: "4@abcd1234"}},
	}

	// Anonymised tail matching a completed turn followed by /compact + server-restart system notice + checkpoint.
	for _, tc := range []struct {
		name string
		text string
	}{
		{"subagents_and_background", "All your subagents and background tasks have been stopped due to server restart. If you want a subagent to continue working, it needs to be revived."},
		{"background_only", "All your background tasks have been stopped due to server restart. Interrupted subagents are being resumed automatically."},
		{"with_notice_prefix", "[Notice] All your subagents and background tasks have been stopped due to server restart."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restartItem := proto.Item{ID: "6@c1#0", Seq: 6, Role: "system", Kind: proto.KindNotice, Text: tc.text, TS: tCompact}
			meta, compact := IsCompactionMetaItem(restartItem)
			if !meta || compact {
				t.Fatalf("IsCompactionMetaItem(restart) = (%v, %v), want (true, false)", meta, compact)
			}
			items := append(append([]proto.Item(nil), closedBase...),
				proto.Item{ID: "5@c1#0", Seq: 5, Role: "system", Kind: proto.KindNotice, Text: CompactNotice, TS: tCompact},
				restartItem,
				proto.Item{ID: "7@c1#0", Seq: 7, Role: "system", Kind: proto.KindNotice, Text: CompactedNotice, Compact: &proto.Compact{PreTokens: 300000}, TS: tCompact},
			)
			if gotKey, gotAt := LastTurnEnd(items); gotKey != endKey || !gotAt.Equal(tWork) {
				t.Fatalf("LastTurnEnd = (%q, %v), want (%q, %v)", gotKey, gotAt, endKey, tWork)
			}
			if HasOpenTurn(items) {
				t.Fatal("HasOpenTurn = true, want false for closed turn followed by /compact and plain server-restart notice")
			}
			gotKey, gotAt, ok := CompactionTailNoticeAt(items)
			if !ok || gotKey != endKey || !gotAt.Equal(tCompact) {
				t.Fatalf("CompactionTailNoticeAt = (%q, %v, %v), want (%q, %v, true)", gotKey, gotAt, ok, endKey, tCompact)
			}
		})
	}

	// Refusal cases:
	// 1. Lone server-restart notice without any compaction notice must NOT satisfy CompactionTailNoticeAt.
	loneRestart := append(append([]proto.Item(nil), closedBase...),
		proto.Item{ID: "6@c1#0", Seq: 6, Role: "system", Kind: proto.KindNotice, Text: "All your subagents and background tasks have been stopped due to server restart.", TS: tCompact},
	)
	if key, _, ok := CompactionTailNoticeAt(loneRestart); ok || key != "" {
		t.Fatalf("lone server-restart notice without compaction notice must not match: key=%q ok=%v", key, ok)
	}

	// 2. Restart interrupting a running turn (no turn_duration) or running background task stays open.
	runningTurn := []proto.Item{
		{ID: "1@u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Run build.", TS: tWork},
		{ID: "2@t1#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "run_command", TS: tWork.Add(time.Second)},
		{ID: "3@r1#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, Text: "Tool is running as a background task with task id: conv/task-1", TS: tWork.Add(2 * time.Second)},
		{ID: "4@c1#0", Seq: 4, Role: "system", Kind: proto.KindNotice, Text: CompactNotice, TS: tCompact},
		{ID: "5@c1#0", Seq: 5, Role: "system", Kind: proto.KindNotice, Text: "All your subagents and background tasks have been stopped due to server restart.", TS: tCompact},
		{ID: "6@c1#0", Seq: 6, Role: "system", Kind: proto.KindNotice, Text: CompactedNotice, TS: tCompact},
	}
	if !HasOpenTurn(runningTurn) {
		t.Fatal("restart interrupting a running background task / turn must still report HasOpenTurn=true")
	}
	if key, _ := LastTurnEnd(runningTurn); key != "" {
		t.Fatalf("restart interrupting a running turn must have empty LastTurnEnd, got %q", key)
	}
	if _, _, ok := CompactionTailNoticeAt(runningTurn); ok {
		t.Fatal("restart interrupting a running turn must not match CompactionTailNoticeAt")
	}

	// 3. Task receipts, sub-agent reports, wake/user/injected/spoofed items, word-boundary mismatches, and post-restart activity must refuse.
	for _, tc := range []struct {
		name         string
		item         proto.Item
		wantOpenTurn bool
	}{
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
			item:         proto.Item{ID: "x6", Role: "system", Kind: proto.KindNotice, Text: "All your subagents and background tasks have been stopped due to server restartx", TS: tCompact},
			wantOpenTurn: false,
		},
		{
			name:         "arbitrary_system_notice",
			item:         proto.Item{ID: "x7", Role: "system", Kind: proto.KindNotice, Text: "Unrelated notice", TS: tCompact},
			wantOpenTurn: false,
		},
		{
			name:         "post_restart_assistant_activity",
			item:         proto.Item{ID: "x8", Role: "assistant", Kind: proto.KindText, Text: "Resuming work now.", TS: tCompact.Add(time.Second)},
			wantOpenTurn: true,
		},
	} {
		t.Run("refuse_"+tc.name, func(t *testing.T) {
			if meta, compact := IsCompactionMetaItem(tc.item); meta || compact {
				t.Fatalf("IsCompactionMetaItem = (%v, %v), want (false, false)", meta, compact)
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
