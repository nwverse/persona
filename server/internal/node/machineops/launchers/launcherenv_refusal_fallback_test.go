package launchers

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// The settings files Persona generates carry both refusal switches: automatic fallback off and the same-model retry
// of a structured refusal off (#51986): an Agent's start (claude-settings, with Persona's hooks or alone), a start
// whose hooks are a plugin (the env alone), and a Persona conversation's file with the assistant's overrides for both
// the main conversation and every other. A provider that empties the fallback variable in its own environment pins it
// empty, over the user's settings.json; the retry variable stays on.
func TestRefusalFallbackInGeneratedSettings(t *testing.T) {
	n := testConfig(t.TempDir(), t.TempDir())
	n.managed.SetManaged(refusalLaunchers())
	writeFile(t, filepath.Join(n.dir, "claude-settings.json"), `{"hooks":{"Stop":[]}}`)
	profile := filepath.Join(n.home, "profile")
	writeFile(t, filepath.Join(profile, "settings.json"), `{"env":{"`+refusalFallbackOff+`":"1"}}`)
	cwd := t.TempDir()
	read := func(t *testing.T, path string) map[string]any {
		t.Helper()
		s, err := ReadSettings(path, cwd, n.home)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, tc := range []struct {
		launcher, want, retry string // "-" for unset
	}{
		{"gw", "1", "1"},
		{"emptied", "", "1"},
		{"listed", "1", "1"},
		{"official", "-", "-"},
	} {
		check := func(what, key, want string, s map[string]any) {
			t.Helper()
			env, _ := s["env"].(map[string]any)
			got, set := env[key]
			if want == "-" {
				if set {
					t.Errorf("%s, %s: %s=%v, want unset", tc.launcher, what, key, got)
				}
				return
			}
			if !set || got != want {
				t.Errorf("%s, %s: %s=%v (set %v), want %q", tc.launcher, what, key, got, set, want)
			}
		}
		checkBoth := func(what string, s map[string]any) {
			t.Helper()
			check(what, refusalFallbackOff, tc.want, s)
			check(what, refusalRetryOff, tc.retry, s)
		}
		agent, hooks := n.StartSettings(context.Background(), tc.launcher, "claude", cwd, "")
		if hooks != "" {
			t.Fatalf("%s: hooks came as a plugin: %s", tc.launcher, hooks)
		}
		s := read(t, agent)
		if s["hooks"] == nil {
			t.Errorf("%s: the Agent's settings lost Persona's hooks: %v", tc.launcher, s)
		}
		checkBoth("an Agent's settings", s)
		l := mustManaged(t, n, tc.launcher)
		envOnly, err := n.MergeManagedSettings(tc.launcher, l, "", profile)
		if err != nil {
			t.Fatal(err)
		}
		checkBoth("the env-only settings", read(t, envOnly))
		for _, main := range []bool{true, false} {
			settings, _ := n.StartSettings(context.Background(), tc.launcher, "assistant", cwd, "", profile)
			var entries []string
			for k, v := range modelswitch.ProviderEnv(l, "m1", "", main) {
				entries = append(entries, k+"="+v)
			}
			doc := read(t, settings)
			nodeassistant.NewCompactSettings(entries, false, false).Apply(doc, "", "", "")
			data, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			path, err := WriteSettings(n.dir, "assistant-compact-test.json", data)
			if err != nil {
				t.Fatal(err)
			}
			checkBoth("a Persona conversation's settings (main "+map[bool]string{true: "yes", false: "no"}[main]+")", read(t, path))
		}
	}
}

// refusalFallbackOff is the variable that keeps Claude Code from moving a refused reply to a fallback model of its own.
const refusalFallbackOff = "CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK"

// refusalRetryOff is the variable that keeps Claude Code from retrying a structured refusal on the same model.
const refusalRetryOff = "CLAUDE_CODE_DISABLE_REFUSAL_RETRY"

// envEntries is every value env (KEY=value entries) gives k, in order: more than one would leave it to the reader.
func envEntries(env []string, k string) []string {
	var out []string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, k+"="); ok {
			out = append(out, v)
		}
	}
	return out
}

