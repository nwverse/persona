package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/transcript"
)

func writeImpossibleUsageTranscript(t *testing.T, path string) {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"type": "assistant", "isSidechain": false, "uuid": "a1",
		"message": map[string]any{
			"id": "msg_a1", "role": "assistant", "model": "claude-opus-5-5",
			"content": []map[string]any{{"type": "text", "text": "done"}},
			"usage": map[string]any{
				"input_tokens": 1_700_000, "output_tokens": 25,
				"iterations": []map[string]any{{"input_tokens": 1_700_000}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUsageRetryCooldownDue(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var r UsageRetries
	if !r.Take("conv", now) {
		t.Fatal("the first retry was refused")
	}
	if r.Take("conv", now.Add(UsageRetryEvery)) || !r.Take("other", now) {
		t.Fatal("a retry within the cooldown was allowed, or it held another conversation up")
	}
	if !r.Take("conv", now.Add(UsageRetryEvery+time.Second)) {
		t.Fatal("a retry after the cooldown was refused")
	}
}

// The next look goes on where this one ended: what was repaired, or is fine, is not read again.
func TestRepairUsageGoesOnFromTheLastLook(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	writeImpossibleUsageTranscript(t, path)
	p := newProcess(agentexec.ProcessStart{ID: "s1"})
	lines, largest, backup, err := p.RepairUsage(path)
	if err != nil || lines != 1 || largest != 1_700_000 || backup == "" {
		t.Fatalf("%d lines, largest %d, copy %q (%v)", lines, largest, backup, err)
	}
	writeImpossibleUsageTranscript(t, path) // as if the lines read already had it again
	if lines, _, _, err := p.RepairUsage(path); err != nil || lines != 0 {
		t.Fatalf("read again from the start: %d lines (%v)", lines, err)
	}
}

// The message sent again shows no bubble in the apps: it is only a <persona-context> block.
func TestUsageRetryShowsNoBubble(t *testing.T) {
	line, _ := json.Marshal(map[string]any{"type": "user", "uuid": "u1",
		"message": map[string]any{"role": "user", "content": []map[string]any{{"type": "text", "text": prompts.RenderUsageRetry()}}}})
	var meta transcript.Meta
	if items := transcript.ParseLine(1, line, &meta); len(items) != 0 {
		t.Errorf("items %+v", items)
	}
}

type usageTestNopCloser struct{ io.Writer }

func (usageTestNopCloser) Close() error { return nil }

func usageTestLine(t *testing.T, id string, input int, sidechain bool, text string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"type": "assistant", "isSidechain": sidechain, "uuid": id,
		"message": map[string]any{
			"id": "msg_" + id, "role": "assistant", "model": "claude-opus-5-5",
			"content": []map[string]any{{"type": "text", "text": text}},
			"usage": map[string]any{
				"input_tokens": input, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0, "output_tokens": 25,
				"iterations": []map[string]any{{"input_tokens": input}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func gatewayUsageTranscript(t *testing.T) string {
	user := `{"type":"user","message":{"role":"user","content":"整理一下这周的事"}}` + "\n"
	refusal := `{"type":"assistant","isApiErrorMessage":true,"message":{"model":"<synthetic>","role":"assistant","usage":{"input_tokens":0,"output_tokens":0},"content":[{"type":"text","text":"Prompt is too long · automatic compaction failed: no assistant message in summarization response"}]}}` + "\n"
	return user +
		usageTestLine(t, "a1", 0, false, "先查一下") +
		usageTestLine(t, "s1", 1_706_464, true, "a subagent's own") +
		usageTestLine(t, "a2", 1_706_464, false, `quoted: \"input_tokens\": 9999999`) +
		user + refusal
}

func newEndedUsageProc(id string, tasks []string, holdTurn bool) *Process {
	p := newProcess(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude", Launcher: "claude", Stdin: usageTestNopCloser{io.Discard}})
	if len(tasks) > 0 {
		p.mu.Lock()
		p.tasks = append([]string(nil), tasks...)
		p.mu.Unlock()
	}
	if holdTurn {
		p.HoldTurn()
	}
	close(p.exitCh)
	return p
}

func TestCheckTurnUsageRetriesARefusedMessageOnce(t *testing.T) {
	const id = "11111111-2222-3333-4444-000000000002"
	path := filepath.Join(t.TempDir(), id+".jsonl")
	if err := os.WriteFile(path, []byte(gatewayUsageTranscript(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	var owner Owner
	var retries UsageRetries
	warm := NewWarmPool()
	recoveries := NewRecoveries()
	var resends int
	var logs bytes.Buffer
	actions := NewTurnUsageActions(
		func(string, *Process) bool { return false },
		func(sid string, p *Process) bool {
			if owner.Session(sid) != p || p.Turning() {
				return false
			}
			owner.Take(sid)
			return true
		},
		func(_ context.Context, _ *Process, text string, again *Again) error {
			if text != prompts.RenderUsageRetry() || again == nil {
				t.Fatalf("unexpected resend text=%q again=%v", text, again)
			}
			resends++
			return nil
		},
	)
	logf := func(format string, args ...any) { fmt.Fprintf(&logs, format+"\n", args...) }

	proxy := &stubWarmProxy{}
	warm.Put(id, proxy, "gw", modelswitch.Execution{}, "fp")
	p1 := newEndedUsageProc(id, nil, false)
	owner.Register(id, "", p1)
	CheckTurnUsage(p1, path, recoveries.SendsAgain(id), &retries, warm, actions, logf)
	if resends != 1 || proxy.forgets.Load() != 1 || owner.Has(id) {
		t.Fatalf("resends=%d forgets=%d has=%v logs=%s", resends, proxy.forgets.Load(), owner.Has(id), logs.String())
	}

	// Second impossible usage inside cooldown: repaired and stopped, not resent.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(usageTestLine(t, "a9", 1_500_000, false, "again"))
	_ = f.Close()
	p2 := newEndedUsageProc(id, nil, false)
	owner.Register(id, "", p2)
	CheckTurnUsage(p2, path, recoveries.SendsAgain(id), &retries, warm, actions, logf)
	if resends != 1 || proxy.forgets.Load() != 2 {
		t.Fatalf("resent within cooldown: resends=%d forgets=%d", resends, proxy.forgets.Load())
	}
	if b, _ := os.ReadFile(path); bytes.Contains(b, []byte("1500000")) {
		t.Error("second impossible usage was not repaired")
	}

	// No impossible usage left: neither stopped nor resent even with fresh cooldown.
	retries = UsageRetries{}
	p3 := newEndedUsageProc(id, nil, false)
	owner.Register(id, "", p3)
	CheckTurnUsage(p3, path, recoveries.SendsAgain(id), &retries, warm, actions, logf)
	if resends != 1 || !owner.Has(id) {
		t.Fatalf("stopped or resent without repair: resends=%d has=%v", resends, owner.Has(id))
	}
}

func TestCheckTurnUsageAfterAFinishedTurnAndBusyProcess(t *testing.T) {
	const id = "11111111-2222-3333-4444-000000000003"
	path := filepath.Join(t.TempDir(), id+".jsonl")
	var owner Owner
	var retries UsageRetries
	warm := NewWarmPool()
	var resends int
	actions := NewTurnUsageActions(
		func(sid string, p *Process) bool {
			tasks, _ := p.ToldTasks()
			if owner.Session(sid) != p || p.Working() || len(tasks) > 0 {
				return false
			}
			owner.Take(sid)
			return true
		},
		func(sid string, p *Process) bool {
			if owner.Session(sid) != p || p.Turning() {
				return false
			}
			owner.Take(sid)
			return true
		},
		func(context.Context, *Process, string, *Again) error { resends++; return nil },
	)

	for _, tasks := range [][]string{nil, {"tail -f deploy.log"}} {
		if err := os.WriteFile(path, []byte(usageTestLine(t, "a1", 1_176_124, false, "done")), 0o600); err != nil {
			t.Fatal(err)
		}
		proxy := &stubWarmProxy{}
		warm.Put(id, proxy, "gw", modelswitch.Execution{}, "fp")
		p := newEndedUsageProc(id, tasks, false)
		owner.Register(id, "", p)
		CheckTurnUsage(p, path, nil, &retries, warm, actions, nil)
		if b, _ := os.ReadFile(path); bytes.Contains(b, []byte("1176124")) {
			t.Errorf("tasks %v: not repaired", tasks)
		}
		wantForget := int32(1)
		if tasks != nil {
			wantForget = 0
		}
		if running := owner.Has(id); running != (tasks != nil) || resends != 0 || proxy.forgets.Load() != wantForget {
			t.Errorf("tasks %v: running=%v resends=%d forgets=%d wantForget=%d", tasks, running, resends, proxy.forgets.Load(), wantForget)
		}
	}

	// Busy process: transcript repaired, process left running, no resend.
	if err := os.WriteFile(path, []byte(gatewayUsageTranscript(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	busy := newEndedUsageProc(id, nil, true)
	owner.Register(id, "", busy)
	CheckTurnUsage(busy, path, NewRecoveries().SendsAgain(id), &retries, warm, actions, nil)
	if !owner.Has(id) || resends != 0 {
		t.Fatalf("busy process stopped or resent: has=%v resends=%d", owner.Has(id), resends)
	}
	if b, _ := os.ReadFile(path); bytes.Count(b, []byte("1706464")) != 2 {
		t.Error("sidechain entry or main repair wrong")
	}
}

func TestCheckTurnUsageGivesWayAndWaitsForInFlightMessage(t *testing.T) {
	const id = "11111111-2222-3333-4444-000000000005"
	path := filepath.Join(t.TempDir(), id+".jsonl")
	if err := os.WriteFile(path, []byte(gatewayUsageTranscript(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	var owner Owner
	var writeMu sync.Mutex
	var retries UsageRetries
	recoveries := NewRecoveries()
	again := recoveries.SendsAgain(id)
	p := newEndedUsageProc(id, nil, false)
	owner.Register(id, "", p)

	entered := make(chan struct{})
	release := make(chan struct{})
	var resends int
	actions := NewTurnUsageActions(
		func(string, *Process) bool { return false },
		func(sid string, proc *Process) bool {
			close(entered)
			writeMu.Lock()
			defer writeMu.Unlock()
			if owner.Session(sid) != proc || proc.Turning() {
				return false
			}
			owner.Take(sid)
			return true
		},
		func(context.Context, *Process, string, *Again) error {
			if !recoveries.Due(again) {
				return fmt.Errorf("superseded")
			}
			resends++
			return nil
		},
	)

	// Hold the write lock while a newer message supersedes the process.
	writeMu.Lock()
	done := make(chan struct{})
	go func() { defer close(done); CheckTurnUsage(p, path, again, &retries, nil, actions, nil) }()
	<-entered
	if p.Stopped() {
		t.Fatal("process stopped while write lock was held")
	}
	recoveries.Cancel(id, nil)
	owner.Take(id)
	close(release)
	writeMu.Unlock()
	<-done
	if resends != 0 || p.Stopped() {
		t.Fatalf("superseded retry proceeded: resends=%d stopped=%v", resends, p.Stopped())
	}

	// Stale process cannot overwrite the current process's retry token.
	current := newEndedUsageProc(id, nil, false)
	owner.Register(id, "", current)
	want := recoveries.SendsAgain(id)
	if !recoveries.Due(want) || owner.Session(id) != current {
		t.Fatal("current retry token disturbed")
	}
}
