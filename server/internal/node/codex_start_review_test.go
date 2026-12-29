//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const reviewPane = "w1:p2"
const reviewPrompt = "Inspect the sample."

func reviewFixture(t *testing.T, f *fakeHerdr, cwd, thread, count string) {
	t.Helper()
	withCodexWaits(t)
	oldWait, oldReview := codexStartWait, codexReviewWait
	codexStartWait, codexReviewWait = 100*time.Millisecond, 5*time.Second
	t.Cleanup(func() { codexStartWait, codexReviewWait = oldWait, oldReview })
	f.reply("agent.get", map[string]any{"agent": agentOf("codex", thread, proto.StatusBlocked, reviewPane, "w1:t2", "w1", cwd, "")})
	f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{map[string]any{"pid": os.Getpid(), "name": "codex"}}}})
	f.after(func(c herdrCall) {
		if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
			f.setScreen(reviewPane, strings.Replace(codexHooksReviewScreen, "8 hooks", count+" hooks", 1))
		}
	})
}

func reviewChoice(ix proto.Interaction, index int) proto.Resolution {
	q := ix.Questions[0]
	return proto.Resolution{Answers: map[string]string{q.Question: q.Options[index].Label}}
}

func TestCodexReviewPreparedOwnerContinues(t *testing.T) {
	n, f, cwd, rf, _ := codexStartSettingsFixture(t)
	reviewFixture(t, f, cwd, remoteRaw, "13")
	hub := withFakeHub(t, n)
	hub.answers(func(ix proto.Interaction) proto.Resolution {
		if ix.SessionID != remoteRaw || !ix.Resumable || !ix.CanCancel || ix.Reversible == nil || *ix.Reversible ||
			!ix.Private || !strings.Contains(ix.Questions[0].Question, "13") || !strings.Contains(ix.Questions[0].Question, "won’t run") {
			t.Errorf("wrong review: %+v", ix)
		}
		if rf.count("turn/start") != 0 || len(f.trace("pane.send_keys", "tab.close")) != 0 {
			t.Error("acted before the owner replied")
		}
		<-time.After(2 * codexStartWait)
		return reviewChoice(ix, 1)
	})
	var steps int
	f.after(func(c herdrCall) {
		if c.Method == "pane.send_keys" {
			if !slices.Equal(keysOf(c), []string{"escape"}) {
				t.Errorf("unexpected keys: %v", keysOf(c))
			}
			f.setScreen(reviewPane, cxLoading)
			steps = 1
		} else if c.Method == "pane.read" && steps > 0 {
			steps++
			if steps == 2 {
				f.setScreen(reviewPane, cxMCP)
			}
			if steps == 3 {
				if rf.count("turn/start") != 0 {
					t.Error("submitted before MCP readiness")
				}
				f.setScreen(reviewPane, cxReady)
			}
		}
	})
	rf.responds(func(method string, p map[string]any) (any, bool) {
		switch method {
		case "mcpServerStatus/list":
			return map[string]any{"data": []any{map[string]any{"name": "persona_reports", "runtimeStatus": "connected", "tools": map[string]any{"report_to_supervisor": map[string]any{}, "todo_decisions": map[string]any{}, "todo_repositories_get": map[string]any{}}}}}, true
		case "thread/start":
			return map[string]any{"thread": map[string]any{"id": remoteRaw}, "model": "example", "reasoningEffort": "low", "sandbox": map[string]any{"type": "readOnly", "networkAccess": true}, "approvalPolicy": "never"}, true
		}
		return nil, false
	})
	argv, err := n.codexReadonlyArgs("codex", []string{"codex"}, proto.ModePlan)
	mustNoErr(t, err)
	s, err := n.startCodex(i18n.With(t.Context(), i18n.En), n.defaultHost().(host.Launcher), cwd, "codex", argv, modelExecution{Model: "example", Effort: "low"}, reviewPrompt, "w1", "", proto.ModePlan)
	mustNoErr(t, err)
	turns := rf.sent("turn/start")
	if s.SessionID != remoteRaw || len(hub.interactions()) != 1 || len(f.trace("pane.send_keys")) != 1 || len(f.trace("tab.close")) != 0 ||
		rf.count("thread/start") != 1 || len(turns) != 1 || turns[0]["threadId"] != remoteRaw || turns[0]["sandboxPolicy"].(map[string]any)["type"] != "readOnly" {
		t.Fatalf("session %v turns %v keys %v", s, turns, f.trace("pane.send_keys"))
	}
}

