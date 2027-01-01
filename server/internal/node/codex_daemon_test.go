//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask/codexdialog"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A Codex pane on a shared app-server (docs/integrations/codex.md "Sessions on the daemon"): joined on its own, then its messages, async
// answers and approvals go through the protocol; against the synthetic app-server of codex_remote_test.go.

func TestCodexDaemonPaneJoinsAndSendsThroughTheProtocol(t *testing.T) {
	n, f, _, _ := daemonPane(t)
	if route, note := n.codexPool.Route(remoteRaw, n.state, n.codexArgv); route != codexdaemon.RouteTerminal || note == "" {
		t.Fatalf("before joining: %q %q", route, note)
	}
	n.codexPool.JoinPanes(context.Background(), n.codexPool.ObserveExits(&n.codexPanes))
	// A join marks the thread joined before its thread/resume goes out, so approvals sent during the resume are taken:
	// the route alone can say app_server before the app-server has the call (#19483).
	waitFor(t, "joined, its thread/resume at the app-server", func() bool {
		route, _ := n.codexPool.Route(remoteRaw, n.state, n.codexArgv)
		return route == codexdaemon.RouteAppServer && f.Count("thread/resume") > 0
	})
	resume := f.Sent("thread/resume")
	if len(resume) != 1 || resume[0]["threadId"] != remoteRaw {
		t.Fatalf("resume %v", resume)
	}
	for k := range resume[0] {
		if k != "threadId" && k != "excludeTurns" {
			t.Errorf("join overrides the session: %s", k) // no model, cwd, sandbox, instructions
		}
	}
	n.codexPool.JoinPanes(context.Background(), n.codexPool.ObserveExits(&n.codexPanes)) // joined: not again
	time.Sleep(50 * time.Millisecond)
	if f.Count("thread/resume") != 1 {
		t.Errorf("joined twice")
	}
	// A message is a turn on the app-server: nothing goes near the terminal (this node has no host to type into).
	if err := n.sender().Send(context.Background(), remoteRaw, "hello from the phone", nil, inputwire.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	if starts := f.Sent("turn/start"); len(starts) != 1 || inputText(starts[0]) != "hello from the phone" {
		t.Fatalf("turn/start %v", starts)
	}
}

func TestCodexDaemonJoinsActiveThreadsOutsidePanes(t *testing.T) {
	n := remoteTestNode(t)
	withFakeHub(t, n)
	_, first := connectRemoteFixture(t, n, t.TempDir(), "first", remoteRaw)
	f, second := connectRemoteFixture(t, n, t.TempDir(), "second", remoteRaw, remoteOther)
	fixtureNotice(first, agentexec.CodexMessage{Method: "thread/status/changed", Params: agentexec.CodexPayload(json.RawMessage(`{"threadId":"` + remoteRaw + `","status":{"type":"active"}}`))})
	external := threadOf(first, remoteRaw).PublicID()
	f.Responds(func(m string, p map[string]any) (any, bool) {
		return map[string]any{"thread": map[string]any{"id": remoteRaw, "parentThreadId": remoteOther, "status": map[string]any{"type": "active", "activeFlags": []string{"waitingOnApproval"}}}}, m == "thread/read" && p["threadId"] == remoteRaw
	})
	if err := fixtureRefresh(second); err != nil {
		t.Fatal(err)
	}
	f.Mu.Lock()
	f.ResumeRequest = true
	f.Mu.Unlock()
	n.codexPool.JoinPanes(context.Background(), n.codexPool.ObserveExits(&n.codexPanes))
	waitFor(t, "external thread subscribed and child approval replayed", func() bool {
		return n.codexPool.Joined(external) && f.ReplyCount() == 1
	})
	if n.codexPool.Joined(threadOf(second, remoteOther).PublicID()) || len(n.codexPool.Inventory().Joined) != 0 {
		t.Fatal("automatic join subscribed to the idle thread or persisted a join")
	}
	if err := n.codexPool.Attach(context.Background(), threadOf(second, remoteRaw).PublicID()); err == nil {
		t.Fatal("explicit join of a subagent succeeded")
	}
}

// A join the app-server refuses leaves the pane on the terminal, with the reason, and is tried again only later.
func TestCodexDaemonJoinFailure(t *testing.T) {
	n, f, _, _ := daemonPane(t)
	f.Mu.Lock()
	f.Reject = "thread/resume"
	f.Mu.Unlock()
	n.codexPool.JoinPanes(context.Background(), n.codexPool.ObserveExits(&n.codexPanes))
	waitFor(t, "the failure noted", func() bool {
		_, note := n.codexPool.Route(remoteRaw, n.state, n.codexArgv)
		return strings.Contains(note, "接入 app-server 失败")
	})
	n.codexPool.JoinPanes(context.Background(), n.codexPool.ObserveExits(&n.codexPanes))
	time.Sleep(50 * time.Millisecond)
	if f.Count("thread/resume") != 1 {
		t.Errorf("retried at once: %d", f.Count("thread/resume"))
	}
}

// Approvals come as Codex cards with the reason and what "always" allows; a refusal with words declines, and the words go
// into the turn after.
func TestCodexDaemonApprovalCardsAndRefusal(t *testing.T) {
	n, f, _, fh := daemonPane(t)
	no := false
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution {
		return proto.Resolution{Allow: &no, Message: "use the cache"}
	}
	fh.mu.Unlock()
	n.codexPool.JoinPanes(context.Background(), n.codexPool.ObserveExits(&n.codexPanes))
	waitFor(t, "joined", func() bool { return n.codexPool.Joined(remoteRaw) })
	f.Push(map[string]any{"id": 9, "method": "item/commandExecution/requestApproval", "params": map[string]any{
		"threadId": remoteRaw, "itemId": "cmd-9", "command": "/bin/zsh -lc 'curl -sI https://example.com'", "reason": "needs network"}})
	waitFor(t, "the card", func() bool { return len(fh.interactions()) == 1 })
	ix := fh.interactions()[0]
	if ix.Agent != "codex" || ix.ToolName != "Bash" || ix.Summary != "curl -sI https://example.com" || ix.Reason != "needs network" ||
		ix.AlwaysLabel != "本会话不再问这个命令" {
		t.Errorf("card %+v", ix)
	}
	waitFor(t, "declined", func() bool { return f.ReplyCount() == 1 })
	f.Mu.Lock()
	var decision struct {
		Decision string `json:"decision"`
	}
	_ = json.Unmarshal(f.Replies[0].Result, &decision)
	f.Mu.Unlock()
	if decision.Decision != "decline" {
		t.Errorf("decision %q", decision.Decision)
	}
	waitFor(t, "the reason passed on", func() bool { return len(f.Sent("turn/start")) == 1 })
	if text := inputText(f.Sent("turn/start")[0]); !strings.Contains(text, "use the cache") {
		t.Errorf("reason sent as %q", text)
	}
}

// daemonQuestion writes the thread's history: it asks an async question, and then holds more.
func daemonQuestion(t *testing.T, n *Node, more string) string {
	t.Helper()
	dir := filepath.Join(n.home, ".codex", "sessions", time.Now().Format("2006"), time.Now().Format("01"), time.Now().Format("02"))
	path := filepath.Join(dir, "rollout-2026-11-02T10-00-00-"+remoteRaw+".jsonl")
	history := cxToday(strings.Replace(cxMeta, cxID, remoteRaw, 1)+"\n"+cxAsyncCall+more) + "\n"
	if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(path, []byte(history), 0o600)); err != nil {
		t.Fatal(err)
	}
	n.codexPool.Register(filepath.Join(n.home, ".codex"), remoteRaw, path)
	return path
}

