package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/echomatch"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// echoItems parses Claude Code transcript lines the way the node serves them.
func echoItems(t *testing.T, lines ...string) []proto.Item {
	t.Helper()
	var meta transcript.Meta
	var out []proto.Item
	for i, l := range lines {
		out = append(out, transcript.ParseLine(i+1, []byte(l), &meta)...)
	}
	return out
}

func userLine(uuid string, at time.Time, content string) string {
	b, _ := json.Marshal(content)
	return fmt.Sprintf(`{"type":"user","uuid":%q,"timestamp":%q,"message":{"role":"user","content":%s}}`, uuid, at.UTC().Format(time.RFC3339Nano), b)
}

func userBlocks(uuid string, at time.Time, blocks string) string {
	return fmt.Sprintf(`{"type":"user","uuid":%q,"timestamp":%q,"message":{"role":"user","content":%s}}`, uuid, at.UTC().Format(time.RFC3339Nano), blocks)
}

func queuedLine(uuid string, at time.Time, prompt string) string {
	b, _ := json.Marshal(prompt)
	return fmt.Sprintf(`{"type":"attachment","uuid":%q,"timestamp":%q,"attachment":{"type":"queued_command","prompt":%s,"commandMode":"prompt","origin":{"kind":"human"}}}`, uuid, at.UTC().Format(time.RFC3339Nano), b)
}

func assistantLine(uuid string, at time.Time, text string) string {
	b, _ := json.Marshal(text)
	return fmt.Sprintf(`{"type":"assistant","uuid":%q,"timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":%s}]}}`, uuid, at.UTC().Format(time.RFC3339Nano), b)
}

func echoTurnEndLine(at time.Time) string {
	return fmt.Sprintf(`{"type":"system","subtype":"turn_duration","uuid":"turn-end","parentUuid":"older","timestamp":%q,"durationMs":1000}`, at.UTC().Format(time.RFC3339Nano))
}

func appendEchoTestLine(t *testing.T, path, line string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

func tagsOf(items []proto.Item) map[string]string {
	out := map[string]string{}
	for _, it := range items {
		if it.ClientMsgID != "" {
			out[it.ID] = it.ClientMsgID
		}
	}
	return out
}

func sameTags(t *testing.T, got []proto.Item, want map[string]string) {
	t.Helper()
	g := tagsOf(got)
	if len(g) != len(want) {
		t.Fatalf("tags %v, want %v", g, want)
	}
	for id, c := range want {
		if g[id] != c {
			t.Fatalf("tags %v, want %v", g, want)
		}
	}
}

type echoHub struct {
	mu     sync.Mutex
	echoes []transcriptindex.EchoRecord
}

func (h *echoHub) got() []transcriptindex.EchoRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]transcriptindex.EchoRecord(nil), h.echoes...)
}

func withEchoHub(t *testing.T, n *Node) *echoHub {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	end := &echoHub{}
	hub.OnEvent = func(event string, params json.RawMessage) {
		if event != "session.echo" {
			return
		}
		var r transcriptindex.EchoRecord
		_ = json.Unmarshal(params, &r)
		end.mu.Lock()
		end.echoes = append(end.echoes, r)
		end.mu.Unlock()
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = n.peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = n2hW.Close(); _ = h2nW.Close() })
	return end
}

func pageItems(t *testing.T, n *Node, id string) []proto.Item {
	t.Helper()
	res, err := request(t, n, "session.items", map[string]any{"session_id": id, "limit": 50})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res["items"])
	var items []proto.Item
	_ = json.Unmarshal(b, &items)
	return items
}

