package agentprompt

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestWorkflowCommand(t *testing.T) {
	for _, text := range []string{
		"/boost fix the race",
		" \t\n/goal ship the release",
		"/teamwork\nwrap the branch",
		"/swarm split the work",
		"/plan create the migration",
		"/grill-me /Users/example/project",
		"/learn the codebase",
		"/schedule tomorrow",
		"/browser /tmp/report.html",
	} {
		got, ok := WorkflowCommand(text)
		if !ok || got[0] != '/' {
			t.Errorf("WorkflowCommand(%q) = %q,%v", text, got, ok)
		}
	}
	for _, text := range []string{
		"/compact",
		"/status now",
		"/model sonnet",
		"/Users/example/project",
		"/tmp/report",
		"/plan/Users/example",
		"/boosted finish",
		"/planning",
		"／plan create",
		"/ＰＬＡＮ create",
		"please /plan this",
		"ordinary prose",
	} {
		if got, ok := WorkflowCommand(text); ok {
			t.Errorf("WorkflowCommand(%q) unexpectedly matched as %q", text, got)
		}
	}
}

func TestWithContextKeepsOnlyAntigravityCommandsFirst(t *testing.T) {
	const context = "<persona-context>background</persona-context>"
	if got, want := WithContext(Antigravity, " /boost fix\nkeep this", context), "/boost fix\nkeep this\n\n"+context; got != want {
		t.Fatalf("agy prompt = %q, want %q", got, want)
	}
	if got, want := WithContext("claude", "/boost fix", context), context+"\n\n/boost fix"; got != want {
		t.Fatalf("Claude prompt = %q, want %q", got, want)
	}
	if got, want := WithContext(Antigravity, "/tmp/report", context), context+"\n\n/tmp/report"; got != want {
		t.Fatalf("path prompt = %q, want %q", got, want)
	}
	if got, want := WithContext(Antigravity, " \t/boost fix", ""), "/boost fix"; got != want {
		t.Fatalf("contextless workflow prompt = %q, want %q", got, want)
	}
	if got, want := WithContext("claude", " \t/boost fix", ""), " \t/boost fix"; got != want {
		t.Fatalf("contextless non-agy prompt = %q, want %q", got, want)
	}
}

