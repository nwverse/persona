//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRemovingFalsePRDropsQueuedConflict(t *testing.T) {
	for _, replacement := range []string{"", "https://github.com/example/app/pull/13"} {
		t.Run(replacement, func(t *testing.T) {
			s, f, task := newPRConflictTask(t, nil)
			ctx := context.Background()
			status := TodoPRStatus{URL: task.PRURL, State: "open", HeadOID: "false-pr-head", Conflicts: true, CheckedAt: time.Now()}
			if err := s.applyPRStatus(ctx, task, status); err != nil {
				t.Fatal(err)
			}
			signal, ok := pendingPRConflict(s, task.ID)
			if !ok {
				t.Fatal("no conflict queued before the false PR was removed")
			}
			if err := s.forgetTaskPR(ctx, task.ID, task.PRURL, replacement); err != nil {
				t.Fatal(err)
			}
			if _, holds := s.digestEntry(ctx, signal, ""); holds {
				t.Fatal("a confirmed issue still produced an actionable PR conflict")
			}
			if s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{signal}, "", time.Now(), time.Time{}) ||
				len(f.notices()) != 0 {
				t.Fatal("a conflict for the removed issue reached the supervisor")
			}
		})
	}
}

func TestDirectSupervisionSideTranscriptConfirmsWithPushesReleased(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	_, g := directSupervisionTask(t, s, f, "conv2", "Side review ready")
	setSettings(t, s, func(v *Settings) { v.Leaders = nil }) // an ordinary side conversation, not a direction lead
	tries := relayTries(f, "conv2")
	if !s.deliverDigest(t.Context(), s.settings(t.Context()), "conv2", []superviseSignal{g}, "", time.Now(), time.Time{}) {
		t.Fatal("side supervision was not delivered")
	}
	if s.queuedFor("conv2") != 0 || s.supervising("conv2") {
		t.Fatal("confirmed side supervision stayed queued or held pushes")
	}
	f.mu.Lock()
	reads, items := f.itemReads, len(f.sentItems["conv2"])
	send := f.sends[len(f.sends)-1]
	f.mu.Unlock()
	if send[holdPushesParam] != false || reads == 0 || items != 1 {
		t.Fatalf("side transcript confirmation: hold=%v reads=%d items=%d", send[holdPushesParam], reads, items)
	}
	if got := triesOf(f, tries); len(got) != 1 || got[0] == "" {
		t.Fatalf("side sends = %q, want one stable once-ID", got)
	}
	if pending := storedSupervisePending(t, s); len(pending) != 0 {
		t.Fatalf("confirmed side delivery retained pending outbox entries: %+v", pending)
	}
}

// updateOwnerWork writes only the private owner-work evidence. It must not hold todos.writing while waiting for the
// ledger: independent to-do writes should remain available while owner-work evidence waits.
func TestUpdateOwnerWorkWaitsForTheLedgerWithoutTheTodoWriter(t *testing.T) {
	s, _, todo, _ := ownerInstructionTask(t)
	s.supervise.writeMu.Lock()
	unlock := sync.OnceFunc(s.supervise.writeMu.Unlock)
	defer unlock()
	done := make(chan error, 1)
	go func() {
		done <- s.updateOwnerWork(context.Background(), todo.ID, func(v *Supervision) bool { return false })
	}()
	waitFor(t, "owner work at the ledger lock", func() bool {
		for _, stack := range goroutineStacks() {
			if strings.Contains(stack, "[sync.Mutex.Lock]") && strings.Contains(stack, "(*Service).updateOwnerWork") {
				return true
			}
		}
		return false
	})
	if !s.todos.writing.TryLock() {
		t.Fatal("updateOwnerWork holds todos.writing while waiting for supervise.writeMu")
	}
	s.todos.writing.Unlock()
	unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("updateOwnerWork did not finish after releasing the ledger lock")
	}
}