func TestCodexReviewOrdinaryStartReceipt(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		t.Run(map[bool]string{true: "terminal", false: "owner"}[terminal], func(t *testing.T) {
			n, f := stalledCodexNode(t)
			cwd := filepath.Join(n.home, "proj")
			reviewFixture(t, f, cwd, "", "8")
			hub := withFakeHub(t, n)
			key := proto.NewStartIdempotencyKey(time.Now())
			params := map[string]any{"cwd": cwd, "launcher": "codex", "permission_mode": "plan", "prompt": reviewPrompt, "idempotency_key": key, "op_id": key, "todo_creation_id": "sample-todo"}
			files := make(chan codexStartFile, 2)
			ready := func() {
				writeWaitRollout(t, n.home, cwd, startThread, time.Now(), reviewPrompt)
				f.setScreen(reviewPane, "› "+reviewPrompt+"\n\n"+cxReady)
			}
			f.after(func(c herdrCall) {
				if c.Method == "pane.send_input" {
					if path := codexStartFilePath(str(c.Params["text"])); path != "" {
						b, _ := os.ReadFile(path)
						var file codexStartFile
						_ = json.Unmarshal(b, &file)
						files <- file
					}
				}
				if c.Method == "pane.send_keys" {
					if !slices.Equal(keysOf(c), []string{"escape"}) || terminal {
						t.Errorf("wrong keys: %v", keysOf(c))
					}
					ready()
				}
			})
			hub.answers(func(ix proto.Interaction) proto.Resolution {
				st, err := n.startRequestStatus(t.Context(), key)
				if err != nil || st.State != proto.StartStatusPending || !strings.Contains(ix.Questions[0].Question, "8") {
					t.Errorf("status=%+v err=%v question=%+v", st, err, ix)
				}
				duplicate, stop := context.WithTimeout(t.Context(), 25*time.Millisecond)
				defer stop()
				if _, err := requestCtx(t, duplicate, n, "session.start", params); err == nil {
					t.Error("duplicate start did not wait for the original receipt")
				}
				if terminal {
					ready()
					// A late click in the app must not type into the composer.
				}
				return reviewChoice(ix, 1)
			})
			for i := 0; i < 2; i++ {
				res, err := request(t, n, "session.start", params)
				mustNoErr(t, err)
				if s := decodeSessions(t, []any{res["session"]})[0]; s.SessionID != startThread {
					t.Fatalf("session: %+v", s)
				}
			}
			st, err := n.startRequestStatus(t.Context(), key)
			state, _ := n.state.get(startThread)
			if len(files) != 1 {
				t.Fatalf("launched %d times", len(files))
			}
			file := <-files
			if err != nil || st.State != proto.StartStatusStarted || st.SessionID.String() != startThread || state.AppMode != proto.ModePlan || state.StartOpID != string(key) ||
				file.Prompt != reviewPrompt || !strings.Contains(strings.Join(file.Argv, " "), "read-only") || len(f.trace("tab.create")) != 1 ||
				len(f.trace("pane.send_keys")) != map[bool]int{true: 0, false: 1}[terminal] || len(hub.interactions()) != 1 {
				t.Fatalf("result=%+v err=%v mode=%v file=%v trace=%v", st, err, state.AppMode, file.Argv, f.trace("tab.create", "pane.send_keys"))
			}
			for _, call := range f.trace("pane.send_input", "agent.prompt") {
				if strings.Contains(call, reviewPrompt) {
					t.Fatalf("retyped task: %s", call)
				}
			}
		})
	}
}