// End to end on the node: a send into a Claude pane (the fake herdr's prompt makes Claude write the line) is tied to
// that line in pages, and the hub is told what was expected and what was found. A node started again knows nothing
// until the hub hands its records back (session.echoes): then the same page carries the id again, and a message it
// was still waiting for when it stopped is found.
func TestEchoTiesAnImageOnlyClaudeStart(t *testing.T) {
	n, fake, home := herdrNode(t)
	n.claudeTiming.Grace = 60 * time.Millisecond
	withFirstPromptWaits(t, 500*time.Millisecond, 3*time.Second)
	cwd := mkdir(t, filepath.Join(home, "project"))
	startPane(t, fake, screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi"))
	const image = "aW1hZ2U="
	const clientID = "image-only-start"
	fake.after(func(call herdrCall) {
		if call.Method != "agent.prompt" {
			return
		}
		prompt := str(call.Params["text"])
		if !strings.HasPrefix(prompt, "<attached_images>") || !strings.Contains(prompt, "\npath:") {
			t.Errorf("missing Claude attachment paths in %q", prompt)
		}
		text, _ := json.Marshal(prompt)
		blocks := fmt.Sprintf(`[{"type":"image","source":{"type":"base64","media_type":"image/png","data":%q}},{"type":"text","text":%s}]`, image, text)
		appendTranscript(t, home, cwd, startedID(fake), userBlocks("image-input", time.Now(), blocks))
	})
	if _, err := request(t, n, "session.start", map[string]any{
		"cwd": cwd, "workspace_id": "w1", "client_msg_id": clientID,
		"images": []proto.Image{{Mime: "image/png", Data: image}},
	}); err != nil {
		t.Fatal(err)
	}
	n.firstWait.Wait()
	items := pageItems(t, n, startedID(fake))
	if len(items) == 0 || items[0].ClientMsgID != clientID {
		t.Fatalf("image-only start did not match its transcript: %+v", items)
	}
}

func TestEchoAcrossSendPagesAndRestart(t *testing.T) {
	n, f, home := herdrNode(t)
	cwd := mkdir(t, home+"/proj")
	t0 := time.Now()
	path := writeTranscript(t, home, cwd, sidA, t0, assistantLine("a0", t0.Add(-time.Minute), "上一轮的回答"))
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, ""))
	f.setScreens("w1:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi"))
	n.claudeTiming.Grace = 10 * time.Millisecond
	appendLine := func(line string) {
		fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fh.WriteString(line + "\n")
		fh.Close()
	}
	claudeWrites := true // Claude writes the prompted line at once
	f.after(func(c herdrCall) {
		if c.Method == "agent.prompt" && claudeWrites {
			var p struct {
				Text string `json:"text"`
			}
			b, _ := json.Marshal(c.Params)
			_ = json.Unmarshal(b, &p)
			appendLine(userLine(fmt.Sprintf("u-%d", time.Now().UnixNano()), time.Now(), p.Text))
		}
	})
	hub := withEchoHub(t, n)
	if _, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "把发送流程梳理一遍", "client_msg_id": "m-1"}); err != nil {
		t.Fatal(err)
	}
	items := pageItems(t, n, sidA)
	var mine string
	for _, it := range items {
		if it.ClientMsgID == "m-1" {
			mine = it.ID
		}
	}
	if mine == "" || len(tagsOf(items)) != 1 {
		t.Fatalf("tags %v in %+v", tagsOf(items), items)
	}
	waitFor(t, "the hub to hear of it", func() bool { return len(hub.got()) >= 2 })
	got := hub.got()
	if got[0].Line != "" || got[0].AfterSeq != 1 || got[0].Text != "把发送流程梳理一遍" || got[1].Line != echomatch.LineKey(mine) {
		t.Fatalf("hub heard %+v", got)
	}

	// A second send whose line is written only after the node stopped.
	claudeWrites = false
	if _, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "再补一个测试用例", "client_msg_id": "m-2"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the second record", func() bool { return len(hub.got()) >= 3 })
	kept := hub.got()

	n2, f2, _ := herdrNode(t)
	n2.home = home
	seedAgents(t, n2, f2, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, ""))
	appendLine(userLine("late", time.Now(), "再补一个测试用例"))
	if got := pageItems(t, n2, sidA); len(tagsOf(got)) != 0 {
		t.Fatalf("a new node tagged %v before it was told", tagsOf(got))
	}
	if _, err := request(t, n2, "session.echoes", map[string]any{"echoes": kept}); err != nil {
		t.Fatal(err)
	}
	sameTags(t, pageItems(t, n2, sidA), map[string]string{mine: "m-1", "late#0": "m-2"})
}

