//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func mergedRunArgs(key, text string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"run_key": key, "text": text})
	return b
}

func extractRunKey(t *testing.T, prompt string) string {
	t.Helper()
	_, suffix, ok := strings.Cut(prompt, "call schedule_state_set with run_key ")
	if !ok {
		t.Fatalf("prompt missing run_key: %q", prompt)
	}
	key, _, _ := strings.Cut(suffix, " ")
	return key
}

func runQuietTool(s *Service, machine, session, summary string) error {
	_, err := runToolOn(s, machine, session, schedule.ScheduleRunQuietTool, map[string]any{"summary": summary})
	return err
}

// Test 1: Pure scheduled run (fresh_each_run and source conversation), including initial Starting state
// and user prompt landing before StatusWorking: state_note advances and schedule_run_quiet succeeds.
func TestScheduledMergedTurnPureRun(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fresh     bool
		sourceSID string
	}{
		{name: "fresh_each_run", fresh: true},
		{name: "source_conversation", sourceSID: "src-chat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				node := newFakeHub().withMachine()
				s := New(Options{Hub: node, Logf: testLogf(t)})
				s.schedule().SetTurnPoll(time.Second)
				s.runRetry = time.Minute
				setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
				if tc.sourceSID != "" {
					node.known[tc.sourceSID] = true
					node.setSessions("server", proto.Session{
						SessionID: tc.sourceSID, MachineID: "server", Assistant: true,
						Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/tmp/work",
					})
					node.setItems(proto.Item{ID: "prev", Role: "assistant", Kind: proto.KindText, Text: "earlier"})
				}
				task := schedule.Task{
					ID: "batch", Title: "Batch check", Prompt: "Check batch; report only on failures.",
					Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true,
					FreshEachRun: tc.fresh, MachineID: "server", SessionID: tc.sourceSID,
				}
				setTasks(s, task)
				sess, err := runNow(t, s, task.ID)
				if err != nil {
					t.Fatal(err)
				}
				if tc.sourceSID != "" && sess.SessionID != tc.sourceSID {
					t.Fatalf("source run fell back to %q, want %q", sess.SessionID, tc.sourceSID)
				}
				prompt := node.lastSend(t)["text"].(string)
				key := extractRunKey(t, prompt)
				promptItem := proto.Item{
					ID: "u-run", Role: "user", Kind: proto.KindText, Text: prompt,
					TS: time.Now(),
				}
				// Starting=true and newly landed user prompt before StatusWorking must not prematurely end the watch.
				node.setItems(promptItem)
				node.setSessions("server", proto.Session{
					SessionID: sess.SessionID, MachineID: "server", Assistant: true,
					Status: proto.StatusDone, Starting: true, Rev: 1, UpdatedAt: time.Now(),
				})
				synctest.Wait()
				<-time.After(3 * s.schedule().TurnPoll())
				synctest.Wait()

				node.setSessions("server", proto.Session{
					SessionID: sess.SessionID, MachineID: "server", Assistant: true,
					Status: proto.StatusWorking, State: proto.StateWorking, Rev: 2, UpdatedAt: time.Now(),
				})
				<-time.After(2 * s.schedule().TurnPoll())
				synctest.Wait()

				if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "batch #2")); err != nil {
					t.Fatalf("schedule_state_set failed on pure run: %v", err)
				}
				if err := runQuietTool(s, "server", sess.SessionID, "batch #2 clean"); err != nil {
					t.Fatalf("schedule_run_quiet failed on pure run: %v", err)
				}
				doneSess := proto.Session{
					SessionID: sess.SessionID, MachineID: "server", Assistant: true,
					Status: proto.StatusDone, State: proto.StateIdle, LastText: "All clean.",
					Rev: 3, UpdatedAt: time.Now().Add(time.Second),
				}
				node.setItems(promptItem, quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", false), quietReply("All clean."), turnDurationItem())
				node.setSessions("server", doneSess)
				<-time.After(4 * s.schedule().TurnPoll())
				synctest.Wait()

				got, _ := taskByID(s, task.ID)
				if got.StateNote == nil || got.StateNote.Text != "batch #2" || got.StateNote.Revision != 1 {
					t.Fatalf("state note not committed: %+v", got.StateNote)
				}
				_, runs := scheduleState(s)
				if len(runs) == 0 || !runs[len(runs)-1].Quiet || runs[len(runs)-1].Summary != "batch #2 clean" {
					t.Fatalf("run not recorded quiet: %+v", runs)
				}
				if _, quiet := s.schedule().QuietRunTurn(context.Background(), "server", doneSess); !quiet {
					t.Fatal("pure quiet run should suppress push")
				}
				rows := unreadRow(doneSess)
				s.schedule().ApplyQuietRunUnread(rows)
				if rows[0].State != proto.StateIdle {
					t.Fatalf("pure quiet run stayed %s, want idle", rows[0].State)
				}
			})
		})
	}
}

