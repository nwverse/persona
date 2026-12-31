package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

// The background supervisor's rounds (#7315, assistant_round.go). The transcripts below are reduced to what Claude Code
// 2.1.322 writes and ParseRoundAnchor reads.

const roundConversation = "7c1e2d3f-4a5b-4c6d-8e7f-901a2b3c4d5e"

// roundLines builds a transcript's lines.
type roundLines struct {
	lines   []string
	version string
}

func (l *roundLines) add(v map[string]any) *roundLines {
	if _, set := v["version"]; !set && l.version != "" {
		v["version"] = l.version
	}
	raw, _ := json.Marshal(v)
	l.lines = append(l.lines, string(raw))
	return l
}

func roundParent(p string) any {
	if p == "" {
		return nil
	}
	return p
}

// user is a message someone wrote (text), hanging from parent.
func (l *roundLines) user(uuid, parent, text string) *roundLines {
	return l.add(map[string]any{"type": "user", "uuid": uuid, "parentUuid": roundParent(parent), "sessionId": roundConversation,
		"message": map[string]any{"role": "user", "content": text}})
}

// result is a tool's result going back to the model.
func (l *roundLines) result(uuid, parent string) *roundLines {
	return l.add(map[string]any{"type": "user", "uuid": uuid, "parentUuid": roundParent(parent), "message": map[string]any{"role": "user",
		"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": "ok"}}}})
}

// reply is an answer of the model's that stopped for stop ("end_turn", "tool_use").
func (l *roundLines) reply(uuid, parent, stop string) *roundLines {
	return l.add(map[string]any{"type": "assistant", "uuid": uuid, "parentUuid": roundParent(parent), "message": map[string]any{"role": "assistant",
		"content": []any{map[string]any{"type": "text", "text": "好"}}, "stop_reason": stop}})
}

func (l *roundLines) turnEnd(uuid, parent string) *roundLines {
	return l.add(map[string]any{"type": "system", "subtype": "turn_duration", "uuid": uuid, "parentUuid": roundParent(parent)})
}

// roundStarted is a conversation's start turn (u0 → a0, the anchor) and n rounds hanging from a0.
func roundStarted(version string, rounds int) *roundLines {
	l := &roundLines{version: version}
	l.user("u0", "", "这是后台督办对话。回一句「好」就结束。").reply("a0", "u0", "end_turn").turnEnd("t0", "a0")
	for i := 1; i <= rounds; i++ {
		r := fmt.Sprintf("r%d", i)
		l.user(r, "a0", "📋 督办 "+r).reply(r+"a", r, "end_turn").turnEnd(r+"t", r+"a")
	}
	return l
}