// The background breaker's fallback note is a fact of the supervision message, so it is in the digest's language
// like the rest of the entry (#13058): each kind's note per language is pinned by a golden, and digestEntry puts the
// note for the owner's locale above the entry.
func TestBackgroundBreakerNoteFollowsTheDigestLanguage(t *testing.T) {
	s, f, _, _, nextSignal := setupAllStoppedBackground(t)
	ctx := t.Context()
	stopped := nextSignal(1)
	for _, kind := range []struct {
		name    string
		breaker breakerFallback
		facts   []string
	}{
		{"auth", breakerFallback{Kind: prompts.BreakerAuth, Tool: "task_review"}, []string{"assistant_denied: task_review"}},
		{"all_stopped", breakerFallback{Kind: prompts.BreakerAllStopped, Rounds: 2, Reason: "repeated_noop"}, []string{"all_stopped", " 2 ", "repeated_noop"}},
	} {
		for _, tc := range []struct{ locale, want string }{
			{"en", "The background supervisor"},
			{"zh-Hans", "后台督办"},
			{"ja", "バックグラウンドの監督"},
		} {
			t.Run(kind.name+"/"+tc.locale, func(t *testing.T) {
				f.setLocale(tc.locale)
				b := kind.breaker
				g := stopped
				g.Breaker = &b
				note := breakerNote(g, answerLanguage(string(s.botLang(ctx))))
				if !strings.HasPrefix(note, tc.want) || strings.HasSuffix(note, "\n") {
					t.Fatalf("%s note in %s = %q", kind.name, tc.locale, note)
				}
				for _, fact := range kind.facts {
					if !strings.Contains(note, fact) {
						t.Fatalf("%s note in %s lost %q: %q", kind.name, tc.locale, fact, note)
					}
				}
				golden(t, "breaker_note."+kind.name+"."+tc.locale, note)
				e, ok := s.digestEntry(ctx, g, "")
				if !ok {
					t.Fatal("the all_stopped entry did not render")
				}
				if !strings.HasPrefix(e.Detail, note+"\n") {
					t.Fatalf("entry detail does not start with the %s note: %q", tc.locale, e.Detail)
				}
			})
		}
	}
}

// A signal queued by an older hub carries the note as finished text: it is shown as it is, never dropped.
func TestBackgroundBreakerNoteFromAnOlderHubIsShownAsItIs(t *testing.T) {
	s, f, _, _, nextSignal := setupAllStoppedBackground(t)
	f.setLocale("en")
	g := nextSignal(1)
	g.BreakerNote = "note queued before the language change"
	e, ok := s.digestEntry(t.Context(), g, "")
	if !ok || !strings.HasPrefix(e.Detail, g.BreakerNote+"\n") {
		t.Fatalf("an older hub's note was not kept: ok=%v detail=%q", ok, e.Detail)
	}
}

func TestTaskPlanSaysDuplicatesForTodoPRURL(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "Repair upload parser", "Improve parsing.", "", "")
	if err != nil {
		t.Fatal(err)
	}
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].PRURL = "https://github.com/example/project/pull/1234"
	s.todos.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title": "Coordinate release", "prompt": "Follow up on #1234", "machine": "box", "cwd": "/code/app",
		"readonly": true, "why": "The repository is on this computer.", "permission": "plan",
	}}})
	res, err := s.toolTaskPlan(ctx, "conv1", raw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res, "Possible duplicates") || !strings.Contains(res, todo.ID) || !strings.Contains(res, "#1234") {
		t.Fatalf("missing PR-linked to-do duplicate warning: %s", res)
	}
	waitFor(t, "the new task", func() bool { return todoCount(s) == 2 })
}

