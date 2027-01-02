package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
	"github.com/nwverse/persona/server/internal/testkit/runnerexit"
)

// Recovery CLI integration cases moved from the node root: they exercise the real hosted Claude
// stream-json seam through startRecoveryCLI and assistant.send / session.close / sessions.list.

const (
	batch3RefusalStopPrompt   = `{"type":"user","uuid":"u1","timestamp":"2026-01-01T12:00:00Z","isSidechain":false,"message":{"role":"user","content":"Sample request"}}`
	batch3RefusalStopRow      = `{"type":"system","subtype":"model_refusal_no_fallback","uuid":"r1","parentUuid":"u1","timestamp":"2026-01-01T12:00:01Z","isSidechain":false,"trigger":"refusal","originalModel":"primary-model","apiRefusalCategory":"synthetic-policy","apiRefusalExplanation":"Upstream refused the request","refusedUserMessageUuid":"u1"}`
	batch3RefusalStopText     = "API Error: Opus 5.5's safeguards flagged this message"
	batch3RefusalFrontierText = "API Error: Opus 5.5 can't help with this. Start a new session to continue."
)

func batch3RefusalReplyLine(extra, text, stop string) string {
	return `{"type":"assistant","uuid":"e","parentUuid":"r1","timestamp":"2026-01-01T12:00:02Z","isSidechain":false,` + extra +
		`"message":{"id":"m-e","model":"<synthetic>","role":"assistant",` + stop +
		`"usage":{"input_tokens":0,"output_tokens":0},"content":[{"type":"text","text":"` + text + `"}]}}`
}

func batch3RefusalStopReply(extra string) string {
	return batch3RefusalReplyLine(extra, batch3RefusalStopText, `"stop_reason":"refusal",`)
}

func batch3RefusalFrontierReply(extra string) string {
	return batch3RefusalReplyLine(extra, batch3RefusalFrontierText,
		`"stop_reason":"end_turn","stop_details":{"type":"refusal","category":"frontier_llm","explanation":"Upstream refused the request"},`)
}

const batch3ClaudeLikeCLI = testkit.ClaudeCLIAuthStatus + `printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init"}'
model=primary-model
case "$*" in *'--model fallback-model'*) model=fallback-model ;; esac
inits=0
while IFS= read -r line; do
  case "$line" in
    *'"subtype":"initialize"'*)
      rid=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      inits=$((inits+1))
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{}}}\n' "$rid"
      if [ "$inits" -ge 2 ]; then
        echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
      fi ;;
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
      count=$(cat "$CLI_FAKE_DIR/attempts" 2>/dev/null || echo 0)
      count=$((count+1))
      echo "$count" > "$CLI_FAKE_DIR/attempts"
      if [ "$count" -eq 2 ] && [ -n "$CLI_FAKE_RETRY_RESULT_GATE" ]; then
        while [ ! -f "$CLI_FAKE_RETRY_RESULT_GATE" ]; do sleep 0.01; done
      fi
      printf '{"type":"stream_event","event":{"type":"message_start","message":{"model":"%s","usage":{"input_tokens":5}}},"parent_tool_use_id":null}\n' "$model"
      if [ -n "$CLI_FAKE_RETRY_RESULT_GATE" ] && [ "$count" -le 2 ]; then
        echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 503 no eligible upstream account is currently available"}'
      elif [ "$count" -le 2 ]; then
        echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"There is an issue with the selected model (primary-model). It may not exist or you may not have access to it."}'
      else
        echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"answered by fallback"}},"parent_tool_use_id":null}'
        echo '{"type":"result","subtype":"success","is_error":false,"result":"answered by fallback"}'
      fi ;;
  esac
done
`

