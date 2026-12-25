package hookreceipt

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestExtractToolError(t *testing.T) {
	cases := []struct {
		name      string
		in        hookwire.Input
		wantScope string
		wantSig   string
		wantOK    bool
	}{
		{
			name: "bash git failure via error field",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"FOO=1 git status --short"}`),
				FailureDetail: "fatal: not a git repository (or any of the parent directories)",
			},
			wantScope: "cli:git",
			wantSig:   "fatal_not_a_git_repository_or_any_of_the_parent_directories",
			wantOK:    true,
		},
		{
			name: "bash docker failure via tool_response stderr",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"sudo docker ps"}`),
				ToolResponse:  hookwire.Payload(`{"stderr":"Cannot connect to the Docker daemon"}`),
			},
			wantScope: "runtime:docker",
			wantSig:   "cannot_connect_to_the_docker_daemon",
			wantOK:    true,
		},
		{
			name: "bash ssh failure maps to host scope",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"ssh build-box uname -a"}`),
				FailureDetail: "Permission denied (publickey).",
			},
			wantScope: "host:ssh",
			wantSig:   "permission_denied_publickey",
			wantOK:    true,
		},
		{
			name: "persona MCP tool is skipped",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "mcp__persona__report_to_supervisor",
				ToolInput:     hookwire.Payload(`{"kind":"done"}`),
				FailureDetail: "invalid parameter",
			},
			wantOK: false,
		},
		{
			name: "user interrupt is skipped",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"go test ./..."}`),
				FailureDetail: "interrupted",
				IsInterrupt:   true,
			},
			wantOK: false,
		},
		{
			name: "non-shell tool is skipped",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Read",
				ToolInput:     hookwire.Payload(`{"file_path":"/tmp/a"}`),
				FailureDetail: "no such file",
			},
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scope, sig, ok := ExtractToolError(tc.in)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (scope=%q sig=%q)", ok, tc.wantOK, scope, sig)
			}
			if !ok {
				return
			}
			if scope != tc.wantScope || sig != tc.wantSig {
				t.Fatalf("got (%q, %q), want (%q, %q)", scope, sig, tc.wantScope, tc.wantSig)
			}
		})
	}
}

func TestQueueToolErrorCapsDedupAndFailOpen(t *testing.T) {
	in := hookwire.Input{
		HookEventName: "PostToolUseFailure",
		SessionID:     wireids.SessionID("sess-1"),
		ToolName:      "Bash",
		ToolInput:     hookwire.Payload(`{"command":"git status"}`),
		FailureDetail: "fatal: not a git repository",
		Cwd:           "/tmp/work",
	}

	t.Run("attaches single <=256B antidote once per session and item", func(t *testing.T) {
		var q Queue
		oversized := "Run git with -C <repo-root>. " + strings.Repeat("extra ", 60)
		var methods []string
		call := func(_ context.Context, method string, req, out any) error {
			methods = append(methods, method)
			query := req.(assistantwire.ToolErrorRecallQuery)
			if query.ToolScope != "cli:git" || query.ErrorSig != "fatal_not_a_git_repository" {
				t.Fatalf("unexpected query: %+v", query)
			}
			*(out.(*assistantwire.ToolErrorRecallReply)) = assistantwire.ToolErrorRecallReply{
				ItemID:   "pitfall-1",
				Antidote: oversized,
			}
			return nil
		}

		first := q.ToolError(t.Context(), in, nil, call)
		res, ok := first.(result)
		if !ok || res.Output.Event != "PostToolUseFailure" {
			t.Fatalf("unexpected first hook output: %#v", first)
		}
		if res.Output.Text == "" || len(res.Output.Text) > ToolErrorAntidoteMaxBytes {
			t.Fatalf("antidote len = %d, want 1..%d (%q)", len(res.Output.Text), ToolErrorAntidoteMaxBytes, res.Output.Text)
		}
		if len(methods) != 1 || methods[0] != assistantwire.NodeToolErrorRecall {
			t.Fatalf("unexpected RPC methods: %v", methods)
		}

		// Repeat of the same (session_id, item_id) must be suppressed.
		existing := result{Output: contextText{Event: "PostToolUseFailure", Text: "existing receipt"}}
		second := q.ToolError(t.Context(), in, existing, call)
		if second.(result).Output.Text != "existing receipt" {
			t.Fatalf("duplicate (session, item) was not suppressed: %#v", second)
		}

		// SessionStart resets the session's dedup table.
		q.Boundary("SessionStart", "sess-1", "", "", false)
		afterReset := q.ToolError(t.Context(), in, existing, call)
		gotText := afterReset.(result).Output.Text
		if !strings.HasPrefix(gotText, "existing receipt\n\n") {
			t.Fatalf("existing receipt not preserved after reset: %q", gotText)
		}
	})

	t.Run("timeout fails open without altering out", func(t *testing.T) {
		var q Queue
		call := func(ctx context.Context, _ string, _, _ any) error {
			<-ctx.Done()
			return ctx.Err()
		}
		start := time.Now()
		got := q.ToolError(t.Context(), in, nil, call)
		if got != nil {
			t.Fatalf("timeout returned non-nil output: %#v", got)
		}
		if elapsed := time.Since(start); elapsed > 600*time.Millisecond {
			t.Fatalf("tool_error hook blocked for %s", elapsed)
		}
	})

	t.Run("cache stays bounded across sessions and items", func(t *testing.T) {
		var q Queue
		for s := 0; s < toolErrorMaxSessions+32; s++ {
			sid := fmt.Sprintf("sess-%d", s)
			for i := 0; i < toolErrorMaxItemsPerSess+10; i++ {
				q.markToolErrorSeen(sid, fmt.Sprintf("item-%d", i))
			}
		}
		q.mu.Lock()
		sessCount := len(q.toolErrors.sessions)
		maxItems := 0
		for _, entry := range q.toolErrors.sessions {
			if len(entry.seen) > maxItems {
				maxItems = len(entry.seen)
			}
		}
		q.mu.Unlock()
		if sessCount > toolErrorMaxSessions {
			t.Fatalf("session cache grew to %d > %d", sessCount, toolErrorMaxSessions)
		}
		if maxItems > toolErrorMaxItemsPerSess {
			t.Fatalf("per-session item cache grew to %d > %d", maxItems, toolErrorMaxItemsPerSess)
		}
		// Ensure hookwire JSON tag compatibility for error field.
		var decoded hookwire.Input
		if err := json.Unmarshal([]byte(`{"hook_event_name":"PostToolUseFailure","error":"exit status 2"}`), &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.FailureDetail != "exit status 2" {
			t.Fatalf("FailureDetail = %q, want exit status 2", decoded.FailureDetail)
		}
	})
}