func (l *roundLines) write(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(l.lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The anchor is the end of the first turn on the chain Claude Code resumes, or none.
func TestRoundAnchor(t *testing.T) {
	withTool := &roundLines{version: "2.1.322"}
	withTool.user("u0", "", "start").reply("a0", "u0", "tool_use").result("x0", "a0").reply("a1", "x0", "end_turn").turnEnd("t0", "a1").
		user("r1", "a1", "📋 round").reply("r1a", "r1", "end_turn")
	sidechain := roundStarted("2.1.322", 0)
	sidechain.add(map[string]any{"type": "assistant", "uuid": "side", "parentUuid": "a0", "isSidechain": true,
		"message": map[string]any{"role": "assistant", "content": []any{}, "stop_reason": "end_turn"}})
	sidechain.user("r1", "a0", "📋 round").reply("r1a", "r1", "end_turn")
	compacted := roundStarted("2.1.322", 2)
	compacted.add(map[string]any{"type": "system", "subtype": "compact_boundary", "uuid": "cb", "parentUuid": nil, "logicalParentUuid": "r2a"}).
		add(map[string]any{"type": "user", "uuid": "cs", "parentUuid": "cb", "isCompactSummary": true, "message": map[string]any{"role": "user", "content": "summary"}}).
		user("r3", "cs", "📋 round 3").reply("r3a", "r3", "end_turn")
	unanswered := &roundLines{version: "2.1.322"}
	unanswered.user("u0", "", "start").reply("a0", "u0", "tool_use").result("x0", "a0")
	meta := &roundLines{version: "2.1.322"}
	meta.add(map[string]any{"type": "user", "uuid": "m0", "parentUuid": nil, "isMeta": true, "message": map[string]any{"role": "user", "content": "caveat"}}).
		user("u0", "m0", "start").reply("a0", "u0", "end_turn").user("r1", "a0", "📋 round").reply("r1a", "r1", "end_turn")
	broken := roundStarted("2.1.322", 1)
	broken.user("r2", "gone", "📋 round 2").reply("r2a", "r2", "end_turn")
	owner := roundStarted("2.1.322", 2)
	owner.user("o1", "r2t", "a question of the owner's").reply("o1a", "o1", "end_turn") // a plain resume of the latest round
	for _, c := range []struct {
		name  string
		lines *roundLines
		want  string
	}{
		{"a plain start turn", roundStarted("2.1.322", 0), "a0"},
		{"a start turn with a tool call: its end", withTool, "a1"},
		{"a subagent's line is not the conversation's", sidechain, "a0"},
		{"rounds already branched from it", roundStarted("2.1.322", 3), "a0"},
		{"the owner wrote after the latest round", owner, "a0"},
		{"a meta line before the first message", meta, "a0"},
		{"compacted: the first turn is off the chain", compacted, ""},
		{"the first turn never ended", unanswered, ""},
		{"a chain that does not reach it", broken, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := c.lines.write(t, filepath.Join(t.TempDir(), "t.jsonl"))
			got, err := ParseRoundAnchor(path)
			if err != nil {
				t.Fatal(err)
			}
			st, _ := os.Stat(path)
			if got.Anchor() != c.want || got.Version() != "2.1.322" || got.Size() != st.Size() {
				t.Fatalf("ParseRoundAnchor = %+v, want anchor %q, version 2.1.322, size %d", got, c.want, st.Size())
			}
		})
	}
	if _, err := ParseRoundAnchor(filepath.Join(t.TempDir(), "none.jsonl")); err == nil {
		t.Fatal("a file that is not there has an anchor")
	}
}

// Only Claude Code takes a round: Codex and a guest conversation keep their context, with no anchor read. (Agent
// runtimes never get here: admitAssistant refuses supervision on one before it looks at a round.)
func TestSuperviseRoundOnCodexOrGuestKeepsContext(t *testing.T) {
	var n roundFile
	for _, c := range []struct {
		name  string
		agent string
		guest bool
	}{
		{"codex", "codex", false},
		{"a guest", "claude", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, r := WithSuperviseRound(context.Background())
			if got, _ := r.plan(context.Background(), n, roundConversation, nil, c.agent, c.guest, false); got != "" {
				t.Fatalf("a round: %+v", got)
			}
			if out := r.Answer(map[string]any{}); out["context"] != W123RoundKept || out["why"] != W123RoundWhyUnsupported {
				t.Fatalf("answer %v", out)
			}
		})
	}
	// A live process of another agent's, the same.
	_, r := WithSuperviseRound(context.Background())
	p := NewProcess(agentexec.ProcessStart{Agent: "codex"}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	if got, _ := r.plan(context.Background(), n, roundConversation, p, "claude", false, false); got != "" {
		t.Fatalf("a round on another agent's process: %+v", got)
	}
	if out := r.Answer(map[string]any{}); out["context"] != W123RoundKept || out["why"] != W123RoundWhyUnsupported {
		t.Fatalf("answer %v", out)
	}
	// No round asked for: nothing on the answer, and nothing to set.
	var none *RoundResult
	none.set(W123RoundKept, W123RoundWhyBusy)
	if out := none.Answer(map[string]any{"session_id": "x"}); len(out) != 1 {
		t.Fatalf("answer %v", out)
	}
}

// A Claude Code older than the one --resume-session-at was measured on keeps the context; one whose version is not known
// either (the running process's, then the transcript's, then the machine's).
func TestSuperviseRoundOldClaudeKeepsContext(t *testing.T) {
	for _, c := range []struct {
		name, version, running string
		want                   string
	}{
		{"older", "2.1.300", "", W123RoundWhyUnsupported},
		{"not known", "", "", W123RoundWhyUnsupported},
		{"the running process is newer than its transcript's last line", "2.1.300", "2.1.322", ""},
		{"newer", "2.2.0", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := roundFile(roundStarted(c.version, 1).write(t, filepath.Join(t.TempDir(), "round.jsonl")))
			var p *Process
			if c.running != "" {
				p = NewProcess(agentexec.ProcessStart{Agent: "claude"}, agentexec.ProcessRun{ClaudeVersion: c.running}, modelswitch.Execution{}, nil)
			}
			_, r := WithSuperviseRound(context.Background())
			got, tools := r.plan(context.Background(), n, roundConversation, p, "claude", false, false)
			out := r.Answer(map[string]any{})
			if c.want == "" {
				if got != "a0" || tools != W123RoundToolSet || out["context"] != W123RoundFresh {
					t.Fatalf("%+v %v", got, out)
				}
				return
			}
			if got != "" || out["context"] != W123RoundKept || out["why"] != c.want {
				t.Fatalf("%+v %v", got, out)
			}

		})
	}
}

// A round's process is not compacted when it is let go idle: that would cut the first turn off the chain the next
// round resumes on.
func TestRoundProcessIsNotIdleCompacted(t *testing.T) {
	p := NewProcess(agentexec.ProcessStart{Agent: "claude"}, agentexec.ProcessRun{Context: IdleCompactDefault + 1}, modelswitch.Execution{}, nil)
	if !p.IdleCompactable() {
		t.Fatal("an ordinary long conversation is not compacted")
	}
	p = NewProcess(agentexec.ProcessStart{Agent: "claude", Round: true}, agentexec.ProcessRun{Context: IdleCompactDefault + 1}, modelswitch.Execution{}, nil)
	if p.IdleCompactable() {
		t.Fatal("a round's process is compacted")
	}
}

