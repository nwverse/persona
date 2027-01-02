package sessionops_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// claudeRewindTestNode sets up an offline Claude assistant whose transcript lives under the node's assistant project folder and whose record.View.Cwd is the real assistant directory (so isAssistantSession recognizes it without a live process or restart); fakeClaudeHomeBash runs under zsh when installed and the production bash fallback on CI.

func claudeRewindTestNode(t *testing.T, l *roundLines, fail bool) (*testNode, string, string) {
	n, argv, input := claudeConversation(t, l, fail, recordtest.Row{Launcher: "claude", OriginKnown: true}, "")
	n.must("node.configure", map[string]any{"keep_sessions": []string{roundConversation}})
	return n, argv, input
}

func rewindAssistantTranscript(version string) *roundLines {
	l := &roundLines{version: version}
	l.user("u1", "", "first question").
		reply("a1", "u1", "end_turn").
		turnEnd("t1", "a1").
		user("u2", "t1", "second question").
		reply("a2", "u2", "end_turn").
		turnEnd("t2", "a2").
		user("u3", "t2", "third question").
		reply("a3", "u3", "end_turn").
		turnEnd("t3", "a3")
	return l
}

type cancelsEverything struct{ p *nodeassistant.Process }

func (c *cancelsEverything) Close() error { return nil }
func (c *cancelsEverything) Write(b []byte) (int, error) {
	var r agentexec.ControlResponse
	if json.Unmarshal(b, &r) == nil && r.RequestID != "" {
		go c.p.ControlResponse(agentexec.ControlResponse{RequestID: agentexec.ControlRequestID(r.RequestID), Subtype: "success", Response: agentexec.ControlPayload(json.RawMessage(`{"cancelled":true}`))})
	}
	return len(b), nil
}

// The rewind and replay share the same store. The running node handles the
// real transcript, admission, process launch and delivery of the held text.
type stoppedRewind struct {
	nodeassistant.ClaudeRewindIO
	n        *testNode
	rows     *record.Store
	sessions *sessionassistant.Sessions
}

func (r stoppedRewind) SendHeld(ctx context.Context, id string) error {
	return r.sessions.ReplayHeld(ctx, r.n.ctx, r.rows, nil, id, func(id string) string { return assistantProjectPath(os.Getenv("HOME"), id) }, r.n.node)
}

// A process that does not exit in time could still write and answer: nothing is rewound, it stays the conversation's process, and
// the messages already taken back from it are kept.
func TestRewindRefusesWhenTheTurnDoesNotStop(t *testing.T) {
	n, _, input := claudeRewindTestNode(t, rewindAssistantTranscript("2.1.353"), false)
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = osproc.GroupAttr()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	st := recordtest.Row{Launcher: "claude", Cwd: startAssistantDir()}
	in := &cancelsEverything{}
	p := testProc(agentexec.ProcessStart{ID: roundConversation, Agent: "claude", Launcher: "claude", Cwd: st.Cwd, Cmd: cmd, Stdin: in}, agentexec.ProcessRun{ClaudeVersion: "2.1.353", Busy: true, Lifecycle: true})
	in.p = p
	p.WatchedOn(nil, nil, false)
	p.Started()
	holdsInput(t, p, true, agentexec.ProcessInput{Text: "KEPT"})
	n.node.Assistants().Register(roundConversation, "", p)
	rows := recordtest.New(map[string]recordtest.Row{roundConversation: st})
	sessions := new(sessionassistant.Sessions)
	io := stoppedRewind{n.node, n, rows, sessions}
	seat := nodeassistant.NewSeat(nil, n.node, n.node.Assistants(), new(execpolicy.PolicyStore))
	rewinds := seat.Rewinds(rows, nodeassistant.NewRecoveries(), sessions, time.Second, 20*time.Millisecond, 20*time.Millisecond)
	request := nodeassistant.RewindTo("u2#0", "", 0, nil).Confirm(nodeassistant.RestoreConversation, proto.RewindReasonRewind, true, false)
	_, err := rewinds.Claude(t.Context(), roundConversation, request, io)
	if re, ok := errors.AsType[*rpc.Error](err); !ok || re.Code != "rewind_busy" || !strings.Contains(string(re.Data), `"reason":"not_stopped"`) {
		t.Fatalf("refused with %+v", err)
	}
	st, _ = recordtest.Get(rows, roundConversation)
	if n.node.Assistants().Session(roundConversation) != p || st.PendingRewindCutUUID != "" || len(st.RewindCuts) != 0 || st.PendingRewindAnchor != "" || len(st.RewindHeld) != 1 {
		t.Fatalf("something was rewound or lost: %+v", st)
	}
	_ = cmd.Wait()
	p.Ended()
	p.ExitHandled()
	awaitCondition(t, "the message taken back to go in", func() bool { b, _ := os.ReadFile(input); return strings.Contains(string(b), "KEPT") })
}