func TestCodexReviewRejectsStaleOrAutomaticAnswers(t *testing.T) {
	for _, tc := range []string{"changed", "process", "delegate", "cancel", "timeout", "lost reply"} {
		t.Run(tc, func(t *testing.T) {
			n, f := stalledCodexNode(t)
			cwd := filepath.Join(n.home, "proj")
			reviewFixture(t, f, cwd, "", "13")
			codexReviewWait = 300 * time.Millisecond
			hub := withFakeHub(t, n)
			hub.answers(func(ix proto.Interaction) proto.Resolution {
				pick := reviewChoice(ix, 1)
				switch tc {
				case "changed":
					f.setScreen(reviewPane, codexHooksReviewScreen)
				case "process":
					f.reply("agent.get", map[string]any{"agent": agentOf("claude", "", proto.StatusIdle, reviewPane, "w1:t2", "w1", cwd, "")})
				case "delegate":
					pick.AnsweredBy = proto.AnsweredByAssistant
				case "cancel":
					return proto.Resolution{Cancel: true}
				case "timeout":
					return proto.Resolution{Dismiss: true}
				case "lost reply":
					f.reply("pane.send_keys", herdrFail{Code: "unavailable", Message: "lost"})
				}
				return pick
			})
			_, err := request(t, n, "session.start", map[string]any{"cwd": cwd, "launcher": "codex", "prompt": reviewPrompt})
			want := proto.CodeAgentStartStalled
			if tc == "lost reply" || tc == "process" {
				want = proto.CodeStartOutcomeUnknown
			}
			if rpcCode(err) != want || len(hub.interactions()) != 1 {
				t.Fatalf("got %v, cards=%v", err, hub.interactions())
			}
			if len(f.trace("pane.send_keys")) != map[bool]int{true: 1}[tc == "lost reply"] || len(f.trace("tab.close", "pane.close")) != map[bool]int{true: 1}[want == proto.CodeAgentStartStalled] {
				t.Fatalf("actions %v", f.trace("pane.send_keys", "tab.close", "pane.close"))
			}
		})
	}
}

func TestCodexReviewReconnectKeepsOccurrence(t *testing.T) {
	n, _ := testNode(t)
	n.keeperState = newAssistantKeeper()
	next, _ := testNode(t)
	first := withFakeHub(t, n)
	second := withFakeHub(t, next)
	next.share.Store(n.switches())
	first.answers(func(ix proto.Interaction) proto.Resolution {
		next.switches().receive(next)
		n.peer.Close(rpc.ErrClosed)
		return proto.Resolution{}
	})
	second.answers(func(ix proto.Interaction) proto.Resolution { return reviewChoice(ix, 1) })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	frame := codexstart.PauseReview(codexHooksReviewScreen, codexHooksReview(ctx)).(*codexstart.Review)
	ix := codexReviewCard(ctx, frame, remoteRaw, "")
	res := n.askCodexReview(ctx, ix)
	got := second.interactions()
	if len(first.interactions()) != 1 || len(got) != 1 || got[0].ID != ix.ID || !got[0].CreatedAt.Equal(ix.CreatedAt) || res.Answers[ix.Questions[0].Question] != ix.Questions[0].Options[1].Label {
		t.Fatalf("reconnect: %v %v", got, res)
	}
}

func TestCodexReviewTerminalDismissesOutstandingQuestion(t *testing.T) {
	n, f := stalledCodexNode(t)
	cwd := filepath.Join(n.home, "proj")
	reviewFixture(t, f, cwd, "", "13")
	hub := withFakeHub(t, n)
	done := make(chan struct{})
	defer close(done)
	hub.answers(func(ix proto.Interaction) proto.Resolution {
		f.setScreen(reviewPane, cxReady)
		<-done
		return reviewChoice(ix, 1)
	})
	out, err := request(t, n, "session.start", map[string]any{"launcher": "codex", "cwd": cwd})
	mustNoErr(t, err)
	s := decodeSessions(t, []any{out["session"]})[0]
	if !isCodexWaitID(s.SessionID) || len(f.trace("pane.send_keys", "tab.close")) != 0 {
		t.Fatalf("wrong session or actions: %+v", s)
	}
	until := time.After(2 * time.Second)
	for {
		hub.mu.Lock()
		withdrawals := slices.Clone(hub.byEvent["interaction.cancel"])
		hub.mu.Unlock()
		if len(withdrawals) == 1 && strings.Contains(withdrawals[0], hub.interactions()[0].ID) {
			break
		}
		select {
		case <-until:
			t.Fatalf("pending question not withdrawn: %v", withdrawals)
		case <-time.After(time.Millisecond):
		}
	}
}

