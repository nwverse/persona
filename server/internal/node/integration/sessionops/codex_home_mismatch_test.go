package sessionops_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

const (
	homeMismatchThread  = "019a1930-7e92-7073-9bb8-d2ad3126f399"
	homeMismatchControl = "PERSONA_TEST_CODEX_HOME_MISMATCH_DIR"
)

// TestFakeCodexHomeMismatchServer is the stub Codex app-server subprocess driven by
// TestCodexAssistantResumeHomeMismatchRefusal. It reads the home to attest during
// initialize from <ctrl>/attest-home, logs every JSON-RPC method to <ctrl>/methods,
// and exits once <ctrl>/leave appears.
func TestFakeCodexHomeMismatchServer(t *testing.T) {
	ctrl := os.Getenv(homeMismatchControl)
	if ctrl == "" {
		t.Skip("helper subprocess for TestCodexAssistantResumeHomeMismatchRefusal")
	}
	attestRaw, err := os.ReadFile(filepath.Join(ctrl, "attest-home"))
	if err != nil {
		os.Exit(2)
	}
	attestHome := strings.TrimSpace(string(attestRaw))
	rolloutPath := filepath.Join(attestHome, "sessions", "2026", "12", "30", "rollout-"+homeMismatchThread+".jsonl")

	appendMethod := func(method string) {
		f, err := os.OpenFile(filepath.Join(ctrl, "methods"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		_, _ = fmt.Fprintln(f, method)
		_ = f.Close()
	}

	in, out := bufio.NewScanner(os.Stdin), json.NewEncoder(os.Stdout)
	in.Buffer(nil, 1<<24)
	for in.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &m) != nil || len(m.ID) == 0 {
			continue
		}
		appendMethod(m.Method)
		result := map[string]any{}
		switch m.Method {
		case "initialize":
			result["codexHome"] = attestHome
		case "mcpServerStatus/list":
			result["data"] = []any{map[string]any{
				"name":  "persona",
				"tools": map[string]any{"todo_list": 1},
			}}
		case "thread/start":
			var p struct {
				Cwd string `json:"cwd"`
			}
			_ = json.Unmarshal(m.Params, &p)
			_ = os.MkdirAll(filepath.Dir(rolloutPath), 0o700)
			header, _ := json.Marshal(map[string]any{
				"type":    "session_meta",
				"payload": map[string]any{"id": homeMismatchThread, "cwd": p.Cwd},
			})
			_ = os.WriteFile(rolloutPath, append(header, '\n'), 0o600)
			result["thread"] = map[string]any{"id": homeMismatchThread, "path": rolloutPath}
		case "thread/resume":
			result["thread"] = map[string]any{"id": homeMismatchThread, "path": rolloutPath}
		case "turn/start":
			result["turn"] = map[string]any{"id": "turn-1", "status": "inProgress"}
		}
		_ = out.Encode(map[string]any{"id": m.ID, "result": result})
		if m.Method == "turn/start" {
			_ = out.Encode(map[string]any{
				"method": "turn/completed",
				"params": map[string]any{
					"threadId": homeMismatchThread,
					"turn":     map[string]any{"id": "turn-1", "status": "completed"},
				},
			})
			go func() {
				tick := time.NewTicker(5 * time.Millisecond)
				defer tick.Stop()
				for range tick.C {
					if _, err := os.Stat(filepath.Join(ctrl, "leave")); err == nil {
						_ = os.WriteFile(filepath.Join(ctrl, "exited"), nil, 0o600)
						os.Exit(0)
					}
				}
			}()
		}
	}
}