func TestAssistantSafeguardsRefusalStopsWithoutResendAndAllowsOwnerSwitch(t *testing.T) {
	t.Setenv("CLI_FAKE_MODELS", `[{"value":"default","resolvedModel":"claude-opus-5-5[1m]"},{"value":"opus","resolvedModel":"claude-opus-5-5[1m]"},{"value":"opus[1m]","resolvedModel":"claude-opus-5-5[1m]"},{"value":"sonnet","resolvedModel":"claude-opus-5-5[1m]"},{"value":"sonnet[1m]","resolvedModel":"claude-opus-5-5[1m]"},{"value":"haiku","resolvedModel":"claude-opus-5-5[1m]"},{"value":"opusplan"},{"value":"claude-sonnet-5","resolvedModel":"claude-sonnet-5"}]`)
	for _, tc := range []struct {
		name, text string
		reply      func(string) string
	}{
		{"safeguards", batch3RefusalStopText, batch3RefusalStopReply},
		{"frontier", batch3RefusalFrontierText, batch3RefusalFrontierReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shText := strings.ReplaceAll(tc.text, "'", `'\''`)
			f := startRecoveryCLI(t, recordtest.Row{}, testkit.ClaudeCLIAuthStatus+`case "$*" in *--include-partial-messages*) printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv" ;; esac
echo '{"type":"system","subtype":"init"}'
echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
model=claude-opus-5-5; case "$*" in *'--model claude-sonnet-5'*) model=claude-sonnet-5 ;; esac
while IFS= read -r line; do
  case "$line" in
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
      printf '{"type":"stream_event","event":{"type":"message_start","message":{"model":"%s","usage":{"input_tokens":5}}},"parent_tool_use_id":null}\n' "$model"
      if [ "$model" = claude-sonnet-5 ]; then
        echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"answered by sonnet"}},"parent_tool_use_id":null}'
        echo '{"type":"result","subtype":"success","is_error":false,"result":"answered by sonnet"}'
      else
        echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"`+shText+`"}'
      fi ;;
  esac
done
`)
			id := f.send("", "claude", "original request")
			batch3Idle(f, id)
			if got := strings.Count(f.file("user.jsonl"), `"type":"user"`); got != 1 {
				t.Fatalf("refusal triggered %d requests, want 1 (argv:\n%s)", got, f.file("cli-argv"))
			}
			if got := len(strings.Split(strings.TrimSpace(f.file("cli-argv")), "\n")); got != 1 {
				t.Fatalf("refusal restarted CLI %d times, want 1", got)
			}
			if p := f.proc(id); p == nil || nowOf(p).Busy || !strings.Contains(p.LastState().TurnErr.Text, tc.text) || f.node.Assistants().Recoveries().Of(id) != nil {
				t.Fatalf("idle state after refusal: proc=%+v recovery=%v", p, f.node.Assistants().Recoveries().Of(id))
			}
			kept := []string{
				`{"type":"user","uuid":"u0","timestamp":"2026-01-01T11:59:00Z","isSidechain":false,"message":{"role":"user","content":"kept"}}`,
				`{"type":"assistant","uuid":"a0","parentUuid":"u0","timestamp":"2026-01-01T11:59:01Z","isSidechain":false,"message":{"id":"m0","model":"claude-opus-5-5","role":"assistant","content":[{"type":"text","text":"ok"}]}}`,
			}
			lines := append(append([]string{}, kept...), batch3RefusalStopPrompt, batch3RefusalStopRow, tc.reply(`"isApiErrorMessage":true,`))
			path := batch3WriteAssistantTranscript(t, os.Getenv("HOME"), id, lines...)
			f.send(id, "claude", "try sonnet", modelswitch.Execution{Model: "claude-sonnet-5", Fingerprint: "fp-sonnet"})
			batch3Idle(f, id)
			if got, err := os.ReadFile(path); err != nil || string(got) != strings.Join(kept, "\n")+"\n" {
				t.Fatalf("refused tail was not pruned before owner switch (err=%v):\n%s", err, got)
			}
			if p2 := f.proc(id); !strings.Contains(f.file("cli-argv"), "--model claude-sonnet-5") || p2 == nil || p2.Runs().Model != "claude-sonnet-5" || p2.LastState().TurnErr.Text != "" {
				t.Fatalf("owner switch failed: proc=%+v argv=%s", p2, f.file("cli-argv"))
			}
		})
	}
}