// agent_start names work like it on the same computer from another conversation, with the ids agent_send needs and
// who supervises it, and still starts; another computer's work, or a to-do it says it is distinct from, is no
// duplicate (#30249).
func TestAgentStartHintsOtherConversationsWork(t *testing.T) {
	for name, c := range map[string]struct {
		machine        string
		distinct, want bool
	}{"same computer": {"box", false, true}, "another computer": {"mac", false, false}, "distinct": {"box", true, false}} {
		t.Run(name, func(t *testing.T) {
			s, f := newQuietService(t)
			setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
			f.mu.Lock()
			f.sessions["mac"] = nil
			f.mu.Unlock()
			todo, err := s.createTodo(context.Background(), "Sign in to the example site", "notes", "conv1", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.linkTodoAgent(context.Background(), todo.ID, "box", "main0001", todo.Title, "/code/app", "claude"); err != nil {
				t.Fatal(err)
			}
			f.setSessions("box", proto.Session{SessionID: "main0001", Cwd: "/code/app", Status: proto.StatusWorking, State: proto.StateWorking})
			args := map[string]any{"machine": c.machine, "cwd": "/code/app", "prompt": "Sign in to the example site with the saved profile"}
			if c.distinct {
				args["distinct_from"] = []map[string]string{{"todo_id": todo.ID, "reason": "another account"}}
			}
			res, err := runJSON(t, s, "lead1", "agent_start", args)
			if err != nil || !strings.HasPrefix(res, "Started on ") {
				t.Fatalf("the start: %q, %v", res, err)
			}
			hinted := strings.Contains(res, "Possible duplicates on this computer") && strings.Contains(res, "to-do "+todo.ID) &&
				strings.Contains(res, "supervised by the main conversation (conv1): agent_send machine=box session_id=main0001")
			if hinted != c.want || !c.want && strings.Contains(res, "Possible duplicates") {
				t.Fatalf("hint %v, want %v: %s", hinted, c.want, res)
			}
		})
	}
}

func TestOwnerResultOrdinaryTurnDelivery(t *testing.T) {
	for _, name := range []string{"visible", "conversation source", "input before result", "reason", "note",
		"no reply", "empty reply", "stale reply", "narration", "queued input", "other conversation", "Agent resumed", "owner check"} {
		t.Run(name, func(t *testing.T) {
			s, f, todo, at := ownerDeliveryTask(t, nil)
			input := ownerDeliveryInput(at.Add(time.Second), false)
			items := ownerDeliveryReply(input, input.TS.Add(time.Second))
			fields := map[string]any{"verdict": reviewAccepted}
			accepted, notice := false, false
			switch name {
			case "visible":
				accepted = true
			case "conversation source":
				items[0].Source = &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: todo.Origin}
				accepted = true
			case "input before result":
				items[0].TS = at.Add(-time.Second)
				accepted = true
			case "reason", "note":
				items = items[:1] // Delivery is the notice committed with acceptance in this open ordinary turn.
				fields[name] = investigationAnswer
				accepted, notice = true, true
			case "no reply":
				items = items[:1]
			case "empty reply":
				items[1].Text = "  "
			case "stale reply":
				items = ownerDeliveryReply(ownerDeliveryInput(at.Add(-2*time.Second), false), at.Add(-time.Second))
			case "narration":
				items[1].Narration = true
			case "queued input":
				items[0].Queued = true
			case "other conversation":
				items[0].Source = &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "other"}
				fields["reason"] = investigationAnswer
			case "Agent resumed":
				s.taskWorking(t.Context(), "box", "s1", startRow{})
			case "owner check":
				if _, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
					"verdict": reviewAccepted, "user_check": true, "note": investigationAnswer,
				})); err != nil {
					t.Fatal(err)
				}
			}
			ownerDeliveryHistory(f, todo.Origin, items...)
			_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, fields))
			if name == "owner check" {
				if !errors.Is(err, errOwnerResultNeedsReview) || todoNow(s, todo.ID).DoneAt != nil {
					t.Fatalf("visible ordinary reply bypassed the pending owner check: %v", err)
				}
				return
			}
			if !accepted {
				assertOwnerResultRefused(t, s, todo.ID, err)
				return
			}
			if err != nil {
				t.Fatalf("ordinary turn must deliver the result: %v", err)
			}
			assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
			if notice {
				assertOwnerResultNotice(t, s, todo, at)
			}
		})
	}
}