// TestCodexAssistantResumeHomeMismatchRefusal proves end-to-end through the real node RPC
// that resuming a Codex thread when the stub app-server attests a different CODEX_HOME during
// initialize returns a distinct machine-readable codex_home_mismatch refusal without exposing
// either local path or issuing thread/resume, and resumes cleanly once the original home returns.
func TestCodexAssistantResumeHomeMismatchRefusal(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		home := os.Getenv("HOME")
		t.Setenv("SHELL", "/bin/sh")
		t.Setenv("PATH", os.Getenv("PATH")+":/usr/bin:/bin")
		bin := filepath.Join(home, ".local", "bin")
		ctrl := filepath.Join(home, "codex-ctrl")
		homeA := n.codexHome
		homeB := filepath.Join(home, ".codex-other-secret-home")
		for _, dir := range []string{bin, ctrl, homeB} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(ctrl, "attest-home"), []byte(homeA), 0o600); err != nil {
			t.Fatal(err)
		}
		fakeexe.WriteMode(t, filepath.Join(bin, "codex"), fmt.Sprintf("#!/bin/sh\n%s='%s' exec '%s' -test.run='^TestFakeCodexHomeMismatchServer$'\n",
			homeMismatchControl, ctrl, os.Args[0]), 0o700)

		cwd := filepath.Join(home, ".persona", "assistant")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}

		// Step 1: Start a Codex conversation on home A and let its app-server exit cleanly.
		first := n.call("assistant.send", map[string]any{
			"launcher":     "codex",
			"cwd":          cwd,
			"text":         "first turn on home A",
			"origin":       "user",
			"origin_known": true,
		})
		if first.code != "" || first.result == "" {
			t.Fatalf("initial start failed: %+v", first)
		}
		var started struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal([]byte(first.result), &started); err != nil || started.SessionID == "" {
			t.Fatalf("unexpected start result %q (%v)", first.result, err)
		}
		deltasBefore := len(n.events("session.delta"))
		listsBefore := len(n.events("sessions.changed"))
		if err := os.WriteFile(filepath.Join(ctrl, "leave"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		n.until("first app-server exited and detached", func() bool {
			if _, err := os.Stat(filepath.Join(ctrl, "exited")); err != nil {
				return false
			}
			return len(n.events("session.delta")) > deltasBefore && len(n.events("sessions.changed")) > listsBefore
		})
		_ = os.Remove(filepath.Join(ctrl, "leave"))
		_ = os.Remove(filepath.Join(ctrl, "exited"))
		_ = os.Remove(filepath.Join(ctrl, "methods"))

		// Step 2: Simulate switching to launcher B that attests home B during initialize.
		if err := os.WriteFile(filepath.Join(ctrl, "attest-home"), []byte(homeB), 0o600); err != nil {
			t.Fatal(err)
		}
		mismatch := n.call("assistant.send", map[string]any{
			"session_id":   started.SessionID,
			"launcher":     "codex",
			"cwd":          cwd,
			"text":         "background supervision update",
			"origin":       "user",
			"origin_known": true,
		})
		if mismatch.code != assistantwire.CodeAssistantStartFailed {
			t.Fatalf("mismatch code = %q (reply=%+v), want %q", mismatch.code, mismatch, assistantwire.CodeAssistantStartFailed)
		}
		var data struct {
			Reason    string `json:"reason"`
			Delivered string `json:"delivered"`
			Retryable *bool  `json:"retryable"`
		}
		if err := json.Unmarshal([]byte(mismatch.data), &data); err != nil {
			t.Fatalf("unmarshal mismatch data %q: %v", mismatch.data, err)
		}
		if data.Reason != assistantwire.ReasonCodexHomeMismatch || data.Delivered != "none" || data.Retryable == nil || *data.Retryable {
			t.Fatalf("mismatch data = %s, want reason=%s delivered=none retryable=false", mismatch.data, assistantwire.ReasonCodexHomeMismatch)
		}
		for _, secret := range []string{homeA, homeB, filepath.Base(homeB)} {
			if strings.Contains(mismatch.message, secret) || strings.Contains(mismatch.data, secret) {
				t.Fatalf("mismatch refusal leaked path %q: message=%q data=%q", secret, mismatch.message, mismatch.data)
			}
		}
		methodsRaw, err := os.ReadFile(filepath.Join(ctrl, "methods"))
		if err != nil {
			t.Fatalf("read stub methods: %v", err)
		}
		methods := strings.Fields(string(methodsRaw))
		if !slices.Contains(methods, "initialize") {
			t.Fatalf("expected initialize before home check, got methods=%v", methods)
		}
		if slices.Contains(methods, "thread/resume") || slices.Contains(methods, "turn/start") {
			t.Fatalf("mismatched home must fail before thread/resume and turn/start, got methods=%v", methods)
		}

		// Step 3: Restore launcher A (attesting home A) -> resume succeeds.
		_ = os.Remove(filepath.Join(ctrl, "methods"))
		if err := os.WriteFile(filepath.Join(ctrl, "attest-home"), []byte(homeA), 0o600); err != nil {
			t.Fatal(err)
		}
		resumed := n.call("assistant.send", map[string]any{
			"session_id":   started.SessionID,
			"launcher":     "codex",
			"cwd":          cwd,
			"text":         "resumed after restoring launcher A",
			"origin":       "user",
			"origin_known": true,
		})
		if resumed.code != "" || resumed.result == "" {
			t.Fatalf("resume after restoring home A failed: %+v", resumed)
		}
		methodsRaw, err = os.ReadFile(filepath.Join(ctrl, "methods"))
		if err != nil {
			t.Fatalf("read resumed methods: %v", err)
		}
		methods = strings.Fields(string(methodsRaw))
		if !slices.Contains(methods, "thread/resume") || !slices.Contains(methods, "turn/start") {
			t.Fatalf("expected thread/resume and turn/start after restoring home A, got methods=%v", methods)
		}
		_ = os.WriteFile(filepath.Join(ctrl, "leave"), nil, 0o600)
	})
}