// A watch pushes the line Claude writes as soon as it takes a message, before the send has returned: that push must
// already carry the client_msg_id. It used to be expected only after the send, so the one push of the line went out
// without it and the app's "sending" bubble waited for a page (#4855).
func TestEchoTagsThePushOfALineWrittenWhileTyping(t *testing.T) {
	n, f, home := herdrNode(t)
	cwd := mkdir(t, home+"/proj")
	t0 := time.Now()
	path := writeTranscript(t, home, cwd, sidA, t0, assistantLine("a0", t0.Add(-time.Minute), "上一轮的回答"))
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, ""))
	f.setScreens("w1:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi"))
	n.claudeTiming.Grace = 10 * time.Millisecond
	hub := withHub(t, n)
	if err := n.WatchFor(context.Background(), sidA, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.unwatch(sidA) })
	f.after(func(c herdrCall) {
		if c.Method != "agent.prompt" {
			return
		}
		fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = fh.WriteString(userLine("u-typed", time.Now(), "把发送流程梳理一遍") + "\n")
		fh.Close()
		// the send is still on its way when the watch reads the line (it ticks every 250 ms)
		deadline := time.Now().Add(3 * time.Second)
		for !hasText(hub, "把发送流程梳理一遍") && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
	})
	if _, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "把发送流程梳理一遍", "client_msg_id": "m-1"}); err != nil {
		t.Fatal(err)
	}
	for _, it := range hub.got() {
		if it.Text == "把发送流程梳理一遍" {
			if it.ClientMsgID != "m-1" {
				t.Fatalf("the line was pushed with client_msg_id %q, want m-1", it.ClientMsgID)
			}
			return
		}
	}
	t.Fatal("the line written while typing was never pushed")
}

