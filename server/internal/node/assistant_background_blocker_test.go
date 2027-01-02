//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/node/runtimeextras"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/warmtest"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

type busyRefusalPayload struct {
	Delivered            string                         `json:"delivered"`
	Reason               assistantwire.BusyReason       `json:"reason"`
	BackgroundTasks      []proto.BlockingBackgroundTask `json:"background_tasks"`
	BackgroundTasksCount int                            `json:"background_tasks_count"`
}

func decodeBusyRefusal(t *testing.T, err error) (*rpc.Error, busyRefusalPayload) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want *rpc.Error", err)
	}
	if re.Code != assistantwire.CodeConversationBusy {
		t.Fatalf("code = %q, want %q", re.Code, assistantwire.CodeConversationBusy)
	}
	var payload busyRefusalPayload
	if err := json.Unmarshal(re.Data, &payload); err != nil {
		t.Fatalf("unmarshal refusal data %s: %v", re.Data, err)
	}
	if payload.Delivered != sessionexec.DeliveredNone {
		t.Fatalf("delivered = %q, want %q", payload.Delivered, sessionexec.DeliveredNone)
	}
	return re, payload
}

func TestBusyRefusalDistinguishesBackgroundTasksTurnAndCompacting(t *testing.T) {
	started := time.Now().UTC().Add(-15 * time.Minute).Truncate(time.Second)
	longDesc := strings.Repeat("build-step-", 12) + "tail"

	t.Run("background_tasks_only", func(t *testing.T) {
		p := testProc(agentexec.ProcessStart{})
		running, _ := json.Marshal([]map[string]any{
			{"task_id": "t1", "task_type": "shell", "description": longDesc, "started_at": started},
			{"task_id": "t2", "task_type": "monitor", "description": "tail server logs", "started_at": started.Add(5 * time.Minute)},
		})
		if _, _, err := assistantNode(t).recordBackgroundTasksChanged(p, running); err != nil {
			t.Fatal(err)
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			ctx := i18n.With(context.Background(), lang)
			re, payload := decodeBusyRefusal(t, nodeassistant.BusyRefusal(ctx, p, "rpc-errors.assistant_categories_busy", "rpc-errors.assistant_categories_background_tasks"))
			if payload.Reason != assistantwire.BusyReasonBackgroundTasks {
				t.Fatalf("lang=%s reason=%q, want %q", lang, payload.Reason, assistantwire.BusyReasonBackgroundTasks)
			}
			if payload.BackgroundTasksCount != 2 || len(payload.BackgroundTasks) != 2 {
				t.Fatalf("lang=%s tasks=%+v count=%d, want 2", lang, payload.BackgroundTasks, payload.BackgroundTasksCount)
			}
			if utf8.RuneCountInString(payload.BackgroundTasks[0].Description) > subagentlife.BlockingDescRunes {
				t.Fatalf("description not truncated: len=%d %q", utf8.RuneCountInString(payload.BackgroundTasks[0].Description), payload.BackgroundTasks[0].Description)
			}
			if !strings.HasSuffix(payload.BackgroundTasks[0].Description, "…") {
				t.Fatalf("truncated description missing ellipsis: %q", payload.BackgroundTasks[0].Description)
			}
			if !payload.BackgroundTasks[0].StartedAt.Equal(started) {
				t.Fatalf("started_at = %v, want %v", payload.BackgroundTasks[0].StartedAt, started)
			}
			if !strings.Contains(re.Message, "tail server logs") || !strings.Contains(re.Message, "2") {
				t.Fatalf("lang=%s message %q should name task count and descriptions", lang, re.Message)
			}
		}
	})

	t.Run("turn_running_overrides_background_tasks", func(t *testing.T) {
		p := testProcAt(agentexec.ProcessStart{}, agentexec.ProcessRun{Busy: true, Tasks: []string{"tail server logs"}}, modelExecution{})
		re, payload := decodeBusyRefusal(t, nodeassistant.BusyRefusal(i18n.With(context.Background(), i18n.En), p, "rpc-errors.assistant_categories_busy", "rpc-errors.assistant_categories_background_tasks"))
		if payload.Reason != assistantwire.BusyReasonTurn {
			t.Fatalf("reason = %q, want %q", payload.Reason, assistantwire.BusyReasonTurn)
		}
		if len(payload.BackgroundTasks) != 0 || payload.BackgroundTasksCount != 0 {
			t.Fatalf("turn-running refusal should not report background_tasks: %+v", payload)
		}
		if want := i18n.T(i18n.En, "rpc-errors.assistant_categories_busy"); re.Message != want {
			t.Fatalf("message = %q, want %q", re.Message, want)
		}
	})

	t.Run("compacting_only", func(t *testing.T) {
		p := testProcAt(agentexec.ProcessStart{}, agentexec.ProcessRun{Tasks: []string{"tail server logs"}}, modelExecution{}, func(p *nodeassistant.Process) { p.CompactionAsked("", time.Now()) })
		_, payload := decodeBusyRefusal(t, nodeassistant.BusyRefusal(i18n.With(context.Background(), i18n.En), p, "rpc-errors.assistant_categories_busy", "rpc-errors.assistant_categories_background_tasks"))
		if payload.Reason != assistantwire.BusyReasonCompacting {
			t.Fatalf("reason = %q, want %q", payload.Reason, assistantwire.BusyReasonCompacting)
		}
		if len(payload.BackgroundTasks) != 0 {
			t.Fatalf("compacting refusal should not report background_tasks: %+v", payload)
		}
	})
}

