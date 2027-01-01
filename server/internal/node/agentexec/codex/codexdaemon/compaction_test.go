package codexdaemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit/codexdriver"
)

// The user's /compact to a Codex on its app-server (#10188, compaction.go): thread/compact/start while the
// thread rests, a refusal with nothing sent while a turn runs, and anything more than the bare command a message as
// before. A Codex reached through its terminal still has it typed. Against the synthetic app-server of
// fixture_test.go.

// compactRemote is a node joined to nothing yet, with one thread on a connected synthetic app-server, and that
// thread's session id.
func compactRemote(t *testing.T) (*Registry, *codexdriver.Server, string) {
	t.Helper()
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	return n, f, n.Register(home, remoteRaw, "")
}

// nothingSent: err refused the message before anything reached Codex, with code.
func nothingSent(t *testing.T, err error, code string) {
	t.Helper()
	if refusalCode(err) != code {
		t.Fatalf("want a %s refusal, got %v", code, err)
	}
	var data struct {
		Delivered string `json:"delivered"`
	}
	_ = json.Unmarshal(errorData(err), &data)
	if data.Delivered != sessionexec.DeliveredNone {
		t.Fatalf("a refusal that sent nothing says delivered %q", data.Delivered)
	}
}

func TestCodexRemoteCompactWhileIdle(t *testing.T) {
	for _, text := range []string{"/compact", "  /compact\n"} {
		t.Run(text, func(t *testing.T) {
			n, f, id := compactRemote(t)
			if err := n.Send(context.Background(), id, text, nil); err != nil {
				t.Fatal(err)
			}
			compact := f.Sent("thread/compact/start")
			if len(compact) != 1 || compact[0]["threadId"] != remoteRaw || len(compact[0]) != 1 {
				t.Fatalf("thread/compact/start %v", compact)
			}
			if starts, steers := f.Count("turn/start"), f.Count("turn/steer"); starts+steers != 0 {
				t.Fatalf("the command went to the model too: %d turn/start, %d turn/steer", starts, steers)
			}
			if f.Count("thread/resume") != 1 { // joined, so the compaction's turn and items reach the node
				t.Fatalf("thread/resume calls = %d, want 1", f.Count("thread/resume"))
			}
		})
	}
}

func TestCodexRemoteCompactRefusedWhileATurnRuns(t *testing.T) {
	t.Run("a turn the node started", func(t *testing.T) {
		n, f, id := compactRemote(t)
		if err := n.Send(context.Background(), id, "合成请求", nil); err != nil {
			t.Fatal(err)
		}
		nothingSent(t, n.Send(context.Background(), id, "/compact", nil), "codex_compact_busy")
		if f.Count("thread/compact/start") != 0 || f.Count("turn/steer") != 0 || f.Count("turn/start") != 1 {
			t.Fatalf("compact %d, steer %d, start %d", f.Count("thread/compact/start"), f.Count("turn/steer"), f.Count("turn/start"))
		}
	})
	// The node last saw the thread rest; a turn began since (typed at the computer): the app-server's word decides.
	t.Run("a turn begun since the node last looked", func(t *testing.T) {
		n, f, id := compactRemote(t)
		f.Mu.Lock()
		f.Active = true
		f.Mu.Unlock()
		nothingSent(t, n.Send(context.Background(), id, "/compact", nil), "codex_compact_busy")
		if got := f.Count("thread/compact/start") + f.Count("turn/steer") + f.Count("turn/start"); got != 0 {
			t.Fatalf("%d calls reached the model, want none", got)
		}
	})
	t.Run("the thread could not be read", func(t *testing.T) {
		n, f, id := compactRemote(t)
		f.Mu.Lock()
		f.Reject = "thread/read"
		f.Mu.Unlock()
		nothingSent(t, n.Send(context.Background(), id, "/compact", nil), "codex_read_only")
		if got := f.Count("thread/compact/start") + f.Count("turn/steer") + f.Count("turn/start"); got != 0 {
			t.Fatalf("%d calls reached the model, want none", got)
		}
	})
}

// An app-server without thread/compact/start refuses it: the refusal is passed on, and the command is not sent to the
// model instead.
func TestCodexRemoteCompactUnsupported(t *testing.T) {
	n, f, id := compactRemote(t)
	f.Mu.Lock()
	f.Reject, f.RejectCode = "thread/compact/start", -32601
	f.Mu.Unlock()
	nothingSent(t, n.Send(context.Background(), id, "/compact", nil), "codex_refused")
	if f.Count("thread/compact/start") != 1 || f.Count("turn/start") != 0 {
		t.Fatalf("compact %d, start %d", f.Count("thread/compact/start"), f.Count("turn/start"))
	}
}

// Only the bare command is Codex's: with a photo, with words after it, or as part of a word, it is a message.
func TestCodexRemoteCompactOnlyAlone(t *testing.T) {
	photo := []proto.Image{{Mime: "image/png", Data: "iVBORw0KGgo="}}
	for _, c := range []struct {
		name, text string
		images     []proto.Image
	}{
		{"with a photo", "/compact", photo},
		{"with words after it", "/compact now", nil},
		{"part of a word", "/compacting", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, f, id := compactRemote(t)
			if err := n.Send(context.Background(), id, c.text, c.images); err != nil {
				t.Fatal(err)
			}
			starts := f.Sent("turn/start")
			if len(starts) != 1 || inputText(starts[0]) != c.text || f.Count("thread/compact/start") != 0 {
				t.Fatalf("turn/start %v, compact %d", starts, f.Count("thread/compact/start"))
			}
			if in, _ := starts[0]["input"].([]any); len(in) != 1+len(c.images) {
				t.Fatalf("input %v", in)
			}
		})
	}
}

func inputText(p map[string]any) string {
	in, _ := p["input"].([]any)
	if len(in) == 0 {
		return ""
	}
	m, _ := in[0].(map[string]any)
	s, _ := m["text"].(string)
	return s
}

func refusalCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func errorData(err error) []byte {
	if e, ok := err.(*rpc.Error); ok {
		return e.Data
	}
	return nil
}

func refusalOf(t *testing.T, err error) (string, map[string]any) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("not a refusal: %v", err)
	}
	data := map[string]any{}
	_ = json.Unmarshal(re.Data, &data)
	return re.Code, data
}

func TestCodexRemoteOtherInvalidRequestStaysUnknown(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.Register(home, remoteRaw, "")
	f.Mu.Lock()
	f.Reject = "turn/start"
	f.RejectMessage = "another invalid request"
	f.Mu.Unlock()
	_, data := refusalOf(t, n.Send(context.Background(), id, "follow up once", nil))
	if data["delivered"] != "unknown" {
		t.Fatalf("an unrelated invalid request became safe to retry: %v", data)
	}
}