// A send that surely did not reach the pane leaves no record: a later line with the same words is not tied to it.
func TestEchoForgetsASendThatFailed(t *testing.T) {
	n := &Node{}
	err := n.messages().Send(sidA, "m-x", "继续", 0, stream.Position{}, func() error { return fmt.Errorf("pane gone") })
	if err == nil {
		t.Fatal("the send's error was lost")
	}
	if _, ok := n.echoes.Record(sidA, "m-x"); ok {
		t.Fatal("a failed send is still expected")
	}
	if err := n.messages().Send(sidA, "m-y", "继续", 0, stream.Position{}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.echoes.Record(sidA, "m-y"); !ok {
		t.Fatal("a send that went out is not expected")
	}
}

func TestHeldEchoStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change string
		want   proto.SessionEchoState
	}{
		{name: "idle after the turn ended", want: proto.EchoKnownUnseen},
		{name: "idle but the turn ended before the send", change: "before", want: proto.EchoUnknown},
		{name: "idle but the turn ended at the send time", change: "equal", want: proto.EchoUnknown},
		{name: "idle without a recorded turn end", change: "no end", want: proto.EchoUnknown},
		{name: "agent still working", change: "working", want: proto.EchoUnknown},
		{name: "another turn started", change: "open", want: proto.EchoUnknown},
		{name: "agent no longer live", change: "offline", want: proto.EchoUnknown},
		{name: "known unseen after restart", change: "restored", want: proto.EchoKnownUnseen},
		{name: "seen outside latest turns", change: "seen", want: proto.EchoSeen},
		{name: "no record", change: "missing", want: proto.EchoUnknown},
		{name: "another session", change: "other", want: proto.EchoUnknown},
		{name: "forgotten", change: "forgotten", want: proto.EchoUnknown},
		{name: "runtime without a tie", change: "runtime", want: proto.EchoUnknown},
		{name: "expired matching window", change: "old", want: proto.EchoUnknown},
		{name: "queued or accepted", change: "accepted", want: proto.EchoUnknown},
		{name: "in flight", change: "active", want: proto.EchoUnknown},
		{name: "incomplete transcript line", change: "partial", want: proto.EchoUnknown},
		{name: "rewritten transcript", change: "rewritten", want: proto.EchoUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home := herdrNode(t)
			cwd := mkdir(t, home+"/proj")
			now := time.Now()
			path := writeTranscript(t, home, cwd, sidA, now, userLine("older", now.Add(-time.Minute), "hello"))
			base := n.messages().Base(sidA)
			r := transcriptindex.EchoRecord{SessionID: sidA, ClientMsgID: "m1", Text: "hello", SentAt: now, In: base.In(), AfterSeq: base.Seq(), History: base.History()}
			ended := now.Add(time.Second)
			switch tc.change {
			case "before":
				ended = now.Add(-time.Second)
			case "equal":
				ended = now
			}
			if tc.change != "no end" {
				appendEchoTestLine(t, path, echoTurnEndLine(ended))
			}
			params := map[string]any{"session_id": sidA, "client_msg_id": "m1"}
			switch tc.change {
			case "seen":
				appendEchoTestLine(t, path, userLine("landed", now, "hello"))
				for i := range 6 {
					appendEchoTestLine(t, path, userLine(fmt.Sprintf("later-%d", i), now, "other"))
				}
			case "open":
				appendEchoTestLine(t, path, userLine("new-turn", now.Add(2*time.Second), "other"))
			case "other":
				params["session_id"] = sidB
			case "runtime":
				r.In = transcriptindex.EchoInRuntime
			case "old":
				r.SentAt = now.Add(-transcriptindex.EchoWithin - time.Minute)
			case "accepted":
				r.Accepted = true
			case "active":
				started, release := make(chan struct{}), make(chan struct{})
				defer close(release)
				go func() {
					_ = n.execution().Deliveries().Once("m1", func() error { close(started); <-release; return nil })
				}()
				<-started
			case "partial":
				file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, err = file.WriteString(`{"type":"user"`)
				file.Close()
				if err != nil {
					t.Fatal(err)
				}
			case "rewritten":
				replacement := userLine("replacement", now, "new history") + "\n" + echoTurnEndLine(ended) + "\n"
				if err := os.WriteFile(path, []byte(replacement), 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.change {
			case "missing":
			case "restored":
				n, f, _ = herdrNode(t)
				n.home = home
				if _, err := request(t, n, "session.echoes", map[string]any{"echoes": []transcriptindex.EchoRecord{r}}); err != nil {
					t.Fatal(err)
				}
			default:
				n.echoes.Expect(r)
			}
			if tc.change == "forgotten" {
				n.echoes.Forget(sidA, "m1")
			}
			if tc.change != "offline" {
				status := proto.StatusIdle
				if tc.change == "working" {
					status = proto.StatusWorking
				}
				seedAgents(t, n, f, claudeAgent(sidA, status, "w1:p1", "w1:t1", "w1", cwd, ""))
			}
			out, err := request(t, n, proto.MethodSessionEchoStatus, params)
			if err != nil || out["state"] != string(tc.want) {
				t.Fatalf("status %v, error %v, want %s", out, err, tc.want)
			}
		})
	}
}

func TestHeldEchoStatusWaitsForCodexTurnEnd(t *testing.T) {
	n, f, home := herdrNode(t)
	cwd := mkdir(t, home+"/proj")
	now := time.Now()
	writeRollout(t, home, sidA, cwd, now, now, event("task_started"))
	seedAgents(t, n, f, agentOf("codex", sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, ""))
	base := n.messages().Base(sidA)
	n.echoes.Expect(transcriptindex.EchoRecord{SessionID: sidA, ClientMsgID: "m1", Text: "hello", SentAt: now,
		In: base.In(), AfterSeq: base.Seq(), History: base.History()})
	params := map[string]any{"session_id": sidA, "client_msg_id": "m1"}
	check := func(want proto.SessionEchoState) {
		t.Helper()
		out, err := request(t, n, proto.MethodSessionEchoStatus, params)
		if err != nil || out["state"] != string(want) {
			t.Fatalf("status %v, error %v, want %s", out, err, want)
		}
	}
	check(proto.EchoUnknown)
	path := n.TranscriptPath(sidA)
	eventAt := func(kind string, at time.Time) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":%q}}`, at.UTC().Format(time.RFC3339Nano), kind)
	}
	appendEchoTestLine(t, path, eventAt("task_complete", now.Add(-time.Second)))
	check(proto.EchoUnknown)
	appendEchoTestLine(t, path, eventAt("task_started", now))
	appendEchoTestLine(t, path, eventAt("task_complete", now.Add(time.Second)))
	check(proto.EchoKnownUnseen)
	appendEchoTestLine(t, path, eventAt("task_started", now.Add(2*time.Second)))
	check(proto.EchoUnknown)
}

