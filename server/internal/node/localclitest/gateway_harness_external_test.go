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

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakegateway"
)

// One gateway's address and key start both harnesses' real programs, each on its own protocol (docs/integrations/
// launchers.md "Several harnesses on one gateway"). Run by hand, with the programs to use:
// PERSONA_TEST_CLAUDE=… PERSONA_TEST_CODEX=… go test ./internal/node/localclitest -run TestHarnessProgramsOnOneGateway -v
// The gateway is a local fake; the programs get a new home and a proxy that answers nothing.
func TestHarnessProgramsOnOneGateway(t *testing.T) {
	const key = "fake-gateway-key"
	gw := fakegateway.New(t, key)
	for _, tc := range []struct {
		program, path, answer string
		launcher              proto.ManagedLauncher
		args                  []string
	}{
		{"PERSONA_TEST_CLAUDE", "POST /v1/messages", fakegateway.MessagesAnswer,
			proto.ManagedLauncher{Name: "team", BaseURL: gw.URL, APIKey: key, Model: "claude-opus-5-5"}, []string{"-p", "ping"}},
		{"PERSONA_TEST_CODEX", "POST /v1/responses", fakegateway.ResponsesAnswer,
			proto.ManagedLauncher{Name: "team-codex", Agent: "codex", BaseURL: gw.URL + "/v1", APIKey: key, Model: "gpt-6.1-sol"},
			[]string{"exec", "--skip-git-repo-check", "ping"}},
	} {
		agent := tc.launcher.AgentType()
		t.Run(agent, func(t *testing.T) {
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
