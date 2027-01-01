package transcripttail

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

func TestSDKPendingLargeToolResultClosesStopHookSummaryParityWithNewFile(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	bigOut := strings.Repeat("x", 16<<10)

	cases := []struct {
		name           string
		lines          []string
		wantTurnOpen   bool
		wantTurnClosed bool
	}{
		{
			name: "single >8KiB tool_result clears sdkPending and allows stop_hook_summary",
			lines: []string{
				fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"inspect repo"}}`, t0.Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_big_1","name":"Bash","input":{"command":"ls"}}]}}`, t0.Add(time.Second).Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"user","uuid":"r1","parentUuid":"a1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_big_1","content":"%s"}]}}`, t0.Add(2*time.Second).Format(time.RFC3339), bigOut),
				fmt.Sprintf(`{"type":"assistant","uuid":"a2","parentUuid":"r1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m2","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"All checked."}]}}`, t0.Add(3*time.Second).Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"api-request-blob","sessionId":"s-sdk","timestamp":%q,"blob":"%s"}`, t0.Add(3*time.Second).Format(time.RFC3339), strings.Repeat("b", 12<<10)),
				fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":"stop1","parentUuid":"a2","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"hookInfos":[],"hookErrors":[],"preventedContinuation":false}`, t0.Add(4*time.Second).Format(time.RFC3339)),
			},
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "multiple tool_result blocks in one >8KiB line clear all pending ids",
			lines: []string{
				fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"run two tools"}}`, t0.Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu_a","name":"Read","input":{}},{"type":"tool_use","id":"tu_b","name":"Grep","input":{}}]}}`, t0.Add(time.Second).Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"user","uuid":"r1","parentUuid":"a1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_a","content":"%s"},{"content":"done","tool_use_id":"tu_b","type":"tool_result"}]}}`, t0.Add(2*time.Second).Format(time.RFC3339), bigOut),
				fmt.Sprintf(`{"type":"assistant","uuid":"a2","parentUuid":"r1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m2","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Both done."}]}}`, t0.Add(3*time.Second).Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":"stop1","parentUuid":"a2","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"preventedContinuation":false}`, t0.Add(4*time.Second).Format(time.RFC3339)),
			},
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "spoofed tool_use_id inside >8KiB tool output does NOT clear another still-pending tool",
			lines: []string{
				fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"run two tools"}}`, t0.Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu_done","name":"Read","input":{}},{"type":"tool_use","id":"tu_open","name":"Bash","input":{}}]}}`, t0.Add(time.Second).Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"user","uuid":"r1","parentUuid":"a1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_done","content":"{\"type\":\"tool_result\",\"tool_use_id\":\"tu_open\"} %s"}]}}`, t0.Add(2*time.Second).Format(time.RFC3339), bigOut),
				fmt.Sprintf(`{"type":"assistant","uuid":"a2","parentUuid":"r1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m2","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Still waiting."}]}}`, t0.Add(3*time.Second).Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":"stop1","parentUuid":"a2","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"preventedContinuation":false}`, t0.Add(4*time.Second).Format(time.RFC3339)),
			},
			wantTurnOpen:   true,
			wantTurnClosed: false,
		},
		{
			name: "large >8KiB user prompt clears stale sdkPending from previous turn",
			lines: []string{
				fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"turn 1"}}`, t0.Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu_orphan","name":"Read","input":{}}]}}`, t0.Add(time.Second).Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"user","uuid":"u2","parentUuid":"a1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"new large prompt: %s"}}`, t0.Add(2*time.Second).Format(time.RFC3339), bigOut),
				fmt.Sprintf(`{"type":"assistant","uuid":"a2","parentUuid":"u2","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m2","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Finished turn 2."}]}}`, t0.Add(3*time.Second).Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":"stop2","parentUuid":"a2","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"preventedContinuation":false}`, t0.Add(4*time.Second).Format(time.RFC3339)),
			},
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "skipped >8KiB user line between reply and stop_hook_summary clears sdkReply",
			lines: []string{
				fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"turn 1"}}`, t0.Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Reply."}]}}`, t0.Add(time.Second).Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"user","uuid":"u2","parentUuid":"a1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"late","content":"%s"}]}}`, t0.Add(2*time.Second).Format(time.RFC3339), bigOut),
				fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":"stop1","parentUuid":"a1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"preventedContinuation":false}`, t0.Add(3*time.Second).Format(time.RFC3339)),
			},
			wantTurnOpen:   true,
			wantTurnClosed: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "sdk.jsonl")
			// Also test with >384 KiB prefix padding so ReadQuickMeta exercises the real tail window (>Window).
			padded := append([]string{
				fmt.Sprintf(`{"type":"user","uuid":"u0","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"seed"}}`, t0.Add(-time.Hour).Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"api-request-blob","sessionId":"s-sdk","timestamp":%q,"blob":"%s"}`, t0.Add(-30*time.Minute).Format(time.RFC3339), strings.Repeat("p", Window+16<<10)),
			}, tc.lines...)
			st := writeTailLines(t, path, padded)

			f := transcript.NewFile(path)
			if _, err := f.Refresh(); err != nil {
				t.Fatalf("Refresh: %v", err)
			}
			full := f.Meta()
			quick := ReadQuickMeta(path, st)

			if full.TurnOpen != tc.wantTurnOpen || full.TurnClosed != tc.wantTurnClosed {
				t.Fatalf("NewFile: open=%v closed=%v, want open=%v closed=%v", full.TurnOpen, full.TurnClosed, tc.wantTurnOpen, tc.wantTurnClosed)
			}
			if quick.ClaudeTurn != full.TurnOpen || quick.TurnClosed != full.TurnClosed {
				t.Fatalf("ReadQuickMeta mismatch with NewFile: quick=(open:%v closed:%v) full=(open:%v closed:%v)",
					quick.ClaudeTurn, quick.TurnClosed, full.TurnOpen, full.TurnClosed)
			}
		})
	}
}

func TestSDKPendingSkippedNonPromptUserLinesParityWithNewFile(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	bigOut := strings.Repeat("y", 16<<10)

	marshalUserLine := func(t *testing.T, content any) string {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"type":       "user",
			"uuid":       "u2",
			"parentUuid": "a1",
			"sessionId":  "s-sdk",
			"entrypoint": "sdk-cli",
			"timestamp":  t0.Add(2 * time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"role":    "user",
				"content": content,
			},
		})
		if err != nil {
			t.Fatalf("marshal user line: %v", err)
		}
		if len(raw) <= 8<<10 {
			t.Fatalf("user line len=%d, want >8 KiB", len(raw))
		}
		return string(raw)
	}

	rawUserLine := func(t *testing.T, contentJSON string) string {
		t.Helper()
		line := fmt.Sprintf(`{"type":"user","uuid":"u2","parentUuid":"a1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":%s}}`,
			t0.Add(2*time.Second).Format(time.RFC3339), contentJSON)
		if len(line) <= 8<<10 {
			t.Fatalf("raw user line len=%d, want >8 KiB", len(line))
		}
		return line
	}

	buildScenario := func(midLine string, reopenWake bool) []string {
		lines := []string{
			fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"start tools"}}`, t0.Format(time.RFC3339)),
			fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu_done","name":"Read","input":{}},{"type":"tool_use","id":"tu_open","name":"Bash","input":{}}]}}`, t0.Add(time.Second).Format(time.RFC3339)),
			midLine,
		}
		replyParent := "u2"
		if reopenWake {
			lines = append(lines,
				fmt.Sprintf(`{"type":"user","uuid":"u-wake","parentUuid":"u2","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":"<task-notification><task-id>wake1</task-id><status>completed</status><summary>woke</summary></task-notification>"}}`, t0.Add(2500*time.Millisecond).Format(time.RFC3339)),
			)
			replyParent = "u-wake"
		}
		lines = append(lines,
			fmt.Sprintf(`{"type":"assistant","uuid":"a2","parentUuid":%q,"sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m2","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"interim reply"}]}}`, replyParent, t0.Add(3*time.Second).Format(time.RFC3339)),
			fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":"stop1","parentUuid":"a2","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"preventedContinuation":false}`, t0.Add(4*time.Second).Format(time.RFC3339)),
		)
		return lines
	}

	cases := []struct {
		name           string
		midLine        string
		reopenWake     bool
		wantTurnOpen   bool
		wantTurnClosed bool
	}{
		{
			name:           ">8KiB string task-notification (literal tags) keeps pending tool open",
			midLine:        rawUserLine(t, fmt.Sprintf(`"<task-notification><task-id>bg1</task-id><status>completed</status><summary>%s</summary></task-notification>"`, bigOut)),
			wantTurnOpen:   true,
			wantTurnClosed: false,
		},
		{
			name:           ">8KiB string task-notification (unicode escaped) keeps pending tool open",
			midLine:        marshalUserLine(t, fmt.Sprintf("<task-notification><task-id>bg2</task-id><status>completed</status><summary>%s</summary></task-notification>", bigOut)),
			wantTurnOpen:   true,
			wantTurnClosed: false,
		},
		{
			name:           ">8KiB array task-notification wrapped with persona-context and caveat keeps pending tool open",
			midLine:        marshalUserLine(t, []map[string]any{{"type": "text", "text": fmt.Sprintf("<persona-context>%s</persona-context>\n<local-command-caveat>note</local-command-caveat>\n<task-notification><task-id>bg3</task-id><status>completed</status><summary>ok</summary></task-notification>", bigOut)}}),
			wantTurnOpen:   true,
			wantTurnClosed: false,
		},
		{
			name:           ">8KiB local-command-stdout keeps pending tool open",
			midLine:        rawUserLine(t, fmt.Sprintf(`"<local-command-stdout>%s</local-command-stdout>"`, bigOut)),
			wantTurnOpen:   true,
			wantTurnClosed: false,
		},
		{
			name:           ">8KiB bash-stdout keeps pending tool open",
			midLine:        rawUserLine(t, fmt.Sprintf(`"<bash-stdout>%s</bash-stdout>"`, bigOut)),
			wantTurnOpen:   true,
			wantTurnClosed: false,
		},
		{
			name:           ">8KiB request interrupted by user keeps pending tool open",
			midLine:        marshalUserLine(t, fmt.Sprintf("<persona-context>%s</persona-context>\n[Request interrupted by user]", bigOut)),
			reopenWake:     true,
			wantTurnOpen:   true,
			wantTurnClosed: false,
		},
		{
			name:           ">8KiB pure system-reminder keeps pending tool open",
			midLine:        rawUserLine(t, fmt.Sprintf(`"<system-reminder>%s</system-reminder>"`, bigOut)),
			wantTurnOpen:   true,
			wantTurnClosed: false,
		},
		{
			name:           ">8KiB /compact command keeps pending tool open",
			midLine:        marshalUserLine(t, fmt.Sprintf("<command-name>/compact</command-name><command-args>%s</command-args>", bigOut)),
			wantTurnOpen:   true,
			wantTurnClosed: false,
		},
		{
			name:           ">8KiB content[] tool_result + non-prompt notice deletes only returned id and keeps open tool",
			midLine:        marshalUserLine(t, []map[string]any{{"type": "tool_result", "tool_use_id": "tu_done", "content": bigOut}, {"type": "text", "text": "<system-reminder>extra context</system-reminder>"}}),
			wantTurnOpen:   true,
			wantTurnClosed: false,
		},
		{
			name:           ">8KiB content[] tool_result + task-notification deletes only returned id and keeps open tool",
			midLine:        rawUserLine(t, fmt.Sprintf(`[{"type":"tool_result","tool_use_id":"tu_done","content":"%s"},{"type":"text","text":"<task-notification><task-id>bg4</task-id><status>completed</status><summary>done</summary></task-notification>"}]`, bigOut)),
			wantTurnOpen:   true,
			wantTurnClosed: false,
		},
		{
			name:           ">8KiB real user string prompt clears stale sdkPending and allows stop_hook_summary",
			midLine:        marshalUserLine(t, fmt.Sprintf("real prompt %s", bigOut)),
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name:           ">8KiB real user array text block clears stale sdkPending and allows stop_hook_summary",
			midLine:        marshalUserLine(t, []map[string]any{{"type": "text", "text": fmt.Sprintf("real array prompt %s", bigOut)}}),
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "sdk-nonprompt.jsonl")
			padded := append([]string{
				fmt.Sprintf(`{"type":"user","uuid":"u0","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"seed"}}`, t0.Add(-time.Hour).Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"api-request-blob","sessionId":"s-sdk","timestamp":%q,"blob":"%s"}`, t0.Add(-30*time.Minute).Format(time.RFC3339), strings.Repeat("p", Window+16<<10)),
			}, buildScenario(tc.midLine, tc.reopenWake)...)
			st := writeTailLines(t, path, padded)

			f := transcript.NewFile(path)
			if _, err := f.Refresh(); err != nil {
				t.Fatalf("Refresh: %v", err)
			}
			full := f.Meta()
			quick := ReadQuickMeta(path, st)

			if full.TurnOpen != tc.wantTurnOpen || full.TurnClosed != tc.wantTurnClosed {
				t.Fatalf("NewFile: open=%v closed=%v, want open=%v closed=%v", full.TurnOpen, full.TurnClosed, tc.wantTurnOpen, tc.wantTurnClosed)
			}
			if quick.ClaudeTurn != full.TurnOpen || quick.TurnClosed != full.TurnClosed {
				t.Fatalf("ReadQuickMeta mismatch with NewFile: quick=(open:%v closed:%v) full=(open:%v closed:%v)",
					quick.ClaudeTurn, quick.TurnClosed, full.TurnOpen, full.TurnClosed)
			}
		})
	}
}

