package convattention

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssistantSilentSupervisionAndFoldedBackgroundUnread(t *testing.T) {
	ctx := t.Context()
	t0 := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)

	t.Run("direction leader silent supervision and interaction_answer finish_silent suppress unread without affecting main", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			toolName string
			toolIn   string
			toolOut  string
		}{
			{
				name:     "supervision_finish silent",
				toolName: "mcp__persona__supervision_finish",
				toolIn:   `{"visibility":"silent","summary":"Handled silently"}`,
				toolOut:  `{"visibility":"silent","summary":"Handled silently"}`,
			},
			{
				name:     "interaction_answer finish_silent",
				toolName: "mcp__persona__interaction_answer",
				toolIn:   `{"id":"ix1","answer":"approved","finish_silent":true}`,
				toolOut:  `{"answered":true,"visibility":"silent","summary":"Answered silently"}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				store := &platformtest.MemStore{}
				c, h := newAttentionOn(t, store)
				visibleAt := t0
				silentAt := t0.Add(10 * time.Minute)
				items := []proto.Item{
					attentionTestItem(1, visibleAt.Add(-time.Minute), "user", proto.KindText, "Plan the release"),
					attentionTestItem(2, visibleAt.Add(-time.Second), "assistant", proto.KindText, "Release plan ready"),
					attentionTestItem(3, visibleAt, "", "turn_duration", ""),
					{Seq: 4, TS: silentAt.Add(-time.Minute), Role: "user", Kind: proto.KindText,
						Text: prompts.MessageSourceText("Worker finished subtask", &proto.MessageSource{Kind: proto.SourceSupervision})},
					attentionTestTool(5, silentAt.Add(-2*time.Second), "fin", tc.toolName, tc.toolIn),
					attentionTestResult(6, silentAt.Add(-time.Second), "fin", tc.toolOut, false),
					attentionTestItem(7, silentAt, "", "turn_duration", ""),
				}
				h.setItems(items...)

				// Untracked non-main chat triggers zero transcript reads and stays unread.
				row := proto.Session{
					MachineID: "server", SessionID: "leader-1", Assistant: true,
					Status: proto.StatusDone, State: proto.StateUnread, Rev: 12,
					SeenAt: visibleAt.Add(time.Second),
					Work:   &proto.WorkState{JustFinished: true},
				}
				c.Refresh(row, "conv-main", "server")
				c.Apply(&row, "conv-main", "server")
				if row.State != proto.StateUnread || attentionReads(h) != 0 {
					t.Fatalf("untracked chat was modified or scanned: state=%s reads=%d", row.State, attentionReads(h))
				}

				// Track on demand (as assistant.send / supervision_finish does), then restart on the same store.
				c.TrackBackgroundSource(ctx, "server", "leader-1", proto.SourceSupervision, &proto.MessageSource{Kind: proto.SourceSupervision})
				c, h = newAttentionOn(t, store)
				h.setItems(items...)

				if _, ok := c.mainConversationAttention(ctx, "server", "leader-1", row.Rev); !ok {
					t.Fatal("expected tracked direction leader conversation to classify")
				}
				// SilentReaction must stay false for supervision rounds (never suppress reaction-only push gate).
				if c.SilentReaction(ctx, "server", row) {
					t.Fatal("SilentReaction = true for supervision round, want false")
				}

				// Earlier visible reply already seen: suppress unread and clear stale JustFinished.
				c.Apply(&row, "conv-main", "server")
				if row.State != proto.StateIdle {
					t.Fatalf("state = %s, want idle after silent supervision round", row.State)
				}
				if row.Work != nil && row.Work.JustFinished {
					t.Fatal("Work.JustFinished remained true after silent suppression")
				}

				// Earlier visible reply NOT yet seen: must stay unread (never swallow real unread).
				unreadEarlier := row
				unreadEarlier.State = proto.StateUnread
				unreadEarlier.SeenAt = visibleAt.Add(-2 * time.Minute)
				c.Apply(&unreadEarlier, "conv-main", "server")
				if unreadEarlier.State != proto.StateUnread {
					t.Fatalf("earlier unseen visible reply was hidden: state=%s", unreadEarlier.State)
				}

				// Pending card + UnseenResult on tracked non-main chat:
				// - verified silent scan suppresses stale UnseenResult when earlier visible was seen;
				// - earlier unseen visible reply keeps UnseenResult true;
				// - cache miss or failed scan preserves UnseenResult (fail open).
				withCard := proto.Session{
					MachineID: "server", SessionID: "leader-1", Assistant: true,
					Status: proto.StatusDone, State: proto.StateNeedsYou, Rev: 12,
					PendingInteractions: 1, SeenAt: visibleAt.Add(time.Second), UnseenResult: true,
				}
				c.Apply(&withCard, "conv-main", "server")
				if withCard.UnseenResult || withCard.State != proto.StateNeedsYou {
					t.Fatalf("pending card after seen silent round: unseen=%v state=%s", withCard.UnseenResult, withCard.State)
				}
				withCard.UnseenResult = true
				withCard.SeenAt = visibleAt.Add(-2 * time.Minute)
				c.Apply(&withCard, "conv-main", "server")
				if !withCard.UnseenResult || withCard.State != proto.StateNeedsYou {
					t.Fatalf("pending card hiding earlier unseen reply: unseen=%v state=%s", withCard.UnseenResult, withCard.State)
				}

				missCard := proto.Session{
					MachineID: "server", SessionID: "leader-1", Assistant: true,
					Status: proto.StatusDone, State: proto.StateNeedsYou, Rev: 99,
					PendingInteractions: 1, SeenAt: visibleAt.Add(time.Second), UnseenResult: true,
				}
				c.Apply(&missCard, "conv-main", "server")
				if !missCard.UnseenResult || missCard.State != proto.StateNeedsYou {
					t.Fatalf("cache miss cleared UnseenResult on non-main chat: unseen=%v state=%s", missCard.UnseenResult, missCard.State)
				}
				c.putConversationAttention(ctx, "server", "leader-1", conversationAttentionEntry{Rev: 99, Failed: true})
				c.Apply(&missCard, "conv-main", "server")
				if !missCard.UnseenResult || missCard.State != proto.StateNeedsYou {
					t.Fatalf("failed scan cleared UnseenResult on non-main chat: unseen=%v state=%s", missCard.UnseenResult, missCard.State)
				}

				// Later visibility=user / user reply / failure at next revision restores unread.
				promoted := append(append([]proto.Item(nil), items...),
					attentionTestItem(8, silentAt.Add(time.Minute), "user", proto.KindText, "Need owner decision"),
					attentionTestItem(9, silentAt.Add(2*time.Minute), "assistant", proto.KindText, "Please confirm step 2."),
					attentionTestItem(10, silentAt.Add(3*time.Minute), "", "turn_duration", ""),
				)
				h.setItems(promoted...)
				row.Rev++
				row.State = proto.StateUnread
				if _, ok := c.mainConversationAttention(ctx, "server", "leader-1", row.Rev); !ok {
					t.Fatal("expected next revision scan to succeed")
				}
				c.Apply(&row, "conv-main", "server")
				if row.State != proto.StateUnread {
					t.Fatalf("later user-visible reply stayed suppressed: state=%s", row.State)
				}
			})
		}
	})

	t.Run("merged folded background rounds suppress unread when strictly foldable and fail open otherwise", func(t *testing.T) {
		visibleAt := t0
		bgAt := t0.Add(15 * time.Minute)
		// Mirrors: "后台汇报 · 4 条（督办 2 · 已结案审批 1 · 自动转达 1）"
		merged := []proto.Item{
			attentionTestItem(1, visibleAt.Add(-time.Minute), "user", proto.KindText, "Start direction"),
			attentionTestItem(2, visibleAt.Add(-time.Second), "assistant", proto.KindText, "Started."),
			attentionTestItem(3, visibleAt, "", "turn_duration", ""),
			// Supervision 1 (silent)
			{Seq: 4, TS: bgAt, Role: "user", Kind: proto.KindText,
				Text: prompts.MessageSourceText("Task 1 progress", &proto.MessageSource{Kind: proto.SourceSupervision})},
			attentionTestTool(5, bgAt.Add(time.Second), "s1", "mcp__persona__supervision_finish", `{"visibility":"silent","summary":"ok"}`),
			attentionTestResult(6, bgAt.Add(2*time.Second), "s1", `{"visibility":"silent","summary":"ok"}`, false),
			attentionTestItem(7, bgAt.Add(3*time.Second), "", "turn_duration", ""),
			// Settled internal approval
			{Seq: 8, TS: bgAt.Add(10 * time.Second), Role: "user", Kind: proto.KindText,
				Text: prompts.MessageSourceText("Review internal task", &proto.MessageSource{Kind: proto.SourceSupervision})},
			attentionTestTool(9, bgAt.Add(11*time.Second), "rev1", "mcp__persona__task_review", `{"verdict":"accepted"}`),
			attentionTestResult(10, bgAt.Add(12*time.Second), "rev1", `{"background":true,"message":"accepted"}`, false),
			attentionTestItem(11, bgAt.Add(13*time.Second), "", "turn_duration", ""),
			// Automatic relay (no visible formal reply)
			{Seq: 12, TS: bgAt.Add(20 * time.Second), Role: "user", Kind: proto.KindText,
				Text: prompts.MessageSourceText("Relay from sibling", &proto.MessageSource{Kind: proto.SourceConversation})},
			attentionTestTool(13, bgAt.Add(21*time.Second), "c1", "mcp__persona__conversation_send", `{"conversation_id":"peer","text":"noted"}`),
			attentionTestResult(14, bgAt.Add(22*time.Second), "c1", `{"ok":true}`, false),
			attentionTestItem(15, bgAt.Add(23*time.Second), "", "turn_duration", ""),
		}

		c, h := newAttentionOn(t, &platformtest.MemStore{})
		h.setItems(merged...)
		c.TrackBackground(ctx, "server", "leader-merged")

		row := proto.Session{
			MachineID: "server", SessionID: "leader-merged", Assistant: true,
			Status: proto.StatusDone, State: proto.StateUnread, Rev: 20,
			SeenAt: visibleAt.Add(time.Second),
		}
		if _, ok := c.mainConversationAttention(ctx, "server", "leader-merged", row.Rev); !ok {
			t.Fatal("expected merged folded background rounds to classify")
		}
		c.Apply(&row, "conv-main", "server")
		if row.State != proto.StateIdle {
			t.Fatalf("merged folded background rounds remained unread: state=%s", row.State)
		}

		// Adding a formal reply to the conversation relay fails open to unread.
		withReply := append(append([]proto.Item(nil), merged[:14]...),
			attentionTestItem(15, bgAt.Add(23*time.Second), "assistant", proto.KindText, "Here is the update you should read."),
			attentionTestItem(16, bgAt.Add(24*time.Second), "", "turn_duration", ""),
		)
		h.setItems(withReply...)
		row.Rev++
		row.State = proto.StateUnread
		if _, ok := c.mainConversationAttention(ctx, "server", "leader-merged", row.Rev); !ok {
			t.Fatal("expected fail-open revision scan to succeed")
		}
		c.Apply(&row, "conv-main", "server")
		if row.State != proto.StateUnread {
			t.Fatalf("conversation relay with visible formal reply was silenced: state=%s", row.State)
		}
	})

	t.Run("ordinary owner-only assistant chats are never tracked and incur zero RPCs", func(t *testing.T) {
		c, h := newAttentionOn(t, &platformtest.MemStore{})
		// Owner prompt (nil source) and owner-protected sends must NOT register tracking even when roundKind is non-empty.
		c.TrackBackgroundSource(ctx, "server", "ordinary-chat", "", nil)
		c.TrackBackgroundSource(ctx, "server", "ordinary-chat", proto.SourceConversation, &proto.MessageSource{Kind: proto.SourceConversation, OwnerQuoted: true})
		c.TrackBackgroundSource(ctx, "server", "ordinary-chat", proto.SourceSupervision, &proto.MessageSource{Kind: proto.SourceSupervision, OwnerQuoted: true})
		c.TrackBackgroundSource(ctx, "server", "ordinary-chat", proto.SourceNotice, &proto.MessageSource{Kind: proto.SourceNotice, OwnerSubscribed: true})

		row := proto.Session{
			MachineID: "server", SessionID: "ordinary-chat", Assistant: true,
			Status: proto.StatusDone, State: proto.StateUnread, Rev: 5,
		}
		c.Refresh(row, "conv-main", "server")
		c.Apply(&row, "conv-main", "server")
		if row.State != proto.StateUnread || attentionReads(h) != 0 {
			t.Fatalf("ordinary chat should never be scanned: state=%s reads=%d", row.State, attentionReads(h))
		}
	})

	t.Run("Refresh asynchronously scans tracked non-main chat and publishes sessions", func(t *testing.T) {
		c, h := newAttentionOn(t, &platformtest.MemStore{})
		h.publishedCh = make(chan string, 1)
		visibleAt := t0
		silentAt := t0.Add(10 * time.Minute)
		h.setItems(attentionTestItems(visibleAt, silentAt)...)
		c.TrackBackground(ctx, "server", "leader-async")
		row := proto.Session{
			MachineID: "server", SessionID: "leader-async", Assistant: true,
			Status: proto.StatusDone, State: proto.StateUnread, Rev: 15,
			SeenAt: visibleAt.Add(time.Second),
		}
		h.setNodeSession(&row)
		c.Refresh(row, "conv-main", "server")

		select {
		case gotMachine := <-h.publishedCh:
			if gotMachine != "server" {
				t.Fatalf("PublishSessions machine = %q, want %q", gotMachine, "server")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Refresh did not trigger PublishSessions after classifying tracked non-main chat")
		}
		e, ok := c.CachedVerdict("server", "leader-async", 15)
		if !ok || !e.Silent {
			t.Fatalf("Refresh did not cache silent verdict for tracked non-main chat: %+v, %v", e, ok)
		}
		c.Apply(&row, "conv-main", "server")
		if row.State != proto.StateIdle {
			t.Fatalf("Apply after Refresh state = %s, want idle", row.State)
		}
	})

	t.Run("upgrading from v2 invalidates stale visible verdicts while preserving tracked hints", func(t *testing.T) {
		store := &platformtest.MemStore{}
		if err := store.PutSetting(ctx, conversationAttentionPrevKey, map[string]conversationAttentionEntry{
			conversationAttentionCacheKey("server", "conv-main"): {Rev: 9, HasVisible: true, VisibleAt: t0.Add(3 * time.Minute)},
			conversationAttentionCacheKey("server", "tracked-1"): {Rev: 14, Track: true, HasVisible: true, VisibleAt: t0.Add(3 * time.Minute)},
			conversationAttentionCacheKey("server", "untracked"): {Rev: 7, HasVisible: true, VisibleAt: t0.Add(3 * time.Minute)},
		}); err != nil {
			t.Fatal(err)
		}

		c, h := newAttentionOn(t, store)
		items := []proto.Item{
			{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText,
				Text: prompts.MessageSourceText("Automatic relay", &proto.MessageSource{Kind: proto.SourceConversation, Title: "Worker"})},
			attentionTestTool(2, t0.Add(time.Second), "t1", "Read", `{}`),
			attentionTestResult(3, t0.Add(2*time.Second), "t1", "ok", false),
			attentionTestItem(4, t0.Add(3*time.Second), "", "turn_duration", ""),
		}
		h.setItems(items...)

		// Stale v2 visible verdict for main must be invalidated and re-classified as silent.
		mainRow := proto.Session{MachineID: "server", SessionID: "conv-main", Assistant: true, Status: proto.StatusDone, State: proto.StateUnread, Rev: 9}
		if _, ok := c.CachedVerdict("server", "conv-main", 9); ok {
			t.Fatal("stale v2 verdict survived upgrade for main")
		}
		if _, ok := c.mainConversationAttention(ctx, "server", "conv-main", 9); !ok {
			t.Fatal("expected main conversation to re-scan under v3")
		}
		c.Apply(&mainRow, "conv-main", "server")
		if mainRow.State != proto.StateIdle || attentionReads(h) != 1 {
			t.Fatalf("main after v2->v3 upgrade: state=%s reads=%d, want idle with 1 read", mainRow.State, attentionReads(h))
		}

		// Track hint from v2 must survive for tracked-1 while its stale rev-14 visible verdict is dropped.
		if _, ok := c.CachedVerdict("server", "tracked-1", 14); ok {
			t.Fatal("stale v2 verdict survived upgrade for tracked-1")
		}
		if !c.tracksReaction("server", "tracked-1") {
			t.Fatal("v2 Track hint was lost on v3 upgrade")
		}
		if c.tracksReaction("server", "untracked") {
			t.Fatal("untracked v2 entry unexpectedly became tracked on v3 upgrade")
		}
		if _, ok := c.mainConversationAttention(ctx, "server", "tracked-1", 14); !ok {
			t.Fatal("expected tracked-1 to re-scan under v3")
		}
		trackedRow := proto.Session{MachineID: "server", SessionID: "tracked-1", Assistant: true, Status: proto.StatusDone, State: proto.StateUnread, Rev: 14}
		c.Apply(&trackedRow, "conv-main", "server")
		if trackedRow.State != proto.StateIdle || attentionReads(h) != 2 {
			t.Fatalf("tracked-1 after v2->v3 upgrade: state=%s reads=%d, want idle with 2 reads", trackedRow.State, attentionReads(h))
		}
	})
}