func TestCategoriesStaleBackgroundTaskRefusalLiveVisibilityAndStopAndSend(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	f := cliTest(t)
	ctx := i18n.With(context.Background(), i18n.En)
	cwd := prepareCategoriesDir(t, f.n, ".persona/assistant", []string{})

	id, err := f.n.admitAssistant(ctx, assistantMessage{cwd: cwd, launcher: "claude", text: "turn 1"}, cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	p1 := f.proc(id)
	if p1 == nil {
		t.Fatal("expected live resident process")
	}

	started := time.Now().UTC().Add(-12 * time.Minute).Truncate(time.Second)
	rawTasks, err := json.Marshal([]map[string]any{
		{"task_id": "bg-1", "task_type": "shell", "description": "long-running integration suite", "started_at": started.Format(time.RFC3339Nano)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.n.recordBackgroundTasksChanged(p1, rawTasks); err != nil {
		t.Fatal(err)
	}

	// The session snapshot published by the node must include the live background task so the
	// conversation never looks plainly idle to hub/clients while the task runs.
	var sawBG bool
	for _, s := range f.n.AssistantSessionsIn(nil) {
		if s.SessionID == id {
			if len(s.Background) == 1 && s.Background[0].Description == "long-running integration suite" && s.Background[0].StartedAt.Equal(started) {
				sawBG = true
			}
		}
	}
	if !sawBG {
		t.Fatalf("assistantSessions() did not include live background task: %+v", f.n.AssistantSessionsIn(nil))
	}

	// Promote PERSONA_CATEGORIES: send must be refused with reason="background_tasks" and keep p1 alive (#13246).
	sensitive := []string{"finance"}
	f.n.setSessionCategories(id, &sensitive, false)
	_, err = f.n.admitAssistant(ctx, assistantMessage{id: id, cwd: cwd, launcher: "claude", text: "blocked message"}, cliExec())
	re, payload := decodeBusyRefusal(t, err)
	if payload.Reason != assistantwire.BusyReasonBackgroundTasks || payload.BackgroundTasksCount != 1 || len(payload.BackgroundTasks) != 1 {
		t.Fatalf("unexpected refusal payload: %+v", payload)
	}
	if payload.BackgroundTasks[0].Description != "long-running integration suite" || !payload.BackgroundTasks[0].StartedAt.Equal(started) {
		t.Fatalf("unexpected task detail: %+v", payload.BackgroundTasks[0])
	}
	if !strings.Contains(re.Message, "long-running integration suite") {
		t.Fatalf("refusal message %q missing task description", re.Message)
	}
	if f.proc(id) != p1 {
		t.Fatal("refusal must leave live background process running (#13246)")
	}

	// Explicit owner action: stop background tasks and send with stopped-tasks notice.
	stopped, err := f.n.assistantStopBackgroundTasks(ctx, id)
	if err != nil {
		t.Fatalf("assistantStopBackgroundTasks: %v", err)
	}
	if len(stopped) != 1 || stopped[0] != "long-running integration suite" {
		t.Fatalf("stopped = %v, want [long-running integration suite]", stopped)
	}
	if f.proc(id) != nil {
		t.Fatal("expected old process detached after stopping background tasks")
	}

	sendCtx := nodeassistant.WithStoppedBackgroundTasks(ctx, stopped)
	if _, err := f.n.admitAssistant(sendCtx, assistantMessage{id: id, cwd: cwd, launcher: "claude", text: "proceed after stop"}, cliExec()); err != nil {
		t.Fatalf("admitAssistant after stop: %v", err)
	}
	f.idle(t, id)
	p2 := f.proc(id)
	if p2 == nil || p2 == p1 {
		t.Fatalf("expected fresh process with updated categories; p1=%p p2=%v", p1, p2)
	}
	if val, ok := envCategories(nowOf(p2).Cmd.Env); !ok || val != "finance" {
		t.Fatalf("recycled process categories = (%v, %q), want (true, finance)", ok, val)
	}
	stdin := f.file("stdin.jsonl")
	if !strings.Contains(stdin, "The owner chose to stop background tasks before sending the message below") ||
		!strings.Contains(stdin, "long-running integration suite") ||
		!strings.Contains(stdin, "proceed after stop") {
		t.Fatalf("stdin missing stopped-tasks notice or user message: %s", stdin)
	}
}

func TestStopBackgroundTasksRefusesActiveTurnAndCompaction(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	f := cliTest(t)
	ctx := i18n.With(context.Background(), i18n.En)
	cwd := prepareCategoriesDir(t, f.n, ".persona/assistant", []string{})

	id, err := f.n.admitAssistant(ctx, assistantMessage{cwd: cwd, launcher: "claude", text: "turn 1"}, cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	p := f.proc(id)

	feedAssistant(f.n, p, tasksLine("bg task"))
	p.HoldTurn()
	if _, err := f.n.assistantStopBackgroundTasks(ctx, id); err == nil {
		t.Fatal("expected stop to refuse while foreground turn is active")
	} else {
		_, payload := decodeBusyRefusal(t, err)
		if payload.Reason != assistantwire.BusyReasonTurn {
			t.Fatalf("reason = %q, want %q", payload.Reason, assistantwire.BusyReasonTurn)
		}
	}
	if f.proc(id) != p {
		t.Fatal("active turn process must stay untouched")
	}

	p.ReleaseTurn()
	p.CompactionAsked("", time.Now())
	if _, err := f.n.assistantStopBackgroundTasks(ctx, id); err == nil {
		t.Fatal("expected stop to refuse while compaction is active")
	} else {
		_, payload := decodeBusyRefusal(t, err)
		if payload.Reason != assistantwire.BusyReasonCompacting {
			t.Fatalf("reason = %q, want %q", payload.Reason, assistantwire.BusyReasonCompacting)
		}
	}
	if f.proc(id) != p {
		t.Fatal("compacting process must stay untouched")
	}
}

func TestSupervisionPolicyOrRoleChangeDeliversAndRecyclesWhileSupervisionDeliveryWaits(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	f := cliTest(t)
	ctx := i18n.With(context.Background(), i18n.En)
	cwd := prepareCategoriesDir(t, f.n, ".persona/assistant", []string{})

	policyV1 := "Supervision policy v1"
	policyV2 := "Supervision policy v2 (hub upgrade prose revision)"
	sidePolicy := "Side supervisor policy"
	roleMain := assistantwire.SupervisionRoleMain
	roleSide := assistantwire.SupervisionRoleSide

	execV1 := cliExec().withSupervision(&policyV1).withSupervisionRole(&roleMain)
	id, err := f.n.admitAssistant(ctx, assistantMessage{cwd: cwd, launcher: "claude", text: "initial"}, execV1)
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	p1 := f.proc(id)

	feedAssistant(f.n, p1, tasksLine("watch deployment"))
	// Compaction lets the new policy reach the role check despite the frozen opening.
	f.n.processes.ContextCompacted(f.n.recoveryRecords(), newUUID, id)

	// The new role's own delivery (main -> side) still waits for it.
	execSide := cliExec().withSupervision(&sidePolicy).withSupervisionRole(&roleSide)
	_, err = f.n.admitAssistant(sessionassistant.WithSupervision(ctx), assistantMessage{id: id, cwd: cwd, launcher: "claude", text: "supervision"}, execSide)
	if _, payload := decodeBusyRefusal(t, err); payload.Reason != assistantwire.BusyReasonBackgroundTasks || f.proc(id) != p1 {
		t.Fatalf("supervision delivery reason = %q, want %q", payload.Reason, assistantwire.BusyReasonBackgroundTasks)
	}

	// An ordinary message after the role changed, or after its prose did, goes into p1, which is let go once settled.
	execV2 := cliExec().withSupervision(&policyV2).withSupervisionRole(&roleMain)
	for _, exec := range []modelExecution{execSide, execV2} {
		if _, err := f.n.admitAssistant(ctx, assistantMessage{id: id, cwd: cwd, launcher: "claude", text: "ordinary message"}, exec); err != nil {
			t.Fatalf("message to role %q refused while a background task runs: %v", exec.SupervisionRole, err)
		}
		f.idle(t, id)
	}
	if f.proc(id) != p1 {
		t.Fatal("the message must go into the existing process without killing its background task")
	}
	retireArmed := p1.Retiring()
	if !retireArmed || !p1.Retiring() {
		t.Fatalf("expected p1.retire armed for settle recycle (retire=%v retiring=%v)", retireArmed, p1.Retiring())
	}

	// Once background tasks clear and p1 settles, roundSettled retires p1 so the next send runs on v2.
	if _, _, err := f.n.recordBackgroundTasksChanged(p1, json.RawMessage(`[]`)); err != nil {
		t.Fatal(err)
	}
	f.n.settleSoon(p1)
	cliWait(t, "retiring process recycled once background task ends", func() bool {
		return f.proc(id) == nil
	})

	if _, err := f.n.admitAssistant(ctx, assistantMessage{id: id, cwd: cwd, launcher: "claude", text: "after recycle"}, execV2); err != nil {
		t.Fatalf("post-recycle send: %v", err)
	}
	f.idle(t, id)
	p2 := f.proc(id)
	if p2 == nil || p2 == p1 || nowOf(p2).Model.SupervisionInstructions != policyV2 || nowOf(p2).Model.SupervisionRole != roleMain {
		t.Fatalf("expected fresh process on policy v2 / main; p2=%v model=%+v", p2, nowOf(p2).Model)
	}
}

// An Antigravity message that cannot join the request its background work holds open (#32474): the node words the
// runtime's refusal with the row's background tasks as for Claude, sends the owner's Stop background tasks and send as
// a stop-flagged Send now, and never stops a running turn that way.
func TestAgyBackgroundRefusalAndStop(t *testing.T) {
	const convRow = "agy-" + agyTestID
	n, _ := runtimeNode(t)
	host := dialAgyCompanionForStoppedTest(t, n, convRow, time.Now())
	list := func(status string) {
		bg := []map[string]any{{"id": "task-1", "kind": "shell", "command": "make check", "started_at": time.Now().UTC().Format(time.RFC3339)}}
		if err := host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": convRow, "cwd": n.home, "status": status, "background": bg}}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "row "+status, func() bool {
			row, _, ok := n.runtimes.RowOf(convRow)
			return ok && row.Status == status && len(row.Background) == 1
		})
	}
	list(proto.StatusDone)
	setRuntimeAnswer(host, func(string, json.RawMessage) (any, error) {
		return nil, &rpc.Error{Code: "busy", Message: "Antigravity session is busy", Data: json.RawMessage(`{"delivered":"none","reason":"background_tasks","retryable":true}`)}
	})
	_, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": convRow})
	if re, p := decodeBusyRefusal(t, err); p.Reason != assistantwire.BusyReasonBackgroundTasks || p.BackgroundTasksCount != 1 || p.BackgroundTasks[0].Description != "make check" || !strings.Contains(re.Message, "make check") {
		t.Fatalf("refusal %q %+v, want the background task named", re.Message, p)
	}
	setRuntimeAnswer(host, nil)
	if stopped, err := n.assistantStopBackgroundTasks(context.Background(), convRow); err != nil || len(stopped) != 1 || stopped[0] != "make check" {
		t.Fatalf("stop = %q, %v", stopped, err)
	}
	if sends := host.got("session.queue.send_now"); len(sends) != 2 || strings.Contains(string(sends[0]), `"stop_background":true`) || !strings.Contains(string(sends[1]), `"stop_background":true`) {
		t.Fatalf("send_now calls = %s", sends)
	}
	list(proto.StatusWorking)
	_, err = n.assistantStopBackgroundTasks(context.Background(), convRow)
	if _, p := decodeBusyRefusal(t, err); p.Reason != assistantwire.BusyReasonTurn || len(host.got("session.queue.send_now")) != 2 {
		t.Fatalf("stop during a turn = %+v", p)
	}
}

func waitForTaskGoroutine(t *testing.T, status, frame string) {
	t.Helper()
	waitClosely(t, 5*time.Second, frame, func() bool { return goroutineAt(status, frame) })
}

func TestOfflineCodexAssistantRestartDiscoveryAndRecovery(t *testing.T) {
	const id = "019a0000-2000-7000-8000-333333333302"
	for _, first := range []string{"list", "recover"} {
		t.Run(first, func(t *testing.T) {
			n := remoteAssistantTestNode(t)
			cwd := filepath.Join(n.dir, "tracks", "research")
			path := writeOfflineAssistantHeader(t, n.home, id, cwd, nil)
			st := recordtest.Row{Launcher: "codex", Tasks: []string{"watch CI"}, AppMode: "plan",
				SegmentOperation: "segment-receipt", SegmentInputs: []string{"client-input"}, OriginKnown: true}
			saved, err := json.Marshal(map[string]recordtest.Row{id: st})
			if err != nil {
				t.Fatal(err)
			}
			var loaded map[string]recordtest.Row
			if err := json.Unmarshal(saved, &loaded); err != nil {
				t.Fatal(err)
			}
			recordtest.Load(n.state, loaded)
			if first == "list" {
				count := 0
				for _, row := range n.listing().List(context.Background(), false) {
					if row.SessionID == id {
						count++
						if row.Cwd != cwd || row.Status != proto.StatusOffline {
							t.Fatalf("offline row = %+v", row)
						}
					}
				}
				if count != 1 {
					t.Fatalf("assistant rows = %d, want 1", count)
				}
			} else {
				old := time.Now().Add(-2 * sessionexec.OfflineWindow)
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
			}
			told := 0
			n.recoverAssistantTasks(func(gotID, text string) error {
				told++
				if row, _ := recordtest.Get(n.state, gotID); gotID != id || row.Cwd != cwd || !strings.Contains(text, "watch CI") {
					t.Fatalf("lost task routed to %s with state %+v and text %q", gotID, row, text)
				}
				return errors.New("keep the task receipt for retry")
			})
			got, _ := recordtest.Get(n.state, id)
			if told != 1 || got.Cwd != cwd || !slices.Equal(got.Tasks, st.Tasks) || got.AppMode != st.AppMode ||
				got.SegmentOperation != st.SegmentOperation || !slices.Equal(got.SegmentInputs, st.SegmentInputs) {
				t.Fatalf("lost-task attempts = %d, state = %+v", told, got)
			}
		})
	}
}

func TestRecoverAssistantTasksAfterConfigReady(t *testing.T) {
	const id = "019a0000-2000-7000-8000-333333333313"
	n := remoteTestNode(t)
	n.sessionConfigReady, n.assistantConfigReady = make(chan struct{}), make(chan struct{})
	n.sessionListingPending.Store(true)
	cwd := identity.HealthDir(n.home)
	writeOfflineAssistantHeader(t, n.home, id, cwd, nil)
	recordtest.Put(n.state, id, recordtest.Row{Launcher: "codex", Tasks: []string{"watch CI"}})
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "manager_id": "assistant"}); err != nil {
		t.Fatal(err)
	}
	told := 0
	ctx, cancel := context.WithTimeout(t.Context(), configWait/2)
	defer cancel()
	n.recoverAssistantTasksAfterConfig(ctx, func(gotID, text string) error {
		told++
		if gotID != id || !strings.Contains(text, "watch CI") {
			t.Errorf("sent to %s with %q", gotID, text)
		}
		return nil
	})
	if st, _ := recordtest.Get(n.state, id); told != 1 || st.Cwd != cwd || len(st.Tasks) != 0 {
		t.Fatalf("told %d times, state = %+v", told, st)
	}
}

func TestRecoverAssistantTasksAfterConfigTimeoutThenLate(t *testing.T) {
	const deferred = "019a0000-2000-7000-8000-333333333314"
	const early = "019a0000-2000-7000-8000-333333333315"
	n := remoteTestNode(t)
	n.sessionConfigReady, n.assistantConfigReady = make(chan struct{}), make(chan struct{})
	n.sessionListingPending.Store(true)
	cwd := identity.HealthDir(n.home)
	writeOfflineAssistantHeader(t, n.home, deferred, cwd, nil)
	recordtest.Put(n.state, deferred, recordtest.Row{Launcher: "codex", Tasks: []string{"watch CI"}})
	recordtest.Put(n.state, early, recordtest.Row{Launcher: "claude", Cwd: identity.AssistantDir(n.home), Tasks: []string{"early task"}})
	attempted := make(chan string, 4)
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		defer close(done)
		n.recoverAssistantTasksAfterConfig(ctx, func(id, _ string) error {
			attempted <- id
			if id == early {
				return errors.New("delivery unconfirmed")
			}
			return nil
		})
	}()
	select {
	case id := <-attempted:
		if id != early {
			t.Fatalf("before full configuration attempted %s, want %s", id, early)
		}
	case <-time.After(configWait + 5*time.Second):
		t.Fatal("the timeout did not trigger a recovery scan")
	}
	n.publisher().Configured()
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "manager_id": "assistant"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("late configuration did not finish recovery")
	}
	close(attempted)
	var ids []string
	for id := range attempted {
		ids = append(ids, id)
	}
	if !slices.Equal(ids, []string{deferred}) {
		t.Fatalf("late attempts = %v, want only %s", ids, deferred)
	}
	if st, _ := recordtest.Get(n.state, deferred); st.Cwd != cwd || len(st.Tasks) != 0 {
		t.Fatalf("deferred state = %+v", st)
	}
	if st, _ := recordtest.Get(n.state, early); len(st.Tasks) != 1 {
		t.Fatalf("attempt with unconfirmed delivery was lost: %+v", st)
	}
}

func TestRecoverAssistantTasksAfterConfigCanceled(t *testing.T) {
	n := assistantNode(t)
	n.assistantConfigReady = make(chan struct{})
	recordtest.Put(n.state, testThread, recordtest.Row{Cwd: "/home/u/.persona/assistant", Tasks: []string{"would be sent"}})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.recoverAssistantTasksAfterConfig(ctx, func(id, _ string) error {
			t.Errorf("canceled recovery attempted %s", id)
			return nil
		})
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(configWait / 2):
		t.Fatal("recovery kept waiting for configuration after cancellation")
	}
}

func TestAssistantTaskStateKeepsCodexVisibleAfterRestart(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	n := assistantNode(t)
	next := remoteTestNode(t)
	cwd := identity.AssistantDir(next.home)
	start := time.Now().UTC().Truncate(time.Second)
	legacy := recordtest.Row{Cwd: cwd, Launcher: "codex", StartedAt: start}
	hub := map[string]recordtest.Row{id: legacy}
	tasksHub(t, n, hub)

	recordtest.Put(n.state, id, recordtest.Row{Pane: "pane-1"})
	recordtest.Load(n.state, map[string]recordtest.Row{id: legacy})
	recordtest.Put(n.state, id, recordtest.Row{})
	tasks := []string{"watch a build"}
	recordtest.Edit(n.state, id, func(st *recordtest.Row) bool { st.Tasks = tasks; return true })
	saved, err := json.Marshal(hub)
	if err != nil {
		t.Fatal(err)
	}
	var loaded map[string]recordtest.Row
	if err := json.Unmarshal(saved, &loaded); err != nil {
		t.Fatal(err)
	}
	recordtest.Load(next.state, loaded)
	row := loaded[id]
	if row.Cwd != cwd || row.Launcher != "codex" || !row.StartedAt.Equal(start) ||
		row.Pane != "" || !slices.Equal(row.Tasks, tasks) {
		t.Fatalf("reloaded assistant state: %+v", row)
	}

	dir := filepath.Join(next.codexHome(), "sessions", "2026", "11", "09")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(dir, "rollout-2026-11-09T01-00-00-"+id+".jsonl")
	if err := os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"originator":"codex_sdk_ts"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := (codexCLI{plainCLI{next}}).CodexAssistantsAtRestIn(nil, nil)
	if len(rows) != 1 || rows[0].SessionID != id || rows[0].Cwd != cwd || rows[0].Status != proto.StatusOffline ||
		!next.isAssistantSession(id) {
		t.Fatalf("restarted node did not recognize the resting assistant: %+v", rows)
	}
}