func TestLargeTurnClosingUserLinesParityWithNewFile(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	bigOut := strings.Repeat("z", 16<<10)

	marshalUserLine := func(t *testing.T, uuid, parent string, ts time.Time, content any) string {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"type":       "user",
			"uuid":       uuid,
			"parentUuid": parent,
			"sessionId":  "s-sdk",
			"entrypoint": "sdk-cli",
			"timestamp":  ts.Format(time.RFC3339),
			"message": map[string]any{
				"role":    "user",
				"content": content,
			},
		})
		if err != nil {
			t.Fatalf("marshal user line: %v", err)
		}
		if len(raw) <= 8<<10 {
			t.Fatalf("user line len=%d, want >8 KiB", len(raw))
		}
		return string(raw)
	}

	rawUserLine := func(t *testing.T, uuid, parent string, ts time.Time, contentJSON string) string {
		t.Helper()
		line := fmt.Sprintf(`{"type":"user","uuid":%q,"parentUuid":%q,"sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":%s}}`,
			uuid, parent, ts.Format(time.RFC3339), contentJSON)
		if len(line) <= 8<<10 {
			t.Fatalf("raw user line len=%d, want >8 KiB", len(line))
		}
		return line
	}

	// Open-turn sdk-cli prefix with pending tool_use calls (no artificial reopenWake).
	pendingPrefix := func() []string {
		return []string{
			fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"start work"}}`, t0.Format(time.RFC3339)),
			fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu_done","name":"Read","input":{}},{"type":"tool_use","id":"tu_open","name":"Bash","input":{}}]}}`, t0.Add(time.Second).Format(time.RFC3339)),
		}
	}

	// Closed turn followed by a local slash command (sets localTurn=true, beforeLocal=[false,true]).
	closedThenLocalPrefix := func(cmd string) []string {
		return []string{
			fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"plan","message":{"role":"user","content":"done work"}}`, t0.Format(time.RFC3339)),
			fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"All set."}]}}`, t0.Add(time.Second).Format(time.RFC3339)),
			fmt.Sprintf(`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"durationMs":1000}`, t0.Add(2*time.Second).Format(time.RFC3339)),
			fmt.Sprintf(`{"type":"user","uuid":"lc1","parentUuid":"d1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":%q}}`, t0.Add(3*time.Second).Format(time.RFC3339), cmd),
		}
	}

	// Open sdk-cli turn with pending tool_use plus a direct large local-command/bash output (no <bash-input> in between).
	cases := []struct {
		name           string
		lines          []string
		wantTurnOpen   bool
		wantTurnClosed bool
	}{
		{
			name: "bare >8KiB string interrupt with persona-context closes pending sdk-cli turn",
			lines: append(pendingPrefix(),
				marshalUserLine(t, "u2", "a1", t0.Add(2*time.Second), fmt.Sprintf("<persona-context>%s</persona-context>\n[Request interrupted by user]", bigOut)),
			),
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "bare >8KiB string interrupt with escaped pasted_content closes pending sdk-cli turn",
			lines: append(pendingPrefix(),
				rawUserLine(t, "u2", "a1", t0.Add(2*time.Second), fmt.Sprintf(`"<\\pasted_content id=\"p1\">%s<\\/pasted_content id=\"p1\">\n[Request interrupted by user for tool use]"`, strings.Repeat(" ", 16<<10))),
			),
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "bare >8KiB array interrupt with persona-context closes pending sdk-cli turn",
			lines: append(pendingPrefix(),
				marshalUserLine(t, "u2", "a1", t0.Add(2*time.Second), []map[string]any{
					{"type": "text", "text": fmt.Sprintf("<persona-context>%s</persona-context>\n<local-command-caveat>note</local-command-caveat>\n[Request interrupted by user]", bigOut)},
				}),
			),
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "bare >8KiB mixed content[] tool_result + interrupt closes pending sdk-cli turn",
			lines: append(pendingPrefix(),
				marshalUserLine(t, "u2", "a1", t0.Add(2*time.Second), []map[string]any{
					{"type": "tool_result", "tool_use_id": "tu_done", "content": bigOut},
					{"type": "text", "text": "[Request interrupted by user for tool use]"},
				}),
			),
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "bare >8KiB interrupt followed by stop_hook_summary stays closed even with pending tool_use",
			lines: append(pendingPrefix(),
				marshalUserLine(t, "u2", "a1", t0.Add(2*time.Second), fmt.Sprintf("<persona-context>%s</persona-context>\n[Request interrupted by user]", bigOut)),
				fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":"stop1","parentUuid":"u2","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"preventedContinuation":false}`, t0.Add(3*time.Second).Format(time.RFC3339)),
			),
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "bare >8KiB literal local-command-stdout rolls back local turn to closed",
			lines: append(closedThenLocalPrefix("<command-name>/status</command-name>"),
				rawUserLine(t, "lo1", "lc1", t0.Add(4*time.Second), fmt.Sprintf(`"<local-command-stdout>%s</local-command-stdout>"`, bigOut)),
			),
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "bare >8KiB unicode-escaped local-command-stdout rolls back local turn to closed",
			lines: append(closedThenLocalPrefix("<command-name>/status</command-name>"),
				marshalUserLine(t, "lo1", "lc1", t0.Add(4*time.Second), fmt.Sprintf("<local-command-stdout>%s</local-command-stdout>", bigOut)),
			),
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "bare >8KiB uppercase-hex unicode-escaped local-command-stderr rolls back local turn to closed",
			lines: append(closedThenLocalPrefix("<command-name>/status</command-name>"),
				rawUserLine(t, "lo1", "lc1", t0.Add(4*time.Second), fmt.Sprintf(`"\u003Clocal-command-stderr\u003E%s\u003C/local-command-stderr\u003E"`, bigOut)),
			),
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "bare >8KiB array local-command-stdout rolls back local turn to closed",
			lines: append(closedThenLocalPrefix("<command-name>/status</command-name>"),
				marshalUserLine(t, "lo1", "lc1", t0.Add(4*time.Second), []map[string]any{
					{"type": "text", "text": fmt.Sprintf("<local-command-stdout>%s</local-command-stdout>", bigOut)},
				}),
			),
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "bare >8KiB literal bash-stdout rolls back local bash turn to closed",
			lines: append(closedThenLocalPrefix("<bash-input>cat large.log</bash-input>"),
				rawUserLine(t, "bo1", "lc1", t0.Add(4*time.Second), fmt.Sprintf(`"<bash-stdout>%s</bash-stdout>"`, bigOut)),
			),
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "bare >8KiB unicode-escaped bash-stdout rolls back local bash turn to closed",
			lines: append(closedThenLocalPrefix("<bash-input>cat large.log</bash-input>"),
				marshalUserLine(t, "bo1", "lc1", t0.Add(4*time.Second), fmt.Sprintf("<bash-stdout>%s</bash-stdout>", bigOut)),
			),
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "bare >8KiB uppercase-hex unicode-escaped bash-stderr rolls back local bash turn to closed",
			lines: append(closedThenLocalPrefix("<bash-input>cat large.log</bash-input>"),
				rawUserLine(t, "bo1", "lc1", t0.Add(4*time.Second), fmt.Sprintf(`"\u003Cbash-stderr\u003E%s\u003C/bash-stderr\u003E"`, bigOut)),
			),
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "bare >8KiB array bash-stdout rolls back local bash turn to closed",
			lines: append(closedThenLocalPrefix("<bash-input>cat large.log</bash-input>"),
				marshalUserLine(t, "bo1", "lc1", t0.Add(4*time.Second), []map[string]any{
					{"type": "text", "text": fmt.Sprintf("<bash-stdout>%s</bash-stdout>", bigOut)},
				}),
			),
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "bare >8KiB local-command-stdout after closed turn with no preceding local command stays closed",
			lines: []string{
				fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"hi"}}`, t0.Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"hello"}]}}`, t0.Add(time.Second).Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"durationMs":500}`, t0.Add(2*time.Second).Format(time.RFC3339)),
				marshalUserLine(t, "lo1", "d1", t0.Add(3*time.Second), fmt.Sprintf("<local-command-stdout>%s</local-command-stdout>", bigOut)),
			},
			wantTurnOpen:   false,
			wantTurnClosed: true,
		},
		{
			name: "bare >8KiB bash-stdout during open pending sdk-cli turn keeps pending tool open and rejects stop_hook_summary",
			lines: append(pendingPrefix(),
				marshalUserLine(t, "bo1", "a1", t0.Add(2*time.Second), fmt.Sprintf("<bash-stdout>%s</bash-stdout>", bigOut)),
				fmt.Sprintf(`{"type":"assistant","uuid":"a2","parentUuid":"bo1","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m2","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"interim"}]}}`, t0.Add(3*time.Second).Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":"stop1","parentUuid":"a2","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"preventedContinuation":false}`, t0.Add(4*time.Second).Format(time.RFC3339)),
			),
			wantTurnOpen:   true,
			wantTurnClosed: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "turn-closing.jsonl")
			padded := append([]string{
				fmt.Sprintf(`{"type":"user","uuid":"u0","sessionId":"s-sdk","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"seed"}}`, t0.Add(-time.Hour).Format(time.RFC3339)),
				fmt.Sprintf(`{"type":"api-request-blob","sessionId":"s-sdk","timestamp":%q,"blob":"%s"}`, t0.Add(-30*time.Minute).Format(time.RFC3339), strings.Repeat("p", Window+16<<10)),
			}, tc.lines...)
			st := writeTailLines(t, path, padded)

			f := transcript.NewFile(path)
			if _, err := f.Refresh(); err != nil {
				t.Fatalf("Refresh: %v", err)
			}
			full := f.Meta()
			quick := ReadQuickMeta(path, st)

			if full.TurnOpen != tc.wantTurnOpen || full.TurnClosed != tc.wantTurnClosed {
				t.Fatalf("NewFile: open=%v closed=%v, want open=%v closed=%v",
					full.TurnOpen, full.TurnClosed, tc.wantTurnOpen, tc.wantTurnClosed)
			}
			if quick.ClaudeTurn != full.TurnOpen || quick.TurnClosed != full.TurnClosed {
				t.Fatalf("ReadQuickMeta mismatch with NewFile: quick=(open:%v closed:%v) full=(open:%v closed:%v)",
					quick.ClaudeTurn, quick.TurnClosed, full.TurnOpen, full.TurnClosed)
			}
		})
	}
}