// refusalLaunchers are the providers the start-path tests below run: "gw" lacks the fallback models, "emptied" lacks
// them too but empties the variable in its own environment, "listed" serves them all and "official" is Anthropic's API.
func refusalLaunchers() []proto.ManagedLauncher {
	lackingList := []proto.ProviderModel{{ID: "m1"}}
	servingList := []proto.ProviderModel{{ID: "m1"}, {ID: "claude-opus-4-8"}, {ID: "claude-opus-5"}, {ID: "claude-sonnet-5"}}
	return []proto.ManagedLauncher{
		{Name: "gw", Kind: "api", BaseURL: "https://gw.example.com", APIKey: "sk-test-1", Model: "m1", Models: lackingList},
		{Name: "emptied", Kind: "api", BaseURL: "https://gw.example.com", APIKey: "sk-test-1", Model: "m1", Models: lackingList, Env: refusalFallbackOff + "="},
		{Name: "listed", Kind: "api", BaseURL: "https://gw.example.com", APIKey: "sk-test-1", Model: "m1", Models: servingList},
		{Name: "official", Kind: "api", BaseURL: "https://api.anthropic.com", APIKey: "sk-test-1", Model: "m1", Models: lackingList},
	}
}

// What `personad launch` gets for a provider (launcher.env) and does with it: for one behind a gateway the variables
// reach the claude it execs, a Persona conversation's too (PERSONA_ASSISTANT=1), and its settings env. An empty value
// from the launcher's own environment replaces the shell's, so claude sees it empty, once. `personad launch` drops an
// inherited CLAUDE_CODE_DISABLE_REFUSAL_RETRY when the provider sets it (#52000), since the shell's value would
// otherwise come first in the environment Claude Code reads. A provider that sets none (Anthropic's API) leaves the
// shell's alone.
func TestRefusalFallbackReachesPersonadLaunch(t *testing.T) {
	n := testConfig(t.TempDir(), t.TempDir())
	n.managed.SetManaged(refusalLaunchers())
	shell := []string{"PATH=/usr/bin", refusalFallbackOff + "=0", refusalRetryOff + "=0"}
	for _, tc := range []struct {
		launcher, want, retry string // want/retry "-": what the shell gave stays
		replaced              bool   // the shell's fallback value is dropped, not only followed
	}{
		{"gw", "1", "1", false},
		{"emptied", "", "1", true},
		{"listed", "1", "1", false},
		{"official", "-", "-", false},
	} {
		raw, err := json.Marshal(n.testEnv(tc.launcher))
		if err != nil {
			t.Fatal(err)
		}
		var resp launcherEnvResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Error != "" {
			t.Fatalf("%s: %s", tc.launcher, resp.Error)
		}
		if _, err := resp.ClaudeArgs([]string{"-p"}, t.TempDir(), func(string) {}); err != nil {
			t.Fatalf("%s: %v", tc.launcher, err)
		}
		env, clear := resp.Env, resp.Clear
		for _, v := range []struct {
			key, want string
			replaced  bool
		}{
			{refusalFallbackOff, tc.want, tc.replaced},
			{refusalRetryOff, tc.retry, tc.retry != "-"},
		} {
			if v.want == "-" {
				if got := envEntries(env, v.key); len(got) != 0 {
					t.Errorf("%s: launch env sets %s=%q", tc.launcher, v.key, got)
				}
				c, e := modelswitch.LaunchEnvFor(clear, env, false)
				if got := envEntries(append(modelswitch.WithoutEnv(shell, c), e...), v.key); len(got) != 1 || got[0] != "0" {
					t.Errorf("%s: the shell's %s became %q", tc.launcher, v.key, got)
				}
				if _, set := ManagedSettingsEnv(mustManaged(t, n, tc.launcher))[v.key]; set {
					t.Errorf("%s: settings env sets %s", tc.launcher, v.key)
				}
				continue
			}
			for _, assistant := range []bool{false, true} {
				c, e := modelswitch.LaunchEnvFor(clear, env, assistant)
				final := append(modelswitch.WithoutEnv(shell, c), e...) // as Launch builds it
				got := envEntries(final, v.key)
				if len(got) == 0 || got[len(got)-1] != v.want || v.replaced && len(got) != 1 {
					t.Errorf("%s (assistant %v): claude gets %s=%q, want %q last (only: %v)", tc.launcher, assistant, v.key, got, v.want, v.replaced)
				}
			}
			if got, set := ManagedSettingsEnv(mustManaged(t, n, tc.launcher))[v.key]; !set || got != v.want {
				t.Errorf("%s: settings env %s=%q (set %v), want %q", tc.launcher, v.key, got, set, v.want)
			}
		}
	}
}

func mustManaged(t *testing.T, n Config, name string) proto.ManagedLauncher {
	t.Helper()
	l, ok := n.managed.Launcher(name)
	if !ok {
		t.Fatalf("no managed launcher %s", name)
	}
	return l
}