// After a restart, a conversation whose tasks died gets told once; herdr sessions and running ones are left alone.
func TestRecoverAssistantTasksAfterRestart(t *testing.T) {
	n := assistantNode(t)
	const lost, alive, herdrOne = "11111111-2222-3333-4444-000000000001", "11111111-2222-3333-4444-000000000002", "11111111-2222-3333-4444-000000000003"
	cwd := identity.AssistantDir(n.home)
	recordtest.Put(n.state, lost, recordtest.Row{Cwd: cwd, Tasks: []string{"tail the deploy log", "Sleep 23 minutes"}})
	recordtest.Put(n.state, alive, recordtest.Row{Cwd: cwd, Tasks: []string{"still mine"}})
	recordtest.Put(n.state, herdrOne, recordtest.Row{Cwd: filepath.Join(n.home, "src"), Tasks: []string{"not an assistant"}})
	n.processes.Register(alive, "", testProc(agentexec.ProcessStart{ID: alive}))
	sent := map[string]string{}
	n.recoverAssistantTasks(func(id, text string) error { sent[id] = text; return nil })
	if len(sent) != 1 || !strings.Contains(sent[lost], "tail the deploy log") || !strings.Contains(sent[lost], "Sleep 23 minutes") {
		t.Fatalf("sent %v", sent)
	}
	if st, _ := recordtest.Get(n.state, lost); len(st.Tasks) != 0 {
		t.Fatal("the lost tasks should be forgotten once told")
	}
	n.recoverAssistantTasks(func(id, text string) error { t.Fatalf("told %s twice", id); return nil })
}

func TestAdoptedTasksPersistAfterStateReload(t *testing.T) {
	t.Cleanup(hooks.OverrideReplayRetryAfterForTest(time.Millisecond))
	for _, name := range []string{"observed list replaces hub ledger", "failed list preserves hub ledger", "Claude list replaces hub ledger", "silent Claude preserves hub ledger"} {
		t.Run(name, func(t *testing.T) {
			old, next := codexTestNode(t), codexTestNode(t)
			residentOf(old, next)
			next.backgroundWatch.SetProcessProbe(func() map[int]subagentlife.ProcessRow { return map[int]subagentlife.ProcessRow{} }) // the session list's real ps can outlast the waits below
			p, conn, _, oldHub := installCodexTaskFixture(t, old, func(v *procNow) { v.Tasks, v.TasksObserved = nil, false })
			codex := p
			claude, observe := strings.Contains(name, "Claude"), strings.Contains(name, "replaces")
			if claude {
				p = testProc(agentexec.ProcessStart{ID: agentexec.SessionID(p.ID()), Agent: "claude"})
				old.processes.Register(p.ID(), "", p)
			}
			old.seat().HandOverConnection(old.execution())
			adopted := next.seat().TakeOver()
			if len(adopted) != 1 || adopted[0] != p {
				t.Fatalf("adopted %v, want original process", adopted)
			}
			requests := captureCodexTaskRequests(codex)
			fh := withFakeHub(t, next)
			fh.state = "temporarily unavailable" // no session map: state.load fails until the test puts one here
			next.startState(t.Context(), adopted)
			want := map[bool][]string{true: {"后台命令：current after adoption"}, false: oldHub[p.ID()].Tasks}[observe]
			awaitCodexTaskSync(t, next.stateMissed)
			if claude && observe {
				next.readAssistant(p, strings.NewReader(`{"type":"system","subtype":"background_tasks_changed","tasks":[{"description":"`+want[0]+`"}]}`+"\n"))
			} else if !claude {
				list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
				done := taskReader(p)
				reply := agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"current after adoption"}]}`))}
				if !observe {
					reply = agentexec.CodexMessage{ID: list.ID, Error: &nodeproto.CodexError{Code: -32000, Message: "inventory unavailable"}}
				}
				conn.Receive(reply)
				awaitCodexTaskSync(t, done)
			}
			if _, exists := recordtest.Get(next.state, p.ID()); exists {
				t.Fatal("fixture loaded a session before the retry")
			}
			fh.mu.Lock()
			fh.state = oldHub
			fh.mu.Unlock()
			awaitCodexTaskSync(t, next.stateReady)
			if st, exists := recordtest.Get(next.state, p.ID()); !exists || !slices.Equal(st.Tasks, want) {
				t.Fatalf("reloaded session tasks: %v, want %v", st.Tasks, want)
			}
			if observe {
				waitFor(t, "the adopted inventory to reach the hub", func() bool {
					fh.mu.Lock()
					defer fh.mu.Unlock()
					return slices.ContainsFunc(fh.byEvent["state.put"], func(put string) bool { return strings.Contains(put, want[0]) })
				})
			}
		})
	}
}

func TestCodexSegmentRetireWaitsForPhaseOneInventory(t *testing.T) {
	for _, test := range []struct {
		name, data string
		retired    bool
	}{
		{name: "nonempty", data: `{"data":[{"command":"still running"}]}`},
		{name: "unknown", data: `{"data":null}`},
		{name: "explicitly empty", data: `{"data":[]}`, retired: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			n := codexTestNode(t)
			p, conn, _, hub := installCodexTaskFixtureOn(t, n, agentexec.CodexLink{Thread: testThread, Turn: "missed"}, func(v *procNow) { v.Busy, v.Tasks, v.Born = true, nil, time.Now().Add(-5*time.Minute) }) // quiet since
			requests := captureCodexTaskRequests(p)
			n.reconcileQuietCodexTurn(p, agentexec.QuietTurn{ID: "missed", Out: p.LastOut()})
			list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			waiting := &taskInventoryWaitContext{Context: ctx, entered: make(chan struct{})}
			result := make(chan error, 1)
			go func() {
				_, err := n.segmentOps().Retire(waiting, n.state, p.ID(), 4, 0)
				result <- err
			}()
			select {
			case <-waiting.entered:
			case err := <-result:
				t.Fatalf("retire returned before joining Phase 1 inventory: %v", err)
			case <-ctx.Done():
				t.Fatal("retire did not join Phase 1 inventory")
			}
			conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(test.data))})
			if err := <-result; test.retired && err != nil || !test.retired && runtimeextras.RPCCode(err) != "busy" {
				t.Fatalf("retire with %s inventory: %v", test.name, err)
			}
			st, ok := recordtest.Get(n.state, p.ID())
			if !ok || st.SegmentRetired != test.retired || hub[p.ID()].SegmentRetired != test.retired || codexTaskProcess(n, p.ID()) != p {
				t.Fatalf("retire with %s inventory: state=%+v", test.name, st)
			}
			select {
			case extra := <-requests:
				t.Fatalf("retire sent an extra inventory request: %s", extra.Method)
			default:
			}
		})
	}
	t.Run("new turn arrived before busy was set", func(t *testing.T) {
		n := codexTestNode(t)
		p, _, _, hub := installCodexTaskFixtureOn(t, n, agentexec.CodexLink{Thread: testThread, Turn: "new-turn"}, func(v *procNow) { v.Busy, v.Tasks, v.TasksObserved = false, nil, true })
		if _, err := n.segmentOps().Retire(t.Context(), n.state, p.ID(), 4, 0); runtimeextras.RPCCode(err) != "busy" {
			t.Fatalf("retire allowed the new turn: %v", err)
		}
		st, exists := recordtest.Get(n.state, p.ID())
		saved, persisted := hub[p.ID()]
		if !exists || !persisted || st.SegmentRetired || saved.SegmentRetired {
			t.Fatal("retire changed the node or hub ledger during the new turn")
		}
	})
}

func TestCodexRecoveryRechecksInventoryAtDetach(t *testing.T) {
	for _, change := range []string{"new task", "new empty revision", "unobserved", "sync in flight", "replacement"} {
		t.Run(change, func(t *testing.T) {
			n := codexTestNode(t)
			hub := withFakeHub(t, n)
			p, conn, _, ledger := installCodexTaskFixture(t, n, func(s *procNow) { s.Launcher = "codex" })
			recordtest.Edit(n.state, p.ID(), func(st *recordtest.Row) bool { st.Launcher = "codex"; return true })
			p.HoldTurn()
			requests := captureCodexTaskRequests(p)
			preflight := make(chan struct{})
			var once sync.Once
			hub.mu.Lock()
			hub.onContext = func(context.Context) { once.Do(func() { close(preflight) }) }
			hub.mu.Unlock()
			recovery := n.retried(p)
			unlock := n.assistantExec().Life().Take(p.ID())
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(unlock) }
			defer release()
			ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				_, err := n.admitAssistant(nodeassistant.WithRecovery(ctx, recovery, true), assistantMessage{id: p.ID(), cwd: p.StartedWith().Cwd, launcher: "codex", text: "retry"}, modelExecution{SupervisionInstructions: "recovery policy"})
				result <- err
			}()
			list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
			select {
			case <-preflight:
			case err := <-result:
				t.Fatalf("retry did not reach restart preflight: %v", err)
			case <-ctx.Done():
				t.Fatal("retry did not reach restart preflight")
			}
			want := p
			var lateList agentexec.CodexMessage
			var syncDone <-chan struct{}
			switch change {
			case "new task", "new empty revision", "sync in flight":
				syncDone = requestTaskSync(conn.Process())
				lateList = nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
				if change != "sync in flight" {
					reply := json.RawMessage(`{"data":[]}`)
					if change == "new task" {
						reply = json.RawMessage(`{"data":[{"command":"new work"}]}`)
					}
					conn.Receive(agentexec.CodexMessage{ID: lateList.ID, Result: agentexec.CodexPayload(reply)})
					awaitCodexTaskSync(t, syncDone)
				}
			case "unobserved":
				p.InvalidateUpdateTasks()
			case "replacement":
				want = testProcAt(agentexec.ProcessStart{ID: agentexec.SessionID(p.ID()), Agent: "codex", Launcher: "codex", Cwd: p.StartedWith().Cwd}, agentexec.ProcessRun{TasksObserved: true}, modelExecution{})
				n.mu.Lock()
				n.processes.Register(p.ID(), "", want)
				n.mu.Unlock()
			}
			release()
			select {
			case err := <-result:
				if !errors.Is(err, errAssistantRecoveryTasks) {
					t.Fatalf("retry with changed %s: %v, want recovery task refusal", change, err)
				}
			case <-ctx.Done():
				t.Fatal("retry failed to finish after the inventory changed")
			}
			if codexTaskProcess(n, p.ID()) != want || p.Stopped() || want.Stopped() {
				t.Fatal("retry detached a process after its preflight evidence changed")
			}
			if change == "new task" && !slices.Equal(ledger[p.ID()].Tasks, []string{"后台命令：new work"}) {
				t.Fatalf("retry changed the fresh task ledger: %v", ledger[p.ID()].Tasks)
			}
			if change == "sync in flight" {
				conn.Receive(agentexec.CodexMessage{ID: lateList.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
				awaitCodexTaskSync(t, syncDone)
			}
		})
	}
}

type taskSelectionHookContext struct {
	context.Context
	onSelection func()
	once        sync.Once
}

func (c *taskSelectionHookContext) Value(key any) any {
	if key == (taskInputKey{}) {
		c.once.Do(c.onSelection)
		return true
	}
	return c.Context.Value(key)
}

func TestCodexOrdinarySendPreservesConcurrentTaskInventory(t *testing.T) {
	n := codexTestNode(t)
	n.machineID = "fixture"
	hub := withFakeHub(t, n)
	cwd := resolved(t, t.TempDir())
	p, _, _, ledger := installCodexTaskFixture(t, n, func(s *procNow) { s.Cwd, s.Launcher = cwd, "codex" })
	recordtest.Edit(n.state, p.ID(), func(st *recordtest.Row) bool {
		st.Cwd, st.Launcher = cwd, "codex"
		return true
	})
	writeFile(t, filepath.Join(cwd, "notes.txt"), "data")
	text := fmt.Sprintf(`<persona-context kind="file" path="notes.txt" machine="%s" cwd="%s" launcher="codex">Notes</persona-context>`, n.machineID, cwd)
	beforeLife := make(chan struct{})
	var observed sync.Once
	hub.mu.Lock()
	hub.onContext = func(context.Context) { observed.Do(func() { close(beforeLife) }) }
	hub.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	want := []string{"newly observed terminal"}
	selected := &taskSelectionHookContext{Context: ctx, onSelection: func() {
		commitTaskRead(p, 0, want, nil)
	}}
	unlock := n.assistantExec().Life().Take(p.ID())
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(unlock) }
	defer release()
	sent := make(chan error, 1)
	go func() {
		_, err := n.admitAssistant(selected, assistantMessage{id: p.ID(), cwd: cwd, launcher: "codex", text: text}, modelExecution{OriginKnown: true})
		sent <- err
	}()
	select {
	case <-beforeLife:
	case err := <-sent:
		t.Fatalf("send did not reach metadata persistence: %v", err)
	case <-ctx.Done():
		t.Fatal("send did not reach metadata persistence")
	}
	state, exists := recordtest.Get(n.state, p.ID())
	saved, persisted := ledger[p.ID()]
	cancel()
	release()
	<-sent
	if !exists || !persisted || !state.OriginKnown || !saved.OriginKnown ||
		!slices.Equal(state.Tasks, want) || !slices.Equal(saved.Tasks, want) {
		t.Fatalf("send metadata overwrote the task inventory: state=%v hub=%v, want %v", state.Tasks, saved.Tasks, want)
	}
}

func TestCodexCloseAndDisconnectHaveDifferentTaskRecovery(t *testing.T) {
	for _, name := range []string{"explicit close", "disconnect", "disconnect after clean ACK"} {
		t.Run(name, func(t *testing.T) {
			n := codexTestNode(t)
			p, conn, server, hub := installCodexTaskFixture(t, n)
			requests := captureCodexTaskRequests(p)
			done := requestTaskSync(conn.Process())
			list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			if name == "disconnect after clean ACK" {
				cleaned := make(chan error, 1)
				go func() { cleaned <- conn.CleanBackgroundTerminals(t.Context()) }()
				clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
				conn.Receive(agentexec.CodexMessage{ID: clean.ID, Result: agentexec.CodexPayload(json.RawMessage(`{}`))})
				if err := <-cleaned; err != nil {
					t.Fatal(err)
				}
			}
			explicit := name == "explicit close"
			if explicit {
				if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": p.ID()}); err != nil {
					t.Fatal(err)
				}
			} else {
				exitWatched(p)
				go func() {
					<-server.ended
					exits(p)
				}()
				n.seat().ReapConnection(n.execution(), restartRecords{}, keeperStopGrace, keeperKillWait)
			}
			conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"late task"}]}`))})
			awaitCodexTaskSync(t, done)
			want := []string{"watch CI"}
			if explicit {
				want = nil
			}
			revision := uint64(1)
			if name == "disconnect after clean ACK" {
				revision += 2
			}
			assertCodexTaskInventory(t, n, p, hub, want, false, revision)
			if !p.Stopped() {
				t.Fatal("process was not stopped")
			}
			next := assistantNode(t)
			next.home, next.dir = n.home, n.dir // the same computer: the same home and data directory
			recordtest.Load(next.state, hub)
			var woken []string
			next.recoverAssistantTasks(func(id, text string) error {
				if id != p.ID() || !strings.Contains(text, "watch CI") {
					t.Errorf("unexpected recovery wakeup for %s: %q", id, text)
				}
				woken = append(woken, id)
				return nil
			})
			if len(woken) != len(want) {
				t.Fatalf("reconnect woke %v, want %d wakeups", woken, len(want))
			}
		})
	}
}

