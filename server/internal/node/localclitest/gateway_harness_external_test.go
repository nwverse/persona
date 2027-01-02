//go:build !windows

package localclitest_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakegateway"
)

// A managed channel starts both harnesses' real programs on one address and key, each on its own protocol, and a
// provider saved for Claude Code alone still starts as it did (docs/integrations/launchers.md "The matrix"). Run by hand,
// with the programs to use:
// PERSONA_TEST_CLAUDE=… PERSONA_TEST_CODEX=… go test ./internal/node/localclitest -run TestHarnessProgramsOnAChannel -v
// The gateway is a local fake; the programs get a new home and a proxy that answers nothing.
func TestHarnessProgramsOnAChannel(t *testing.T) {
	const key = "fake-gateway-key"
	gw := fakegateway.New(t, key)
	// Codex adds /responses to its address, so the channel names the one its Responses API is at, as in Add provider.
	channel := models.StoredChannel{Name: "team", DisplayName: "Team Gateway", BaseURL: gw.URL, Auth: "bearer", Share: models.ShareAll,
		Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}, {Protocol: proto.ProtocolOpenAIResponses, BaseURL: gw.URL + "/v1"}},
		Models:    []proto.ChannelModel{{Canonical: "claude-opus-5-5"}, {Canonical: "gpt-6.1-sol"}}}
	// alias is the launcher the channel makes for runtime, as a computer gets it once model is picked.
	alias := func(runtime, model string) proto.ManagedLauncher {
		for _, r := range channel.Runs(models.MergeRuntimeCaps(models.BuiltinRuntimeCaps(), nil)) {
			if r.Runtime == runtime && r.API == "" {
				l := channel.Alias(r).ManagedLauncher
				l.APIKey, l.Model = key, model
				return l
			}
		}
		t.Fatalf("the channel runs no %s", runtime)
		return proto.ManagedLauncher{}
	}
	for _, tc := range []struct {
		name, program, path, answer string
		launcher                    proto.ManagedLauncher
		args                        []string
	}{
		{"claude on the channel", "PERSONA_TEST_CLAUDE", "POST /v1/messages", fakegateway.MessagesAnswer, alias("claude", "claude-opus-5-5"), []string{"-p", "ping"}},
		{"codex on the channel", "PERSONA_TEST_CODEX", "POST /v1/responses", fakegateway.ResponsesAnswer, alias("codex", "gpt-6.1-sol"), []string{"exec", "--skip-git-repo-check", "ping"}},
		{"a provider for claude alone", "PERSONA_TEST_CLAUDE", "POST /v1/messages", fakegateway.MessagesAnswer,
			proto.ManagedLauncher{Name: "solo", BaseURL: gw.URL, APIKey: key, Model: "claude-opus-5-5"}, []string{"-p", "ping"}},
	} {
		agent := tc.launcher.AgentType()
		t.Run(tc.name, func(t *testing.T) {
			program := os.Getenv(tc.program)
			if program == "" {
				t.Skip("set " + tc.program + " to run the real program")
			}
			h := start(t, names[0], tc.launcher)
			// The program on PATH notes its arguments and becomes the real one.
			argsFile := filepath.Join(h.fakeDir, "real.args")
			t.Setenv("REAL_PROGRAM", program)
			write(t, filepath.Join(h.home, "real", agent), "#!/bin/sh\nprintf '%s\\n' \"$@\" >> "+argsFile+
				"\nexport HTTPS_PROXY=http://127.0.0.1:9 NO_PROXY=127.0.0.1 CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1\nexec \"$REAL_PROGRAM\" \"$@\"\n", 0o700)
			if err := os.Rename(filepath.Join(h.home, "real", agent), filepath.Join(h.home, "bin", agent)); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(os.Getenv("CODEX_HOME"), 0o700); err != nil { // Codex refuses one that is not there
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, append([]string{"launch", tc.launcher.Name}, tc.args...)...)
			cmd.Dir = h.home
			gw.Take()
			out, err := cmd.CombinedOutput()
			calls := gw.Take()
			t.Logf("calls %v", calls)
			if err != nil || !strings.Contains(string(out), tc.answer) || strings.Contains(string(out), key) {
				t.Fatalf("%v: %s", err, strings.ReplaceAll(string(out), key, "***"))
			}
			if args, err := os.ReadFile(argsFile); err != nil || !strings.Contains(string(args), "ping") || strings.Contains(string(args), key) {
				t.Fatalf("the program's arguments are missing or hold the key: %v", err)
			}
			asked := false
			for _, c := range calls {
				if c.Model != "" && (c.Path != tc.path || c.Model != tc.launcher.Model) {
					t.Errorf("asked %+v", c)
				}
				asked = asked || c.Path == tc.path && c.Model == tc.launcher.Model
			}
			if !asked {
				t.Errorf("never asked %s for %s", tc.path, tc.launcher.Model)
			}
		})
	}
}