func TestAssistantMidChainSafeguardsRefusalStopsImmediately(t *testing.T) {
	t.Setenv("CLI_FAKE_MODELS", `[{"value":"default"},{"value":"primary-model","resolvedModel":"primary-model"},{"value":"fallback-model","resolvedModel":"fallback-model"},{"value":"third-model","resolvedModel":"third-model"}]`)
	f := startRecoveryCLI(t, recordtest.Row{}, testkit.ClaudeCLIAuthStatus+`case "$*" in *--include-partial-messages*) printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv" ;; esac
echo '{"type":"system","subtype":"init"}'
echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
model=primary-model; case "$*" in *'--model fallback-model'*) model=fallback-model ;; *'--model third-model'*) model=third-model ;; esac
while IFS= read -r line; do
  case "$line" in
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
      printf '{"type":"stream_event","event":{"type":"message_start","message":{"model":"%s","usage":{"input_tokens":5}}},"parent_tool_use_id":null}\n' "$model"
      if [ "$model" = primary-model ]; then echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"There is an issue with the selected model (primary-model). It may not exist or you may not have access to it."}'
      elif [ "$model" = fallback-model ]; then echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: Opus 5.5'\''s safeguards flagged this message"}'
      else echo '{"type":"result","subtype":"success","is_error":false,"result":"should not run third-model"}'; fi ;;
  esac
done
`)
	id := f.send("", "claude", "start")
	batch3Idle(f, id)
	if got := strings.Count(f.file("user.jsonl"), `"type":"user"`); got != 3 || strings.Contains(f.file("cli-argv"), "--model third-model") {
		t.Fatalf("mid-chain refusal: attempts=%d argv=\n%s", got, f.file("cli-argv"))
	}
	if p := f.proc(id); p == nil || nowOf(p).Busy || !strings.Contains(p.LastState().TurnErr.Text, "safeguards flagged") || f.node.Assistants().Recoveries().Of(id) != nil {
		t.Fatalf("mid-chain refusal state: proc=%v recovery=%v", p != nil, f.node.Assistants().Recoveries().Of(id))
	}
}

func TestAssistantTransientErrorWaitsForManager(t *testing.T) {
	f := startRecoveryCLI(t, recordtest.Row{}, testkit.ClaudeCLIAuthStatus+`printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  case "$line" in *'"type":"user"'*)
    printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
    count=$(cat "$CLI_FAKE_DIR/refusals" 2>/dev/null || echo 0)
    if [ "$count" -eq 0 ]; then
      echo 1 > "$CLI_FAKE_DIR/refusals"
      echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 503 no eligible upstream account is currently available"}'
    else
      echo '{"type":"stream_event","event":{"type":"message_start","message":{"model":"primary-model","usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"answered"}},"parent_tool_use_id":null}'
      echo '{"type":"result","subtype":"success","is_error":false,"result":"answered"}'
    fi ;;
  esac
done
`)
	id := f.send("", "claude", "original request")
	batch3Idle(f, id)
	if got := f.file("user.jsonl"); strings.Count(got, `"type":"user"`) != 1 || strings.Count(got, "original request") != 1 {
		t.Fatalf("node started a retry instead of waiting for the manager: %s", got)
	}
}