// A tell that fails (its launcher not up yet after the restart, the deadline) keeps the record of the lost tasks on
// the hub, so the next connection tells the conversation; dropping it first left the conversation waiting forever
// for a notification that cannot come (#6306).
func TestRecoverAssistantTasksKeptWhenTheTellFails(t *testing.T) {
	const lost = "11111111-2222-3333-4444-000000000001"
	n := assistantNode(t)
	hub := map[string]recordtest.Row{lost: {Cwd: identity.AssistantDir(n.home), Tasks: []string{"watch CI until it finishes"}}}
	tasksHub(t, n, hub)
	recordtest.Load(n.state, hub)
	tries := 0
	n.recoverAssistantTasks(func(id, text string) error {
		tries++
		return errors.New("launcher not ready: context deadline exceeded")
	})
	if tries != 1 {
		t.Fatalf("tried to tell it %d times, want 1", tries)
	}
	if st, _ := recordtest.Get(n.state, lost); !slices.Equal(st.Tasks, []string{"watch CI until it finishes"}) {
		t.Fatalf("after a failed tell the node remembers %v", st.Tasks)
	}
	if got := hub[lost].Tasks; !slices.Equal(got, []string{"watch CI until it finishes"}) {
		t.Fatalf("after a failed tell the hub keeps %v", got)
	}

	next := assistantNode(t)            // the next connection loads what the hub kept
	next.home, next.dir = n.home, n.dir // the same computer: the same home and data directory
	tasksHub(t, next, hub)
	recordtest.Load(next.state, hub)
	told := map[string]int{}
	next.recoverAssistantTasks(func(id, text string) error {
		told[id]++
		if !strings.Contains(text, "watch CI until it finishes") {
			t.Errorf("told %q", text)
		}
		return nil
	})
	if told[lost] != 1 || len(told) != 1 {
		t.Fatalf("the next connection told %v, want the conversation once", told)
	}
	if len(hub[lost].Tasks) != 0 {
		t.Fatalf("told, the hub still keeps %v", hub[lost].Tasks)
	}
}

// A tell that goes clears the record once, on the hub too, and only the tasks it named: what the woken conversation
// re-armed while being told is its new list and stays.
func TestRecoverAssistantTasksClearedOnceTold(t *testing.T) {
	const lost, rearmed = "11111111-2222-3333-4444-000000000001", "11111111-2222-3333-4444-000000000002"
	n := assistantNode(t)
	cwd := identity.AssistantDir(n.home)
	hub := map[string]recordtest.Row{
		lost:    {Cwd: cwd, Tasks: []string{"tail the deploy log"}},
		rearmed: {Cwd: cwd, Tasks: []string{"watch CI until it finishes"}},
	}
	tasksHub(t, n, hub)
	recordtest.Load(n.state, hub)
	told := map[string]int{}
	n.recoverAssistantTasks(func(id, text string) error {
		told[id]++
		if id == rearmed { // the send started its process, which re-armed the watch before the send returned
			p := testProcAt(agentexec.ProcessStart{ID: agentexec.SessionID(id)}, agentexec.ProcessRun{Tasks: []string{"watch CI again"}}, modelExecution{})
			n.seat().Publish(p)
			n.commitAssistantTasks(p, nodeassistant.TasksTakenOver(n)) // its background_tasks_changed
		}
		return nil
	})
	if told[lost] != 1 || told[rearmed] != 1 || len(told) != 2 {
		t.Fatalf("told %v, want each conversation once", told)
	}
	if st, _ := recordtest.Get(n.state, lost); len(st.Tasks) != 0 || len(hub[lost].Tasks) != 0 {
		t.Fatalf("told, still remembered: node %v, hub %v", st.Tasks, hub[lost].Tasks)
	}
	if st, _ := recordtest.Get(n.state, rearmed); !slices.Equal(st.Tasks, []string{"watch CI again"}) || !slices.Equal(hub[rearmed].Tasks, st.Tasks) {
		t.Fatalf("the re-armed list was lost: node %v, hub %v", st.Tasks, hub[rearmed].Tasks)
	}
	n.recoverAssistantTasks(func(id, text string) error { t.Fatalf("told %s twice", id); return nil })
}

func TestCodexOrdinaryRestartWaitsAndRechecksTaskInventory(t *testing.T) {
	t.Run("waits for Phase 1 list", func(t *testing.T) {
		n := codexTestNode(t)
		withFakeHub(t, n)
		p, conn, _, hub := installCodexTaskFixtureOn(t, n, agentexec.CodexLink{Thread: testThread, Turn: "missed"}, func(v *procNow) {
			v.Cwd, v.Launcher, v.CategoriesKnown = resolved(t, t.TempDir()), "codex", true
			v.Busy, v.Tasks = true, nil
			v.Born = time.Now().Add(-5 * time.Minute) // quiet since
		})
		recordtest.Edit(n.state, p.ID(), func(st *recordtest.Row) bool {
			st.Cwd, st.Launcher = p.StartedWith().Cwd, p.StartedWith().Launcher
			return true
		})
		n.setSessionCategories(p.ID(), &[]string{"finance"}, false)
		requests := captureCodexTaskRequests(p)
		n.reconcileQuietCodexTurn(p, agentexec.QuietTurn{ID: "missed", Out: p.LastOut()})
		list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
		ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
		defer cancel()
		result := make(chan error, 1)
		go func() {
			_, err := n.admitAssistant(ctx, assistantMessage{id: p.ID(), cwd: p.StartedWith().Cwd, launcher: "codex", text: "continue"})
			result <- err
		}()
		waitForTaskGoroutine(t, "[select]", "assistant.(*Process).AwaitTaskSync(")
		conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"still running"}]}`))})
		select {
		case err := <-result:
			if runtimeextras.RPCCode(err) != assistantwire.CodeConversationBusy {
				t.Fatalf("send with a running terminal: %v, want conversation busy", err)
			}
		case <-ctx.Done():
			t.Fatal("send did not resume after the list arrived")
		}
		if codexTaskProcess(n, p.ID()) != p || p.Stopped() {
			t.Fatal("ordinary send replaced Codex while its terminal was still running")
		}
		assertCodexTaskInventory(t, n, p, hub, []string{"后台命令：still running"}, true, 1)
		select {
		case extra := <-requests:
			t.Fatalf("send issued an extra Codex request: %s", extra.Method)
		default:
		}
	})
	t.Run("a new turn entered", func(t *testing.T) {
		n := codexTestNode(t)
		p, _, _, _ := installCodexTaskFixtureOn(t, n, agentexec.CodexLink{Thread: testThread, Turn: "new turn"})
		commitTaskRead(p, 0, []string{}, nil)
		_, revision, err := p.ObservedTasks()
		if err != nil {
			t.Fatal(err)
		}
		if n.detachAssistantForRestart(p, &revision, false) || codexTaskProcess(n, p.ID()) != p {
			t.Fatal("ordinary restart detached Codex after a new turn entered")
		}
	})
	t.Run("checks evidence again at detach", func(t *testing.T) {
		n := codexTestNode(t)
		p, _, _, _ := installCodexTaskFixture(t, n)
		commitTaskRead(p, 0, []string{}, nil)
		_, revision, err := p.ObservedTasks()
		if err != nil {
			t.Fatal(err)
		}
		commitTaskRead(p, revision, []string{}, nil)
		if n.detachAssistantForRestart(p, &revision, false) || codexTaskProcess(n, p.ID()) != p {
			t.Fatal("ordinary restart accepted an obsolete empty revision")
		}
		revision++
		if !n.detachAssistantForRestart(p, &revision, false) || codexTaskProcess(n, p.ID()) != nil {
			t.Fatal("ordinary restart rejected a matching, explicitly empty, idle process")
		}
	})
}

func TestCodexStopLedgerSurvivesKeeperExitBeforeCleanReturns(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		name := "next load"
		if replacement {
			name = "same ID replacement"
		}
		t.Run(name, func(t *testing.T) {
			old, next := codexTestNode(t), codexTestNode(t)
			residentOf(old, next)
			next.home = old.home
			p, conn, _, oldHub := installCodexTaskFixture(t, old)
			exitWatched(p)
			requests := captureCodexTaskRequests(p)
			stopped := make(chan error, 1)
			go func() { stopped <- interruptAssistantEntry(old, p.ID()) }()
			clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
			old.seat().HandOverConnection(old.execution())
			p.WaitedFor()
			old.detachReaped(p)
			defer exits(p)

			if adopted := next.seat().TakeOver(); len(adopted) != 0 {
				t.Fatalf("adopted already reaped process: %v", adopted)
			}
			want := []string(nil)
			fh := withFakeHub(t, next)
			if replacement {
				want = []string{"replacement terminal"}
				next.processes.Register(p.ID(), "", testProcAt(agentexec.ProcessStart{ID: agentexec.SessionID(p.ID())}, agentexec.ProcessRun{Tasks: want}, modelExecution{}))
			}
			loaded := oldHub[p.ID()]
			if replacement {
				loaded.Tasks = want
			}
			fh.mu.Lock()
			fh.state = map[string]recordtest.Row{p.ID(): loaded}
			fh.mu.Unlock()
			nextHub := map[string]recordtest.Row{p.ID(): loaded}
			tasksHub(t, next, nextHub)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if !next.fetchState(ctx) {
				t.Fatal("next owner failed to load state")
			}
			state, exists := recordtest.Get(next.state, p.ID())
			if !exists || !slices.Equal(state.Tasks, want) || !slices.Equal(nextHub[p.ID()].Tasks, want) {
				t.Errorf("next load kept the wrong tasks: state=%v hub=%v want=%v", state.Tasks, nextHub[p.ID()].Tasks, want)
			}
			next.recoverAssistantTasks(func(id, text string) error {
				t.Errorf("recovered tasks after explicit Stop for %s: %s", id, text)
				return nil
			})
			conn.Receive(agentexec.CodexMessage{ID: clean.ID, Error: &nodeproto.CodexError{Code: -32000, Message: "process exited"}})
			if err := <-stopped; err != nil || !p.Stopped() {
				t.Fatalf("Stop did not finish for the reaped process: %v", err)
			}
			if current := codexTaskProcess(next, p.ID()); replacement && (current == nil || current.Stopped()) {
				t.Fatal("old Stop affected the replacement process")
			}
		})
	}
}

// ---- P1-2: White-box usage-retry concurrency interleavings across AssistantLine, Writes lock, and admitAssistant ----

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

func usageLine(t *testing.T, id string, input int, sidechain bool, text string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"type": "assistant", "isSidechain": sidechain, "uuid": id,
		"message": map[string]any{"id": "msg_" + id, "role": "assistant", "model": "claude-opus-5-5",
			"content": []map[string]any{{"type": "text", "text": text}},
			"usage": map[string]any{"input_tokens": input, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0, "output_tokens": 25,
				"iterations": []map[string]any{{"input_tokens": input}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func gatewayTranscript(t *testing.T) string {
	user := `{"type":"user","message":{"role":"user","content":"summarize this week"}}` + "\n"
	refusal := `{"type":"assistant","isApiErrorMessage":true,"message":{"model":"<synthetic>","role":"assistant","usage":{"input_tokens":0,"output_tokens":0},"content":[{"type":"text","text":"Prompt is too long · automatic compaction failed: no assistant message in summarization response"}]}}` + "\n"
	return user +
		usageLine(t, "a1", 0, false, "checking") +
		usageLine(t, "s1", 1_706_464, true, "a subagent's own") +
		usageLine(t, "a2", 1_706_464, false, `quoted: \"input_tokens\": 9999999`) +
		user + refusal
}

