//go:build unix

package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/proto"
)

type failedRestorePipe struct{ *fakeClaudeIn }

func (w failedRestorePipe) Write(b []byte) (int, error) {
	var line struct{ Type string }
	if err := json.Unmarshal(b, &line); err != nil {
		return 0, err
	}
	if line.Type == "user" && len(w.userLines()) == 2 {
		return 0, errors.New("broken pipe restoring original")
	}
	return w.fakeClaudeIn.Write(b)
}

func TestClaudeQueueReportIndependentOfTurnAndSameText(t *testing.T) {
	f := cliTestBash(t)
	ctx := t.Context()
	cwd := t.TempDir()
	id, err := f.n.assistantSend(ctx, "", cwd, "claude", "initial", nil, "", "", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	p := f.proc(id)
	pipe := &fakeClaudeIn{p: p, queueAtOnce: true, taken: map[string]bool{}}
	original := p.stdin
	defer func() { p.stdin = original }()
	p.stdin = failedRestorePipe{pipe}
	p.mu.Lock()
	p.busy = true
	p.mu.Unlock()
	if err := p.writeInput(assistantInput{deliveryID: "original", text: "OK", content: []map[string]any{{"type": "text", "text": "OK"}}}); err != nil {
		t.Fatal(err)
	}
	urgent := withA2APriority(ctx, a2aPriorityOpts{Priority: "urgent"})
	if got, err := f.n.assistantSend(urgent, id, cwd, "claude", "urgent", nil, "", "", cliExec()); err != nil || got != id || !slices.Equal(queuedNow(p), []string{"urgent"}) {
		t.Fatalf("accepted urgent send: %q, %v, queue %v", got, err, queuedNow(p))
	}
	row := proto.Session{SessionID: id, Status: proto.StatusDone, LastText: "finished"}
	f.n.decorateAssistantExitError(&row)
	if !assistantwire.NormalFinish(row) {
		t.Errorf("normal finish classified as %q: %q", row.TurnErrorKind, row.TurnError)
	}
	p.stdin = pipe
	owner := context.WithValue(ctx, tuiOwnerInputKey{}, "different")
	if _, err := f.n.assistantSend(owner, id, cwd, "claude", "OK", nil, "", "", cliExec()); err != nil {
		t.Fatal(err)
	}
	var ids []string
	notice, err := tuisubmit.FlushInputReports(ctx, f.n.tuiInputPath(id), func(_ context.Context, r devicewire.ModelInputReport) error {
		if r.State != devicewire.ModelInputUnconfirmed {
			t.Fatalf("unexpected report %+v", r)
		}
		ids = append(ids, string(r.ClientMsgID))
		return nil
	})
	if notice || err != nil || !slices.Equal(ids, []string{"original"}) {
		t.Fatalf("exit warning %v, error %v, reports %v", notice, err, ids)
	}
}