func TestCodexReviewPreparedTerminalResolution(t *testing.T) {
	for _, tc := range []string{"ready", "used", "cancel"} {
		t.Run(tc, func(t *testing.T) {
			n, f, cwd, rf, _ := codexStartSettingsFixture(t)
			reviewFixture(t, f, cwd, remoteRaw, "8")
			hub := withFakeHub(t, n)
			hub.answers(func(ix proto.Interaction) proto.Resolution {
				if tc == "cancel" {
					return reviewChoice(ix, 2)
				}
				if tc == "used" {
					rf.responds(func(method string, p map[string]any) (any, bool) {
						return map[string]any{"data": []any{map[string]any{"id": "existing"}}}, method == "thread/turns/list"
					})
				}
				f.setScreen(reviewPane, cxReady)
				return reviewChoice(ix, 0)
			})
			s, err := n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", []string{"codex"}, modelExecution{Model: "example", Effort: "low"}, reviewPrompt, "w1", "", "")
			switch tc {
			case "ready":
				if err != nil || s.SessionID != remoteRaw || rf.count("turn/start") != 1 {
					t.Fatalf("resume %v %v", s, err)
				}
			case "used":
				if rpcCode(err) != proto.CodeStartOutcomeUnknown || rf.count("turn/start") != 0 || len(f.trace("tab.close")) != 0 {
					t.Fatalf("disturbed a used start: %v", err)
				}
			case "cancel":
				if rpcCode(err) != proto.CodeAgentStartStalled || rf.count("turn/start") != 0 || rf.count("thread/unsubscribe") != 1 || len(f.trace("tab.close")) != 1 {
					t.Fatalf("cancel: %v", err)
				}
			}
			if len(f.trace("pane.send_keys")) != 0 {
				t.Error("unexpected keys")
			}
		})
	}
}

// Drive the Orca socket adapter through the same session.start a task uses.
// The fake only materializes the CLI's argv prompt after Escape.
func TestCodexReviewOrcaReadOnlyTask(t *testing.T) {
	withCodexWaits(t)
	f := newOrcaCodexPreferenceFixture(t, map[string][]string{"codex": {"codex"}})
	n := f.n
	h := n.hosts.Get(host.Orca).(*orcaHost)
	procs := &fakeProcs{}
	h.scan = procs.scan
	hub := withFakeHub(t, n)
	var launched, continued atomic.Int32
	hub.answers(func(ix proto.Interaction) proto.Resolution {
		if continued.Load() != 0 {
			t.Error("key before owner consent")
		}
		return reviewChoice(ix, 1)
	})
	f.o.Handle("terminal.read", func(p map[string]any) any {
		text := strings.Replace(codexHooksReviewScreen, "8 hooks", "13 hooks", 1)
		if continued.Load() != 0 {
			text = "› " + orcaCodexPreferencePrompt + "\n\n" + cxReady
		}
		return orcaRead(text, "")
	})
	f.o.Handle("terminal.send", func(p map[string]any) any {
		text := str(p["text"])
		if text == "\x1b" {
			if p["expectedIncarnationId"] != "inc_1" {
				t.Errorf("unfenced write: %v", p)
			}
			continued.Add(1)
			f.recordError(f.completeRollout())
			clearRolloutCache(filepath.Join(f.home, ".codex"))
		} else {
			launched.Add(1)
			f.recordError(f.capture(text))
			procs.set("tab_1:leaf_1", orca.NewProc(os.Getpid(), "codex", f.cwd, time.Now(), procStartMark(os.Getpid())))
		}
		return map[string]any{"send": map[string]any{"handle": p["terminal"], "accepted": true, "bytesWritten": len(text)}}
	})
	key := proto.NewStartIdempotencyKey(time.Now())
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	res, err := requestCtx(t, ctx, n, "session.start", map[string]any{"launcher": "codex", "permission_mode": "plan", "cwd": f.cwd, "prompt": orcaCodexPreferencePrompt, "idempotency_key": key, "op_id": key})
	mustNoErr(t, err)
	if s := decodeSessions(t, []any{res["session"]})[0]; s.SessionID != startThread || launched.Load() != 1 || continued.Load() != 1 || len(hub.interactions()) != 1 || len(f.handlerErrors) != 0 {
		t.Fatalf("session=%v launches=%d choices=%d errors=%v", s, launched.Load(), continued.Load(), f.handlerErrors)
	}
	if st, _ := n.state.get(startThread); st.AppMode != proto.ModePlan || st.StartOpID != string(key) {
		t.Fatalf("mode=%s op=%s", st.AppMode, st.StartOpID)
	}
	assertNoOrcaSettingsMutations(t, f.o)
}