func refusedTurn(t *testing.T, n *Node, id string) (path string, logs *syncBuffer, proc func(started func(*nodeassistant.Process)) *nodeassistant.Process) {
	path = filepath.Join(t.TempDir(), id+".jsonl")
	n.localTranscripts.Paths().SetNow(id, path)
	_ = os.WriteFile(path, []byte(gatewayTranscript(t)), 0o600)
	logs = sendsStop(t, n, id)
	cwd := t.TempDir()
	return path, logs, func(started func(*nodeassistant.Process)) *nodeassistant.Process {
		p := testProcAt(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude", Launcher: "claude", Cwd: cwd, Stdin: nopCloser{io.Discard}, Cmd: &exec.Cmd{}}, agentexec.ProcessRun{}, modelExecution{Model: "primary-model"}, started)
		n.mu.Lock()
		defer n.mu.Unlock()
		n.processes.Register(id, "", p)
		return p
	}
}

func TestCheckTurnUsageGivesWayToWhatCameFirst(t *testing.T) {
	const id = "11111111-2222-3333-4444-000000000005"
	message := func(n, _ *Node) error {
		if _, err := n.admitAssistant(t.Context(), assistantMessage{id: id, text: "never mind"}, modelExecution{Model: "fallback-model"}); err == nil || !strings.Contains(err.Error(), "stopped on fallback-model") {
			return fmt.Errorf("the message ended otherwise: %v", err)
		}
		return nil
	}
	for name, comes := range map[string]func(n, next *Node) error{
		"stop":                        func(n, _ *Node) error { return n.interruptAssistantTarget(id) },
		"stop on the next connection": func(_, next *Node) error { return next.interruptAssistantTarget(id) },
		"close": func(n, _ *Node) error {
			target, err := n.processes.Bind(id, n.assistantInput(time.Time{}))
			if err == nil {
				_, err = target.Close(t.Context(), target.Binding(), agentexec.CloseRequest{})
			}
			return err
		},
		"message":         message,
		"message at once": message,
	} {
		n, next := assistantNode(t), assistantNode(t)
		residentOf(n, next)
		_, logs, proc := refusedTurn(t, n, id)
		p := proc(exitWatched)
		p.HoldTurn()
		pushes, over := n.output().Lock(id), func() bool { return p.Stopped() && !n.execution().Writes().Pending(id) }
		if name == "message at once" {
			pushes.Lock()
			over = func() bool { return !p.Turning() }
		}
		go n.readAssistant(p, strings.NewReader(`{"type":"result","is_error":true,"result":"Prompt is too long"}`+"\n"))
		waitFor(t, "the refused turn to be over, and nobody to wait for its process", over)
		if err := comes(n, next); err != nil {
			t.Fatal(name, err)
		}
		stop, _ := recordtest.Get(n.state, id)
		if name == "message at once" {
			pushes.Unlock()
			waitFor(t, "the refused process to be let go", p.Stopped)
		}
		exits(p)
		waitFor(t, "the retry to be over", func() bool { return strings.Contains(logs.String(), "send the refused message again: ") })
		if now, _ := recordtest.Get(n.state, id); strings.Contains(logs.String(), "stopped on primary-model") || now.StopCause != stop.StopCause || now.StopCauseAt != stop.StopCauseAt {
			t.Errorf("%s: the refused message went again, stop %q@%d: %s", name, now.StopCause, now.StopCauseAt, logs.String())
		}
	}
}

func TestCheckTurnUsageWaitsForAMessageOnItsWay(t *testing.T) {
	const id = "11111111-2222-3333-4444-000000000006"
	n, next := assistantNode(t), assistantNode(t)
	residentOf(n, next)
	next.carriedBooks = n.books()
	_, logs, proc := refusedTurn(t, n, id)
	p := proc(exitWatched)
	sendsStop(t, next, id)
	sent, preparing, done := make(chan error, 1), make(chan struct{}), make(chan struct{})
	n.logger = log.New(io.MultiWriter(logs, &injectLogWriter{at: "reported an impossible usage", then: func() {
		defer close(preparing)
		go func() {
			_, err := next.admitAssistant(t.Context(), assistantMessage{id: id, text: "never mind"}, modelExecution{Model: "fallback-model"})
			sent <- err
		}()
		waitForTaskGoroutine(t, "sync.Mutex.Lock", "node.(*Node).launcherModelCheck(")
	}}), "", 0)
	modelProbeCache.Lock()
	go func() {
		defer close(done)
		n.processes.CheckTurnUsage(p, n.TranscriptPath(p.ID()), n.processes.Recoveries().SendsAgain(id), n.processes.WarmPool(), n.turnUsageActions(), n.logger.Printf)
	}()
	<-preparing
	waitFor(t, "the refused turn's end", func() bool { return p.Stopped() || goroutineAt("select", "keyqueue.(*Queue).Take(") })
	if p.Stopped() {
		t.Error("the process was let go under the message")
	}
	modelProbeCache.Unlock()
	err := <-sent
	waitFor(t, "the refused process to be let go", p.Stopped)
	exits(p)
	<-done
	if err == nil || !strings.Contains(err.Error(), "stopped on fallback-model") || strings.Contains(logs.String(), "stopped on primary-model") {
		t.Errorf("the message ended with %v, or the refused one went after it: %s", err, logs.String())
	}
}

func TestStaleResultDoesNotReplaceUsageRetryToken(t *testing.T) {
	const id = "11111111-2222-3333-4444-000000000007"
	n := assistantNode(t)
	_, _, proc := refusedTurn(t, n, id)
	old := proc(alreadyEnded)
	current := proc(alreadyEnded)
	want := n.processes.Recoveries().SendsAgain(id)
	n.AssistantLine(old, []byte(`{"type":"result","is_error":true,"result":"Prompt is too long"}`))
	if !n.processes.Recoveries().Due(want) {
		t.Fatal("a replaced process's late result overwrote the current process's usage-retry token")
	}
	if n.processes.Session(id) != current {
		t.Fatal("current process was disturbed")
	}
}

// ---- P1-3: White-box Codex stop, in-flight adoption, and failed-stop keeper handover ----

func TestCodexStopCannotReviveForgottenTasks(t *testing.T) {
	n := assistantNode(t)
	p, conn, _, hub := installCodexTaskFixture(t, n)
	requests := captureCodexTaskRequests(p)
	syncDone := requestTaskSync(conn.Process())
	list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
	stopped := make(chan error, 1)
	go func() { stopped <- interruptAssistantEntry(n, p.ID()) }()
	clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
	conn.Receive(agentexec.CodexMessage{ID: clean.ID, Result: agentexec.CodexPayload(json.RawMessage(`{}`))})
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"stale inventory"}]}`))})
	awaitCodexTaskSync(t, syncDone)
	assertCodexTaskInventory(t, n, p, hub, nil, false, 3)
}

func TestCodexInFlightTaskInventorySurvivesAdoption(t *testing.T) {
	old, next := assistantNode(t), assistantNode(t)
	residentOf(old, next)

	p, conn, _, oldHub := installCodexTaskFixture(t, old)
	nextHub := map[string]recordtest.Row{}
	tasksHub(t, next, nextHub)
	recordtest.Load(next.state, oldHub)
	requests := captureCodexTaskRequests(p)
	done := requestTaskSync(conn.Process())
	list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
	old.seat().HandOverConnection(old.execution())

	release := recordtest.HoldWrites(old.state)
	defer release()
	conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"handover terminal"}]}`))})
	waitForTaskGoroutine(t, "sync.Mutex.Lock", "node.commitTaskRead(")

	adopted := next.seat().TakeOver()
	if len(adopted) != 1 || adopted[0] != p {
		t.Fatalf("adopted %v, want the original process", adopted)
	}
	next.seat().ResumeAdopted(next.state, adopted, true, adoptionOutput{next})
	release()
	refresh := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
	want := []string{"后台命令：handover terminal"}
	assertCodexTaskInventory(t, next, p, nextHub, want, true, 1)
	conn.Receive(agentexec.CodexMessage{ID: refresh.ID, Error: &nodeproto.CodexError{Code: -32000, Message: "refresh unavailable"}})
	awaitCodexTaskSync(t, done)
	assertCodexTaskInventory(t, next, p, nextHub, want, false, 2)
}

func TestCodexFailedStopFollowsExactKeeperProcess(t *testing.T) {
	for _, timing := range []string{"kept", "adopted", "replaced after adoption"} {
		t.Run(timing, func(t *testing.T) {
			old, next := codexTestNode(t), codexTestNode(t)
			residentOf(old, next)
			p, conn, _, oldHub := installCodexTaskFixture(t, old)
			oldState := oldHub[p.ID()]
			nextHub := map[string]recordtest.Row{}
			tasksHub(t, next, nextHub)
			requests := captureCodexTaskRequests(p)
			done := make(chan error, 1)
			go func() { done <- interruptAssistantEntry(old, p.ID()) }()
			clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
			old.seat().HandOverConnection(old.execution())
			var replacement *nodeassistant.Process
			if timing != "kept" {
				recordtest.Put(next.state, p.ID(), oldState)
				if adopted := next.seat().TakeOver(); len(adopted) != 1 || adopted[0] != p {
					t.Fatalf("adopted %v, want original process", adopted)
				}
				if timing == "replaced after adoption" {
					replacement = testProc(agentexec.ProcessStart{ID: agentexec.SessionID(p.ID())})
					next.processes.Register(p.ID(), "", replacement)
					next.seat().Keep(replacement)
					recordtest.Edit(next.state, p.ID(), func(st *recordtest.Row) bool { st.Tasks = []string{"replacement task"}; return true })
				}
			}
			conn.Receive(agentexec.CodexMessage{ID: clean.ID, Error: &nodeproto.CodexError{Code: -32000, Message: "cleanup refused"}})
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if timing == "kept" {
				if adopted := next.seat().TakeOver(); len(adopted) != 0 {
					t.Fatalf("failed Stop left the keeper able to adopt %v", adopted)
				}
				recordtest.Load(next.state, map[string]recordtest.Row{p.ID(): oldState})
				next.state.ClearStoppedTasks(next.seat().StoppedTasks)
			}
			if !p.Stopped() || codexTaskProcess(next, p.ID()) != replacement {
				t.Fatal("failed Stop did not stop and detach the exact process")
			}
			var want []string
			if replacement != nil {
				want = []string{"replacement task"}
			}
			st, exists := recordtest.Get(next.state, p.ID())
			saved, persisted := nextHub[p.ID()]
			if !exists || !persisted || !slices.Equal(st.Tasks, want) || !slices.Equal(saved.Tasks, want) {
				t.Fatalf("failed Stop ledger: state=%v hub=%v, want %v", st.Tasks, saved.Tasks, want)
			}
		})
	}
}

// ---- P1-4 + P1-1 regression: End-to-end cache-keepalive proxy mounting, renewal, trip/busy retry, and Agy worker env ----

func cacheTestUpstream(t *testing.T, f *cliFixture) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	writeFile(t, filepath.Join(f.dir, "cache-wire.py"), warmtest.WirePython)
	script := strings.Replace(fakeCLI, `*'"type":"user"'*)`, `*'"type":"user"'*)`+"\n      python3 \"$CLI_FAKE_DIR/cache-wire.py\" \"$@\"", 1)
	replaceFakeClaude(t, script)
	return warmtest.Upstream(t, cacheFixtureBody, portProbeAgents)
}

func cacheProxyOf(n *Node, p *nodeassistant.Process) nodeassistant.WarmProxy {
	return n.processes.WarmPool().Proxy(p.ID())
}

func lookAtCacheWarm(n *Node, now time.Time) {
	for _, c := range n.processes.WarmPool().Checks() {
		n.checkCacheWarm(context.Background(), c, now)
		c.Done()
	}
}

func TestAssistantCacheProxyScopeAndLauncherPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		allow, managed, override bool
	}{{"main", true, false, false}, {"lead", true, true, false}, {"background", false, false, false}, {"worker", false, false, false}, {"child", false, false, false}, {"override", true, false, true}, {"inherited-child", true, false, false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := cliTestBash(t)
			t.Setenv("CACHE_FIXTURE_BODY", cacheFixtureBody)
			if tc.name == "inherited-child" {
				t.Setenv("CACHE_FIXTURE_CHILD", "1")
			}
			upstream, requests, marked := cacheTestUpstream(t, f)
			launcher := "gw"
			if tc.managed {
				f.fakeLaunch(t)
				f.n.setManaged([]proto.ManagedLauncher{{Name: launcher, Kind: "api", BaseURL: upstream.URL, Model: "example-model"}})
			} else {
				rc := fmt.Sprintf("gw() { export ANTHROPIC_BASE_URL=%q; command claude \"$@\"; }\n", upstream.URL)
				if tc.override {
					file := filepath.Join(os.Getenv("HOME"), "override.json")
					writeFile(t, file, fmt.Sprintf(`{"env":{"ANTHROPIC_BASE_URL":%q}}`, upstream.URL))
					rc = fmt.Sprintf("gw() { command claude \"$@\" --settings %q; }\n", file)
				}
				writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"), rc)
				settleFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"))
				writeFile(t, filepath.Join(os.Getenv("HOME"), ".bashrc"), rc)
				settleFile(t, filepath.Join(os.Getenv("HOME"), ".bashrc"))
			}
			e := cliExec()
			e.Model = "example-model"
			e.IsMain = tc.name == "main"
			e.FollowsSetting = tc.name == "lead" || tc.name == "background"
			policy := &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
			if tc.allow {
				e.CacheKeepalive = policy
			}
			p, err := f.n.spawnClaude(newUUID(), t.TempDir(), launcher, false, false, e)
			if err != nil {
				t.Fatal(err)
			}
			defer f.n.stopAssistant(p.ID())
			if (cacheBase(p) != "") != tc.allow {
				t.Fatal("wrong process got a proxy")
			}
			// A send marks the conversation busy before it writes (writeQueuedAgain); the turn's result clears it. Without
			// that, f.idle below could pass before the node read the provider's message_start, and Tick found nothing yet.
			p.HoldTurn()
			if err := p.Write([]byte(`{"type":"user","message":{"role":"user","content":"fixture"}}`)); err != nil {
				t.Fatal(err)
			}
			cliWait(t, "fake provider request", func() bool { return requests.Load() == 1 })
			f.idle(t, p.ID())
			// The result clears busy before it sends the turn's last delta, the clear of its live text: wait for that too,
			// or it can land between the snapshots below and read as the refresh's output.
			cliWait(t, "the turn's live text cleared", func() bool {
				f.fh.mu.Lock()
				defer f.fh.mu.Unlock()
				return len(f.fh.deltas) > 0 && f.fh.deltas[len(f.fh.deltas)-1] == ""
			})
			var barrier any
			if err := f.n.peer.Call(context.Background(), "assistant.lark", map[string]any{}, &barrier); err != nil {
				t.Fatal(err)
			}
			f.fh.mu.Lock()
			deltas, interactions := len(f.fh.deltas), len(f.fh.asked)
			f.fh.mu.Unlock()
			before := f.file("stdin.jsonl")
			if tc.allow {
				cacheProxyOf(f.n, p).Tick(context.Background(), time.Now().Add(55*time.Minute), policy, true)
			}
			want := int32(0)
			if tc.allow && !tc.override && tc.name != "inherited-child" {
				want = 1
			}
			if marked.Load() != want {
				t.Fatalf("refreshes %d want %d", marked.Load(), want)
			}
			if f.file("stdin.jsonl") != before {
				t.Fatal("keepalive wrote a conversation input")
			}
			if err := f.n.peer.Call(context.Background(), "assistant.lark", map[string]any{}, &barrier); err != nil {
				t.Fatal(err)
			}
			f.fh.mu.Lock()
			afterDeltas, afterInteractions := len(f.fh.deltas), len(f.fh.asked)
			newDeltas := slices.Clone(f.fh.deltas[deltas:])
			f.fh.mu.Unlock()
			if afterDeltas != deltas || afterInteractions != interactions {
				t.Fatalf("refresh emitted UI output or interactions: deltas %q, interactions %d -> %d", newDeltas, interactions, afterInteractions)
			}
			if want == 1 {
				// Idle reaping releases the CLI, but its Runner still owns the snapshot.
				p.Stop()
				select {
				case <-p.Exited():
				case <-time.After(10 * time.Second):
					t.Fatal("hosted CLI did not release")
				}
				select {
				case <-p.RunnerProc().Done():
					t.Fatal("idle release discarded the warm cache")
				default:
				}
				f.fh.mu.Lock()
				f.fh.model = map[string]any{"launcher": launcher, "model": e.Model, "model_fingerprint": e.Fingerprint, "is_main": e.IsMain, "cache_keepalive": policy}
				f.fh.mu.Unlock()
				f.n.sweepCacheWarm(context.Background(), time.Now().Add(110*time.Minute))
				cliWait(t, "the authorized reaper's refresh", func() bool { return marked.Load() == 2 })
				old := p.RunnerProc()
				next, err := f.n.spawnClaude(p.ID(), p.StartedWith().Cwd, launcher, true, false, e)
				if err != nil {
					t.Fatal(err)
				}
				if next.RunnerProc() == old {
					t.Fatal("resume reused the released CLI")
				}
				select {
				case <-old.Done():
				default:
					t.Fatal("old cache runner was not retired before resume")
				}
				cliWait(t, "cached conversation resumes", func() bool { return strings.Contains(f.file("cli-argv"), "--resume "+p.ID()) })
				p = next

				f.fh.mu.Lock()
				delete(f.fh.model, "cache_keepalive")
				f.fh.mu.Unlock()
				lookAtCacheWarm(f.n, time.Now().Add(165*time.Minute))
				if marked.Load() != 2 {
					t.Fatal("removed role kept refreshing")
				}
			}
			if strings.Contains(f.log.String(), "fixture-key") || strings.Contains(f.log.String(), "fixture prompt") {
				t.Fatal("private log")
			}
		})
	}
}

func TestCacheWarmAfterAssistantSend(t *testing.T) {
	warmtest.CheckAfterSend(t, newUUID, func(t *testing.T, model map[string]any) (*record.Store, warmtest.Send, func(time.Time)) {
		f := cliTestBash(t)
		t.Setenv("CACHE_FIXTURE_BODY", cacheFixtureBody)
		up, calls, renewals := cacheTestUpstream(t, f)
		f.fakeLaunch(t)
		f.n.setManaged([]proto.ManagedLauncher{{Name: "gw", Kind: "api", BaseURL: up.URL, Model: "example-model"}})
		f.fh.mu.Lock()
		f.fh.model = model
		f.fh.mu.Unlock()
		send := func(msg map[string]any) (*nodeassistant.Process, *atomic.Int32) {
			raw, err := nodeCall(t, f.n, "assistant.send", msg)
			if err != nil {
				t.Fatal(err)
			}
			var sent struct {
				ID string `json:"session_id"`
			}
			if err := json.Unmarshal(raw, &sent); err != nil || sent.ID == "" {
				t.Fatal("unexpected send result", err)
			}
			cliWait(t, "provider request", func() bool { return calls.Load() == 1 })
			f.idle(t, sent.ID)
			t.Cleanup(f.n.processes.WarmPool().Close)
			return f.proc(sent.ID), renewals
		}
		return f.n.state, send, func(now time.Time) { lookAtCacheWarm(f.n, now) }
	})
}

func TestAssistantCacheProxyMountsForHTTPSManagedLauncher(t *testing.T) {
	const gateway = "https://gateway.example/anthropic"
	for _, tc := range []struct {
		name  string
		allow bool
	}{{"attested", true}, {"no-role", false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := cliTestBash(t)
			f.fakeLaunch(t)
			f.n.setManaged([]proto.ManagedLauncher{{Name: "gw", Kind: "api", BaseURL: gateway, Model: "example-model"}})
			e := cliExec()
			e.Model = "example-model"
			e.IsMain = true
			if tc.allow {
				e.CacheKeepalive = &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
			}
			c := f.n.assistantCompactionPolicy("gw", t.TempDir(), "", e)
			if !c.endpointKnown || c.endpoint != gateway {
				t.Fatalf("managed endpoint %q known=%v", c.endpoint, c.endpointKnown)
			}
			id := newUUID()
			p, err := f.n.spawnClaude(id, t.TempDir(), "gw", false, false, e)
			if err != nil {
				t.Fatal(err)
			}
			defer f.n.stopAssistant(p.ID())
			if mounted := cacheBase(p) != ""; mounted != tc.allow {
				t.Fatalf("proxy mounted: %v, want %v", mounted, tc.allow)
			}
			dir := f.n.dir
			if dir == "" {
				dir = filepath.Join(f.n.home, ".persona")
			}
			b, err := os.ReadFile(filepath.Join(dir, "launcher-settings", "assistant-compact-"+id+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var s struct {
				Env map[string]any `json:"env"`
			}
			if err := json.Unmarshal(b, &s); err != nil {
				t.Fatal(err)
			}
			base, _ := s.Env["ANTHROPIC_BASE_URL"].(string)
			if tc.allow {
				if base != cacheBase(p) || !strings.HasPrefix(base, "http://127.0.0.1:") {
					t.Fatalf("settings base %q, want the proxy", base)
				}
				if s.Env[nodeassistant.PromptCaching1hEnv] != "1" {
					t.Fatalf("settings %s = %v, want 1", nodeassistant.PromptCaching1hEnv, s.Env[nodeassistant.PromptCaching1hEnv])
				}
				if f.n.processes.WarmPool().Proxy(id) == nil {
					t.Fatal("proxy not registered for refreshes")
				}
			} else if strings.HasPrefix(base, "http://127.0.0.1:") {
				t.Fatalf("unattested start points at a proxy: %q", base)
			} else if _, set := s.Env[nodeassistant.PromptCaching1hEnv]; set {
				t.Fatalf("unattested start asks for one-hour cache writes")
			}
		})
	}
}

func TestAssistantCacheWarmTripRecyclesClaude(t *testing.T) {
	for _, stage := range []string{"result", "next send", "idle release", "during compaction"} {
		t.Run(stage, func(t *testing.T) {
			f := cliTestBash(t)
			f.fakeLaunch(t)
			f.fh.setCatalog("launch", nil)
			const launcher = "cache-gateway"
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/private-provider-path/v1/messages" {
					panic(http.ErrAbortHandler)
				}
				http.NotFound(w, r)
			}))
			t.Cleanup(up.Close)
			upstream := up.URL + "/private-provider-path"
			f.n.setManaged([]proto.ManagedLauncher{{Name: launcher, Kind: "api", BaseURL: upstream}})
			e := cliExec()
			e.IsMain = true
			e.CacheKeepalive = &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cwd := t.TempDir()
			id, err := f.n.admitAssistant(ctx, assistantMessage{cwd: cwd, launcher: launcher, text: "initial turn"}, e)
			if err != nil {
				t.Fatal(err)
			}
			f.idle(t, id)
			first := f.proc(id)
			if cacheBase(first) == "" {
				t.Fatal("eligible conversation did not mount a cache proxy")
			}
			path := filepath.Join(cwd, id+".jsonl")
			writeFile(t, path, `{"type":"user","message":{"role":"user","content":"initial turn"}}`+"\n")
			f.n.localTranscripts.Paths().SetNow(id, path)

			var done chan error
			if stage == "during compaction" {
				done = make(chan error, 1)
				first.CompactedTo(idleCompactPolicy.ContextTokens)
				recordtest.Edit(f.n.state, id, func(st *recordtest.Row) bool {
					st.IdleCompaction = &recordwire.IdleCompactionState{Policy: idleCompactPolicy, Since: time.Now().Add(-time.Hour), Tokens: idleCompactPolicy.ContextTokens}
					return true
				})
				writeFile(t, filepath.Join(f.dir, "hold"), "")
				received := nodeassistant.WithIdleReceipt(ctx, f.n.state, id, &idleCompactPolicy, &proto.MessageSource{Kind: proto.SourceFollowup})
				go func() {
					_, err := f.n.admitAssistant(received, assistantMessage{id: id, cwd: cwd, launcher: launcher, text: "continue directly"}, e)
					done <- err
				}()
				cliWait(t, "idle compaction", func() bool { return strings.Contains(f.file("stdin.jsonl"), `"/compact"`) })
			}
			for i := range 2 {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, cacheBase(first)+"/v1/messages", strings.NewReader(cacheFixtureBody))
				if err != nil {
					t.Fatal(err)
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusBadGateway {
					t.Fatalf("failure %d: status %d", i+1, resp.StatusCode)
				}
				if i == 0 && first.CacheWarmTripped() {
					t.Fatal("one failure tripped the cache proxy")
				}
			}
			cliWait(t, "the node learns the second failure tripped the proxy", first.CacheWarmTripped)
			switch stage {
			case "result":
				f.n.readAssistant(first, strings.NewReader("{\"type\":\"result\",\"is_error\":true,\"result\":\"502 upstream request failed\"}\n"))
				select {
				case <-first.Exited():
				case <-ctx.Done():
					t.Fatal("the tripped CLI never exited")
				}
				failure := assistantExitErrorRow(f.n, id, proto.StatusIdle).TurnError
				if failure != "502 upstream request failed" {
					t.Fatalf("turn failure at recycle = %q", failure)
				}
			case "next send":
				first.HoldTurn()
				// Exercise session.send with a fixed client_msg_id so Deliveries.SendOnce observes the busy refusal:
				// it must carry delivered=none (not be cached as unknown) so retrying after busy clears delivers once.
				sendParams := map[string]any{
					"session_id":        id,
					"text":              "wait for the turn",
					"client_msg_id":     "cache-warm-busy-retry-1",
					"is_main":           true,
					"model":             e.Model,
					"model_fingerprint": e.Fingerprint,
					"cache_keepalive":   e.CacheKeepalive,
				}
				_, err := nodeCall(t, f.n, "session.send", sendParams)
				if refusalCode(err) != "busy" || !sessionexec.ConfirmedNotDelivered(err) {
					t.Fatalf("send into a busy, tripped process returned %v (want busy with delivered=none)", err)
				}
				if !first.Alive() || strings.Contains(f.file("stdin.jsonl"), "wait for the turn") {
					t.Fatal("the active turn was interrupted or the new message reached the tripped CLI")
				}
				first.ReleaseTurn()
				if _, err := nodeCall(t, f.n, "session.send", sendParams); err != nil {
					t.Fatalf("same client_msg_id retry after busy cleared failed: %v", err)
				}
				cliWait(t, "retried message delivered once", func() bool {
					return strings.Count(f.file("stdin.jsonl"), "wait for the turn") == 1
				})
				if got := strings.Count(f.file("stdin.jsonl"), "wait for the turn"); got != 1 {
					t.Fatalf("retried message deliveries = %d, want 1", got)
				}
			case "idle release":
				f.n.compactIdle(first)
				if first.Alive() || strings.Contains(f.file("stdin.jsonl"), `"/compact"`) {
					t.Fatal("idle release tried compacting with the tripped proxy")
				}
			}
			if done != nil {
				if err := os.Remove(filepath.Join(f.dir, "hold")); err != nil {
					t.Fatal(err)
				}
				idleCompactStream(f.n, first, `{"type":"system","subtype":"compact_boundary","compact_metadata":{"post_tokens":90000}}`, `{"type":"result","subtype":"success"}`)
				idleCompactAwait(t, done)
			} else if stage != "next send" {
				if _, err := f.n.admitAssistant(ctx, assistantMessage{id: id, cwd: cwd, launcher: launcher, text: "continue directly"}, e); err != nil {
					t.Fatal(err)
				}
			}
			p := f.proc(id)
			if p == nil || p == first || first.Alive() || cacheBase(p) != "" || p.StartupCatalog() != "launch" {
				t.Fatal("next message did not replace the tripped CLI with a direct one")
			}
			settings, err := launchers.ReadSettings(filepath.Join(f.n.dir, "launcher-settings", "assistant-compact-"+id+".json"), cwd, f.n.home)
			if err != nil {
				t.Fatal(err)
			}
			env, _ := settings["env"].(map[string]any)
			if env["ANTHROPIC_BASE_URL"] != upstream || env[nodeassistant.PromptCaching1hEnv] != nil {
				t.Fatal("replacement CLI settings did not use the original upstream with the ordinary cache TTL")
			}
			if logs := f.log.String(); strings.Contains(logs, "private-provider-path") {
				t.Fatalf("the provider's private path reached the log: %q", logs)
			}
		})
	}
}

