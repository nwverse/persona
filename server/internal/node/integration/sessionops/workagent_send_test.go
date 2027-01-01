package sessionops_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func workTerminal(t *testing.T, kind, status string) (*testNode, *terminal, string, string) {
	t.Helper()
	n := startNode(t, nil)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	home := filepath.Dir(n.codexHome)
	f := n.listenTerminal()
	f.mu.Lock()
	f.agentKind, f.agentStatus, f.agentID, f.agentCwd, f.anonymous = kind, status, agyConvID, home, kind != "agy"
	f.mu.Unlock()
	id := kind + "-w1-p1"
	n.configure()
	n.untilRow("the terminal for "+kind, id, func(row proto.Session) bool { return row.PaneID == pane && row.Agent == kind })
	return n, f, home, id
}

func TestWorkAgentSendImages(t *testing.T) {
	images := []proto.Image{{Mime: "image/png", Data: "AQI="}, {Mime: "image/gif", Data: "AwQ="}}
	for _, kind := range []string{"agy", "cursor"} {
		for _, tc := range []struct {
			name   string
			text   string
			images []proto.Image
			bad    bool
		}{
			{"text and two images", "Look at these.", images, false},
			{"image only", "", images[:1], false},
			{"plain text", "  keep the spaces  ", nil, false},
			{"invalid image", "Look at this.", []proto.Image{{Mime: "image/png", Data: "!"}}, true},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {

				n, f, home, id := workTerminal(t, kind, proto.StatusIdle)
				if kind == "agy" {
					path := writeAgyTranscript(t, home, agyConvID)
					f.setBeforeAnswer(func(method string, params json.RawMessage) {
						if method != "agent.prompt" {
							return
						}
						var p struct{ Text string }
						if err := json.Unmarshal(params, &p); err != nil {
							t.Error(err)
							return
						}
						quoted, _ := json.Marshal(p.Text)
						if err := appendAgyUserInputE(path, string(quoted[1:len(quoted)-1])); err != nil {
							t.Error(err)
						}
					})
				}
				got := n.ask("session.send", id, map[string]any{"text": tc.text, "images": tc.images})
				var prompts []string
				for _, method := range []string{"agent.prompt", "pane.send_text"} {
					for _, raw := range f.typedMethods(method) {
						var p map[string]any
						if err := json.Unmarshal([]byte(raw), &p); err != nil {
							t.Fatal(err)
						}
						text, _ := p["text"].(string)
						if method == "agent.prompt" && p["target"] == pane {
							prompts = append(prompts, text)
						}
						if method == "pane.send_text" && p["pane_id"] == pane {
							prompts = append(prompts, strings.TrimSuffix(strings.TrimPrefix(text, "\x1b[200~"), "\x1b[201~"))
						}
					}
				}
				var err error
				if got.result == "" {
					err = errors.New(got.message)
				}
				if tc.bad {
					if err == nil || len(prompts) != 0 {
						t.Errorf("invalid image: error %v, delivered %q", err, prompts)
					}
					return
				}
				if err != nil || len(prompts) != 1 {
					t.Fatalf("send: error %v, delivered %q", err, prompts)
				}
				if len(tc.images) == 0 {
					if prompts[0] != tc.text {
						t.Errorf("plain prompt %q, want %q", prompts[0], tc.text)
					}
					return
				}
				prefix := "<attached_images>\n"
				if tc.text != "" {
					prefix = tc.text + "\n\n" + prefix
				}
				block, open := strings.CutPrefix(prompts[0], prefix)
				block, closed := strings.CutSuffix(block, "\n</attached_images>")
				paths := strings.Split(block, "\n")
				if !open || !closed || len(paths) != len(tc.images) {
					t.Fatalf("prompt %q, want %d attached image paths after %q", prompts[0], len(tc.images), tc.text)
				}
				for i, path := range paths {
					dir := filepath.Dir(path)
					if filepath.Dir(dir) != filepath.Join(home, ".persona", "uploads") {
						t.Fatalf("attachment path outside the dated upload directory: %q", path)
					}
					if _, err := time.Parse(time.DateOnly, filepath.Base(dir)); err != nil {
						t.Fatal(err)
					}
					data, err := os.ReadFile(path)
					want := []string{"\x01\x02", "\x03\x04"}[i]
					if err != nil || string(data) != want {
						t.Errorf("image %d: bytes %x, error %v, want %x", i, data, err, want)
					}
				}
			})
		}
	}
}