func TestAssistantAccountRestrictedWithModelUnavailableWordingDoesNotRetry(t *testing.T) {
	const errText = `API Error: 503 {\"error\":{\"code\":\"account_disabled\",\"message\":\"Model not available for this account\"}}`
	f := startRecoveryCLI(t, recordtest.Row{}, testkit.ClaudeCLIAuthStatus+`printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  case "$line" in *'"type":"user"'*)
    printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
    count=$(cat "$CLI_FAKE_DIR/failures" 2>/dev/null || echo 0)
    if [ "$count" -eq 0 ]; then
      echo 1 > "$CLI_FAKE_DIR/failures"
      echo '{"type":"stream_event","event":{"type":"message_start","message":{"model":"primary-model","usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"first answer"}},"parent_tool_use_id":null}'
      echo '{"type":"result","subtype":"success","is_error":false,"result":"first answer"}'
    else
      echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"`+errText+`"}'
    fi ;;
  esac
done
`)
	id := f.send("", "claude", "original request")
	batch3Idle(f, id)
	batch3WriteProcessTranscript(t, f.proc(id), id,
		`{"type":"assistant","uuid":"first","timestamp":"2026-11-10T00:00:00Z","message":{"role":"assistant","model":"primary-model","content":[{"type":"text","text":"first answer"}]}}`)
	startAssistantReplyOf(t, f.call("assistant.send", map[string]any{
		"session_id": id, "cwd": startAssistantDir(), "launcher": "claude", "text": "next request",
		"origin": "user", "origin_known": true,
	}))
	batch3Idle(f, id)
	got := f.file("user.jsonl")
	if strings.Count(got, `"type":"user"`) != 2 || strings.Count(got, "next request") != 1 || strings.Contains(got, "temporary model-service error") {
		t.Fatalf("node retried an explicit account_disabled error with model-unavailable wording: %s", got)
	}
	raw := `API Error: 503 {"error":{"code":"account_disabled","message":"Model not available for this account"}}`
	if assistantrecovery.ModelRouteUnavailable(raw) {
		t.Fatalf("ModelRouteUnavailable(%q) = true, want false", raw)
	}
	v := assistantrecovery.ClassifyFailure(true, false, false, false, false, false, "claude", raw, "primary-model", time.Now(), time.Now(), time.Hour, []string{proto.TurnErrorTransient})
	if !v.Stop() || v.Missing() || v.Ordinary() || v.DeferScheduler() {
		t.Fatalf("ClassifyFailure(%q) = %+v, want stop-only verdict", raw, v)
	}
}

func TestAssistantTransientErrorRetriesAModelThatJustAnswered(t *testing.T) {
	f := startRecoveryCLI(t, recordtest.Row{}, testkit.ClaudeCLIAuthStatus+`printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  case "$line" in *'"type":"user"'*)
    printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
    count=$(cat "$CLI_FAKE_DIR/failures" 2>/dev/null || echo 0)
    if [ "$count" -eq 0 ]; then
      echo 1 > "$CLI_FAKE_DIR/failures"
      echo '{"type":"stream_event","event":{"type":"message_start","message":{"model":"primary-model","usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"first answer"}},"parent_tool_use_id":null}'
      echo '{"type":"result","subtype":"success","is_error":false,"result":"first answer"}'
    elif [ "$count" -eq 1 ]; then
      echo 2 > "$CLI_FAKE_DIR/failures"
      echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"There is an issue with the selected model (primary-model). It may not exist or you may not have access to it."}'
    else
      echo '{"type":"stream_event","event":{"type":"message_start","message":{"model":"primary-model","usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"recovered answer"}},"parent_tool_use_id":null}'
      echo '{"type":"result","subtype":"success","is_error":false,"result":"recovered answer"}'
    fi ;;
  esac
done
`)
	id := f.send("", "claude", "original request")
	batch3Idle(f, id)
	batch3WriteProcessTranscript(t, f.proc(id), id,
		`{"type":"assistant","uuid":"first","timestamp":"2026-11-10T00:00:00Z","message":{"role":"assistant","model":"primary-model","content":[{"type":"text","text":"first answer"}]}}`)
	startAssistantReplyOf(t, f.call("assistant.send", map[string]any{
		"session_id": id, "cwd": startAssistantDir(), "launcher": "claude", "text": "next request",
		"origin": "user", "origin_known": true,
	}))
	batch3Idle(f, id)
	got := f.file("user.jsonl")
	if strings.Count(got, "next request") != 1 {
		t.Fatalf("the owner's message was not sent exactly once: %s", got)
	}
	var retryText string
	for _, raw := range strings.Split(strings.TrimSpace(got), "\n") {
		var line struct {
			Message struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatal(err)
		}
		for _, block := range line.Message.Content {
			if strings.Contains(block.Text, "temporary model-service error") {
				retryText = block.Text
			}
		}
	}
	if retryText != prompts.RenderModelRetry() {
		t.Fatalf("a transient model route did not use the retry prompt: %s", got)
	}
	p := f.proc(id)
	if p == nil {
		t.Fatal("missing process after recovery")
	}
	asked, _, _ := p.TurnAsked()
	if nowOf(p).ReplyModel != "primary-model" || asked.RepliedAt.IsZero() {
		t.Fatalf("the recovered model did not answer: %+v", p)
	}
}