// Test 2: Scheduled run turn merged with automated non-user messages (conversation_send, supervision,
// or scheduled prompt queued into an automated turn) still stages/commits state and ends quietly,
// while human user input still blocks quiet and roundTurn stays strict for scheduled provenance.
func TestScheduledMergedTurnWithAutomatedMessages(t *testing.T) {
	relayed := func(id, text string, queued bool, ts time.Time) proto.Item {
		return proto.Item{
			ID: id, Role: "user", Kind: proto.KindText, Queued: queued, TS: ts,
			Text: prompts.MessageSourceText(text, &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer-1", Title: "Peer"}),
		}
	}
	supervised := func(id, text string, queued bool, ts time.Time) proto.Item {
		return proto.Item{
			ID: id, Role: "user", Kind: proto.KindText, Queued: queued, TS: ts,
			Text: prompts.MessageSourceText(text, &proto.MessageSource{Kind: proto.SourceSupervision}),
		}
	}
	for _, tc := range []struct {
		name  string
		build func(prompt proto.Item, now time.Time) []proto.Item
		quiet bool
	}{
		{"queued conversation_send mid-turn", func(p proto.Item, now time.Time) []proto.Item {
			return []proto.Item{p, relayed("r1", "status update", true, now.Add(time.Second))}
		}, true},
		{"unqueued conversation_send merged after prompt", func(p proto.Item, now time.Time) []proto.Item {
			return []proto.Item{p, relayed("r2", "status update", false, now.Add(time.Second))}
		}, true},
		{"queued supervision mid-turn", func(p proto.Item, now time.Time) []proto.Item {
			return []proto.Item{p, supervised("s1", "supervision digest", true, now.Add(time.Second))}
		}, true},
		{"unqueued supervision merged after prompt", func(p proto.Item, now time.Time) []proto.Item {
			return []proto.Item{p, supervised("s2", "supervision digest", false, now.Add(time.Second))}
		}, true},
		{"scheduled prompt queued into conversation_send turn", func(p proto.Item, now time.Time) []proto.Item {
			p.Queued = true
			return []proto.Item{relayed("r0", "heads up", false, now), p}
		}, true},
		{"human user message mid-turn blocks quiet", func(p proto.Item, now time.Time) []proto.Item {
			return []proto.Item{p, {ID: "h1", Role: "user", Kind: proto.KindText, Text: "what about PR 2?", Queued: true, TS: now.Add(time.Second)}}
		}, false},
		{"scheduled prompt queued into human turn blocks quiet", func(p proto.Item, now time.Time) []proto.Item {
			p.Queued = true
			return []proto.Item{{ID: "h0", Role: "user", Kind: proto.KindText, Text: "check this first", TS: now}, p}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				node := newFakeHub().withMachine()
				s := New(Options{Hub: node, Logf: testLogf(t)})
				s.schedule().SetTurnPoll(time.Second)
				s.runRetry = time.Minute
				setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
				task := schedule.Task{
					ID: "patrol", Title: "Daily review", Prompt: "Review items; report only changes.",
					Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true, FreshEachRun: true,
				}
				setTasks(s, task)
				sess, err := runNow(t, s, task.ID)
				if err != nil {
					t.Fatal(err)
				}
				prompt := node.lastSend(t)["text"].(string)
				key := extractRunKey(t, prompt)
				now := time.Now()
				pItem := proto.Item{
					ID: "u-run", Role: "user", Kind: proto.KindText, Text: prompt,
					TS: now,
				}
				items := tc.build(pItem, now)
				// Strict roundTurn must still refuse every merged-message turn.
				if schedule.RoundTurn(items, now, task.Label()) {
					t.Fatal("roundTurn must reject turns with merged messages")
				}
				node.setItems(items...)
				node.setSessions("server", proto.Session{
					SessionID: sess.SessionID, MachineID: "server", Assistant: true,
					Status: proto.StatusWorking, State: proto.StateWorking, Rev: 2, UpdatedAt: now,
				})
				synctest.Wait()
				<-time.After(2 * s.schedule().TurnPoll())
				synctest.Wait()

				if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "day-2")); err != nil {
					t.Fatalf("schedule_state_set refused on merged turn: %v", err)
				}
				qErr := runQuietTool(s, "server", sess.SessionID, "no new findings")
				if tc.quiet && qErr != nil {
					t.Fatalf("schedule_run_quiet refused on automated merged turn: %v", qErr)
				}
				if !tc.quiet && qErr == nil {
					t.Fatal("schedule_run_quiet must be refused when human input is in the turn")
				}
				endItems := append(items, quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", !tc.quiet), quietReply("Done."), turnDurationItem())
				doneSess := proto.Session{
					SessionID: sess.SessionID, MachineID: "server", Assistant: true,
					Status: proto.StatusDone, State: proto.StateIdle, LastText: "Done.",
					Rev: 3, UpdatedAt: now.Add(time.Minute),
				}
				node.setItems(endItems...)
				node.setSessions("server", doneSess)
				<-time.After(4 * s.schedule().TurnPoll())
				synctest.Wait()

				got, _ := taskByID(s, task.ID)
				if got.StateNote == nil || got.StateNote.Text != "day-2" {
					t.Fatalf("state note not committed: %+v", got.StateNote)
				}
				_, runs := scheduleState(s)
				if gotQuiet := runs[len(runs)-1].Quiet; gotQuiet != tc.quiet {
					t.Fatalf("run quiet = %v, want %v", gotQuiet, tc.quiet)
				}
				if _, pushQuiet := s.schedule().QuietRunTurn(context.Background(), "server", doneSess); pushQuiet != tc.quiet {
					t.Fatalf("quietRunTurn = %v, want %v", pushQuiet, tc.quiet)
				}
			})
		})
	}
}

