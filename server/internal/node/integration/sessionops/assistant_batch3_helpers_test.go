package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/testkit"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

var batch3ViewErrorsAnswer = map[string]any{
	"text":                "- 现在：测试时间",
	"view_errors":         "<persona-view-errors>\nexample problem\n</persona-view-errors>",
	"view_error_receipts": []map[string]any{{"item_id": "item-1", "digest": "d1"}},
}

type batch3EmptyStartInput struct {
	Type    string `json:"type"`
	Message struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
}

func batch3UserInputs(t *testing.T, stdin string) []batch3EmptyStartInput {
	t.Helper()
	var inputs []batch3EmptyStartInput
	for line := range strings.SplitSeq(strings.TrimSpace(stdin), "\n") {
		if line == "" {
			continue
		}
		var input batch3EmptyStartInput
		if err := json.Unmarshal([]byte(line), &input); err != nil {
			t.Fatal(err)
		}
		if input.Type == "user" {
			inputs = append(inputs, input)
		}
	}
	return inputs
}

// batch3StartClaudeNode starts a node whose isolated HOME has fake Claude and onboarding
// installed before node.New captures PATH.
func batch3StartClaudeNode(t *testing.T, saved map[string]any, script string, extraPrep func(dataDir string)) *testNode {
	t.Helper()
	return startNodeWithPrep(t, nil, saved, func(data string) {
		home := filepath.Dir(data)
		if err := os.MkdirAll(filepath.Join(data, "assistant"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"hasCompletedOnboarding":true}`), 0o600); err != nil {
			t.Fatal(err)
		}
		installStartClaude(t, script)
		if extraPrep != nil {
			extraPrep(data)
		}
	})
}

func batch3ClaudeScript(body string) string {
	return "#!/bin/sh\ncase \" $* \" in *\" --version \"*) echo '2.1.353 (Claude Code)'; exit 0 ;; esac\n" + fakeexe.ClaudeToolsReady(body)
}

func batch3WriteAssistantTranscript(t *testing.T, home, id string, lines ...string) string {
	t.Helper()
	path := assistantProjectPath(home, id)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	content := ""
	if len(lines) > 0 {
		content = strings.Join(lines, "\n") + "\n"
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func batch3WriteProcessTranscript(t *testing.T, p *nodeassistant.Process, id string, lines ...string) string {
	t.Helper()
	configDir := filepath.Join(os.Getenv("HOME"), ".claude")
	cwd := startAssistantDir()
	if p != nil {
		if d := p.Runs().ConfigDir; d != "" {
			configDir = d
		}
		if c := p.StartedWith().Cwd; c != "" {
			cwd = c
		}
	}
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = real
	}
	proj := regexp.MustCompile("[^A-Za-z0-9]").ReplaceAllString(cwd, "-")
	path := filepath.Join(configDir, "projects", proj, id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	content := ""
	if len(lines) > 0 {
		content = strings.Join(lines, "\n") + "\n"
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func batch3CodexCallOrder(c *codexCLI, method string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, call := range c.calls {
		if call.Method == method {
			return i
		}
	}
	return -1
}

// batch3TurnIdle reports whether an assistant session's process is idle with no active recovery chain.
func batch3TurnIdle(n *testNode, id string) bool {
	if n.node.Assistants().Recoveries().Of(id) != nil {
		return false
	}
	p := n.node.Assistants().Session(id)
	if p == nil || p.Turning() {
		return false
	}
	_, _, chain := p.TurnAsked()
	return chain == nil
}

// batch3Idle waits until the process is idle AND no recovery chain remains active (including across
// a model-switch replacement window).
func batch3Idle(f *recoveryCLI, id string) {
	f.t.Helper()
	f.until("the end of the model recovery turn", func() bool {
		return batch3TurnIdle(f.testNode, id)
	})
	f.must("sessions.list", map[string]any{})
}

const batch3ClaudeFakeCLI = testkit.ClaudeCLIStart + `echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$CLI_FAKE_DIR/stdin.jsonl"
  case "$line" in
    *'"type":"control_request"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      echo "{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":\"$id\"}}" ;;
    *'"type":"user"'*)
      echo '{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
      echo '{"type":"result","subtype":"success","result":"hello"}' ;;
  esac
done
`