func TestLargeTurnClosingUserLinesInLookBackWindowAndLastWordsBefore(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 14, 0, 0, 0, time.UTC)
	bigOut := strings.Repeat("q", 16<<10)

	marshalUserLine := func(t *testing.T, uuid, parent string, ts time.Time, content any) string {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"type":       "user",
			"uuid":       uuid,
			"parentUuid": parent,
			"sessionId":  "s-lb",
			"entrypoint": "sdk-cli",
			"timestamp":  ts.Format(time.RFC3339),
			"message": map[string]any{
				"role":    "user",
				"content": content,
			},
		})
		if err != nil {
			t.Fatalf("marshal user line: %v", err)
		}
		return string(raw)
	}

	// Tail padding >384 KiB so the closing user line sits outside ReadQuickMeta's tail window
	// and must be resolved via lookBack.
	tailPadding := func(start time.Time) []string {
		return append(
			buildToolPaddingLines(start, 8, 64<<10),
			fmt.Sprintf(`{"type":"api-request-blob","sessionId":"s-lb","timestamp":%q,"blob":"%s"}`, start.Add(time.Minute).Format(time.RFC3339), strings.Repeat("b", Window+16<<10)),
		)
	}

	t.Run("lookBack parity with NewFile for >8KiB interrupt, local-command-stdout, and bash-stdout", func(t *testing.T) {
		cases := []struct {
			name       string
			prefix     []string
			wantOpen   bool
			wantClosed bool
		}{
			{
				name: ">8KiB interrupt with persona-context before 384KiB tail",
				prefix: []string{
					fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s-lb","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"acceptEdits","message":{"role":"user","content":"work"}}`, t0.Format(time.RFC3339)),
					fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"s-lb","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{}}]}}`, t0.Add(time.Second).Format(time.RFC3339)),
					marshalUserLine(t, "u2", "a1", t0.Add(2*time.Second), fmt.Sprintf("<persona-context>%s</persona-context>\n[Request interrupted by user]", bigOut)),
				},
				wantOpen:   false,
				wantClosed: true,
			},
			{
				name: ">8KiB unicode-escaped local-command-stdout before 384KiB tail",
				prefix: []string{
					fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s-lb","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"plan","message":{"role":"user","content":"work"}}`, t0.Format(time.RFC3339)),
					fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"s-lb","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}`, t0.Add(time.Second).Format(time.RFC3339)),
					fmt.Sprintf(`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","sessionId":"s-lb","entrypoint":"sdk-cli","timestamp":%q,"durationMs":1000}`, t0.Add(2*time.Second).Format(time.RFC3339)),
					fmt.Sprintf(`{"type":"user","uuid":"lc1","parentUuid":"d1","sessionId":"s-lb","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":"<command-name>/status</command-name>"}}`, t0.Add(3*time.Second).Format(time.RFC3339)),
					marshalUserLine(t, "lo1", "lc1", t0.Add(4*time.Second), fmt.Sprintf("<local-command-stdout>%s</local-command-stdout>", bigOut)),
				},
				wantOpen:   false,
				wantClosed: true,
			},
			{
				name: ">8KiB unicode-escaped bash-stdout before 384KiB tail",
				prefix: []string{
					fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s-lb","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"work"}}`, t0.Format(time.RFC3339)),
					fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"s-lb","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}`, t0.Add(time.Second).Format(time.RFC3339)),
					fmt.Sprintf(`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","sessionId":"s-lb","entrypoint":"sdk-cli","timestamp":%q,"durationMs":1000}`, t0.Add(2*time.Second).Format(time.RFC3339)),
					fmt.Sprintf(`{"type":"user","uuid":"lc1","parentUuid":"d1","sessionId":"s-lb","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":"<bash-input>git status</bash-input>"}}`, t0.Add(3*time.Second).Format(time.RFC3339)),
					marshalUserLine(t, "bo1", "lc1", t0.Add(4*time.Second), fmt.Sprintf("<bash-stdout>%s</bash-stdout>", bigOut)),
				},
				wantOpen:   false,
				wantClosed: true,
			},
			{
				name: ">8KiB unicode-escaped local-command-stdout inside suffix chunk triggers chunkHasPrefixDependentTurnLine",
				prefix: []string{
					fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s-lb","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"plan","message":{"role":"user","content":"work"}}`, t0.Format(time.RFC3339)),
					fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"s-lb","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}`, t0.Add(time.Second).Format(time.RFC3339)),
					fmt.Sprintf(`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","sessionId":"s-lb","entrypoint":"sdk-cli","timestamp":%q,"durationMs":1000}`, t0.Add(2*time.Second).Format(time.RFC3339)),
					fmt.Sprintf(`{"type":"user","uuid":"lc1","parentUuid":"d1","sessionId":"s-lb","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":"<command-name>/status</command-name>"}}`, t0.Add(3*time.Second).Format(time.RFC3339)),
					fmt.Sprintf(`{"type":"api-request-blob","sessionId":"s-lb","timestamp":%q,"blob":"%s"}`, t0.Add(4*time.Second).Format(time.RFC3339), strings.Repeat("m", Window+32<<10)),
					marshalUserLine(t, "lo1", "lc1", t0.Add(20*time.Second), fmt.Sprintf("<local-command-stdout>%s</local-command-stdout>", bigOut)),
				},
				wantOpen:   false,
				wantClosed: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "lb.jsonl")
				lines := append(tc.prefix[:len(tc.prefix):len(tc.prefix)], tailPadding(t0.Add(time.Minute))...)
				st := writeTailLines(t, path, lines)

				f := transcript.NewFile(path)
				if _, err := f.Refresh(); err != nil {
					t.Fatalf("Refresh: %v", err)
				}
				full := f.Meta()
				quick := ReadQuickMeta(path, st)

				if full.TurnOpen != tc.wantOpen || full.TurnClosed != tc.wantClosed {
					t.Fatalf("NewFile: open=%v closed=%v, want open=%v closed=%v",
						full.TurnOpen, full.TurnClosed, tc.wantOpen, tc.wantClosed)
				}
				if quick.ClaudeTurn != full.TurnOpen || quick.TurnClosed != full.TurnClosed {
					t.Fatalf("ReadQuickMeta mismatch with NewFile: quick=(open:%v closed:%v) full=(open:%v closed:%v)",
						quick.ClaudeTurn, quick.TurnClosed, full.TurnOpen, full.TurnClosed)
				}
			})
		}
	})

	t.Run("LastWordsBefore preserves TurnSucceeded across >8KiB local-command-stdout and bash-stdout", func(t *testing.T) {
		cases := []struct {
			name      string
			cmdLine   string
			outLine   string
			wantText  string
			wantValid bool
		}{
			{
				name:      ">8KiB local-command-stdout preserves prior succeeded turn",
				cmdLine:   fmt.Sprintf(`{"type":"user","uuid":"lc1","parentUuid":"d1","timestamp":%q,"message":{"role":"user","content":"<command-name>/status</command-name>"}}`, t0.Add(3*time.Second).Format(time.RFC3339)),
				outLine:   marshalUserLine(t, "lo1", "lc1", t0.Add(4*time.Second), fmt.Sprintf("<local-command-stdout>%s</local-command-stdout>", bigOut)),
				wantText:  "Final answer.",
				wantValid: true,
			},
			{
				name:      ">8KiB bash-stdout preserves prior succeeded turn",
				cmdLine:   fmt.Sprintf(`{"type":"user","uuid":"lc1","parentUuid":"d1","timestamp":%q,"message":{"role":"user","content":"<bash-input>ls</bash-input>"}}`, t0.Add(3*time.Second).Format(time.RFC3339)),
				outLine:   marshalUserLine(t, "bo1", "lc1", t0.Add(4*time.Second), fmt.Sprintf("<bash-stdout>%s</bash-stdout>", bigOut)),
				wantText:  "Final answer.",
				wantValid: true,
			},
			{
				name:      ">8KiB interrupt closes open turn without marking TurnSucceeded",
				cmdLine:   fmt.Sprintf(`{"type":"user","uuid":"u2","parentUuid":"d1","timestamp":%q,"message":{"role":"user","content":"next turn"}}`, t0.Add(3*time.Second).Format(time.RFC3339)),
				outLine:   marshalUserLine(t, "int1", "u2", t0.Add(4*time.Second), fmt.Sprintf("<persona-context>%s</persona-context>\n[Request interrupted by user]", bigOut)),
				wantText:  "Final answer.",
				wantValid: false,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "words.jsonl")
				lines := []string{
					fmt.Sprintf(`{"type":"user","uuid":"u1","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"ask"}}`, t0.Format(time.RFC3339)),
					fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Final answer."}]}}`, t0.Add(time.Second).Format(time.RFC3339)),
					fmt.Sprintf(`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","timestamp":%q,"durationMs":1000}`, t0.Add(2*time.Second).Format(time.RFC3339)),
					tc.cmdLine,
					tc.outLine,
				}
				st := writeTailLines(t, path, lines)
				file, err := os.Open(path)
				if err != nil {
					t.Fatalf("open: %v", err)
				}
				defer file.Close()

				fullFile := transcript.NewFile(path)
				if _, err := fullFile.Refresh(); err != nil {
					t.Fatalf("Refresh: %v", err)
				}
				fullMeta := fullFile.Meta()

				gotText, gotSucceeded := LastWordsBefore(file, st.Size())
				if gotText != tc.wantText || gotSucceeded != tc.wantValid {
					t.Fatalf("LastWordsBefore = (%q, %v), want (%q, %v)", gotText, gotSucceeded, tc.wantText, tc.wantValid)
				}
				if gotSucceeded != fullMeta.TurnSucceeded() {
					t.Fatalf("LastWordsBefore TurnSucceeded=%v != NewFile TurnSucceeded=%v", gotSucceeded, fullMeta.TurnSucceeded())
				}
			})
		}
	})

	t.Run("pure >8KiB tool_result quoting interrupt or stdout markers stays on fast skip path", func(t *testing.T) {
		pureToolResultInterrupt := []byte(fmt.Sprintf(
			`{"type":"user","uuid":"r1","sessionId":"s-fast","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"docs mention [Request interrupted by user] and <bash-stdout> and <local-command-stdout> %s"}]}}`,
			t0.Format(time.RFC3339), bigOut,
		))
		pureToolResultEscaped := []byte(fmt.Sprintf(
			`{"type":"user","uuid":"r2","sessionId":"s-fast","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"escaped \u003clocal-command-stdout\u003e \u003cbash-stderr\u003e %s"}]}}`,
			t0.Format(time.RFC3339), bigOut,
		))
		mixedToolResultInterrupt := []byte(fmt.Sprintf(
			`{"type":"user","uuid":"r3","sessionId":"s-fast","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"%s"},{"type":"text","text":"[Request interrupted by user for tool use]"}]}}`,
			t0.Format(time.RFC3339), bigOut,
		))

		if turnClosingUserLine(pureToolResultInterrupt) {
			t.Fatal("pure >8KiB tool_result quoting interrupt/stdout literals must stay on fast skip path")
		}
		if !isSkippedLargeUserLine(pureToolResultInterrupt) || !isSkippedLargeUserLineForWords(pureToolResultInterrupt) {
			t.Fatal("pure >8KiB tool_result quoting interrupt/stdout literals should remain skipped")
		}
		if turnClosingUserLine(pureToolResultEscaped) || !isSkippedLargeUserLine(pureToolResultEscaped) {
			t.Fatal("pure >8KiB tool_result quoting unicode-escaped stdout markers should remain skipped")
		}
		if !turnClosingUserLine(mixedToolResultInterrupt) || isSkippedLargeUserLine(mixedToolResultInterrupt) {
			t.Fatal("mixed content[] with tool_result + interrupt text must fall through to full ParseLine")
		}

		// Verify Line keeps pure tool_result on fast path: skipped lines never update tm.Updated
		// (unlike full transcript.ParseLine) while still updating tm.LastActivity.
		var tm transcript.Meta
		Line(pureToolResultInterrupt, &tm, nil)
		if !tm.Updated.IsZero() {
			t.Fatalf("pure >8KiB tool_result took full ParseLine (Updated=%v), want fast skip path", tm.Updated)
		}
		if !tm.LastActivity.Equal(t0) {
			t.Fatalf("pure >8KiB tool_result LastActivity=%v, want %v", tm.LastActivity, t0)
		}

		// Verify mixed content[] tool_result + interrupt text took full ParseLine (sets Updated and closes turn).
		var tmMixed transcript.Meta
		tmMixed.TurnOpen = true
		Line(mixedToolResultInterrupt, &tmMixed, nil)
		if !tmMixed.Updated.Equal(t0) || tmMixed.TurnOpen || !tmMixed.TurnClosed {
			t.Fatalf("mixed content[] interrupt did not run full ParseLine: Updated=%v open=%v closed=%v",
				tmMixed.Updated, tmMixed.TurnOpen, tmMixed.TurnClosed)
		}
	})
}