// Test 3: Non-run turns cannot spoof another run's run_key (from another conversation, pasted in a
// relay/user turn, or from an earlier run), and a separate later unqueued conversation_send turn after
// a quiet run ended cannot inherit quiet status or call schedule_run_quiet.
func TestScheduledMergedTurnNonRunSpoofingRefused(t *testing.T) {
	ctx := t.Context()
	node := newFakeHub().withMachine()
	s := newStorelessService(t, node)
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })

	task := schedule.Task{ID: "patrol", Title: "Patrol", Prompt: "Check status", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true}
	setTasks(s, task)
	activeKey := s.schedule().OpenTaskStateDraft()
	earlierKey := s.schedule().OpenTaskStateDraft()
	now := time.Now()
	taskWithKey := task
	taskWithKey.StateRunKey = activeKey
	activePrompt := prompts.MessageSourceText(schedule.TaskPrompt(taskWithKey, now, now, time.UTC, false, false, true), schedule.TaskMessageSource(taskWithKey))
	earlierTask := task
	earlierTask.StateRunKey = earlierKey
	earlierPrompt := prompts.MessageSourceText(schedule.TaskPrompt(earlierTask, now, now, time.UTC, false, false, true), schedule.TaskMessageSource(earlierTask))

	// 1. Another conversation carrying only a conversation_send relay that quotes activeKey's prompt cannot spoof activeKey.
	relayedSpoof := prompts.MessageSourceText(activePrompt, &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "other", Title: "Other"})
	node.setItems(proto.Item{ID: "spoof-1", Role: "user", Kind: proto.KindText, Text: relayedSpoof, TS: now})
	if _, err := s.schedule().ToolScheduleStateSet(ctx, "server", "other-chat", mergedRunArgs(activeKey, "hijack")); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
		t.Fatalf("non-run conversation_send spoofed active run_key: %v", err)
	}
	if err := runQuietTool(s, "server", "other-chat", "hijack quiet"); err == nil || !strings.Contains(err.Error(), "not one") {
		t.Fatalf("non-run conversation accepted schedule_run_quiet: %v", err)
	}

	// 2. An ordinary user turn pasting the run_key line cannot spoof activeKey.
	node.setItems(proto.Item{ID: "spoof-2", Role: "user", Kind: proto.KindText, Text: prompts.ProtectUserMessage(activePrompt), TS: now})
	if _, err := s.schedule().ToolScheduleStateSet(ctx, "server", "user-chat", mergedRunArgs(activeKey, "hijack")); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
		t.Fatalf("user turn spoofed active run_key: %v", err)
	}

	// 3. In a reused chat, an earlier run's key is refused once a newer scheduled prompt is present.
	node.setItems(
		proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: earlierPrompt, TS: now.Add(-time.Minute)},
		proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "done"},
		proto.Item{ID: "u2", Role: "user", Kind: proto.KindText, Text: activePrompt, TS: now},
	)
	if _, err := s.schedule().ToolScheduleStateSet(ctx, "server", "reused", mergedRunArgs(earlierKey, "stale")); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
		t.Fatalf("earlier run key accepted after newer run prompt: %v", err)
	}

	// 4. After a quiet run finishes, a separate later unqueued conversation_send turn does NOT inherit quiet status.
	x := newQuietFixture(t, s, node, nil)
	if err := x.callQuiet(t, "all green"); err != nil {
		t.Fatal(err)
	}
	s.schedule().EndRound("server", x.task.RunSessionID, x.task.ID)
	laterRelay := proto.Item{
		ID: "later-relay", Role: "user", Kind: proto.KindText, TS: now.Add(5 * time.Minute),
		Text: prompts.MessageSourceText("separate later message", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer-2", Title: "Peer"}),
	}
	laterDone := x.done
	laterDone.Rev++
	laterDone.UpdatedAt = now.Add(6 * time.Minute)
	x.end(laterDone, quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", false), quietReply("All green."), laterRelay, quietReply("Handled later relay."))
	if _, quiet := s.schedule().QuietRunTurn(ctx, "server", laterDone); quiet {
		t.Fatal("separate later unqueued conversation_send turn must not inherit previous run's quiet call")
	}
	if err := runQuietTool(s, "server", x.task.RunSessionID, "late quiet"); err == nil || !strings.Contains(err.Error(), "not one") {
		t.Fatalf("ended round still accepted schedule_run_quiet: %v", err)
	}
}

// Test 4: Finished runs and expired runs (past the watch cap / roundTTL) cannot stage state or end quietly;
// while a run waiting on background work keeps both its draft and live round until settled.
func TestScheduledMergedTurnFinishedAndExpiredRefused(t *testing.T) {
	t.Run("finished run rejects late state and quiet", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			node := newFakeHub().withMachine()
			s := New(Options{Hub: node, Logf: testLogf(t)})
			s.schedule().SetTurnPoll(time.Second)
			s.runRetry = time.Minute
			setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
			task := schedule.Task{ID: "patrol", Title: "Patrol", Prompt: "Check", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true, FreshEachRun: true}
			setTasks(s, task)
			sess, err := runNow(t, s, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			prompt := node.lastSend(t)["text"].(string)
			key := extractRunKey(t, prompt)
			now := time.Now()
			pItem := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: prompt, TS: now}
			node.setItems(pItem)
			node.setSessions("server", proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking, Rev: 1, UpdatedAt: now})
			synctest.Wait()
			<-time.After(2 * s.schedule().TurnPoll())
			node.setItems(pItem, quietReply("Done."), turnDurationItem())
			node.setSessions("server", proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle, LastText: "Done.", Rev: 2, UpdatedAt: now.Add(time.Second)})
			<-time.After(4 * s.schedule().TurnPoll())
			synctest.Wait()

			if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "late")); err == nil || !strings.Contains(err.Error(), "no longer accepting state") {
				t.Fatalf("finished run accepted state: %v", err)
			}
			if err := runQuietTool(s, "server", sess.SessionID, "late quiet"); err == nil || !strings.Contains(err.Error(), "not one") {
				t.Fatalf("finished run accepted quiet: %v", err)
			}
		})
	})

	t.Run("timed out run saves its state (#42882) but cannot end quietly", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			node := newFakeHub().withMachine()
			s := New(Options{Hub: node, Logf: testLogf(t)})
			s.schedule().SetTurnPoll(time.Second)
			s.runRetry = time.Minute
			setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
			task := schedule.Task{ID: "patrol", Title: "Patrol", Prompt: "Check", Repeat: schedule.RepeatInterval, EveryMinutes: 60, Enabled: true, FreshEachRun: true}
			setTasks(s, task)
			sess, err := runNow(t, s, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			prompt := node.lastSend(t)["text"].(string)
			key := extractRunKey(t, prompt)
			now := time.Now()
			pItem := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: prompt, TS: now}
			node.setItems(pItem)
			node.setSessions("server", proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking, Rev: 1, UpdatedAt: now})
			synctest.Wait()
			<-time.After(schedule.RunWatchTimeout + time.Minute)
			synctest.Wait()

			if got, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "expired")); err != nil || got != "State saved." {
				t.Fatalf("timed-out run, still the task's latest and unconfirmed, could not save state: %q, %v", got, err)
			}
			if err := runQuietTool(s, "server", sess.SessionID, "expired quiet"); err == nil || !strings.Contains(err.Error(), "not one") {
				t.Fatalf("timed-out run accepted quiet: %v", err)
			}
			if got, _ := taskByID(s, task.ID); got.StateNote == nil || got.StateNote.Text != "expired" || got.StateNote.Revision != 1 {
				t.Fatalf("timed-out run's state note = %+v, want its write at revision 1", got.StateNote)
			}
		})
	})

	t.Run("expired draft and expired live round refused directly", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			node := newFakeHub().withMachine()
			s := New(Options{Hub: node, Logf: testLogf(t)})
			setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
			task := schedule.Task{ID: "patrol", Title: "Patrol", Prompt: "Check", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true}
			setTasks(s, task)
			key := s.schedule().OpenTaskStateDraft()
			task.StateRunKey = key
			now := time.Now()
			s.schedule().NoteRound("server", "s1", task.ID, "", now)
			prompt := prompts.MessageSourceText(schedule.TaskPrompt(task, now, now, time.UTC, false, false, true), schedule.TaskMessageSource(task))
			node.setItems(proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: prompt, TS: now})

			// The first watch window can expire while the draft still accepts state (#33234).
			<-time.After(schedule.RunWatchTimeout + time.Second)
			if _, err := s.schedule().ToolScheduleStateSet(t.Context(), "server", "s1", mergedRunArgs(key, "before cap")); err != nil {
				t.Fatalf("draft expired at the first window: %v", err)
			}
			<-time.After(schedule.RoundTTL - schedule.RunWatchTimeout)
			if _, err := s.schedule().ToolScheduleStateSet(t.Context(), "server", "s1", mergedRunArgs(key, "expired")); err == nil || !strings.Contains(err.Error(), "no longer accepting state") {
				t.Fatalf("expired draft accepted state: %v", err)
			}
			if err := runQuietTool(s, "server", "s1", "expired round"); err == nil || !strings.Contains(err.Error(), "not one") {
				t.Fatalf("expired round accepted quiet: %v", err)
			}
		})
	})
}