func TestSupervisePendingReviewNudgeTodosV2(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	quietDigest(s)
	holdDigest(s)
	ctx := context.Background()

	waitsForReview(t, s, f, todo.ID, "Finished implementation and tests.")
	cur := todoNow(s, todo.ID)
	if cur.Supervision == nil || cur.Supervision.State != reviewPending || cur.Supervision.PendingSince == nil {
		t.Fatalf("expected pending_review with PendingSince, got %+v", cur.Supervision)
	}
	since := *cur.Supervision.PendingSince

	projectAt := func(at time.Time) (assistantwire.TodoSummary, assistantwire.TodoCounts) {
		t.Helper()
		list, err := s.listedTodos(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		p := s.todoProjectionOf(ctx, list, at)
		return p.byID()[todo.ID], p.counts()
	}

	// < 2h: stays in working, no nudge yet.
	v1h, c1h := projectAt(since.Add(90 * time.Minute))
	if v1h.Section != assistantwire.TodoListSectionWorking || c1h.NeedsYou != 0 {
		t.Fatalf("todos_v2 <2h: view=%+v counts=%+v", v1h, c1h)
	}
	if !v1h.NextChangeAt.Equal(since.Add(pendingReviewEscalateAfter).UTC()) {
		t.Fatalf("todos_v2 <2h: next_change_at=%v, want %v", v1h.NextChangeAt, since.Add(pendingReviewEscalateAfter).UTC())
	}
	s.superviseWatch(ctx, since.Add(pendingReviewNudgeAfter-time.Minute))
	if slices.Contains(pendingKinds(s, todo.ID), sigReviewNudge) {
		t.Fatalf("todos_v2 <2h emitted %s early: %v", sigReviewNudge, pendingKinds(s, todo.ID))
	}

	// 2h..24h: emits one lightweight supervisor nudge (deduplicated per round) while staying in working.
	beforeNotices := len(f.notices())
	s.superviseWatch(ctx, since.Add(pendingReviewNudgeAfter+time.Minute))
	if !slices.Contains(pendingKinds(s, todo.ID), sigReviewNudge) {
		t.Fatalf("todos_v2 >2h did not queue %s: %v", sigReviewNudge, pendingKinds(s, todo.ID))
	}
	setSuperviseTimings(s, shortSuperviseTimings)
	releaseDigest(s)
	waitFor(t, "review_nudge supervisor digest", func() bool { return len(f.notices()) > beforeNotices })
	notice := f.notices()[beforeNotices]
	if !strings.Contains(notice, "signal=review_nudge") {
		t.Fatalf("expected signal=review_nudge in supervisor notice:\n%s", notice)
	}

	// Repeated ticks in 2h..24h must not re-nudge for the same pending_review round.
	holdDigest(s)
	s.superviseWatch(ctx, since.Add(4*time.Hour))
	s.superviseWatch(ctx, since.Add(12*time.Hour))
	if slices.Contains(pendingKinds(s, todo.ID), sigReviewNudge) {
		t.Fatalf("duplicate %s queued in same round: %v", sigReviewNudge, pendingKinds(s, todo.ID))
	}

	// > 24h: forced escalation into needs_you, and no further review_nudge.
	v25h, c25h := projectAt(since.Add(25 * time.Hour))
	if v25h.Section != assistantwire.TodoListSectionNeedsYou || c25h.Sections.Of(assistantwire.TodoListSectionNeedsYou) != 1 {
		t.Fatalf("todos_v2 >24h: view=%+v counts=%+v, want needs_you", v25h, c25h)
	}
	s.superviseWatch(ctx, since.Add(25*time.Hour))
	if slices.Contains(pendingKinds(s, todo.ID), sigReviewNudge) {
		t.Fatalf("todos_v2 >24h should not queue %s after escalation: %v", sigReviewNudge, pendingKinds(s, todo.ID))
	}

}

type recordingInboxReminders struct {
	enabled bool
	pending bool
	queries []string
}

func (r *recordingInboxReminders) remindersEnabled(context.Context) bool {
	r.queries = append(r.queries, "enabled")
	return r.enabled
}

func (r *recordingInboxReminders) taskReceivesReminder(task Todo, in *prompts.SuperviseInbox) bool {
	r.queries = append(r.queries, task.ID+"/"+in.Item)
	return true
}

func (r *recordingInboxReminders) eventUnhandled(_ context.Context, key string) bool {
	r.queries = append(r.queries, key)
	return r.pending
}

func TestQueuedSupervisionReadsInboxReminders(t *testing.T) {
	for _, tc := range []struct {
		name, kind       string
		enabled, pending bool
		notices          int
	}{
		{"pending", sigInbox, true, true, 1},
		{"handled before delivery", sigInbox, true, false, 0},
		{"disabled before delivery", sigInbox, false, true, 0},
		{"ordinary event", sigStarted, true, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub := newQuietService(t)
			s.stopSuperviseTimers()
			task := supervisedTodo(t, s, "Queued reminder")
			reader := &recordingInboxReminders{enabled: true, pending: true}
			s.supervise.inboxReminders = reader
			g := superviseSignal{Todo: task.ID, Kind: tc.kind, Key: "event-1", To: "conv1"}
			if tc.kind == sigInbox {
				g.Inbox = &prompts.SuperviseInbox{Item: "item-1", ToAgent: "unhandled", Count: 1}
			}
			hub.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
			s.queueSignal(g)
			s.sendDigest(t.Context())
			if tc.kind == sigInbox {
				waiting := pendingFor(s, task.ID)
				if len(waiting) != 1 || waiting[0].id() != g.id() || s.queuedFor("conv1") != 0 {
					t.Fatal("unhandled event did not wait for revalidation")
				}
			} else if s.queuedFor("conv1") != 1 || len(reader.queries) != 0 {
				t.Fatal("ordinary event should queue without consulting the Inbox")
			}

			reader.queries = nil
			reader.enabled, reader.pending = tc.enabled, tc.pending
			drainQueuedDigest(t, s, hub)
			s.sendDigest(t.Context())
			got := hub.notices()
			if pending := pendingFor(s, task.ID); len(pending) != 0 || len(got) != tc.notices || s.queuedFor("conv1") != 0 {
				t.Fatalf("notices=%q pending=%v queue=%d", got, pending, s.queuedFor("conv1"))
			}
			if len(got) == 1 && !strings.Contains(got[0], "signal="+tc.kind) {
				t.Fatalf("missing %s signal in %q", tc.kind, got[0])
			}
			var want []string
			if tc.kind == sigInbox {
				want = append(want, "enabled")
				if tc.enabled {
					want = append(want, task.ID+"/item-1", g.Key)
				}
			}
			if !slices.Equal(reader.queries, want) {
				t.Fatalf("Inbox queries=%q want=%q", reader.queries, want)
			}
		})
	}
}