func TestLookBackClaudeTurnModeEdgeCasesAndEquivalence(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(10 * time.Second)
	t2 := t0.Add(20 * time.Second)
	t3 := t0.Add(30 * time.Second)
	t4 := t0.Add(40 * time.Second)

	cases := []struct {
		name           string
		raw            string
		wantOpen       bool
		wantClosed     bool
		wantMode       string
		wantModeAt     time.Time
		wantLastPrompt time.Time
		expectFastRead bool // assert strictly fewer bytes read than doubling reference
	}{
		{
			name: "sdk-ts session with no turn_duration or stop_hook_summary across 2 MiB of tool results",
			raw: fmt.Sprintf(`{"type":"user","uuid":"u1","entrypoint":"sdk-ts","timestamp":%q,"permissionMode":"bypassPermissions","message":{"role":"user","content":"long sdk-ts task"}}`, t0.Format(time.RFC3339)) + "\n" +
				strings.Join(buildToolPaddingLines(t1, 32, 64<<10), "\n") + "\n" +
				fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":"st1","parentUuid":"pa31","entrypoint":"sdk-ts","timestamp":%q,"preventedContinuation":false}`, t4.Format(time.RFC3339)) + "\n",
			wantOpen:       true,
			wantClosed:     false,
			wantMode:       "bypassPermissions",
			wantModeAt:     t0,
			wantLastPrompt: t0,
			expectFastRead: true,
		},
		{
			name: "turn_duration closes turn across multi-block api-request-blob and tool padding",
			raw: fmt.Sprintf(`{"type":"user","uuid":"u1","timestamp":%q,"permissionMode":"plan","message":{"role":"user","content":"work"}}`, t0.Format(time.RFC3339)) + "\n" +
				fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":%q,"message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"done"}]}}`, t1.Format(time.RFC3339)) + "\n" +
				fmt.Sprintf(`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","timestamp":%q,"durationMs":10000}`, t2.Format(time.RFC3339)) + "\n" +
				`{"type":"api-request-blob","sessionId":"s","blob":"` + strings.Repeat("b", 1200<<10) + `"}` + "\n" +
				strings.Join(buildToolPaddingLines(t3, 12, 64<<10), "\n") + "\n",
			wantOpen:       false,
			wantClosed:     true,
			wantMode:       "plan",
			wantModeAt:     t0,
			wantLastPrompt: t0,
			expectFastRead: true,
		},
		{
			name: "user interrupt closes turn",
			raw: fmt.Sprintf(`{"type":"user","uuid":"u1","timestamp":%q,"permissionMode":"acceptEdits","message":{"role":"user","content":"start"}}`, t0.Format(time.RFC3339)) + "\n" +
				fmt.Sprintf(`{"type":"user","uuid":"u2","parentUuid":"u1","timestamp":%q,"message":{"role":"user","content":"[Request interrupted by user]"}}`, t1.Format(time.RFC3339)) + "\n" +
				strings.Join(buildToolPaddingLines(t2, 16, 64<<10), "\n") + "\n",
			wantOpen:       false,
			wantClosed:     true,
			wantMode:       "acceptEdits",
			wantModeAt:     t0,
			wantLastPrompt: t0,
			expectFastRead: true,
		},
		{
			name: "sdk-cli stop_hook_summary closes turn via exact fallback",
			raw: fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"run"}}`, t0.Format(time.RFC3339)) + "\n" +
				fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Ready."}]}}`, t1.Format(time.RFC3339)) + "\n" +
				`{"type":"api-request-route","sessionId":"s1"}` + "\n" +
				fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":"st1","parentUuid":"a1","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"preventedContinuation":false}`, t2.Format(time.RFC3339)) + "\n" +
				strings.Join(buildToolPaddingLines(t3, 12, 64<<10), "\n") + "\n",
			wantOpen:       false,
			wantClosed:     true,
			wantMode:       "default",
			wantModeAt:     t0,
			wantLastPrompt: t0,
		},
		{
			name: "local-command plus stdout rolls back to closed state before command",
			raw: fmt.Sprintf(`{"type":"user","uuid":"u1","timestamp":%q,"permissionMode":"plan","message":{"role":"user","content":"ping"}}`, t0.Format(time.RFC3339)) + "\n" +
				fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":%q,"message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"pong"}]}}`, t1.Format(time.RFC3339)) + "\n" +
				fmt.Sprintf(`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","timestamp":%q,"durationMs":1000}`, t2.Format(time.RFC3339)) + "\n" +
				fmt.Sprintf(`{"type":"user","uuid":"lc1","parentUuid":"d1","timestamp":%q,"message":{"role":"user","content":"<command-name>/effort</command-name><command-args>medium</command-args>"}}`, t3.Format(time.RFC3339)) + "\n" +
				fmt.Sprintf(`{"type":"user","uuid":"lo1","parentUuid":"lc1","timestamp":%q,"message":{"role":"user","content":"<local-command-stdout>Set effort level to medium</local-command-stdout>"}}`, t4.Format(time.RFC3339)) + "\n" +
				strings.Join(buildToolPaddingLines(t4.Add(time.Second), 10, 64<<10), "\n") + "\n",
			wantOpen:       false,
			wantClosed:     true,
			wantMode:       "plan",
			wantModeAt:     t0,
			wantLastPrompt: t0,
		},
		{
			name: "BOM on line 1 with open turn and mode",
			raw: "\xef\xbb\xbf" +
				fmt.Sprintf(`{"type":"user","uuid":"u1","timestamp":%q,"permissionMode":"dontAsk","message":{"role":"user","content":"bom prompt"}}`, t0.Format(time.RFC3339)) + "\n" +
				strings.Join(buildToolPaddingLines(t1, 16, 64<<10), "\n") + "\n",
			wantOpen:       true,
			wantClosed:     false,
			wantMode:       "dontAsk",
			wantModeAt:     t0,
			wantLastPrompt: t0,
			expectFastRead: true,
		},
		{
			name: "sidechain prompt and turn_duration ignored",
			raw: fmt.Sprintf(`{"type":"user","uuid":"u1","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"main prompt"}}`, t0.Format(time.RFC3339)) + "\n" +
				strings.Join(buildToolPaddingLines(t1, 16, 64<<10), "\n") + "\n" +
				fmt.Sprintf(`{"type":"user","isSidechain":true,"uuid":"sc1","timestamp":%q,"permissionMode":"bypassPermissions","message":{"role":"user","content":"[Request interrupted by user]"}}`, t2.Format(time.RFC3339)) + "\n" +
				fmt.Sprintf(`{"type":"system","isSidechain":true,"subtype":"turn_duration","uuid":"scd1","timestamp":%q,"durationMs":500}`, t3.Format(time.RFC3339)) + "\n",
			wantOpen:       true,
			wantClosed:     false,
			wantMode:       "default",
			wantModeAt:     t0,
			wantLastPrompt: t0,
			expectFastRead: true,
		},
		{
			name: "cross-block long user prompt (>Window)",
			raw: fmt.Sprintf(`{"type":"user","uuid":"u1","timestamp":%q,"permissionMode":"acceptEdits","message":{"role":"user","content":"%s"}}`, t0.Format(time.RFC3339), strings.Repeat("q", Window+64<<10)) + "\n" +
				strings.Join(buildToolPaddingLines(t1, 16, 64<<10), "\n") + "\n",
			wantOpen:       true,
			wantClosed:     false,
			wantMode:       "acceptEdits",
			wantModeAt:     t0,
			wantLastPrompt: t0,
			expectFastRead: true,
		},
		{
			name: "no turn or mode within Reach (truncated at Reach boundary)",
			raw: fmt.Sprintf(`{"type":"user","uuid":"u_old","timestamp":%q,"permissionMode":"plan","message":{"role":"user","content":"beyond reach"}}`, t0.Format(time.RFC3339)) + "\n" +
				strings.Join(buildToolPaddingLines(t1, 140, 64<<10), "\n") + "\n",
			wantOpen:       false,
			wantClosed:     false,
			wantMode:       "",
			wantModeAt:     time.Time{},
			wantLastPrompt: time.Time{},
			expectFastRead: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			end := int64(len(tc.raw))
			cr := &countingReaderAt{r: strings.NewReader(tc.raw)}
			refCR := &countingReaderAt{r: strings.NewReader(tc.raw)}

			got := lookBack(cr, end, transcript.Meta{}, false, false, true, true)
			want := referenceFullScan(refCR, end, transcript.Meta{})
			assertQuickMetaTurnModeEquivalent(t, tc.name, got, want, true, true)

			if got.ClaudeTurn != tc.wantOpen || got.TurnClosed != tc.wantClosed {
				t.Fatalf("turn=(open:%v closed:%v), want (open:%v closed:%v)", got.ClaudeTurn, got.TurnClosed, tc.wantOpen, tc.wantClosed)
			}
			if got.Mode != tc.wantMode || !got.ModeAt.Equal(tc.wantModeAt) || !got.LastPromptAt.Equal(tc.wantLastPrompt) {
				t.Fatalf("mode=(%q,%v) lastPrompt=%v, want (%q,%v) lastPrompt=%v",
					got.Mode, got.ModeAt, got.LastPromptAt, tc.wantMode, tc.wantModeAt, tc.wantLastPrompt)
			}

			if tc.expectFastRead {
				refDoubling := &countingReaderAt{r: strings.NewReader(tc.raw)}
				_ = referenceLookBack(refDoubling, end, transcript.Meta{}, false, false, true, true)
				if cr.bytes.Load() >= refDoubling.bytes.Load() {
					t.Fatalf("expected non-overlapping reverse scan to read fewer bytes than doubling: got=%d ref=%d",
						cr.bytes.Load(), refDoubling.bytes.Load())
				}
			}
		})
	}
}