// Test 5: When a scheduled run pauses for background work and a supervision/relay message arrives before
// it wraps up, both stateDraft and liveRound stay open until settlement so schedule_state_set and
// schedule_run_quiet both succeed and record on the settled session.
func TestScheduledMergedTurnBackgroundAndSettleKeepsQuietAndState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newFakeHub().withMachine()
		s := New(Options{Hub: node, Logf: testLogf(t)})
		s.schedule().SetTurnPoll(time.Second)
		s.runRetry = time.Minute
		setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
		task := schedule.Task{
			ID: "patrol", Title: "Patrol", Prompt: "Check status; report only on failures.",
			Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true, FreshEachRun: true,
		}
		setTasks(s, task)
		sess, err := runNow(t, s, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		prompt := node.lastSend(t)["text"].(string)
		key := extractRunKey(t, prompt)
		now := time.Now()
		pItem := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: prompt, TS: now}
		bgLaunch := proto.Item{
			ID: "bg1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_bg1",
			Text: "Async agent launched successfully.\nagentId: a1",
		}
		items := []proto.Item{pItem, {ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Agent", ToolUseID: "toolu_bg1"}, bgLaunch}
		node.setItems(items...)
		node.setSessions("server", proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking, Rev: 1, UpdatedAt: now})
		synctest.Wait()
		<-time.After(2 * s.schedule().TurnPoll())

		// First turn pauses while background agent runs.
		items = append(items,
			proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Waiting on subagent."},
			proto.Item{ID: "end-pause", Kind: schedule.TurnDurationKind},
		)
		node.setItems(items...)
		node.setSessions("server", proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle, Rev: 2, UpdatedAt: now.Add(time.Second)})
		<-time.After(5 * s.schedule().TurnPoll())
		synctest.Wait()
		<-time.After(schedule.RunWatchTimeout)
		synctest.Wait()

		// The background notice wakes the conversation to finish.
		items = append(items,
			proto.Item{ID: "note1", Role: "system", Kind: proto.KindNotice, Wake: true, Text: "subagent done",
				Task: &proto.TaskNote{Kind: "agent", Status: "completed", TaskID: "a1", ToolUseID: "toolu_bg1"}},
		)
		node.setItems(items...)
		node.setSessions("server", proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking, Rev: 3, UpdatedAt: now.Add(3 * time.Second)})
		synctest.Wait()
		// Pass another extension deadline with the resumed foreground work still running.
		<-time.After(16 * time.Minute)
		synctest.Wait()
		// A relay joins after the last extension, while settlement can still accept the original draft.
		items = append(items, proto.Item{ID: "rel1", Role: "user", Kind: proto.KindText, TS: time.Now(),
			Text: prompts.MessageSourceText("fyi from sibling", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "sib", Title: "Sibling"})})
		node.setItems(items...)

		if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "cursor-bg")); err != nil {
			t.Fatalf("schedule_state_set failed after background wake + relay: %v", err)
		}
		if err := runQuietTool(s, "server", sess.SessionID, "background check clean"); err != nil {
			t.Fatalf("schedule_run_quiet failed after background wake + relay: %v", err)
		}
		finalSess := proto.Session{
			SessionID: sess.SessionID, MachineID: "server", Assistant: true,
			Status: proto.StatusDone, State: proto.StateIdle, LastText: "All clean.",
			Rev: 4, UpdatedAt: now.Add(4 * time.Second),
		}
		items = append(items, quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", false), quietReply("All clean."), turnDurationItem())
		node.setItems(items...)
		node.setSessions("server", finalSess)
		<-time.After(5 * s.schedule().TurnPoll())
		synctest.Wait()

		got, _ := taskByID(s, task.ID)
		if got.StateNote == nil || got.StateNote.Text != "cursor-bg" {
			t.Fatalf("state note not saved after settlement: %+v", got.StateNote)
		}
		_, runs := scheduleState(s)
		if r := runs[len(runs)-1]; r.Status != schedule.RunOK || !r.Quiet || r.QuietRev != 4 || r.Summary != "background check clean" {
			t.Fatalf("quiet run not recorded on settled session: %+v", r)
		}
	})
}

// A scheduled round whose turn fails is retried in the same conversation, after the retry delay for an ordinary
// failure and after the usage limit's wait for a limit; the retry keeps the round live and a clean retry is quiet.
func TestScheduledMergedTurnRetryKeepsLiveRound(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit bool
	}{{"failure", false}, {"usage limit", true}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				node := newFakeHub().withMachine()
				s := New(Options{Hub: node, Logf: testLogf(t)})
				s.schedule().SetTurnPoll(time.Second)
				s.runRetry = 5 * time.Second
				wait := 10 * s.runRetry
				if tc.limit {
					s.runRetry, wait = time.Hour, 20*time.Second
					s.schedule().SchedState().LimitWait = func(time.Time, time.Time) time.Duration { return 5 * time.Second }
				}
				setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
				task := schedule.Task{ID: "retry", Title: "Retry check", Prompt: "Check; report only failures.",
					Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true}
				setTasks(s, task)
				sess, err := runNow(t, s, task.ID)
				if err != nil {
					t.Fatal(err)
				}
				now := time.Now()
				prompt := proto.Item{ID: "u-first", Role: "user", Kind: proto.KindText,
					Text: node.lastSend(t)["text"].(string), TS: now}
				working := proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true,
					Status: proto.StatusWorking, State: proto.StateWorking, Rev: 1, UpdatedAt: now}
				node.setItems(prompt)
				node.setSessions("server", working)
				synctest.Wait()
				<-time.After(2 * s.schedule().TurnPoll())
				synctest.Wait()

				failed := working
				failed.Status, failed.State = proto.StatusDone, proto.StateIdle
				failed.TurnError, failed.TurnErrorKind = "the model service answered nothing", proto.TurnErrorNoOutput
				if tc.limit {
					reset := now.Add(time.Hour)
					failed.TurnError, failed.TurnErrorKind, failed.TurnErrorResetsAt = limitText, proto.TurnErrorUsageLimit, &reset
				}
				failed.Rev, failed.UpdatedAt = 2, now.Add(time.Second)
				node.setSessions("server", failed)
				retrySent := make(chan proto.Item, 1)
				node.mu.Lock()
				node.onAssistantSend = func(f *fakeHub, p map[string]any) {
					retryPrompt := proto.Item{ID: "u-retry", Role: "user", Kind: proto.KindText,
						Text: p["text"].(string), TS: time.Now()}
					f.items = []proto.Item{retryPrompt}
					f.sessions["server"] = []proto.Session{{SessionID: sess.SessionID, MachineID: "server", Assistant: true,
						Status: proto.StatusWorking, State: proto.StateWorking, Rev: 3, UpdatedAt: time.Now()}}
					retrySent <- retryPrompt
				}
				node.mu.Unlock()

				var retryPrompt proto.Item
				select {
				case retryPrompt = <-retrySent:
				case <-time.After(wait):
					t.Fatal("same-conversation retry was not sent")
				}
				synctest.Wait() // the failed watcher has returned after dispatching its retry
				if got := node.sent(); got != 2 {
					t.Fatalf("scheduled sends = %d, want the initial run and its retry", got)
				}
				round, ok := s.schedule().LiveRound("server", sess.SessionID, time.Now())
				if !ok || round.Task != task.ID {
					t.Fatalf("retry live round = %+v, %v; want task %s", round, ok, task.ID)
				}
				node.setItems(retryPrompt, quietUse("retry-quiet", schedule.ScheduleRunQuietTool))
				if err := runQuietTool(s, "server", sess.SessionID, "retry clean"); err != nil {
					t.Fatalf("clean retry could not call schedule_run_quiet: %v", err)
				}
				done := proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true,
					Status: proto.StatusDone, State: proto.StateIdle, LastText: "All clean.", Rev: 4, UpdatedAt: time.Now().Add(time.Second)}
				node.setItems(retryPrompt, quietUse("retry-quiet", schedule.ScheduleRunQuietTool), quietResult("retry-quiet", false), quietReply("All clean."), turnDurationItem())
				node.setSessions("server", done)
				<-time.After(4 * s.schedule().TurnPoll())
				synctest.Wait()

				if _, quiet := s.schedule().QuietRunTurn(context.Background(), "server", done); !quiet {
					t.Fatal("clean retry turn was not quiet")
				}
				_, runs := scheduleState(s)
				if got := runs[len(runs)-1]; !got.Retried || !got.Quiet || got.Summary != "retry clean" {
					t.Fatalf("retry run was not recorded quiet: %+v", got)
				}
			})
		})
	}
}