// The round's answer holds what was decided, its size once read, and nothing else.
func TestRoundResultAnswer(t *testing.T) {
	ctx, r := WithSuperviseRound(context.Background())
	if SuperviseRoundFrom(ctx) != r || SuperviseRoundFrom(context.Background()) != nil {
		t.Fatal("the round is not on its context only")
	}
	if out := r.Answer(map[string]any{"session_id": "x"}); len(out) != 1 {
		t.Fatalf("undecided: %v", out)
	}
	r.sized(1234)
	r.set(W123RoundFresh, "")
	if out := r.Answer(map[string]any{}); out["context"] != W123RoundFresh || out["why"] != nil || out["transcript_bytes"] != int64(1234) {
		t.Fatalf("fresh: %v", out)
	}
	r.set(W123RoundKept, W123RoundWhyNoAnchor)
	if out := r.Answer(map[string]any{}); out["context"] != W123RoundKept || out["why"] != W123RoundWhyNoAnchor {
		t.Fatalf("kept: %v", out)
	}
}

type roundFile string

func (path roundFile) RoundTranscript(string) (RoundAnchor, error) {
	return ParseRoundAnchor(string(path))
}

func (roundFile) InstalledClaude(context.Context) string { return "" }

func TestRoundForkIdentity(t *testing.T) {
	const fork = "9f8e7d6c-5b4a-4321-8765-abcdef012345"
	rows := recordtest.New(map[string]recordtest.Row{roundConversation: {Launcher: "claude", OriginKnown: true, Origin: "conv1", SupervisionInstructions: "rules"}})
	var owner Owner
	if owner.NoteRoundFork(rows, roundConversation, roundConversation) || owner.NoteRoundFork(rows, "", roundConversation) {
		t.Fatal("invalid fork was accepted")
	}
	if !owner.NoteRoundFork(rows, fork, roundConversation) {
		t.Fatal("a distinct supervision fork was rejected")
	}
	if owner.NoteRoundFork(rows, fork, roundConversation) {
		t.Fatal("duplicate registration invalidates the list twice")
	}
	if owner.RoundParent(nil, fork) != roundConversation || new(Owner).RoundParent(rows, fork) != roundConversation {
		t.Fatal("live and persisted parent must agree")
	}
	if st, ok := recordtest.Get(rows, fork); !ok || !st.OriginKnown || st.Origin != "conv1" || st.SupervisionInstructions != "rules" {
		t.Fatalf("inherited state: %+v", st)
	}
}

// The seat must not spend the stop grace period out of the ordinary turn
// budget. Drive the real ticker to both deadlines without a child process.
type roundWaitLog struct{ outcome string }

func (l *roundWaitLog) AssistantLog(format string, args ...any) {
	l.outcome = fmt.Sprint(args[len(args)-1])
}

func TestRoundTurnDeadlines(t *testing.T) {
	for _, stop := range []bool{false, true} {
		name := "busy turn reaches the bound"
		if stop {
			name = "past the bound"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var o Owner
				var logs roundWaitLog
				p := NewProcess(agentexec.ProcessStart{ID: "round", Agent: "claude", Round: true}, agentexec.ProcessRun{Busy: true}, modelswitch.Execution{}, nil)
				p.WatchedOn(nil, nil, false)
				o.Register(p.ID(), "", p)
				seat := NewSeat(nil, &logs, &o, nil)
				done := make(chan struct{})
				start := time.Now()
				go func() {
					defer close(done)
					seat.AwaitRoundTurn(t.Context(), NewRecoveries(), p)
				}()
				synctest.Wait()
				<-time.After(29 * time.Second)
				synctest.Wait()
				select {
				case <-done:
					t.Fatalf("released an active turn before its bound: %s", logs.outcome)
				default:
				}
				if !stop {
					<-done
					if elapsed := time.Since(start); elapsed != 30*time.Second || logs.outcome != "bound" {
						t.Fatalf("busy wait = %s, %s", elapsed, logs.outcome)
					}
					return
				}
				if !p.StopForAwaiter() {
					t.Fatal("no waiter at stop")
				}
				<-time.After(2 * time.Second)
				synctest.Wait()
				select {
				case <-done:
					t.Fatalf("released a live stopped process past the ordinary bound: %s", logs.outcome)
				default:
				}
				p.Ended()
				<-done
				if elapsed := time.Since(start); elapsed != 31*time.Second || logs.outcome != "stopped" {
					t.Fatalf("stopped wait = %s, %s", elapsed, logs.outcome)
				}
			})
		})
	}
}