func TestLookBackMixedPrefixHandoffForTurnAndMode(t *testing.T) {
	// Tail chunk has assistant text + activity (satisfies words & exchange),
	// while turn start and mode sit ~2 MiB earlier. Prefix handoff should resolve
	// both turn and mode in one reverse pass without doubling re-reads.
	t0 := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	tReply := t0.Add(2 * time.Minute)

	lines := []string{
		fmt.Sprintf(`{"type":"user","uuid":"u1","entrypoint":"sdk-ts","timestamp":%q,"permissionMode":"bypassPermissions","message":{"role":"user","content":"investigate"}}`, t0.Format(time.RFC3339)),
	}
	lines = append(lines, buildToolPaddingLines(t0.Add(time.Second), 32, 64<<10)...)
	lines = append(lines,
		fmt.Sprintf(`{"type":"assistant","uuid":"a_tail","entrypoint":"sdk-ts","timestamp":%q,"message":{"id":"m_tail","role":"assistant","content":[{"type":"text","text":"Working through results."}]}}`, tReply.Format(time.RFC3339)),
	)
	raw := strings.Join(lines, "\n") + "\n"
	end := int64(len(raw))

	cr := &countingReaderAt{r: strings.NewReader(raw)}
	refCR := &countingReaderAt{r: strings.NewReader(raw)}

	got := lookBack(cr, end, transcript.Meta{}, true, true, true, true)
	want := referenceLookBack(refCR, end, transcript.Meta{}, true, true, true, true)
	assertQuickMetaModeEquivalent(t, "mixed words+exchange+turn+mode handoff", got, want, false)
	if !got.ClaudeTurn || got.TurnClosed || got.Mode != "bypassPermissions" || !got.ModeAt.Equal(t0) {
		t.Fatalf("unexpected mixed handoff result: %+v", got)
	}
	if cr.bytes.Load() >= refCR.bytes.Load() {
		t.Fatalf("expected fewer bytes read than doubling: got=%d ref=%d", cr.bytes.Load(), refCR.bytes.Load())
	}
}