// Moved from the root schedule_*_test.go files: root Service wiring (task-plan tool, HTTP start and the cardbook queue) that stays in the assistant root.

func TestLegacyTaskWithoutFingerprintWaits(t *testing.T) {
	g := newGrantFixture(t)
	task, ok := taskByID(g.s, "deps")
	if !ok {
		t.Fatal("fixture task missing")
	}
	task.OwnerConfigTrust = nil
	setTasks(g.s, task)
	machine, session := g.round("deps", nil)
	if _, out := g.plan(machine, session, "/wt/app/x"); !waitsForStart(out) {
		t.Fatalf("an old task without a fingerprint started: %s", out)
	}
}

func TestToolCreatedOwnerRoutineAutoStarts(t *testing.T) {
	g := newGrantFixture(t)
	attestScheduleOwner(t, g.s, "server", "owner-chat")
	// The fixture's node answer reads its own item slice; mirror the attested transcript into it.
	g.setItems(g.f.items)
	out, err := g.s.schedule().ToolScheduleRoutine(context.Background(), "server", "owner-chat",
		json.RawMessage(`{"title":"Tool routine", "prompt":"Owner-defined work", "time":"10:00", "fresh_each_run":true}`))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	id := ""
	for _, candidate := range g.s.schedule().TasksView(context.Background(), nil) {
		if strings.Contains(out, candidate.ID) || candidate.Title == "Tool routine" {
			id = candidate.ID
		}
	}
	if id == "" {
		t.Fatalf("could not find the created task in %q", out)
	}
	machine, session := g.round(id, nil)
	if _, out := g.plan(machine, session, "/wt/app/tool"); !strings.Contains(out, "without asking") {
		t.Fatalf("the owner tool-created round waited: %s", out)
	}
}

// seedLiveSnapshotForStart puts distinctive chat and inbox content in the live snapshot cache so a clean round's
// context can prove the whole snapshot (not just the time line) is omitted.
func seedLiveSnapshotForStart(t *testing.T, s *Service) {
	t.Helper()
	s.live.cache.Publish(&prompts.Snapshot{
		Now:              time.Now(),
		Language:         "zh-Hans",
		Chats:            &prompts.SnapshotChats{Other: []prompts.SnapshotChat{{Name: "CHAT_MARKER_51797"}}},
		FollowingEnabled: true,
		Following:        []prompts.SnapshotFollowing{{Title: "INBOX_MARKER_51797"}},
	}, nil, true, time.Millisecond, time.Now())
}

const cleanStartChatMarker = "CHAT_MARKER_51797"
const cleanStartInboxMarker = "INBOX_MARKER_51797"

// The agent's first context fetch can arrive while session.start is still being handled, before the returned id is
// adopted. The pre-start round registration must already make that conversation's context snapshot-free, for an
// ordinary new conversation and for fresh_each_run.
func TestCleanRoundContextDuringSessionStart(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		name := "ordinary"
		if fresh {
			name = "fresh_each_run"
		}
		t.Run(name, func(t *testing.T) {
			g := newGrantFixture(t)
			task := depsTask()
			if fresh {
				task.FreshEachRun = true
			}
			setTasks(g.s, task)
			seedLiveSnapshotForStart(t, g.s)

			var duringStart ContextResult
			var requestedID string
			hook := func(ctx context.Context, p DeviceCall) error {
				var args map[string]any
				if err := json.Unmarshal(p.Params, &args); err != nil {
					return err
				}
				id, _ := args["new_session_id"].(string)
				if id == "" {
					id, _ = args["session_id"].(string)
				}
				if id == "" {
					return nil
				}
				requestedID = id
				duringStart = g.s.Context(context.Background(), ContextParams{MachineID: p.Device, SessionID: id})
				if !g.s.schedule().OwnerRunCleanConversation(context.Background(), p.Device, id) {
					t.Errorf("the pre-start round must be recognized as a clean owner round")
				}
				return nil
			}
			for _, method := range []string{DeviceSessionStart, DeviceAssistantPrepare, DeviceAssistantSend} {
				g.f.beforeNodeCall(method, hook)
			}
			// A node that honors the requested id returns it.
			g.f.startReply = func(a map[string]any, sess *proto.Session) *proto.StartInstead {
				if id, _ := a["new_session_id"].(string); id != "" {
					sess.SessionID = id
				}
				return nil
			}

			_, session := g.round("deps", nil)
			if session == "" || session != requestedID {
				t.Fatalf("session=%q requested=%q", session, requestedID)
			}
			if strings.Contains(duringStart.Text, cleanStartChatMarker) {
				t.Fatalf("the first-turn context carried chat content during session.start:\n%s", duringStart.Text)
			}
			if strings.Contains(duringStart.Text, cleanStartInboxMarker) {
				t.Fatalf("the first-turn context carried inbox content during session.start:\n%s", duringStart.Text)
			}
		})
	}
}

func TestEligibleScheduleContextOmitsLiveSnapshot(t *testing.T) {
	g := newGrantFixture(t)
	machine, session := g.round("deps", nil)

	text := g.s.Context(context.Background(), ContextParams{MachineID: machine, SessionID: session}).Text
	if strings.Contains(text, "现在：") {
		t.Fatalf("eligible scheduled round carried the live snapshot:\n%s", text)
	}
	if !g.s.schedule().OwnerRunCleanConversation(context.Background(), machine, session) {
		t.Fatal("the persisted run conversation should be clean")
	}

	// Restart: a new Service over the same store reaches the same decision without an in-memory marker.
	restarted := newServiceOn(t, g.f, g.s.store())
	if !restarted.schedule().OwnerRunCleanConversation(context.Background(), machine, session) {
		t.Fatal("clean decision must survive restart from persisted task state")
	}
	restartedText := restarted.Context(context.Background(), ContextParams{MachineID: machine, SessionID: session}).Text
	if strings.Contains(restartedText, "现在：") {
		t.Fatalf("restarted eligible round carried the live snapshot:\n%s", restartedText)
	}

	// A facts-bearing (ineligible) task keeps its snapshot.
	task := depsTask()
	task.ID = "facts"
	task.Facts = true
	g2 := newGrantFixture(t, task)
	m2, s2 := g2.round("facts", nil)
	other := g2.s.Context(context.Background(), ContextParams{MachineID: m2, SessionID: s2}).Text
	if !strings.Contains(other, "现在：") {
		t.Fatalf("an ineligible task must keep the live snapshot:\n%s", other)
	}
}

