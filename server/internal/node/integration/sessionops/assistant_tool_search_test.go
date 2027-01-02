package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

const toolSearchIntegrationScript = fakeClaudeStart + `
settings=; prev=
for a in "$@"; do [ "$prev" = --settings ] && settings=$a; prev=$a; done
off=no
if [ "$ENABLE_TOOL_SEARCH" = false ] && [ -n "$settings" ] && grep -q '"ENABLE_TOOL_SEARCH":"false"' "$settings"; then off=yes; fi
printf '%s %s\n' "${ENABLE_TOOL_SEARCH-unset}" "$off" >> "$HOME/tool-search"
echo '{"type":"system","subtype":"init"}'
if [ -e "$HOME/ts-tasks" ]; then
  echo '{"type":"system","subtype":"background_tasks_changed","tasks":[{"id":"t1","description":"deploy"}]}'
else
  echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
fi
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$HOME/stdin"
  case "$line" in
    *'"type":"control_request"'*)
      rid=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$rid" ;;
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$HOME/user.jsonl"
      if [ "$off" = yes ] && [ ! -e "$HOME/ts-always-refuse" ]; then
        echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"answered"}},"parent_tool_use_id":null}'
        echo '{"type":"result","subtype":"success","is_error":false,"result":"answered"}'
      else
        echo '{"type":"result","subtype":"success","is_error":true,"result":"API Error: 400 request is not representable on this edge: ToolSearch is not supported on this endpoint (defer_loading:true, tool_search_*, tool_reference); resend with all tools loaded"}'
      fi ;;
  esac
done
`

func TestAssistantToolSearchOnAndFollowsEndpoint(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	home := os.Getenv("HOME")
	startBashOnlyPATH(t)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	script := fakeClaudeStart + `
printf '%s\n' "${ENABLE_TOOL_SEARCH-unset}" >> "$HOME/ts-env"
echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  case "$line" in
    *'"type":"control_request"'*)
      rid=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$rid" ;;
    *'"type":"user"'*) echo '{"type":"result","subtype":"success"}' ;;
  esac
done
`
	fakeexe.WriteMode(t, filepath.Join(bin, "claude"), script, 0o700)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	rc := `gw() { export ANTHROPIC_BASE_URL=http://127.0.0.1:9; command claude "$@"; }
own() { export ANTHROPIC_BASE_URL=http://127.0.0.1:9 ENABLE_TOOL_SEARCH=true; command claude "$@"; }
`
	for _, name := range []string{".bashrc", ".zshrc"} {
		p := filepath.Join(home, name)
		if err := os.WriteFile(p, []byte(rc), 0o600); err != nil {
			t.Fatal(err)
		}
		settleFileAt(t, p, 3600e9)
	}

	cwd := startAssistantDir()
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		launcher string
		want     string
	}{
		{"claude", "true"},
		{"gw", "false"},
		{"own", "true"},
	} {
		_ = os.Remove(filepath.Join(home, "ts-env"))
		res := n.call("assistant.send", map[string]any{
			"launcher":          tc.launcher,
			"cwd":               cwd,
			"text":              "hello",
			"model_fingerprint": "ts-test-" + tc.launcher,
		})
		if res.result == "" {
			t.Fatalf("%s: assistant.send failed: %+v", tc.launcher, res)
		}
		var sent struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal([]byte(res.result), &sent)
		n.until(tc.launcher+" env recorded", func() bool {
			b, err := os.ReadFile(filepath.Join(home, "ts-env"))
			return err == nil && strings.TrimSpace(string(b)) != ""
		})
		got, _ := os.ReadFile(filepath.Join(home, "ts-env"))
		if strings.TrimSpace(string(got)) != tc.want {
			t.Fatalf("%s: ENABLE_TOOL_SEARCH=%q, want %q", tc.launcher, strings.TrimSpace(string(got)), tc.want)
		}
		if sent.SessionID != "" {
			n.ask("session.close", sent.SessionID, nil)
		}
	}
}

func TestAssistantToolSearchRefusalRetriesOnceAndBlocksWithBackgroundTasks(t *testing.T) {
	for _, tc := range []struct {
		name      string
		flag      string
		wantUsers int
		wantTurns []string
	}{
		{"retries-once-and-succeeds", "", 2, []string{"true no", "false yes"}},
		{"always-refuse-stops-after-one-retry", "ts-always-refuse", 2, []string{"true no", "false yes"}},
		{"background-tasks-prevent-restart", "ts-tasks", 1, []string{"true no"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			home := os.Getenv("HOME")
			installStartClaude(t, toolSearchIntegrationScript)
			if tc.flag != "" {
				if err := os.WriteFile(filepath.Join(home, tc.flag), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cwd := startAssistantDir()
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			res := n.call("assistant.send", map[string]any{
				"launcher":          "claude",
				"cwd":               cwd,
				"text":              "plan the ferry trip",
				"model_fingerprint": "ts-refusal-" + tc.name,
			})
			if res.result == "" {
				t.Fatalf("assistant.send failed: %+v", res)
			}
			var sent struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal([]byte(res.result), &sent)
			n.until("expected user inputs written", func() bool {
				b, _ := os.ReadFile(filepath.Join(home, "user.jsonl"))
				return strings.Count(string(b), `"type":"user"`) == tc.wantUsers
			})
			n.until("tool-search starts recorded", func() bool {
				b, _ := os.ReadFile(filepath.Join(home, "tool-search"))
				lines := strings.Split(strings.TrimSpace(string(b)), "\n")
				return len(lines) == len(tc.wantTurns)
			})
			gotTurnsRaw, _ := os.ReadFile(filepath.Join(home, "tool-search"))
			gotTurns := strings.Split(strings.TrimSpace(string(gotTurnsRaw)), "\n")
			if !slices.Equal(gotTurns, tc.wantTurns) {
				t.Fatalf("starts tool-search = %v, want %v", gotTurns, tc.wantTurns)
			}
			if tc.wantUsers == 2 {
				retry, _ := json.Marshal(prompts.RenderModelRetry())
				users, _ := os.ReadFile(filepath.Join(home, "user.jsonl"))
				if !strings.Contains(string(users), strings.Trim(string(retry), `"`)) {
					t.Fatalf("resend did not use retry prompt: %s", string(users))
				}
			}
			dataDir := filepath.Dir(n.socket)
			if !nodeassistant.DefaultToolSearchRefusals().Refused(dataDir, "claude", "", "") {
				t.Fatal("refusal was not recorded in DefaultToolSearchRefusals")
			}
		})
	}
}