func TestValidAgyMode(t *testing.T) {
	for _, valid := range []string{"", "boost", "goal", "teamwork", "swarm"} {
		if !ValidAgyMode(valid) {
			t.Errorf("ValidAgyMode(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"none", "bogus", "plan", "BOOST", "SWARM", "/boost", "/swarm", " boost", "swarm ", "ultracode"} {
		if ValidAgyMode(invalid) {
			t.Errorf("ValidAgyMode(%q) = true, want false", invalid)
		}
	}
}

func TestApplyAgyMode(t *testing.T) {
	multiline := "Investigate the race:\n\n```go\nfunc lock() {\n\tmu.Lock()\n}\n```\n\n    preserve indent"
	for _, tc := range []struct {
		name   string
		agent  string
		mode   string
		prompt string
		want   string
	}{
		{
			name:   "boost single line",
			agent:  Antigravity,
			mode:   AgyModeBoost,
			prompt: "Fix the race",
			want:   "/boost Fix the race",
		},
		{
			name:   "goal multiline with code block and indentation",
			agent:  Antigravity,
			mode:   AgyModeGoal,
			prompt: multiline,
			want:   "/goal " + multiline,
		},
		{
			name:   "teamwork multiline",
			agent:  Antigravity,
			mode:   AgyModeTeamwork,
			prompt: "Split and refactor\n\n- step 1\n  - nested",
			want:   "/teamwork Split and refactor\n\n- step 1\n  - nested",
		},
		{
			name:   "swarm multiline with code block and indentation",
			agent:  Antigravity,
			mode:   AgyModeSwarm,
			prompt: multiline,
			want:   "/swarm " + multiline,
		},
		{
			name:   "non-agy claude untouched",
			agent:  "claude",
			mode:   AgyModeBoost,
			prompt: "Fix the race",
			want:   "Fix the race",
		},
		{
			name:   "non-agy claude swarm untouched",
			agent:  "claude",
			mode:   AgyModeSwarm,
			prompt: "Fix the race",
			want:   "Fix the race",
		},
		{
			name:   "non-agy codex untouched",
			agent:  "codex",
			mode:   AgyModeTeamwork,
			prompt: "Fix the race",
			want:   "Fix the race",
		},
		{
			name:   "non-agy cursor untouched",
			agent:  "cursor",
			mode:   AgyModeGoal,
			prompt: "Fix the race",
			want:   "Fix the race",
		},
		{
			name:   "empty mode untouched",
			agent:  Antigravity,
			mode:   AgyModeNone,
			prompt: "Fix the race",
			want:   "Fix the race",
		},
		{
			name:   "invalid mode fail-closed",
			agent:  Antigravity,
			mode:   "bogus",
			prompt: "Fix the race",
			want:   "Fix the race",
		},
		{
			name:   "empty prompt never emits bare command",
			agent:  Antigravity,
			mode:   AgyModeBoost,
			prompt: "",
			want:   "",
		},
		{
			name:   "whitespace-only prompt never emits bare swarm",
			agent:  Antigravity,
			mode:   AgyModeSwarm,
			prompt: "  \t\n  ",
			want:   "  \t\n  ",
		},
		{
			name:   "whitespace-only prompt never emits bare command",
			agent:  Antigravity,
			mode:   AgyModeTeamwork,
			prompt: "  \t\n  ",
			want:   "  \t\n  ",
		},
		{
			name:   "unicode whitespace-only prompt never emits bare command",
			agent:  Antigravity,
			mode:   AgyModeBoost,
			prompt: "\u3000\u00a0",
			want:   "\u3000\u00a0",
		},
		{
			name:   "existing boost not duplicated",
			agent:  Antigravity,
			mode:   AgyModeBoost,
			prompt: "/boost already boosted\nline 2",
			want:   "/boost already boosted\nline 2",
		},
		{
			name:   "existing swarm not duplicated",
			agent:  Antigravity,
			mode:   AgyModeSwarm,
			prompt: " \t/swarm already swarming\nline 2",
			want:   "/swarm already swarming\nline 2",
		},
		{
			name:   "existing swarm not duplicated by teamwork",
			agent:  Antigravity,
			mode:   AgyModeTeamwork,
			prompt: "/swarm keep native swarm\nline 2",
			want:   "/swarm keep native swarm\nline 2",
		},
		{
			name:   "existing goal not duplicated by swarm",
			agent:  Antigravity,
			mode:   AgyModeSwarm,
			prompt: " \t/goal ship it\nline 2",
			want:   "/goal ship it\nline 2",
		},
		{
			name:   "existing goal not duplicated by teamwork",
			agent:  Antigravity,
			mode:   AgyModeTeamwork,
			prompt: " \t/goal ship it\nline 2",
			want:   "/goal ship it\nline 2",
		},
		{
			name:   "existing other workflow command not duplicated",
			agent:  Antigravity,
			mode:   AgyModeBoost,
			prompt: "/plan design first\nline 2",
			want:   "/plan design first\nline 2",
		},
		{
			name:   "existing arbitrary slash command not duplicated",
			agent:  Antigravity,
			mode:   AgyModeBoost,
			prompt: "  /grill-me architecture\nline 2",
			want:   "/grill-me architecture\nline 2",
		},
		{
			name:   "existing custom slash command not duplicated",
			agent:  Antigravity,
			mode:   AgyModeBoost,
			prompt: "/custom_cmd run checks",
			want:   "/custom_cmd run checks",
		},
		{
			name:   "leading filesystem path still gets prefix",
			agent:  Antigravity,
			mode:   AgyModeBoost,
			prompt: "/Users/example/project has a bug",
			want:   "/boost /Users/example/project has a bug",
		},
		{
			name:   "leading file path with extension still gets prefix",
			agent:  Antigravity,
			mode:   AgyModeGoal,
			prompt: "/tmp/report.md needs review",
			want:   "/goal /tmp/report.md needs review",
		},
		{
			name:   "slash command in middle of prompt still gets prefix",
			agent:  Antigravity,
			mode:   AgyModeBoost,
			prompt: "Please run /boost checks on pkg/foo",
			want:   "/boost Please run /boost checks on pkg/foo",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ApplyAgyMode(tc.agent, tc.mode, tc.prompt); got != tc.want {
				t.Fatalf("ApplyAgyMode(%q, %q, %q) = %q, want %q", tc.agent, tc.mode, tc.prompt, got, tc.want)
			}
		})
	}
}

func TestApplyAgyModeProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		agent := rapid.SampledFrom([]string{Antigravity, "claude", "codex", "cursor", ""}).Draw(t, "agent")
		mode := rapid.SampledFrom([]string{AgyModeNone, AgyModeBoost, AgyModeGoal, AgyModeTeamwork, AgyModeSwarm, "bogus", "SWARM"}).Draw(t, "mode")
		prompt := rapid.OneOf(
			rapid.SampledFrom([]string{"", "   \t\n", "/swarm already", "  /plan first", "/Users/example/repo", "/tmp/a.md"}),
			rapid.StringOfN(rapid.RuneFrom([]rune("abcXYZ0123 /\t\n_-.")), 0, 40, -1),
		).Draw(t, "prompt")

		got := ApplyAgyMode(agent, mode, prompt)
		if agent != Antigravity || mode == AgyModeNone || !ValidAgyMode(mode) || strings.TrimSpace(prompt) == "" {
			if got != prompt {
				t.Fatalf("unexpected mutation for agent=%q mode=%q prompt=%q: got=%q", agent, mode, prompt, got)
			}
			return
		}
		// Idempotent: applying any valid mode a second time never double-prefixes.
		second := ApplyAgyMode(agent, AgyModeSwarm, got)
		if second != got {
			t.Fatalf("ApplyAgyMode not idempotent: first=%q second=%q", got, second)
		}
		if strings.HasPrefix(got, "/"+mode+" /") && hasLeadingSlashCommand(strings.TrimPrefix(got, "/"+mode+" ")) {
			t.Fatalf("double-prefixed slash command: %q", got)
		}
	})
}
