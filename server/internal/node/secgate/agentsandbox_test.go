package secgate

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

func TestAgentDataDirsCanonical(t *testing.T) {
	home := t.TempDir()
	canonical := filepath.Join(home, ".persona")
	t.Setenv("PERSONA_HOME", "")
	if got := agentDataDirs(home, canonical); !slices.Equal(got, []string{canonical}) {
		t.Fatalf("canonical root must occur once: %q", got)
	}
	custom := filepath.Join(home, "custom-state")
	t.Setenv("PERSONA_HOME", custom)
	if got := agentDataDirs(home, custom); !slices.Equal(got, []string{custom, canonical}) {
		t.Fatalf("configured root and default: %q", got)
	}
	nodeRoot := filepath.Join(home, "node-state")
	if got := agentDataDirs(home, nodeRoot); !slices.Equal(got, []string{nodeRoot, custom, canonical}) {
		t.Fatalf("distinct configured roots: %q", got)
	}
}

func TestClaudeSandboxReasonKeepsLegacyText(t *testing.T) {
	for _, tc := range []struct {
		name, input, key, want string
	}{
		{name: "invalid JSON", input: "{", key: "node-doctor.sandbox_claude_settings_invalid_json",
			want: "Claude 的设置 --settings 不是合法的 JSON，判断不出它有没有开自带 sandbox"},
		{name: "invalid sandbox", input: `{"sandbox":"unknown"}`, key: "node-doctor.sandbox_claude_settings_invalid_sandbox",
			want: "Claude 的设置 --settings 里的 sandbox 看不懂，判断不出它有没有开自带 sandbox"},
		{name: "enabled", input: `{"sandbox":{"enabled":true}}`, key: "node-doctor.sandbox_claude_own",
			want: "Claude 在 --settings 里开了自带 sandbox（sandbox.enabled），和外层沙箱不能同时用"},
		{name: "disabled", input: `{"sandbox":{"enabled":false}}`},
		{name: "options only", input: `{"sandbox":{"autoAllowBashIfSandboxed":true}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason := claudeSandboxInReason([]byte(tc.input), "--settings")
			if got := reason.Error(); got != tc.want {
				t.Errorf("reason = %q, legacy text = %q", got, tc.want)
			}
			if tc.key == "" {
				if reason != nil {
					t.Errorf("unexpected reason: %+v", reason)
				}
			} else if reason == nil || reason.Key != tc.key {
				t.Errorf("reason = %+v, want key %q", reason, tc.key)
			}
		})
	}
}

// A Codex is wrapped only when it surely runs its tools itself with no sandbox of its own: danger-full-access, in its
// own process (not on the shared app-server daemon or another --remote one), with nothing it cannot read saying
// otherwise.
func TestCodexInner(t *testing.T) {
	old := CodexManagedConfig
	t.Cleanup(func() { CodexManagedConfig = old })
	CodexManagedConfig = nil
	cases := []struct {
		name   string
		argv   []string
		config string
		wrap   bool
	}{
		{"plain codex: the shared daemon runs its tools", []string{"codex"}, `sandbox_mode = "danger-full-access"`, false},
		{"--yolo on the shared daemon", []string{"codex", "--yolo"}, "", false},
		{"its own app-server", []string{"codex", "-c", `sandbox_mode="danger-full-access"`, "--remote", "ws://127.0.0.1:1"}, "", false},
		{"-c sandbox_mode", []string{"codex", "-c", `sandbox_mode="danger-full-access"`}, "", true},
		{"-c and --dangerously-bypass-approvals-and-sandbox", []string{"codex", "-c", "model=m", "--dangerously-bypass-approvals-and-sandbox"}, "", true},
		{"config.toml", []string{"codex", "-c", "model=m"}, `sandbox_mode = "danger-full-access"`, true},
		{"config.toml workspace-write", []string{"codex", "-c", "model=m"}, `sandbox_mode = "workspace-write"`, false},
		{"nothing set", []string{"codex", "-c", "model=m"}, "", false},
		{"the profile wins over the top level", []string{"codex", "-c", "model=m"},
			"sandbox_mode = \"danger-full-access\"\nprofile = \"safe\"\n[profiles.safe]\nsandbox_mode = \"read-only\"\n", false},
		{"-p picks a profile", []string{"codex", "-p", "yolo"}, "[profiles.yolo]\nsandbox_mode = \"danger-full-access\"\n", true},
		{"-s wins over -c", []string{"codex", "-c", `sandbox_mode="danger-full-access"`, "-s", "read-only"}, "", false},
		{"--full-auto", []string{"codex", "-c", `sandbox_mode="danger-full-access"`, "--full-auto"}, "", false},
		{"a profile as a dotted key", []string{"codex", "-c", "model=m"}, "sandbox_mode = \"danger-full-access\"\nprofiles.x.sandbox_mode = \"read-only\"\n", false},
		{"-c on a profile", []string{"codex", "-c", `profiles.x.sandbox_mode="read-only"`, "-c", `sandbox_mode="danger-full-access"`}, "", false},
		{"the prompt is not flags", []string{"codex", "-c", "model=m", "--", "--yolo"}, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			if c.config != "" {
				writeConfig(t, filepath.Join(home, ".codex", "config.toml"), c.config)
			}
			reason := CodexInnerReason(c.argv, nil, filepath.Join(home, "proj"), home)
			why := CodexInnerReason(c.argv, nil, filepath.Join(home, "proj"), home).Error()
			if (why == "") != c.wrap || (reason == nil) != c.wrap || why != reason.Error() {
				t.Errorf("wrap %v, why %q, reason %+v", c.wrap, why, reason)
			}
		})
	}
	t.Run("a project's config", func(t *testing.T) {
		home := t.TempDir()
		writeConfig(t, filepath.Join(home, "proj", ".codex", "config.toml"), `sandbox_mode = "read-only"`)
		if why := CodexInnerReason([]string{"codex", "-c", `sandbox_mode="danger-full-access"`}, nil, filepath.Join(home, "proj", "src"), home).Error(); why == "" {
			t.Error("wrapped with a project config it did not read")
		}
	})
	t.Run("an administrator's config", func(t *testing.T) {
		home := t.TempDir()
		f := filepath.Join(home, "managed_config.toml")
		writeConfig(t, f, "")
		old := CodexManagedConfig
		t.Cleanup(func() { CodexManagedConfig = old })
		CodexManagedConfig = []string{f}
		if why := CodexInnerReason([]string{"codex", "-c", `sandbox_mode="danger-full-access"`}, nil, home, home).Error(); why == "" {
			t.Error("wrapped with an administrator's config")
		}
	})
	t.Run("CODEX_HOME", func(t *testing.T) {
		home := t.TempDir()
		writeConfig(t, filepath.Join(home, "codex2", "config.toml"), `sandbox_mode = "danger-full-access"`)
		if why := CodexInnerReason([]string{"codex", "-c", "model=m"}, []string{"CODEX_HOME=" + filepath.Join(home, "codex2")}, home, home).Error(); why != "" {
			t.Error(why)
		}
	})
}

func writeConfig(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLaunchHookGuard(t *testing.T) {
	if err := LaunchHookGuard([]string{"PATH=/bin", nodeclient.ReadonlyReportTokenEnv + "=" + strings.Repeat("a", 64)}); err == nil {
		t.Fatal("LaunchHookGuard accepted a token")
	} else {
		var ee *codexstart.ReadonlyReportStartError
		if !errors.As(err, &ee) || ee.Reason() != "launch_hook_active" {
			t.Fatalf("LaunchHookGuard error = %v", err)
		}
	}
	if err := LaunchHookGuard([]string{"PATH=/bin"}); err != nil {
		t.Fatalf("LaunchHookGuard without token = %v", err)
	}
}