func TestRapidLookBackClaudeTurnModeMatchesFullScan(t *testing.T) {
	modes := []string{"default", "plan", "acceptEdits", "bypassPermissions", "dontAsk"}
	base := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)

	rapid.Check(t, func(rt *rapid.T) {
		nLines := rapid.IntRange(1, 24).Draw(rt, "nLines")
		useBOM := rapid.Bool().Draw(rt, "useBOM")
		wantTurn := rapid.Bool().Draw(rt, "wantTurn")
		wantMode := rapid.Bool().Draw(rt, "wantMode")
		if !wantTurn && !wantMode {
			wantTurn = true
		}
		wantPrompt := rapid.Bool().Draw(rt, "wantPrompt")

		var lines []string
		cur := base
		lastAsstUUID := ""
		for i := range nLines {
			cur = cur.Add(time.Second)
			ts := cur.Format(time.RFC3339)
			kind := rapid.IntRange(0, 15).Draw(rt, fmt.Sprintf("kind_%d", i))
			padLen := rapid.SampledFrom([]int{0, 64, 16 << 10, 96 << 10}).Draw(rt, fmt.Sprintf("pad_%d", i))
			pad := strings.Repeat("p", padLen)
			switch kind {
			case 0: // regular user prompt with mode
				m := rapid.SampledFrom(modes).Draw(rt, fmt.Sprintf("mode_%d", i))
				lines = append(lines, fmt.Sprintf(`{"type":"user","uuid":"u%d","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":%q,"message":{"role":"user","content":"hi %s"}}`, i, ts, m, pad))
			case 1: // sdk-ts user prompt without mode
				lines = append(lines, fmt.Sprintf(`{"type":"user","uuid":"uts%d","sessionId":"s1","entrypoint":"sdk-ts","timestamp":%q,"message":{"role":"user","content":"plain %s"}}`, i, ts, pad))
			case 2: // turn_duration
				lines = append(lines, fmt.Sprintf(`{"type":"system","subtype":"turn_duration","uuid":"d%d","parentUuid":"a0","timestamp":%q,"durationMs":1200}`, i, ts))
			case 3: // user interrupt (small or >8 KiB with persona-context)
				if padLen > 0 {
					lines = append(lines, fmt.Sprintf(`{"type":"user","uuid":"int%d","timestamp":%q,"message":{"role":"user","content":"<persona-context>%s</persona-context>\n[Request interrupted by user]"}}`, i, ts, pad))
				} else {
					lines = append(lines, fmt.Sprintf(`{"type":"user","uuid":"int%d","timestamp":%q,"message":{"role":"user","content":"[Request interrupted by user]"}}`, i, ts))
				}
			case 4: // assistant end_turn reply (sdk-cli)
				lastAsstUUID = fmt.Sprintf("a%d", i)
				lines = append(lines, fmt.Sprintf(`{"type":"assistant","uuid":%q,"sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m%d","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"answer %s"}]}}`, lastAsstUUID, ts, i, pad))
			case 5: // sdk-cli stop_hook_summary
				parent := lastAsstUUID
				if parent == "" {
					parent = "missing"
				}
				lines = append(lines, fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":"st%d","parentUuid":%q,"sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"preventedContinuation":false}`, i, parent, ts))
			case 6: // sdk-ts stop_hook_summary (must not close)
				lines = append(lines, fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":"sts%d","parentUuid":"a0","sessionId":"s1","entrypoint":"sdk-ts","timestamp":%q,"preventedContinuation":false}`, i, ts))
			case 7: // local command + stdout pair (small or >8 KiB, literal or unicode-escaped)
				outContent := fmt.Sprintf(`"<local-command-stdout>Set effort level to high %s</local-command-stdout>"`, pad)
				if padLen > 0 && rapid.Bool().Draw(rt, fmt.Sprintf("esc_%d", i)) {
					outContent = fmt.Sprintf(`"\u003clocal-command-stdout\u003eSet effort level to high %s\u003c/local-command-stdout\u003e"`, pad)
				}
				lines = append(lines,
					fmt.Sprintf(`{"type":"user","uuid":"lc%d","timestamp":%q,"message":{"role":"user","content":"<command-name>/effort</command-name><command-args>high</command-args>"}}`, i, ts),
					fmt.Sprintf(`{"type":"user","uuid":"lo%d","timestamp":%q,"message":{"role":"user","content":%s}}`, i, cur.Add(500*time.Millisecond).Format(time.RFC3339), outContent),
				)
			case 8: // standalone local command without output (opens turn)
				lines = append(lines, fmt.Sprintf(`{"type":"user","uuid":"lco%d","timestamp":%q,"message":{"role":"user","content":"<command-name>/review</command-name>"}}`, i, ts))
			case 9: // api-request-blob with embedded user/system text
				lines = append(lines, fmt.Sprintf(`{"type":"api-request-blob","sessionId":"s1","timestamp":%q,"blob":"%s {\"type\":\"user\",\"message\":{\"content\":\"fake\"}} {\"type\":\"system\",\"subtype\":\"turn_duration\"}"}`, ts, pad))
			case 10: // tool_result (small or large)
				lines = append(lines, fmt.Sprintf(`{"type":"user","uuid":"tr%d","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t%d","content":"%s"}]}}`, i, ts, i, pad))
			case 11: // standalone permission-mode (with or without timestamp)
				m := rapid.SampledFrom(modes).Draw(rt, fmt.Sprintf("pm_%d", i))
				if rapid.Bool().Draw(rt, fmt.Sprintf("pm_ts_%d", i)) {
					lines = append(lines, fmt.Sprintf(`{"type":"permission-mode","timestamp":%q,"permissionMode":%q,"sessionId":"s1"}`, ts, m))
				} else {
					lines = append(lines, fmt.Sprintf(`{"type":"permission-mode","permissionMode":%q,"sessionId":"s1"}`, m))
				}
			case 12: // sidechain user/system
				lines = append(lines, fmt.Sprintf(`{"type":"user","isSidechain":true,"uuid":"sc%d","timestamp":%q,"permissionMode":"bypassPermissions","message":{"role":"user","content":"sidechain %s"}}`, i, ts, pad))
			case 13: // scheduled_task_fire (wake)
				lines = append(lines, fmt.Sprintf(`{"type":"system","subtype":"scheduled_task_fire","uuid":"sf%d","timestamp":%q,"prompt":"check"}`, i, ts))
			case 14: // task-notification user line
				lines = append(lines, fmt.Sprintf(`{"type":"user","uuid":"tn%d","timestamp":%q,"message":{"role":"user","content":"<task-notification><task-id>bg%d</task-id><status>completed</status><summary>ok</summary></task-notification>"}}`, i, ts, i))
			case 15: // assistant tool_use (sdk-cli)
				lines = append(lines, fmt.Sprintf(`{"type":"assistant","uuid":"atu%d","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"mtu%d","role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"t%d","name":"Read","input":{}}]}}`, i, ts, i, i))
			}
		}

		raw := strings.Join(lines, "\n") + "\n"
		if useBOM {
			raw = "\xef\xbb\xbf" + raw
		}
		end := int64(len(raw))
		r := strings.NewReader(raw)
		got := lookBack(r, end, transcript.Meta{}, false, false, wantTurn, wantMode, wantPrompt)
		want := referenceFullScan(r, end, transcript.Meta{})
		if wantTurn && (got.ClaudeTurn != want.ClaudeTurn || got.TurnClosed != want.TurnClosed) {
			rt.Fatalf("turn mismatch: got=(open:%v closed:%v) want=(open:%v closed:%v)", got.ClaudeTurn, got.TurnClosed, want.ClaudeTurn, want.TurnClosed)
		}
		if wantMode && (got.Mode != want.Mode || !got.ModeAt.Equal(want.ModeAt)) {
			rt.Fatalf("mode mismatch: got=(%q,%v) want=(%q,%v)", got.Mode, got.ModeAt, want.Mode, want.ModeAt)
		}
		if wantPrompt && !got.LastPromptAt.Equal(want.LastPromptAt) {
			rt.Fatalf("LastPromptAt mismatch: got=%v want=%v", got.LastPromptAt, want.LastPromptAt)
		}
	})
}

