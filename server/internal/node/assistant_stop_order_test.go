//go:build unix && (!node_shard || node_assistant)

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
)

func stopOrderNode(t *testing.T) (*Node, string) {
	t.Helper()
	n := codexTestNode(t)
	n.state.put(sidA, sessionState{Launcher: "claude", Cwd: t.TempDir(), RuntimeAssistant: true})
	return n, n.tuiInputPath(sidA)
}

func interruptAtHub(t *testing.T, n *Node, at time.Time) {
	t.Helper()
	p := map[string]any{"session_id": sidA, "interactive": true}
	if !at.IsZero() {
		p["hub_input_at"] = at
	}
	raw, _ := json.Marshal(p)
	if _, err := n.handleMethod(t.Context(), "session.interrupt", raw); err != nil {
		t.Fatal(err)
	}
}

func orderedLine(t *testing.T, path, id, token string, local, hub time.Time) []byte {
	t.Helper()
	p := map[string]any{"client_msg_id": id, "uuid": token, "sent_at": local}
	if !hub.IsZero() {
		p["hub_input_at"] = hub
	}
	raw, _ := json.Marshal(p)
	if err := tuisubmit.AcceptInput(path, raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func orderJournal(t *testing.T, path string) *tuisubmit.InputJournal {
	t.Helper()
	j, err := tuisubmit.OpenInputJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	return j
}

func TestTUIStopBeforeNodeWrite(t *testing.T) {
	fakeClaudeHome(t, fakeClaudeSignedIn+"read line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nread line\n")
	resetTUICooldown(t)
	n := codexTestNode(t)
	withFakeHub(t, n)
	fakeTUIBridge(t, n)
	id, err := n.assistantSend(t.Context(), "", t.TempDir(), "claude", "hello", nil, "", "", modelExecution{Interactive: true, OriginKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	defer n.stopAssistant(id)
	path := n.tuiInputPath(id)
	j := orderJournal(t, path)
	hub := time.Now().Add(5 * time.Second)
	raw, _ := json.Marshal(map[string]any{"session_id": id, "interactive": true, "hub_input_at": hub})
	if _, err = n.handleMethod(t.Context(), "session.interrupt", raw); err != nil {
		t.Fatal(err)
	}
	resetTUICooldown(t)
	n.state.update(id, func(st *sessionState) bool { st.RuntimeAssistant = true; return true })
	raw, _ = json.Marshal(map[string]any{"session_id": id, "text": "queued", "client_msg_id": "delayed", "recover_owner_input": true, "claude_interactive": true, "hub_input_at": hub.Add(-time.Second)})
	if _, err = n.handleMethod(t.Context(), "session.send", raw); err != nil {
		t.Fatal(err)
	}
	p := n.localSessionProc(id)
	p.mu.Lock()
	in := p.written[len(p.written)-1]
	p.mu.Unlock()
	if in.recoverID != "delayed" {
		t.Fatal("owner input was not tracked")
	}
	var buf bytes.Buffer
	sink := &assistantProc{inputJournal: path, stdin: orderWriter{&buf}}
	if err := sink.writeInput(in); err != nil {
		t.Fatal(err)
	}
	if _, send, err := j.StageLine(buf.Bytes(), "", tuisubmit.InputPane{}, false); send || !errors.Is(err, tuisubmit.ErrInputStopped) {
		t.Fatalf("late write sent=%v err=%v", send, err)
	}
	_, out, err := j.Recover(t.Context())
	if err != nil || len(out) != 1 || out[0].State != devicewire.ModelInputCancelled {
		t.Fatalf("missing cancellation: %v %v", out, err)
	}
}

type orderWriter struct{ *bytes.Buffer }

func (orderWriter) Close() error { return nil }

func TestTUIStopOrderRecovery(t *testing.T) {
	for _, skew := range []time.Duration{-5 * time.Second, 5 * time.Second} {
		t.Run(skew.String(), func(t *testing.T) {
			n, path := stopOrderNode(t)
			local := time.Now()
			hub := local.Add(skew)
			interruptAtHub(t, n, hub)
			interruptAtHub(t, n, hub.Add(-time.Second))
			orderedLine(t, path, "before", "a", time.Now(), hub)
			after := orderedLine(t, path, "after", "b", local.Add(-time.Second), hub.Add(time.Nanosecond))
			for range 2 {
				j := orderJournal(t, path)
				lines, out, err := j.Recover(t.Context())
				if err != nil || len(lines) != 1 || !bytes.Equal(lines[0], after) || len(out) != 1 || out[0].ClientMsgID != "before" || out[0].State != devicewire.ModelInputCancelled {
					t.Fatalf("replay=%q reports=%v error=%v", lines, out, err)
				}
				j.Close()
			}
		})
	}
}

func TestTUIStopOrderResend(t *testing.T) {
	n, path := stopOrderNode(t)
	j := orderJournal(t, path)
	hub := time.Now().Add(-5 * time.Second)
	interruptAtHub(t, n, hub)
	line := orderedLine(t, path, "same", "first", time.Now(), hub.Add(-time.Second))
	if _, send, err := j.StageLine(line, "", tuisubmit.InputPane{}, false); send || !errors.Is(err, tuisubmit.ErrInputStopped) {
		t.Fatalf("original sent=%v err=%v", send, err)
	}
	j.Close()
	if _, err := tuisubmit.FlushInputReports(t.Context(), path, func(context.Context, devicewire.ModelInputReport) error { return nil }); err != nil {
		t.Fatal(err)
	}
	j = orderJournal(t, path)
	line = orderedLine(t, path, "same", "new", time.Now(), hub.Add(time.Second))
	for _, want := range []bool{true, false} {
		if _, send, err := j.StageLine(line, "", tuisubmit.InputPane{}, false); send != want || err != nil {
			t.Fatalf("resend sent=%v err=%v", send, err)
		}
	}
}

func TestTUIStopOrderCompatibility(t *testing.T) {
	n, path := stopOrderNode(t)
	j := orderJournal(t, path)
	hub := time.Now().Add(time.Hour)
	interruptAtHub(t, n, hub)
	for _, tc := range []struct {
		id        string
		local, at time.Time
		want      bool
	}{
		{"legacy-before", time.Now().Add(-time.Second), time.Time{}, false},
		{"legacy-after", time.Now(), time.Time{}, true},
		{"ordered", time.Now(), hub.Add(-time.Second), false},
		{"legacy-stop", time.Now(), hub.Add(time.Second), false},
	} {
		line := orderedLine(t, path, tc.id, tc.id, tc.local, tc.at)
		if tc.id == "legacy-stop" {
			interruptAtHub(t, n, time.Time{})
		}
		if _, send, err := j.StageLine(line, "", tuisubmit.InputPane{}, false); send != tc.want || !tc.want && !errors.Is(err, tuisubmit.ErrInputStopped) {
			t.Errorf("%s sent=%v err=%v", tc.id, send, err)
		}
	}
}

func TestTUIStopOrderFallback(t *testing.T) {
	n, path := stopOrderNode(t)
	j := orderJournal(t, path)
	hub := time.Now().Add(-time.Minute)
	interruptAtHub(t, n, hub)
	old := orderedLine(t, path, "old", "a", time.Now(), hub.Add(-time.Second))
	fresh := orderedLine(t, path, "new", "b", time.Now(), hub.Add(time.Second))
	var typed, notice bytes.Buffer
	b := &tuiBridge{spec: tuiSpec{Session: sidA, InputJournal: path, Print: []string{"/bin/cat"}}, inputJournal: j, tr: tuisubmit.NewTranslator(), out: &tuiOut{w: &notice}, stderr: io.Discard}
	lines := make(chan []byte, 1)
	lines <- fresh
	close(lines)
	if code := b.fallback(t.Context(), "test", [][]byte{old}, lines, &typed); code != 0 || !bytes.Equal(typed.Bytes(), fresh) || !strings.Contains(notice.String(), tuisubmit.ErrInputStopped.Error()) {
		t.Fatalf("exit=%d typed=%s notice=%s", code, typed.String(), notice.String())
	}
}