func TestHeldEchoGuardedSendReplacesOnlyUnseenAttempt(t *testing.T) {
	for _, name := range []string{"unseen", "line appeared after status check", "agent started a turn while the retry waited"} {
		t.Run(name, func(t *testing.T) {
			n, f, home := herdrNode(t)
			cwd := mkdir(t, home+"/proj")
			now := time.Now()
			path := writeTranscript(t, home, cwd, sidA, now, assistantLine("older", now, "previous answer"))
			seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, ""))
			f.setScreens("w1:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi"))
			n.claudeTiming.Grace = 10 * time.Millisecond
			f.reply("agent.prompt", herdrFail{Code: "server_error", Message: "host reply lost"})
			p := map[string]any{"session_id": sidA, "text": "hello", "client_msg_id": "m1"}
			for range 2 {
				if _, err := request(t, n, "session.send", p); !sessionexec.MaybeDelivered(err) {
					t.Fatalf("ordinary send should return the cached ambiguous reply, got %v", err)
				}
			}
			appendEchoTestLine(t, path, echoTurnEndLine(time.Now()))
			out, err := request(t, n, proto.MethodSessionEchoStatus, p)
			if err != nil || out["state"] != string(proto.EchoKnownUnseen) {
				t.Fatalf("status %v, error %v", out, err)
			}
			if name == "agent started a turn while the retry waited" {
				unlock := sync.OnceFunc(n.execution().Writes().Take(sidA))
				defer unlock()
				done := make(chan error, 1)
				go func() {
					_, err := request(t, n, proto.MethodSessionSendUnseen, p)
					done <- err
				}()
				waitFor(t, "the retry to wait for input", func() bool {
					_, canRetry := n.execution().Deliveries().Completed("m1")
					return !canRetry
				})
				a := n.panes.View().Agent(sidA)
				a.AgentStatus = proto.StatusWorking
				seedLiveAgent(n, sidA, a)
				unlock()
				if err := <-done; runtimeextras.RPCCode(err) != proto.CodeEchoUnconfirmed {
					t.Fatalf("guarded retry while working: %v", err)
				}
				if _, err := request(t, n, "session.send", p); !sessionexec.MaybeDelivered(err) {
					t.Fatalf("the ambiguous send receipt changed: %v", err)
				}
				if calls := callsOf(f, "agent.prompt"); len(calls) != 1 {
					t.Fatalf("prompted %d times, want 1", len(calls))
				}
				return
			}
			seen := name == "line appeared after status check"
			if seen {
				appendEchoTestLine(t, path, userLine("late", time.Now(), "hello"))
			}
			f.reply("agent.prompt", map[string]any{})
			if _, err := request(t, n, proto.MethodSessionSendUnseen, p); err != nil {
				t.Fatalf("guarded retry: %v", err)
			}
			_, err = request(t, n, proto.MethodSessionSendUnseen, p)
			want := 1
			if seen {
				if err != nil {
					t.Fatalf("seen reply: %v", err)
				}
			} else {
				want = 2
				var re *rpc.Error
				if !errors.As(err, &re) || re.Code != proto.CodeEchoUnconfirmed {
					t.Fatalf("repeat after acceptance: %v", err)
				}
			}
			if calls := callsOf(f, "agent.prompt"); len(calls) != want {
				t.Fatalf("prompted %d times, want %d", len(calls), want)
			}
		})
	}
}