// An async question of a joined thread is answered with the reply envelope as a message on the app-server.
func TestCodexDaemonAsyncAnswer(t *testing.T) {
	n, f, _, _ := daemonPane(t)
	old := codexdialog.Poll
	codexdialog.Poll = 10 * time.Millisecond
	t.Cleanup(func() { codexdialog.Poll = old })
	path := daemonQuestion(t, n, "")
	n.codexPool.JoinPanes(context.Background(), n.codexPool.ObserveExits(&n.codexPanes))
	waitFor(t, "joined", func() bool { return n.codexPool.Joined(remoteRaw) })
	cards := n.codexQuestions().Open(context.Background(), "")
	if len(cards) != 1 || !cards[0].Ask.Async {
		t.Fatalf("cards %+v", cards)
	}
	go func() { // the app-server records the reply as the user's message
		for i := 0; i < 200 && len(f.Sent("turn/start")) == 0; i++ {
			time.Sleep(10 * time.Millisecond)
		}
		if s := f.Sent("turn/start"); len(s) > 0 {
			appendLine(t, path, cxUserLine(inputText(s[0])))
		}
	}()
	err := n.codexAnswer(context.Background(), remoteRaw, cards[0].Interaction.ID, proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Blue"}})
	if err != nil {
		t.Fatal(err)
	}
	want := transcript.CodexReplyMessage([]transcript.CodexReply{{QuestionItemID: transcript.QuestionItemID("call_a1", 0), Question: "Which color should the banner be?", Answer: "Blue"}})
	if got := inputText(f.Sent("turn/start")[0]); got != want {
		t.Errorf("sent %q, want %q", got, want)
	}
}

func TestCodexDaemonBusyAnswerSteersWithoutQueueOrTerminal(t *testing.T) {
	for _, mode := range []string{"steer", "explicit interrupt"} {
		t.Run(mode, func(t *testing.T) {
			n, f, c, _ := daemonPane(t)
			method := "turn/steer"
			if mode == "explicit interrupt" {
				method = "turn/start"
			}
			old := codexdialog.Poll
			codexdialog.Poll = 10 * time.Millisecond
			t.Cleanup(func() { codexdialog.Poll = old })
			path := daemonQuestion(t, n, "\n"+`{"type":"event_msg","payload":{"type":"task_started","turn_id":"busy-turn"}}`)
			n.codexPool.JoinPanes(context.Background(), n.codexPool.ObserveExits(&n.codexPanes))
			waitFor(t, "joined", func() bool { return n.codexPool.Joined(remoteRaw) })
			fixtureTurn(c, remoteRaw, "busy-turn")
			cards := n.codexQuestions().Open(context.Background(), "")
			if len(cards) != 1 || !cards[0].Ask.Async {
				t.Fatalf("cards %+v", cards)
			}
			if mode == "explicit interrupt" {
				f.Mu.Lock()
				f.Response = func(name string, _ map[string]any) (any, bool) {
					if name != "turn/interrupt" {
						return nil, false
					}
					fixtureStatus(c, remoteRaw, proto.StatusIdle)
					appendLine(t, path, `{"type":"event_msg","payload":{"type":"turn_aborted"}}`)
					return map[string]any{}, true
				}
				f.Mu.Unlock()
			}
			go func() { // the app-server records the reply as the user's message
				waitFor(t, "native answer submission", func() bool { return len(f.Sent(method)) > 0 })
				if s := f.Sent(method); len(s) > 0 {
					appendLine(t, path, cxUserLine(inputText(s[0])))
				}
			}()
			resolution := proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Blue"}}
			if mode == "explicit interrupt" {
				resolution.Action = "interrupt_and_deliver"
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if !cards[0].Interaction.CanAnswerWorking {
				t.Fatal("joined async card cannot answer while working")
			}
			err := n.answerInteraction(ctx, remoteRaw, cards[0].Interaction.ID, cards[0].Interaction.CreatedAt, resolution, true, true)
			if err != nil {
				t.Fatal(err)
			}
			want := transcript.CodexReplyMessage([]transcript.CodexReply{{QuestionItemID: transcript.QuestionItemID("call_a1", 0), Question: "Which color should the banner be?", Answer: "Blue"}})
			if got := inputText(f.Sent(method)[0]); got != want {
				t.Errorf("sent %q, want %q", got, want)
			}

			wantInterrupt, wantStart, wantSteer := 0, 0, 1
			if mode == "explicit interrupt" {
				wantInterrupt, wantStart, wantSteer = 1, 1, 0
			}
			if f.Count("thread/queue/add") != 0 || f.Count("turn/start") != wantStart || f.Count("turn/interrupt") != wantInterrupt || f.Count("turn/steer") != wantSteer {
				t.Fatal("answer queued, restarted or interrupted the turn")
			}
			_ = n.answerInteraction(ctx, remoteRaw, cards[0].Interaction.ID, cards[0].Interaction.CreatedAt, resolution, true, true)
			if f.Count(method) != 1 {
				t.Fatal("duplicate answer delivery")
			}

		})
	}
}