func TestWorkAgentSendRefusedByHerdrBlocked(t *testing.T) {
	for _, kind := range []string{"agy", "cursor"} {
		for _, tc := range []struct {
			name       string
			screen     string
			wantDialog string
		}{
			{name: "bare blocked", screen: "ready\n"},
			{name: "dialog on screen", screen: "Allow command?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n", wantDialog: "Allow command?"},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {

				n, f, _, id := workTerminal(t, kind, proto.StatusBlocked)
				f.setError("agent.prompt", "agent_blocked", "interactive input required")
				f.setScreen(tc.screen, "")
				got := n.ask("session.send", id, map[string]any{"text": "hello"})
				code := got.code
				var data map[string]any
				if err := json.Unmarshal([]byte(got.data), &data); err != nil {
					t.Fatalf("expected a refusal, got %+v", got)
				}
				if code != "dialog_open" || data["delivered"] != "none" {
					t.Fatalf("code=%q data=%v, want dialog_open delivered=none", code, data)
				}
				if tc.wantDialog != "" && kind == "agy" {
					if data["dialog"] != tc.wantDialog || data["notice"] != false {
						t.Fatalf("dialog data = %v, want dialog=%q notice=false", data, tc.wantDialog)
					}
				} else if _, has := data["dialog"]; has {
					t.Fatalf("unexpected dialog headline: %v", data)
				}
			})
		}
	}

	// Windows pre-paste blocked detection also marks ErrNotDelivered and ErrDialogOpen alongside ErrAgentBlocked.

	_, _, home, _ := workTerminal(t, "agy", proto.StatusBlocked)
	engine := classic.NewHost(&herdr.Client{Socket: filepath.Join(home, "herdr.sock")}, nil)
	err := engine.PromptPlatform(context.Background(), host.ParsePane(pane), "hello", true)
	if !errors.Is(err, host.ErrAgentBlocked) || !errors.Is(err, host.ErrNotDelivered) || !errors.Is(err, host.ErrDialogOpen) {
		t.Fatalf("windows blocked error missing markers: %v", err)
	}

	var refused *rpc.Error
	var details map[string]any
	if !errors.As(termflow.Botmux(nil).Refusal(err), &refused) || refused.Code != "dialog_open" || json.Unmarshal(refused.Data, &details) != nil || details["delivered"] != "none" {
		t.Fatalf("deliveryRefusal(windows blocked) = %v %v", refused, details)
	}
	// A confirmed blocked refusal never issues a post-send screen read that could overrun the caller's RPC deadline.
	t.Run("cursor/blocked refusal never issues post-send screen read", func(t *testing.T) {

		n, f, _, id := workTerminal(t, "cursor", proto.StatusBlocked)
		f.setError("agent.prompt", "agent_blocked", "interactive input required")
		f.setScreen("Allow command?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n", "")
		var count atomic.Int64
		f.setBeforeAnswer(func(method string, _ json.RawMessage) {
			if method == "pane.read" {
				count.Add(1)
			}
		})
		got := n.ask("session.send", id, map[string]any{"text": "hello"})
		reads := count.Load()
		code := got.code
		var data map[string]any
		if err := json.Unmarshal([]byte(got.data), &data); err != nil {
			t.Fatalf("expected a refusal, got %+v", got)
		}
		if code != "dialog_open" || data["delivered"] != "none" {
			t.Fatalf("code=%q data=%v, want dialog_open delivered=none", code, data)
		}
		if reads != 0 {
			t.Fatalf("pane.read called %d times on blocked refusal, want 0", reads)
		}
	})
}