func TestAgyCacheWarmAssistantSendInjectsWorkerEnvironment(t *testing.T) {
	withShellLaunchers(t)
	n, hub := runtimeNode(t)
	assistantHub(hub)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	hello["caps"].(map[string]any)["assistant_environment"] = true
	host := dialRuntime(t, n, hello)
	cwd := filepath.Join(n.home, ".persona", "assistant")
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": proto.Session{SessionID: "agy-cache-test", Cwd: cwd, Status: proto.StatusIdle}}, nil
		}
		return map[string]bool{"ok": true}, nil
	}
	policy := map[string]any{"enabled": true, "interval_minutes": 55, "max_requests": 24, "cloud_code": map[string]any{"enabled": true}}
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{"launcher": "agy", "cwd": cwd, "text": "example request", "cache_keepalive": policy}); err != nil {
		t.Fatal(err)
	}
	defer n.processes.WarmPool().Close()
	for _, method := range []string{"session.start", "session.send"} {
		calls := host.got(method)
		if len(calls) != 1 {
			t.Fatalf("%s calls=%d", method, len(calls))
		}
		var params struct{ Env map[string]string }
		if err := json.Unmarshal(calls[0], &params); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(params.Env["CLOUD_CODE_URL"], "http://127.0.0.1:") || !strings.Contains(params.Env["NO_PROXY"], "localhost") {
			t.Fatalf("%s missing worker proxy: %+v", method, params.Env)
		}
	}
	if n.processes.WarmPool().Proxy("agy-cache-test") == nil {
		t.Fatal("runtime session was not registered for idle ticks")
	}
}

// ---- P1-6: Full MCP start/resume permission matrix (cli/guest/windows) and real Codex thread/start & thread/resume ----

func assistantMCPTestCache(t *testing.T) string {
	t.Helper()
	cache := filepath.Join(t.TempDir(), "cache space café")
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("LocalAppData", cache)
	base, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(base, "persona", "assistant-mcp")
}

func windowsAssistantMCPTest(t *testing.T) {
	t.Helper()
	original := nodeassistant.CLIMCPFlags
	t.Cleanup(func() { nodeassistant.CLIMCPFlags = original })
	nodeassistant.CLIMCPFlags = func(flags []string) ([]string, func(), error) {
		return nodeassistant.CLIMCPFlagsForOS("windows", flags)
	}
}