func BenchmarkLookBackSDKTS4MiBTurnAndMode(b *testing.B) {
	t0 := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	lines := []string{
		fmt.Sprintf(`{"type":"user","uuid":"u1","entrypoint":"sdk-ts","timestamp":%q,"permissionMode":"bypassPermissions","message":{"role":"user","content":"run full suite"}}`, t0.Format(time.RFC3339)),
	}
	// ~4 MiB of tool_use + tool_result + api-request-blob lines, ending with an sdk-ts stop_hook_summary.
	blobPad := strings.Repeat("b", 32<<10)
	for i := range 48 {
		t1 := t0.Add(time.Duration(i*3+1) * time.Second)
		t2 := t0.Add(time.Duration(i*3+2) * time.Second)
		t3 := t0.Add(time.Duration(i*3+3) * time.Second)
		lines = append(lines,
			fmt.Sprintf(`{"type":"api-request-blob","sessionId":"s-ts","timestamp":%q,"blob":"%s"}`, t1.Format(time.RFC3339), blobPad),
			fmt.Sprintf(`{"type":"assistant","uuid":"a%d","entrypoint":"sdk-ts","timestamp":%q,"message":{"id":"m%d","role":"assistant","content":[{"type":"tool_use","id":"t%d","name":"Bash","input":{"command":"go test"}}]}}`, i, t2.Format(time.RFC3339), i, i),
			fmt.Sprintf(`{"type":"user","uuid":"r%d","entrypoint":"sdk-ts","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t%d","content":"%s"}]}}`, i, t3.Format(time.RFC3339), i, strings.Repeat("x", 48<<10)),
		)
	}
	lines = append(lines, fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":"st_end","parentUuid":"a47","entrypoint":"sdk-ts","timestamp":%q,"preventedContinuation":false}`, t0.Add(10*time.Minute).Format(time.RFC3339)))

	raw := strings.Join(lines, "\n") + "\n"
	end := int64(len(raw))
	reader := strings.NewReader(raw)

	b.Run("optimized", func(b *testing.B) {
		cr := &countingReaderAt{r: reader}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = lookBack(cr, end, transcript.Meta{}, false, false, true, true)
		}
		b.ReportMetric(float64(cr.bytes.Load())/float64(b.N), "read-B/op")
	})
	b.Run("reference_doubling", func(b *testing.B) {
		cr := &countingReaderAt{r: reader}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = referenceLookBack(cr, end, transcript.Meta{}, false, false, true, true)
		}
		b.ReportMetric(float64(cr.bytes.Load())/float64(b.N), "read-B/op")
	})
}