func TestAssistantServiceFailureDoesNotSwitchLauncher(t *testing.T) {
	t.Setenv("CLI_FAKE_MODELS", `[{"value":"default","displayName":"Default"},{"value":"primary-model","resolvedModel":"primary-model","displayName":"Primary"},{"value":"fallback-model","resolvedModel":"fallback-model","displayName":"Fallback"}]`)
	f := startRecoveryCLI(t, recordtest.Row{}, testkit.ClaudeCLIAuthStatus+`printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init"}'
echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
model=primary-model
case "$*" in *'--model fallback-model'*) model=fallback-model ;; esac
while IFS= read -r line; do
  case "$line" in
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
      count=$(cat "$CLI_FAKE_DIR/attempts" 2>/dev/null || echo 0)
      count=$((count+1))
      echo "$count" > "$CLI_FAKE_DIR/attempts"
      if [ "$count" -le 2 ]; then
        if [ "$count" -eq 2 ]; then
          echo '{"type":"stream_event","event":{"type":"message_start","message":{"model":"primary-model","usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
        fi
        echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 503 no eligible upstream account is currently available"}'
      else
        printf '{"type":"stream_event","event":{"type":"message_start","message":{"model":"%s","usage":{"input_tokens":5}}},"parent_tool_use_id":null}\n' "$model"
        echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"answered by fallback"}},"parent_tool_use_id":null}'
        echo '{"type":"result","subtype":"success","is_error":false,"result":"answered by fallback"}'
      fi ;;
  esac
done
`)
	id := f.send("", "claude", "original request")
	batch3Idle(f, id)
	if got := f.file("user.jsonl"); strings.Count(got, `"type":"user"`) != 1 {
		t.Fatalf("node replayed an outage instead of awaiting scheduled recovery: %s", got)
	}
	if got := f.file("cli-argv"); strings.Contains(got, "--model fallback-model") {
		t.Fatalf("temporary outage switched models before manager recovery: %s", got)
	}
}

func TestAssistantRecoveryResendIsNoInterjection(t *testing.T) {
	t.Setenv("CLI_FAKE_MODELS", `[{"value":"default","displayName":"Default"},{"value":"primary-model","resolvedModel":"primary-model","displayName":"Primary"},{"value":"fallback-model","resolvedModel":"fallback-model","displayName":"Fallback"}]`)
	f := startRecoveryCLI(t, recordtest.Row{}, testkit.ClaudeCLIAuthStatus+`printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init","claude_code_version":"2.1.322"}'
echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
model=primary-model
case "$*" in *'--model fallback-model'*) model=fallback-model ;; esac
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$CLI_FAKE_DIR/stdin.jsonl"
  case "$line" in
    *'"type":"control_request"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$id" ;;
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
      count=$(cat "$CLI_FAKE_DIR/attempts" 2>/dev/null || echo 0)
      count=$((count+1))
      echo "$count" > "$CLI_FAKE_DIR/attempts"
      if [ "$count" -eq 1 ]; then
        echo '{"type":"stream_event","event":{"type":"message_start","message":{"model":"primary-model","usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
        echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"There is an issue with the selected model (primary-model). It may not exist or you may not have access to it."}'
      elif [ "$count" -eq 2 ]; then
        echo '{"type":"stream_event","event":{"type":"message_start","message":{"model":"primary-model","usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
        (sleep 0.5; echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"There is an issue with the selected model (primary-model). It may not exist or you may not have access to it."}') &
      else
        printf '{"type":"stream_event","event":{"type":"message_start","message":{"model":"%s","usage":{"input_tokens":5}}},"parent_tool_use_id":null}\n' "$model"
        echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"answered by fallback"}},"parent_tool_use_id":null}'
        echo '{"type":"result","subtype":"success","is_error":false,"result":"answered by fallback"}'
      fi ;;
  esac
done
`)
	id := startAssistantReplyOf(t, f.call("assistant.send", map[string]any{
		"cwd": startAssistantDir(), "launcher": "claude", "text": "original request",
		"model_fingerprint": "fp", "interject_background": true,
	})).SessionID
	f.until("the same-model retry, then the next launcher model's resend", func() bool {
		return strings.Count(f.file("user.jsonl"), `"type":"user"`) == 3
	})
	batch3Idle(f, id)
	if p := f.proc(id); p == nil || p.Runs().Model != "fallback-model" {
		t.Fatalf("the next model did not answer: %+v", p)
	}
	notes := map[string]bool{prompts.RenderInterject(prompts.Interject{}): true, prompts.RenderInterject(prompts.Interject{Background: true}): true}
	lines := strings.Split(strings.TrimSpace(f.file("user.jsonl")), "\n")
	for i, raw := range lines {
		var line struct {
			Message struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatal(err)
		}
		retry, note := false, false
		for _, block := range line.Message.Content {
			retry = retry || block.Text == prompts.RenderModelRetry()
			note = note || notes[block.Text]
		}
		if i > 0 && !retry {
			t.Fatalf("resend %d is not the model retry prompt: %s", i, raw)
		}
		if note {
			t.Errorf("resend %d (%s) carries the mid-turn interjection note: %s", i, map[int]string{0: "the owner's message", 1: "same-model retry", 2: "next model"}[i], raw)
		}
	}
	if got := f.file("stdin.jsonl"); strings.Contains(got, `"subtype":"background_tasks"`) {
		t.Errorf("a recovery resend moved foreground work to the background:\n%s", got)
	}
}