func TestAssistantMCPRegistrationAtStart(t *testing.T) {
	testkit.Slow(t, "starts real assistant processes for each case (about 11 s)")
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	for _, runtime := range []string{"cli", "guest", "windows-cli", "windows-guest"} {
		for _, resume := range []bool{false, true} {
			t.Run(runtime+"/"+map[bool]string{true: "resume", false: "start"}[resume], func(t *testing.T) {
				f := cliTest(t)
				assistantMCPTestCache(t)
				engine := strings.TrimPrefix(runtime, "windows-")
				fileConfig := engine != runtime
				if fileConfig {
					windowsAssistantMCPTest(t)
				}
				n := f.n

				const id = "11111111-2222-3333-4444-555555555555"
				cwd := filepath.Join(n.home, ".persona", "assistant")
				if err := n.preparations.Sync(cwd, n.dir, n.home, n.bin, n.logger); err != nil {
					t.Fatal(err)
				}
				if engine == "guest" {
					cwd = filepath.Join(n.home, ".persona", "guest", "lark")
					if err := os.MkdirAll(cwd, 0o700); err != nil {
						t.Fatal(err)
					}
					recordtest.Put(n.state, id, recordtest.Row{Guest: []string{"lark_agent_reply"}, Cwd: cwd})
				}
				p, err := n.spawnClaude(id, cwd, "claude", resume, false)
				if err != nil {
					t.Fatal(err)
				}
				waitFor(t, "the fake runtime to initialize", func() bool { return p.HasStarted() || !p.Alive() })
				if !p.HasStarted() {
					t.Fatal("fake runtime exited before initialization")
				}

				var servers map[string]any
				var allowed, builtin []string
				flags := nowOf(p).Cmd.Args
				var config struct {
					Servers map[string]any `json:"mcpServers"`
				}
				raw := []byte(mcpFlag(t, flags, "--mcp-config"))
				if fileConfig {
					path := string(raw)
					if !filepath.IsAbs(path) || strings.Contains(path, `\`) {
						t.Fatalf("not an absolute slash path: %q", path)
					}
					var err error
					raw, err = os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
				}
				if err := json.Unmarshal(raw, &config); err != nil {
					t.Fatal(err)
				}
				servers, allowed = config.Servers, strings.Split(mcpFlag(t, flags, "--allowedTools"), ",")
				if engine != "guest" {
					builtin = strings.Split(mcpFlag(t, flags, "--tools"), ",")
				}
				sessionFlag := "--session-id"
				if resume {
					sessionFlag = "--resume"
				}
				if mcpFlag(t, flags, sessionFlag) != id {
					t.Fatalf("wrong session flag: %v", flags)
				}
				if engine == "guest" && (mcpFlag(t, flags, "--tools") != "" || !slices.Contains(flags, "--strict-mcp-config")) {
					t.Fatalf("guest restrictions lost: %v", flags)
				}
				if len(servers) != 1 || servers["persona"] == nil || servers[compat.MCPServer] != nil {
					t.Fatal(servers)
				}
				if engine == "guest" {
					if want := compat.MCPAllowedToolNames([]string{"lark_agent_reply"}); !slices.Equal(allowed, want) {
						t.Fatalf("guest allowed %v, want %v", allowed, want)
					}
				} else if !slices.Contains(allowed, "mcp__persona") || slices.Contains(allowed, "mcp__"+compat.MCPServer) || slices.ContainsFunc(allowed, func(s string) bool { return strings.Contains(s, "office.sh") }) {
					t.Fatalf("allowed = %v", allowed)
				}
				wantBuiltin := []string{"Bash", "Read", "Write", "Edit", "Monitor", "Skill", "Agent", "ListAgents", "SendMessage", "TaskStop", "WebFetch", "WebSearch", "ToolSearch"}
				if engine != "guest" && !slices.Equal(builtin, wantBuiltin) {
					t.Fatalf("built-in tools = %v, want %v", builtin, wantBuiltin)
				}
			})
		}
	}
}

func TestAssistantCodexThreadConfig(t *testing.T) {
	n := codexTestNode(t)
	n.bin = "/example/path with spaces/personad"
	for _, tc := range []struct {
		name    string
		compact bool
	}{
		{name: "default"},
		{name: "compact", compact: true},
	} {
		for _, method := range []string{"thread/start", "thread/resume"} {
			t.Run(tc.name+"/"+method, func(t *testing.T) {
				proc, conn, fake := newFakeCodex(t, n, t.TempDir())
				fake.results[method] = map[string]any{"thread": map[string]any{"id": testThread}}
				var opts codexThreadOptions
				if tc.compact {
					opts = codexThreadOptions{compactLimit: 400000, compactPrompt: "Retain \"details\".\nNext steps."}
				}
				if err := n.openAssistantCodex(t.Context(), conn, testThread, proc.StartedWith().Cwd, method == "thread/resume", opts); err != nil {
					t.Fatal(err)
				}
				var got struct{ Config map[string]any }
				if err := json.Unmarshal(fake.sent(method)[0].Params, &got); err != nil {
					t.Fatal(err)
				}
				want := map[string]any{"shell_environment_policy.inherit": "all", "shell_environment_policy.ignore_default_excludes": true}
				if tc.compact {
					want["model_auto_compact_token_limit"] = float64(opts.compactLimit)
					want["compact_prompt"] = opts.compactPrompt
				}
				prefix := "mcp_servers.persona."
				want[prefix+"command"] = n.bin
				want[prefix+"args"] = []any{"mcp"}
				want[prefix+"env"] = map[string]any{"PERSONA_ASSISTANT": "1", "PERSONA_HOME": n.dir, "PERSONA_SESSION_ID": conn.StartedWith().Key}
				want[prefix+"tool_timeout_sec"] = float64(86400)
				want[prefix+"startup_timeout_sec"] = float64(60)
				if !reflect.DeepEqual(got.Config, want) {
					t.Fatalf("%s config = %#v, want %#v", method, got.Config, want)
				}
			})
		}
	}
}

const toolSearchCLI = fakeCLIAuthStatus + `printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
settings=; prev=
for a in "$@"; do [ "$prev" = --settings ] && settings=$a; prev=$a; done
off=no
if [ "$ENABLE_TOOL_SEARCH" = false ] && [ -n "$settings" ] && grep -q '"ENABLE_TOOL_SEARCH":"false"' "$settings"; then off=yes; fi
printf '%s %s\n' "${ENABLE_TOOL_SEARCH-unset}" "$off" >> "$CLI_FAKE_DIR/tool-search"
echo '{"type":"system","subtype":"init"}'
if [ -e "$CLI_FAKE_DIR/tasks" ]; then
  echo '{"type":"system","subtype":"background_tasks_changed","tasks":[{"id":"t1","description":"deploy"}]}'
else
  echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
fi
while IFS= read -r line; do
  case "$line" in
  *'"type":"control_request"'*)
    id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
    printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$id" ;;
  *'"type":"user"'*)
    printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
    if [ "$off" = yes ] && [ ! -e "$CLI_FAKE_DIR/always-refuse" ]; then
      if [ -e "$CLI_FAKE_DIR/503-first" ] && [ ! -e "$CLI_FAKE_DIR/503-sent" ]; then
        : > "$CLI_FAKE_DIR/503-sent"
        echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 503 no eligible upstream account is currently available"}'
      else
        echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"answered"}},"parent_tool_use_id":null}'
        echo '{"type":"result","subtype":"success","is_error":false,"result":"answered"}'
      fi
    else
      echo '{"type":"result","subtype":"success","is_error":true,"result":"API Error: 400 request is not representable on this edge: ToolSearch is not supported on this endpoint (defer_loading:true, tool_search_*, tool_reference); resend with all tools loaded"}'
    fi ;;
  esac
done
`

func toolSearchCLITest(t *testing.T, flags ...string) *cliFixture {
	t.Helper()
	f := cliTest(t)
	fakeexe.WriteMode(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+toolSearchCLI, 0o700)
	for _, flag := range flags {
		writeFile(t, filepath.Join(f.dir, flag), "")
	}
	return f
}

func TestToolSearchRefusalOnSupervisionTurnPreservesSupervisionIsolation(t *testing.T) {
	f, cwd, id := toolSearchCLITest(t), t.TempDir(), ""
	testkit.CheckToolSearchRefusalOnSupervisionTurn(t, testkit.ToolSearchSupervisionHarness{
		StartOwner: func() error {
			var err error
			id, err = f.n.admitAssistant(context.Background(), assistantMessage{cwd: cwd, launcher: "claude", text: "owner message"}, modelExecution{Model: "claude-owner", Fingerprint: "owner-fp", FollowsSetting: true})
			if err == nil {
				f.idle(t, id)
			}
			return err
		},
		ResetLogs: func() error {
			for _, name := range []string{"tool-search", "user.jsonl"} {
				if err := os.Remove(filepath.Join(f.dir, name)); err != nil && !os.IsNotExist(err) {
					return err
				}
			}
			return nil
		},
		Prepare: func() {
			nodeassistant.DefaultToolSearchRefusals().Note(f.n.dir, "claude", "claude-owner", "https://reset.invalid")
			f.n.stopAssistantProcessAndForgetTasks(id)
		},
		SendSupervision: func() error {
			_, err := f.n.admitAssistant(sessionassistant.WithSupervision(context.Background()), assistantMessage{id: id, cwd: cwd, launcher: "claude", text: "supervision check"}, modelExecution{Model: "claude-owner", Fingerprint: "owner-fp", FollowsSetting: true})
			return err
		},
		WaitForResendIdle: func() {
			cliWait(t, "supervision tool-search resend", func() bool { return strings.Count(f.file("user.jsonl"), `"type":"user"`) == 2 })
			f.idle(t, id)
		},
		Inspect: func() testkit.SupervisionProcState {
			p := f.proc(id)
			sup, off := nowOf(p).Model.Supervision, p.StartedWith().ToolSearchOff
			st, _ := recordtest.Get(f.n.state, id)
			return testkit.SupervisionProcState{Supervision: sup, ToolSearchOff: off, PersistedModel: st.Model, PersistedFP: st.ModelFingerprint, PersistedFollows: st.FollowsSetting, PersistedEffort: st.AppEffort}
		},
	})
}

type warmFake struct {
	nodeassistant.WarmProxy
	tripped bool
	forgets atomic.Int32
}

func (p *warmFake) BaseURL() string { return "http://127.0.0.1:1/cache" }
func (p *warmFake) Tripped() bool   { return p.tripped }
func (p *warmFake) Discarded() bool { return false }
func (p *warmFake) Forget()         { p.forgets.Add(1) }
func (p *warmFake) Close()          {}
func (p *warmFake) Tick(context.Context, time.Time, *assistantwire.CacheKeepalive, bool) {
	panic("a conversation that must not be kept warm was")
}

// The sweep keeps no conversation warm that the manager does not know, that is a visitor's or that is the router's.
func TestCacheWarmSweepForgetsWhatItMayNotKeep(t *testing.T) {
	f := cliTestBash(t)
	policy := map[string]any{"enabled": true, "interval_minutes": 55, "max_requests": 24}
	for name, tc := range map[string]struct {
		model  map[string]any
		record recordtest.Row
	}{
		"unknown":  {},
		"guest":    {model: map[string]any{"launcher": "gw", "cache_keepalive": policy}, record: recordtest.Row{Guest: []string{"tool"}}},
		"visitor":  {model: map[string]any{"launcher": "gw", "cache_keepalive": policy}, record: recordtest.Row{Visitor: true}},
		"a router": {model: map[string]any{"launcher": "gw", "cache_keepalive": policy}, record: recordtest.Row{SessionProfile: string(assistantwire.SessionProfileRouter)}},
	} {
		t.Run(name, func(t *testing.T) {
			f.fh.mu.Lock()
			f.fh.model = tc.model
			f.fh.mu.Unlock()
			id := newUUID()
			recordtest.Put(f.n.state, id, tc.record)
			launcher, current, _ := f.n.assistantModelDecision(t.Context(), id)
			proxy := &warmFake{}
			f.n.processes.WarmPool().Put(id, proxy, launcher, current.Execution, f.n.executionFingerprint(launcher, modelExecution{}))
			f.n.sweepCacheWarm(t.Context(), time.Now())
			cliWait(t, "the look to end", func() bool { return proxy.forgets.Load() == 1 })
		})
	}
}

func TestCacheWarmRecyclingRetainsFailureBeforeReplacement(t *testing.T) {
	n := assistantNode(t)
	p := testProc(agentexec.ProcessStart{ID: agentexec.SessionID(newUUID()), Agent: "claude", Stdin: &stdinBuf{}}, func(p *nodeassistant.Process) {
		p.ResultRead(agentexec.TurnResult{Failure: agentexec.TurnFailure{Text: "502 upstream request failed"}}, nil, nil)
	})
	n.processes.Register(p.ID(), "", testProc(agentexec.ProcessStart{ID: agentexec.SessionID(p.ID()), Agent: "claude"}))
	defer n.assistantExec().Life().Take(p.ID())()
	if !n.recycleTrippedCacheWarm(p) || p.Stopped() {
		t.Fatal("a process that was replaced is none to recycle")
	}
	n.processes.Register(p.ID(), "", p)
	if !n.recycleTrippedCacheWarm(p) || !p.Stopped() {
		t.Fatal("idle CLI was not stopped")
	}
	row := assistantExitErrorRow(n, p.ID(), proto.StatusIdle)
	if got := row.TurnError; got != p.LastState().TurnErr.Text {
		t.Fatalf("failure available to the next send = %q, want %q", got, p.LastState().TurnErr.Text)
	}
}

func toolSearchStartOf(t *testing.T, f *cliFixture, launcher string, execution modelExecution) (*nodeassistant.Process, string, string) {
	t.Helper()
	p, err := f.n.spawnClaude(newUUID(), t.TempDir(), launcher, false, false, execution)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.n.stopAssistant(p.ID()) })
	env := "-"
	if i := slices.IndexFunc(nowOf(p).Cmd.Env, func(kv string) bool { return strings.HasPrefix(kv, toolSearchEnv+"=") }); i >= 0 {
		env = strings.TrimPrefix(nowOf(p).Cmd.Env[i], toolSearchEnv+"=")
	}
	settings := "-"
	if s, err := launchers.ReadSettings(launchers.SettingsArg(nowOf(p).Cmd.Args), p.StartedWith().Cwd, os.Getenv("HOME")); err == nil {
		if v, ok := assistantrecovery.SettingsEnv(s)[toolSearchEnv]; ok {
			settings = v
		}
	}
	return p, env, settings
}

// A conversation on a launcher and model whose endpoint refused tool search since it started restarts with every tool
// loaded on its next message; a spare warmed before is not adopted (#10365).
func TestIdleConversationRestartsWhenItsLauncherRefusedToolSearch(t *testing.T) {
	f := cliTest(t)
	ctx := context.Background()
	id, err := f.n.admitAssistant(ctx, assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "hello"}, cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	first := f.proc(id)
	if _, err := f.n.admitAssistant(ctx, assistantMessage{id: id, launcher: "claude", text: "again"}, cliExec()); err != nil {
		t.Fatal(err)
	}
	if f.proc(id) != first {
		t.Fatal("restarted with nothing refused")
	}
	f.idle(t, id)
	f.n.noteToolSearchRefused("claude", nowOf(first).Model.Model, first.StartedWith().Endpoint) // another conversation's turn was refused
	if _, err := f.n.admitAssistant(ctx, assistantMessage{id: id, launcher: "claude", text: "and again"}, cliExec()); err != nil {
		t.Fatal(err)
	}
	p := f.proc(id)
	if p == first || !p.StartedWith().ToolSearchOff || envValue(nowOf(p).Cmd.Env, toolSearchEnv) != "false" {
		t.Fatalf("not restarted with tool search off: same %v, %+v", p == first, p.StartedWith())
	}
	f.idle(t, id)

	g := cliTest(t)
	cwd := t.TempDir()
	if err := g.n.assistantWarm(cwd, "claude", cliExec()); err != nil {
		t.Fatal(err)
	}
	g.n.mu.Lock()
	spare := g.n.processes.Spare()
	g.n.mu.Unlock()
	t.Cleanup(spare.Stop)
	g.n.noteToolSearchRefused("claude", nowOf(spare).Model.Model, spare.StartedWith().Endpoint)
	if got := g.n.adoptSpareFor(cwd, "claude", "", new(string), cliExec()); got != nil {
		t.Fatal("a spare started with tool search on was adopted after its endpoint refused it")
	}
}

// The next warm replaces a spare its endpoint's refusal made stale since (#10365): it is stopped, and the one waiting
// instead starts with every tool loaded, which the next new conversation adopts rather than cold-starting.
func TestWarmReplacesASpareMadeStaleByAToolSearchRefusal(t *testing.T) {
	f := cliTest(t)
	cwd, execution := t.TempDir(), cliExec()
	execution.ConfigDir = t.TempDir() // the profile the hub warms and starts new conversations in
	if err := f.n.assistantWarm(cwd, "claude", execution); err != nil {
		t.Fatal(err)
	}
	spare := func() *nodeassistant.Process {
		f.n.mu.Lock()
		defer f.n.mu.Unlock()
		return f.n.processes.Spare()
	}
	stale := spare()
	t.Cleanup(stale.Stop)
	f.n.noteToolSearchRefused("claude", nowOf(stale).Model.Model, stale.StartedWith().Endpoint)
	if got := f.n.adoptSpareFor(cwd, "claude", "", &execution.ConfigDir, execution); got != nil {
		t.Fatal("a spare started with tool search on was adopted after its endpoint refused it")
	}
	if err := f.n.assistantWarm(cwd, "claude", execution); err != nil {
		t.Fatal(err)
	}
	fresh := spare()
	if fresh == nil || fresh == stale || !fresh.StartedWith().ToolSearchOff {
		t.Fatalf("the stale spare was kept (same %v), or its replacement has tool search on", fresh == stale)
	}
	t.Cleanup(fresh.Stop)
	cliWait(t, "the stale spare to stop", func() bool { return !stale.Alive() })
	if got := f.n.adoptSpareFor(cwd, "claude", "", &execution.ConfigDir, execution); got != fresh {
		t.Fatal("the spare started with every tool loaded was not adopted")
	}
}

// --model on a managed provider behind a gateway is never a tier alias (#10365): the provider's model for that tier,
// or none; plain claude keeps the alias (its own environment resolves it).
func TestManagedAliasModelArg(t *testing.T) {
	for _, tc := range []struct {
		launcher string
		l        *proto.ManagedLauncher
		want     string // "": no --model
	}{
		{"gw", &proto.ManagedLauncher{Name: "gw", Kind: "api", BaseURL: "https://gw.example.com", Model: "route/claude-opus-5-5", OpusModel: "opus"}, "route/claude-opus-5-5"},
		{"bare", &proto.ManagedLauncher{Name: "bare", BaseURL: "https://gw.example.com", Model: "opus"}, ""},
		{"claude", nil, "opus"},
	} {
		t.Run(tc.launcher, func(t *testing.T) {
			f := cliTest(t)
			if tc.l != nil {
				f.fakeLaunch(t)
				f.n.setManaged([]proto.ManagedLauncher{*tc.l})
			}
			execution := cliExec()
			execution.Model = "opus"
			toolSearchStartOf(t, f, tc.launcher, execution)
			cliWait(t, "claude's arguments", func() bool { return f.file("cli-argv") != "" })
			argv := f.file("cli-argv")
			if model := modelswitch.ModelArg(strings.Fields(argv)); model != tc.want {
				t.Fatalf("--model %q, want %q: %s", model, tc.want, argv)
			}
		})
	}
}