// Saving the full editor form unchanged attests a legacy task, and its next run conversation then auto-starts without
// the owner's Start. A toggle-only body carries no definition and must not attest (covered in the schedule routes tests).
func TestEditorSaveAttestsDefinitionAndNextRoundAutoStarts(t *testing.T) {
	g := newGrantFixture(t)
	stored, _ := taskByID(g.s, "deps")
	stored.OwnerConfigTrust = nil
	setTasks(g.s, stored)

	body := `{"title":"Dependency update","prompt":"Update the app's dependencies and open a PR","repeat":"daily","time":"09:00","enabled":true}`
	rec := request(g.s, "PUT", "/api/v1/assistant/tasks/deps", body)
	if rec.Code != 200 {
		t.Fatalf("unchanged editor save: %d %s", rec.Code, rec.Body.String())
	}
	saved, _ := taskByID(g.s, "deps")
	if !saved.HasOwnerTrust() || saved.OwnerTrustFingerprint() != schedule.OwnerConfigFingerprint(saved) {
		t.Fatalf("the unchanged full form must attest: %+v", saved)
	}

	machine, session := g.round("deps", nil)
	if _, out := g.plan(machine, session, "/wt/app/deps"); !strings.Contains(out, "without asking") {
		t.Fatalf("the next round after an unchanged editor save waited for Start: %s", out)
	}
}

// Moved from the root schedule_*_test.go files: root Service wiring (task-plan tool, HTTP start and the cardbook queue) that stays in the assistant root.

