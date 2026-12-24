package node

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// One gateway's address and key start both harnesses' real programs, each on its own protocol (docs/integrations/
// launchers.md "Several harnesses on one gateway"). Run by hand, with the programs to use:
// PERSONA_TEST_CLAUDE=… PERSONA_TEST_CODEX=… go test ./internal/node -run TestHarnessProgramsOnOneGateway -v
// The gateway is a local fake; the programs get an empty home and a proxy that answers nothing.
func TestHarnessProgramsOnOneGateway(t *testing.T) {
	const key = "fake-gateway-key"
	type call struct{ path, model string }
	var mu sync.Mutex
	var calls []call
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var in struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &in)
		if r.Header.Get("x-api-key") != key && r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(401)
			return
		}
		mu.Lock()
		calls = append(calls, call{r.Method + " " + r.URL.Path, in.Model})
		mu.Unlock()
		event := func(name, data string) { fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data) }
		switch r.URL.Path {
		case "/v1/messages":
			w.Header().Set("Content-Type", "text/event-stream")
			event("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"`+in.Model+`","content":[],"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":1}}}`)
			event("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
			event("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"pong from messages"}}`)
			event("content_block_stop", `{"type":"content_block_stop","index":0}`)
			event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`)
			event("message_stop", `{"type":"message_stop"}`)
		case "/v1/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			item := `{"type":"message","id":"m1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"pong from responses","annotations":[]}]}`
			event("response.created", `{"type":"response.created","response":{"id":"r1"}}`)
			event("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":`+item+`}`)
			event("response.completed", `{"type":"response.completed","response":{"id":"r1","output":[`+item+`],"usage":{"input_tokens":1,"output_tokens":3,"total_tokens":4}}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer gw.Close()

	for _, tc := range []struct {
		program, path, answer string
		launcher              proto.ManagedLauncher
		args                  []string
	}{
		{"PERSONA_TEST_CLAUDE", "POST /v1/messages", "pong from messages",
			proto.ManagedLauncher{Name: "team", BaseURL: gw.URL, APIKey: key, Model: "claude-opus-5-5"}, []string{"-p", "ping"}},
		{"PERSONA_TEST_CODEX", "POST /v1/responses", "pong from responses",
			proto.ManagedLauncher{Name: "team-codex", Agent: "codex", BaseURL: gw.URL + "/v1", APIKey: key, Model: "gpt-6.1-sol"},
			[]string{"exec", "--skip-git-repo-check", "ping"}},
	} {
		t.Run(tc.launcher.AgentType(), func(t *testing.T) {
			program := os.Getenv(tc.program)
			if program == "" {
				t.Skip("set " + tc.program + " to run the real program")
			}
			env := managedEnv(tc.launcher)
			argv := launchArgv(tc.launcher.AgentType(), tc.args, nil, "", tc.launcher.Model, env, "")
			if strings.Contains(strings.Join(argv, " "), key) {
				t.Fatal("the key is in the arguments")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, program, argv[1:]...)
			home := t.TempDir()
			cmd.Dir = home
			cmd.Env = append([]string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "HTTPS_PROXY=http://127.0.0.1:9", "NO_PROXY=127.0.0.1",
				"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}, env...)
			mu.Lock()
			calls = nil
			mu.Unlock()
			out, err := cmd.CombinedOutput()
			mu.Lock()
			defer mu.Unlock()
			t.Logf("calls %v", calls)
			if err != nil || !strings.Contains(string(out), tc.answer) || strings.Contains(string(out), key) {
				t.Fatalf("%v: %s", err, strings.ReplaceAll(string(out), key, "***"))
			}
			asked := false
			for _, c := range calls {
				if c.model != "" && (c.path != tc.path || c.model != tc.launcher.Model) {
					t.Errorf("asked %+v", c)
				}
				asked = asked || c.path == tc.path && c.model == tc.launcher.Model
			}
			if !asked {
				t.Errorf("never asked %s for %s", tc.path, tc.launcher.Model)
			}
		})
	}
}