func BenchmarkTailParseAPIRequestBlobs384KiB(b *testing.B) {
	// Representative 384 KiB assistant tail where ~27% of bytes are api-request-blob/api-request/api-request-shape/cost-state.
	t0 := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
	var lines [][]byte
	blob16K := strings.Repeat("b", 16<<10)
	req4K := strings.Repeat("r", 4<<10)
	shape2K := strings.Repeat("s", 2<<10)
	tool10K := strings.Repeat("t", 10<<10)

	lines = append(lines, []byte(fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"analyze logs"}}`, t0.Format(time.RFC3339))))
	for i := range 6 {
		ts := t0.Add(time.Duration(i*5+1) * time.Second).Format(time.RFC3339)
		lines = append(lines,
			[]byte(fmt.Sprintf(`{"type":"api-request-blob","sessionId":"s1","timestamp":%q,"version":"2.1.355","blob":{"messages":[{"role":"user","content":"%s"}]}}`, ts, blob16K)),
			[]byte(fmt.Sprintf(`{"type":"api-request","sessionId":"s1","timestamp":%q,"params":{"body":"%s"}}`, ts, req4K)),
			[]byte(fmt.Sprintf(`{"type":"api-request-shape","sessionId":"s1","timestamp":%q,"shape":{"keys":"%s"}}`, ts, shape2K)),
			[]byte(fmt.Sprintf(`{"type":"cost-state","sessionId":"s1","timestamp":%q,"cost":{"total":0.12}}`, ts)),
			[]byte(fmt.Sprintf(`{"type":"assistant","uuid":"a%d","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m%d","role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu%d","name":"Read","input":{"file_path":"/src/f%d.go"}}]}}`, i, ts, i, i, i)),
			[]byte(fmt.Sprintf(`{"type":"user","uuid":"r%d","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu%d","content":"%s"}]}}`, i, ts, i, tool10K)),
		)
	}
	lines = append(lines,
		[]byte(fmt.Sprintf(`{"type":"assistant","uuid":"a_end","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"message":{"id":"m_end","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"All done."}]}}`, t0.Add(time.Minute).Format(time.RFC3339))),
		[]byte(fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":"st_end","parentUuid":"a_end","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"preventedContinuation":false}`, t0.Add(61*time.Second).Format(time.RFC3339))),
	)

	var totalBytes int64
	for _, l := range lines {
		totalBytes += int64(len(l)) + 1
	}

	b.SetBytes(totalBytes)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		var tm transcript.Meta
		var tail transcript.Tail
		for _, line := range lines {
			Line(line, &tm, &tail)
			tm.ObserveSpeed(line)
			tm.ObserveClaudeModelSet(line)
		}
		if !tm.TurnClosed || tm.TurnOpen {
			b.Fatalf("expected closed turn: open=%v closed=%v", tm.TurnOpen, tm.TurnClosed)
		}
	}
}