func TestScheduledRunRerunsInNewChatWhilePermissionCardWaits(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	setTasks(h, schedule.Task{ID: "p", Title: "巡检", Prompt: "巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})

	first, err := runNow(t, h, "p")
	if err != nil || first.SessionID == "" {
		t.Fatalf("first run: %+v err=%v", first, err)
	}
	old := first.SessionID

	ix := proto.Interaction{ID: "ix_perm", MachineID: "server", SessionID: old, Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: time.Now()}
	q := n.withQueue(ix)
	pendCard(h, cardbooktest.Card{Ix: ix})
	n.setSessions("server", proto.Session{
		SessionID: old, Status: proto.StatusBlocked, State: proto.StateNeedsYou,
		PendingInteractions: 1, StateSince: time.Now().Add(-time.Minute),
	})

	// The due occurrence diverts to a new conversation and tells once.
	second, err := runNow(t, h, "p")
	if err != nil {
		t.Fatalf("second run should start a new conversation: %v", err)
	}
	if second.SessionID == "" || second.SessionID == old {
		t.Fatalf("the run must leave the blocked conversation: %+v", second)
	}
	if sent := n.lastSend(t); sent["session_id"] != nil && sent["session_id"] != "" {
		t.Fatalf("the new conversation send must not target the old session: %v", sent["session_id"])
	}
	if task, _ := taskByID(h, "p"); task.RunSessionID != second.SessionID {
		t.Fatalf("the task adopts the new conversation: %+v", task)
	}

	// The old card is still pending in the old conversation and nobody answered it.
	if !h.fleet.cards.Has("ix_perm") {
		t.Fatal("the old permission card was removed")
	}
	if len(q.answered) != 0 {
		t.Fatalf("the scheduler must not answer the card: %+v", q.answered)
	}

	notices := permissionRerunNotices(n)
	if len(notices) != 1 {
		t.Fatalf("exactly one rerun notice, got %d: %+v", len(notices), notices)
	}
	if !strings.Contains(notices[0].Title, "新对话") || !strings.Contains(notices[0].SessionID, old) {
		t.Fatalf("notice names the new run but links the old card: %+v", notices[0])
	}
	if !strings.Contains(notices[0].Body, "新对话") {
		t.Fatalf("body should explain the new conversation: %q", notices[0].Body)
	}

	// The next occurrence continues in the new conversation; the same wait is not notified again.
	third, err := runNow(t, h, "p")
	if err != nil {
		t.Fatalf("third run: %v", err)
	}
	if third.SessionID != second.SessionID {
		t.Fatalf("the following run continues the new conversation: %+v", third)
	}
	if got := permissionRerunNotices(n); len(got) != 1 {
		t.Fatalf("the same wait is notified once, got %d", len(got))
	}
	if !h.fleet.cards.Has("ix_perm") || len(q.answered) != 0 {
		t.Fatal("the old card stays unanswered after the next run")
	}
}

// The permission-card rerun opens the switched conversation through the same pre-start registration: its first
// context fetch during the new conversation's start must also be snapshot-free.
func TestCleanRoundContextDuringPermissionSwitchStart(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	task := withOwnerTrust(schedule.Task{ID: "p", Title: "巡检", Prompt: "巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})
	setTasks(h, task)
	seedLiveSnapshotForStart(t, h)

	type seen struct {
		text  string
		clean bool
	}
	contextBySession := map[string]seen{}
	hook := func(ctx context.Context, p DeviceCall) error {
		var args map[string]any
		if err := json.Unmarshal(p.Params, &args); err != nil {
			return err
		}
		id, _ := args["session_id"].(string)
		if id == "" {
			id, _ = args["new_session_id"].(string)
		}
		if id == "" {
			return nil
		}
		res := h.Context(context.Background(), ContextParams{MachineID: p.Device, SessionID: id})
		contextBySession[id] = seen{text: res.Text, clean: h.schedule().OwnerRunCleanConversation(context.Background(), p.Device, id)}
		return nil
	}
	n.beforeNodeCall(DeviceAssistantPrepare, hook)
	n.beforeNodeCall(DeviceAssistantSend, hook)
	n.beforeNodeCall(DeviceSessionStart, hook)

	first, err := runNow(t, h, "p")
	if err != nil || first.SessionID == "" {
		t.Fatalf("first run: %+v err=%v", first, err)
	}
	old := first.SessionID
	ix := proto.Interaction{ID: "ix_perm", MachineID: "server", SessionID: old, Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: time.Now()}
	n.withQueue(ix)
	pendCard(h, cardbooktest.Card{Ix: ix})
	n.setSessions("server", proto.Session{SessionID: old, Status: proto.StatusBlocked, State: proto.StateNeedsYou, PendingInteractions: 1, StateSince: time.Now().Add(-time.Minute)})

	second, err := runNow(t, h, "p")
	if err != nil || second.SessionID == "" || second.SessionID == old {
		t.Fatalf("switch run: %+v err=%v", second, err)
	}
	got, ok := contextBySession[second.SessionID]
	if !ok {
		t.Fatalf("no first-turn context was captured during the switched start %q; sessions=%+v", second.SessionID, contextBySession)
	}
	if !got.clean {
		t.Fatal("the switched conversation's pre-start round must be recognized as clean")
	}
	if strings.Contains(got.text, cleanStartChatMarker) || strings.Contains(got.text, cleanStartInboxMarker) {
		t.Fatalf("the switched first-turn context carried chat/inbox content:\n%s", got.text)
	}
}

func TestPermissionWaitRerunSurvivesRestart(t *testing.T) {
	n := newFakeHub().withMachine()
	st := &memStore{}
	h := newServiceOn(t, n, st)
	sc := setTasks(h, schedule.Task{ID: "p", Title: "巡检", Prompt: "巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})
	if err := h.schedule().SaveLocked(sc, sc.Tasks); err != nil {
		t.Fatal(err)
	}

	first, err := runNow(t, h, "p")
	if err != nil || first.SessionID == "" {
		t.Fatalf("first run: %+v err=%v", first, err)
	}
	old := first.SessionID
	ix := proto.Interaction{ID: "ix_perm", MachineID: "server", SessionID: old, Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: time.Now()}
	q := n.withQueue(ix)
	pendCard(h, cardbooktest.Card{Ix: ix})
	n.setSessions("server", proto.Session{
		SessionID: old, Status: proto.StatusBlocked, State: proto.StateNeedsYou,
		PendingInteractions: 1, StateSince: time.Now().Add(-time.Minute),
	})

	second, err := runNow(t, h, "p")
	if err != nil || second.SessionID == old || second.SessionID == "" {
		t.Fatalf("rerun in a new conversation: %+v err=%v", second, err)
	}
	if got := permissionRerunNotices(n); len(got) != 1 {
		t.Fatalf("one notice before restart, got %d", len(got))
	}

	h.Close()
	h2 := newServiceOn(t, n, st)

	// The node reports the old conversation still blocked with its card after restart.
	pendCard(h2, cardbooktest.Card{Ix: ix})
	n.setSessions("server", proto.Session{
		SessionID: old, Status: proto.StatusBlocked, State: proto.StateNeedsYou,
		PendingInteractions: 1, StateSince: time.Now().Add(-time.Minute),
	})

	third, err := runNow(t, h2, "p")
	if err != nil {
		t.Fatalf("run after restart: %v", err)
	}
	if third.SessionID != second.SessionID {
		t.Fatalf("restarted task keeps its new conversation: got %q want %q", third.SessionID, second.SessionID)
	}
	if got := permissionRerunNotices(n); len(got) != 1 {
		t.Fatalf("the wait is not notified again after restart, got %d", len(got))
	}
	if len(q.answered) != 0 {
		t.Fatalf("no card answer after restart: %+v", q.answered)
	}
}

func permissionRerunNotices(n *fakeHub) []Notification {
	var out []Notification
	for _, p := range n.pushed() {
		if strings.Contains(p.Title, "新对话") {
			out = append(out, p)
		}
	}
	return out
}

func blockPermissionCard(t *testing.T, n *fakeHub, h *Service, machine, session, id string) {
	t.Helper()
	ix := proto.Interaction{ID: id, MachineID: machine, SessionID: session, Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: time.Now()}
	pendCard(h, cardbooktest.Card{Ix: ix})
	n.setSessions(machine, proto.Session{
		SessionID: session, Status: proto.StatusBlocked, State: proto.StateNeedsYou,
		PendingInteractions: 1, StateSince: time.Now().Add(-time.Minute),
	})
}

func TestPermissionCardSwitchBoundSkipsThirdChat(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	setTasks(h, schedule.Task{ID: "p", Title: "巡检", Prompt: "巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})

	first, err := runNow(t, h, "p")
	if err != nil || first.SessionID == "" {
		t.Fatalf("first run: %+v err=%v", first, err)
	}
	old := first.SessionID
	blockPermissionCard(t, n, h, "server", old, "ix_old")

	second, err := runNow(t, h, "p")
	if err != nil || second.SessionID == "" || second.SessionID == old {
		t.Fatalf("first card rerun should open a new conversation: %+v err=%v", second, err)
	}
	switched := second.SessionID

	// The switched conversation stops on its own unanswered card; the old one is still pending.
	blockPermissionCard(t, n, h, "server", switched, "ix_new")

	third, err := runNow(t, h, "p")
	if err == nil || third.SessionID != "" {
		t.Fatalf("the bounded occurrence should be a busy skip, got session=%q err=%v", third.SessionID, err)
	}
	task, _ := taskByID(h, "p")
	if task.RunSessionID != switched {
		t.Fatalf("the task stays on the switched conversation: %q want %q", task.RunSessionID, switched)
	}
	if got := permissionRerunNotices(n); len(got) != 1 {
		t.Fatalf("no second switch reminder: %d", len(got))
	}
	for _, p := range n.pushed() {
		if strings.Contains(p.Title, "这次没跑") {
			t.Fatalf("the bounded skip must not send the waiting notice: %+v", p)
		}
	}
	run := newestRun(t, h, "p", switched)
	if run.Status != schedule.RunSkipped || run.ConversationReason != "permission_wait_second_card" {
		t.Fatalf("the bounded occurrence should be recorded skipped: %+v", run)
	}
}

func TestPermissionCardSwitchBoundSurvivesRestart(t *testing.T) {
	n := newFakeHub().withMachine()
	st := &memStore{}
	h := newServiceOn(t, n, st)
	sc := setTasks(h, schedule.Task{ID: "p", Title: "巡检", Prompt: "巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})
	if err := h.schedule().SaveLocked(sc, sc.Tasks); err != nil {
		t.Fatal(err)
	}

	first, err := runNow(t, h, "p")
	if err != nil || first.SessionID == "" {
		t.Fatalf("first run: %+v err=%v", first, err)
	}
	old := first.SessionID
	blockPermissionCard(t, n, h, "server", old, "ix_old")
	second, err := runNow(t, h, "p")
	if err != nil || second.SessionID == old {
		t.Fatalf("first rerun: %+v err=%v", second, err)
	}
	switched := second.SessionID
	blockPermissionCard(t, n, h, "server", switched, "ix_new")

	h.Close()
	h2 := newServiceOn(t, n, st)
	pendCard(h2, cardbooktest.Card{Ix: proto.Interaction{ID: "ix_old", MachineID: "server", SessionID: old, Kind: proto.IxPermission, CreatedAt: time.Now()}})
	pendCard(h2, cardbooktest.Card{Ix: proto.Interaction{ID: "ix_new", MachineID: "server", SessionID: switched, Kind: proto.IxPermission, CreatedAt: time.Now()}})
	n.setSessions("server", proto.Session{SessionID: old, Status: proto.StatusBlocked, State: proto.StateNeedsYou, PendingInteractions: 1, StateSince: time.Now().Add(-time.Minute)})
	n.setSessions("server", proto.Session{SessionID: switched, Status: proto.StatusBlocked, State: proto.StateNeedsYou, PendingInteractions: 1, StateSince: time.Now().Add(-time.Minute)})

	third, err := runNow(t, h2, "p")
	if err == nil || third.SessionID != "" {
		t.Fatalf("restart bounded skip expected, got session=%q err=%v", third.SessionID, err)
	}
	if got := permissionRerunNotices(n); len(got) != 1 {
		t.Fatalf("the switch notice is not repeated after restart: %d", len(got))
	}
}

// Moved from the root schedule_*_test.go files: root Service wiring (task-plan tool, HTTP start and the cardbook queue) that stays in the assistant root.

func toolResult() proto.Item {
	return proto.Item{Role: "user", Kind: proto.KindToolResult, Text: "ok"}
}

func TestScheduledRoundStartsWithoutAGrant(t *testing.T) {
	g := newGrantFixture(t)
	machine, session := g.round("deps", nil)
	if _, out := g.plan(machine, session, "/wt/app/deps-1"); !strings.Contains(out, "without asking") {
		t.Fatalf("the owner schedule's round waited for Start: %s", out)
	}
	waitFor(t, "the first task's agent", func() bool { return startCount(g.f) == 1 })

	g.s.schedule().EndRound(machine, session, "deps") // the first round's turn ended
	machine, session2 := g.round("deps", nil, toolUse("ToolSearch"), toolResult(), toolUse("mcp__persona__machines_list"), toolResult())
	if session2 != session {
		t.Fatalf("the next round started a new conversation instead of continuing: %s after %s", session2, session)
	}
	if send := g.f.lastSend(t); send["new_session_id"] != nil && send["new_session_id"] != "" {
		t.Fatalf("the round resumed its own conversation, not a new one: %v", send["new_session_id"])
	}
	if _, out := g.plan(machine, session2, "/wt/app/deps-2"); !strings.Contains(out, "without asking") {
		t.Fatalf("the trusted round waited for Start: %s", out)
	}
	waitFor(t, "the second task's agent", func() bool { return startCount(g.f) == 2 })
	if _, out := g.plan(machine, session2, "/wt/other/x"); !strings.Contains(out, "without asking") {
		t.Fatalf("the trusted source was restricted by a removed kind list: %s", out)
	}
}

func TestScheduledRoundWithoutTrustedCleanRoundWaits(t *testing.T) {
	t.Run("not a round the hub started", func(t *testing.T) {
		g := newGrantFixture(t)
		machine, session := g.round("deps", nil)
		g.s.schedule().EndRound(machine, session, "deps") // its turn ended; the owner then writes in the same conversation
		g.setItems([]proto.Item{{Role: "user", Kind: proto.KindText, Text: "also bump the linter", ClientMsgID: "m-1", TS: time.Now()}})
		if _, out := g.plan(machine, session, "/wt/app/x"); !waitsForStart(out) {
			t.Fatalf("an owner's turn used the schedule's trust: %s", out)
		}
	})
	t.Run("an old prompt in the turn", func(t *testing.T) {
		g := newGrantFixture(t)
		machine, session := g.round("deps", nil)
		g.mu.Lock()
		g.items[0].TS = time.Now().Add(-3 * time.Hour) // a prompt from before this round
		g.mu.Unlock()
		if _, out := g.plan(machine, session, "/wt/app/x"); !waitsForStart(out) {
			t.Fatalf("a turn older than the round used the schedule's trust: %s", out)
		}
	})
	t.Run("a verified round trusts its source, not the user_requested field", func(t *testing.T) {
		g := newGrantFixture(t) // start_requested_tasks on (its default)
		machine, session := g.round("deps", nil)
		if _, out := g.plan(machine, session, "/wt/other/x", map[string]any{"user_requested": true}); !strings.Contains(out, "without asking") {
			t.Fatalf("the verified owner schedule round should start: %s", out)
		}
		g.s.schedule().EndRound(machine, session, "deps") // as after a hub restart: the conversation still says whose turn it is
		if _, out := g.plan(machine, session, "/wt/other/y", map[string]any{"user_requested": true}); !waitsForStart(out) {
			t.Fatalf("an ended round's unverified user_requested started a writable task: %s", out)
		}
	})
	t.Run("the retry of a failed round is still the owner schedule's own turn", func(t *testing.T) {
		g := newGrantFixture(t)
		machine, session := g.roundAs("deps", true, nil)
		if _, out := g.plan(machine, session, "/wt/app/x"); !strings.Contains(out, "without asking") {
			t.Fatalf("the schedule's own retry should start: %s", out)
		}
	})
	t.Run("a task from a conversation is not its own run", func(t *testing.T) {
		task := depsTask()
		task.MachineID, task.SessionID = "box", "src"
		g := newGrantFixture(t, task)
		machine, session := g.round("deps", nil)
		if _, out := g.plan(machine, session, "/wt/app/x"); !waitsForStart(out) {
			t.Fatalf("a source-conversation task inherited the owner schedule trust: %s", out)
		}
	})
}

func TestInventoryCleanupApprovalStillWaitsForOwnerStart(t *testing.T) {
	for _, step := range []string{"irreversible", "outward", "money"} {
		t.Run(step, func(t *testing.T) {
			g := newGrantFixture(t)
			machine, session := g.round("deps", nil)
			id, out := g.plan(machine, session, "/wt/app/deps-1", map[string]any{
				"owner_step": step,
				"title":      "Do the sensitive cleanup",
				"prompt":     "Remove cache-a and cache-b and publish the result.",
			})
			if !waitsForStart(out) || id == "" {
				t.Fatalf("the %s step did not wait for Start: %s", step, out)
			}
			if startCount(g.f) != 0 {
				t.Fatalf("a %s step started before the owner's Start", step)
			}
			task, _ := taskByID(g.s, "deps")
			if !task.HasOwnerTrust() || task.OwnerTrustFingerprint() == "" {
				t.Fatal("the owner fingerprint was lost from the schedule")
			}

			// The owner starts this one plan; the fingerprint is not rewritten and no kind grant is stored.
			w := httptest.NewRecorder()
			g.s.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/task-plans/"+id+"/start",
				strings.NewReader(`{"remember":true}`)))
			if w.Code != http.StatusOK {
				t.Fatalf("Start failed: %d %s", w.Code, w.Body.String())
			}
			waitFor(t, "the approved step's agent", func() bool { return startCount(g.f) == 1 })
			again, _ := taskByID(g.s, "deps")
			if !again.HasOwnerTrust() || again.OwnerTrustFingerprint() != task.OwnerTrustFingerprint() {
				t.Fatalf("the Start changed the owner fingerprint: before=%q after=%q", task.OwnerTrustFingerprint(), again.OwnerTrustFingerprint())
			}
		})
	}
}

func TestRoundRefusedForItsOwnTaskKeepsItsRun(t *testing.T) {
	g := newGrantFixture(t)
	machine, session := g.round("deps", nil)
	out, err := roundTaskPlan(g, machine, session, "/wt/app/deps-1")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	g.s.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/task-plans/"+planIDPattern.FindString(out)+"/start", strings.NewReader(`{}`)))
	waitFor(t, "the round's agent", func() bool { return startCount(g.f) == 1 && len(onlyTodo(g.s).Agents) == 1 })
	if _, err := roundTaskPlan(g, machine, session, "/wt/app/deps-1"); err == nil || !strings.Contains(err.Error(), "matches this request") {
		t.Fatalf("the round's same task planned again: %v", err)
	}
	if run := newestRun(t, g.s, "deps", session); run.Status != schedule.RunOK || run.Error != "" {
		t.Fatalf("the round's run = %+v, want it left as it was", run)
	}
}