func TestAssistantRecoveryStopsAfterBothModelsAndTheirRetries(t *testing.T) {
	t.Setenv("CLI_FAKE_MODELS", `[{"value":"default"},{"value":"primary-model","resolvedModel":"primary-model"},{"value":"fallback-model","resolvedModel":"fallback-model"}]`)
	f := startRecoveryCLI(t, recordtest.Row{}, testkit.ClaudeCLIAuthStatus+`echo '{"type":"system","subtype":"init"}'
echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
model=primary-model
case "$*" in *'--model fallback-model'*) model=fallback-model ;; esac
while IFS= read -r line; do
  case "$line" in
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
      printf '{"type":"stream_event","event":{"type":"message_start","message":{"model":"%s","usage":{"input_tokens":5}}},"parent_tool_use_id":null}\n' "$model"
      echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"There is an issue with the selected model ('"$model"'). It may not exist or you may not have access to it."}' ;;
  esac
done
`)
	id := f.send("", "claude", "original request")
	batch3Idle(f, id)
	if got := strings.Count(f.file("user.jsonl"), `"type":"user"`); got != 3 {
		t.Fatalf("two unavailable models made %d requests, want 3", got)
	}
	p := f.proc(id)
	if p == nil || p.Runs().Model != "fallback-model" || nowOf(p).ReplyModel != "fallback-model" || nowOf(p).Busy {
		t.Fatalf("the exhausted recovery did not retain the final model and error state: model=%q reply=%q busy=%v", p.Runs().Model, nowOf(p).ReplyModel, nowOf(p).Busy)
	}
}

func TestAssistantProcessExitClearsItsRecovery(t *testing.T) {
	f := startRecoveryCLI(t, recordtest.Row{}, testkit.ClaudeCLIAuthStatus+runnerexit.ExitOnRetry)
	id := f.send("", "claude", "original request")
	batch3Idle(f, id)
	if got := strings.Count(f.file("user.jsonl"), `"type":"user"`); got != 1 {
		t.Fatalf("temporary failure was immediately replayed: %d sends", got)
	}
	f.ask("session.close", id, nil)
	f.until("the exited process to publish its final state", func() bool {
		return f.node.Assistants().Session(id) == nil && f.node.Assistants().Recoveries().Of(id) == nil
	})
}

