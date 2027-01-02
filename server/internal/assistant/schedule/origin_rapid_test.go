package schedule

import (
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestRapidRunsScheduledTask runs starts, binds, failures, messages into other chats, "New chat next time", time and a
// handover in any order. A session counts as a scheduled task's own exactly while a task has it saved, or is starting it.
func TestRapidRunsScheduledTask(t *testing.T) {
	ctx := t.Context()
	c := newServiceOnST(t, newFakeHubST().withMachine(), newSettingsFaultStore())
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	c.sched.now = func() time.Time { return now }
	type start struct {
		task, session string
		at            time.Time
	}
	rapid.Check(t, func(rt *rapid.T) {
		tasks := map[string]Task{}
		for _, id := range []string{"t1", "t2"} {
			tasks[id] = Task{ID: id, Title: id, Prompt: "Check", Repeat: RepeatInterval, EveryMinutes: 60, Enabled: true}
		}
		setTasks(c, tasks["t1"], tasks["t2"])
		c.sched.Mu.Lock()
		c.sched.rounds = nil
		c.sched.Mu.Unlock()
		saved, sessions := map[string]string{}, []string{"main"}
		var starting []start
		// ended drops the starts of task, of session alone when one is named.
		ended := func(task, session string) {
			kept := starting[:0]
			for _, s := range starting {
				if s.task != task || session != "" && s.session != session {
					kept = append(kept, s)
				}
			}
			starting = kept
		}
		for range rapid.IntRange(1, 25).Draw(rt, "steps") {
			task := rapid.SampledFrom([]string{"t1", "t2"}).Draw(rt, "task")
			switch op := rapid.SampledFrom([]string{"start", "bind", "fail", "deliver", "forget", "wait", "handover"}).Draw(rt, "op"); op {
			case "start":
				session := fmt.Sprintf("s%d", len(sessions))
				sessions = append(sessions, session)
				proof := rapid.SampledFrom([]runProof{runOrdinary, runUnproven}).Draw(rt, "proof")
				c.noteStartRound("mac", session, tasks[task], now, tasks[task], proof)
				starting = append(starting, start{task, session, now})
			case "bind", "fail":
				if len(starting) == 0 {
					continue
				}
				s := rapid.SampledFrom(starting).Draw(rt, "started")
				if op == "fail" {
					c.EndRound("mac", s.session, s.task)
					ended(s.task, s.session)
					continue
				}
				c.AdoptConversation(s.task, false, "mac", s.session, "claude")
				saved[s.task] = s.session
				ended(s.task, "")
			case "deliver":
				c.NoteRound("mac", "main", task, "", now)
			case "forget":
				if _, ok, err := c.ForgetConversation(ctx, task); err != nil || !ok {
					rt.Fatalf("forget %s: %v %v", task, ok, err)
				}
				delete(saved, task)
			case "wait":
				now = now.Add(rapid.SampledFrom([]time.Duration{time.Second, RoundTTL / 2, RoundTTL, RoundTTL + time.Second}).Draw(rt, "for"))
			case "handover":
				version, payload, err := c.HandoverSnapshot(ctx)
				if err == nil {
					c.sched.Mu.Lock()
					c.sched.rounds = nil
					c.sched.Mu.Unlock()
					err = c.HandoverRestore(ctx, version, payload)
				}
				if err != nil {
					rt.Fatalf("handover: %v", err)
				}
				starting = nil
			}
			for _, session := range sessions {
				want := saved["t1"] == session || saved["t2"] == session
				for _, s := range starting {
					want = want || s.session == session && now.Sub(s.at) <= RoundTTL
				}
				if got := c.RunsScheduledTask(ctx, session); got != want {
					rt.Fatalf("%s: scheduled = %v, want %v (saved %v, starting %v)", session, got, want, saved, starting)
				}
			}
		}
	})
}