func TestTaskExecutionEachTurnCanRetryWithoutModelFallback(t *testing.T) {
	t.Setenv("CLI_FAKE_MODELS", `[{"value":"default","displayName":"Default"},{"value":"primary-model","resolvedModel":"primary-model"},{"value":"fallback-model","resolvedModel":"fallback-model"}]`)
	f := startRecoveryCLI(t, recordtest.Row{}, batch3ClaudeLikeCLI)
	if err := os.MkdirAll(startAssistantDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	retryResult := filepath.Join(f.dir, "retry-result")
	t.Setenv("CLI_FAKE_RETRY_RESULT_GATE", retryResult)
	execution := modelswitch.Execution{Strict: true}
	var id string
	var process any
	for turn := 1; turn <= 3; turn++ {
		if err := os.WriteFile(filepath.Join(f.dir, "attempts"), []byte("0\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		next := startAssistantReplyOf(t, f.call("assistant.send", map[string]any{
			"session_id": id, "cwd": startAssistantDir(), "launcher": "claude",
			"text": "task request", "task_execution": execution.Strict,
			"origin": "user", "origin_known": true,
		})).SessionID
		if id != "" && next != id {
			t.Fatalf("send turn %d: previous=%q next=%q", turn, id, next)
		}
		id = next
		f.until("the same-model retry", func() bool {
			return strings.Count(f.file("user.jsonl"), `"type":"user"`) >= 2*turn
		})
		f.until("the recovery send to return", func() bool {
			_, sending := f.node.Assistants().Recoveries().Sending(id)
			return f.node.Assistants().Recoveries().Of(id) != nil && !sending
		})
		if err := os.WriteFile(retryResult, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		batch3Idle(f, id)
		if err := os.Remove(retryResult); err != nil {
			t.Fatal(err)
		}
		if count := strings.Count(f.file("user.jsonl"), `"type":"user"`); count != 2*turn {
			t.Fatalf("turn %d ended after %d total attempts, want %d", turn, count, 2*turn)
		}
		p := f.proc(id)
		if p == nil {
			t.Fatalf("turn %d lost its process", turn)
		}
		if turn == 1 {
			process = p
		} else if p != process {
			t.Fatalf("turn %d replaced the process", turn)
		}
		_, _, recovery := p.TurnAsked()
		model, failure := p.Runs(), p.LastState().TurnErr
		if !model.Strict || model.Model == "fallback-model" || !strings.Contains(failure.Text, "503") {
			t.Errorf("turn %d ended with model %+v and error %q", turn, model, failure)
		}
		if recovery != nil {
			t.Errorf("turn %d left its exhausted recovery on the idle process", turn)
		}
		row := listRows(f.testNode)[id]
		if row.SessionID != id || row.TurnErrorKind != proto.TurnErrorUser || !strings.Contains(row.TurnError, "503") {
			t.Fatalf("turn %d exposed a failure for generic continuation: %+v", turn, row)
		}
	}
	if strings.Contains(f.file("cli-argv"), "--model fallback-model") {
		t.Fatal("task silently changed models")
	}
	if rep := f.call("assistant.send", map[string]any{
		"session_id": id, "text": "Continue", "client_msg_id": "model-retry:" + id + ":1:1",
	}); rep.result != "" || !strings.Contains(rep.message, "assistant recovery superseded") {
		t.Fatalf("stale manager continuation was not refused with superseded error: %+v", rep)
	}
	if count := strings.Count(f.file("user.jsonl"), `"type":"user"`); count != 6 {
		t.Fatalf("stale manager continuation reached the conversation: %d total sends", count)
	}
}

func TestAssistantFallbackAsksClaudeForItsTasks(t *testing.T) {
	t.Setenv("CLI_FAKE_MODELS", `[{"value":"default","displayName":"Default"},{"value":"primary-model","resolvedModel":"primary-model"},{"value":"fallback-model","resolvedModel":"fallback-model"}]`)
	f := startRecoveryCLI(t, recordtest.Row{}, batch3ClaudeLikeCLI)
	id := f.send("", "claude", "original request")
	f.until("the retry and fallback on the next launcher model", func() bool {
		return strings.Count(f.file("user.jsonl"), `"type":"user"`) == 3
	})
	batch3Idle(f, id)
	if p := f.proc(id); p == nil || p.Runs().Model != "fallback-model" {
		t.Fatalf("the next model did not take the turn: %+v", p)
	}
	if got := f.file("cli-argv"); !strings.Contains(got, "--model fallback-model") {
		t.Fatalf("no process was started on the fallback model: %s", got)
	}
}
