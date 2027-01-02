package agymodels

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyWarmProcessEnvKeepsFileSignIn(t *testing.T) {
	withToken, without := agyTokenIso(t, true, true), agyTokenIso(t, false, false)
	base := []string{"PATH=/usr/bin", "HOME=/real-home"}
	if got := fileSignInValues(agyWarmProcessEnv(base, withToken)); !slices.Equal(got, []string{"1"}) {
		t.Errorf("isolated home with a token file: %v, want [1]", got)
	}
	if got := fileSignInValues(agyWarmProcessEnv(base, without)); len(got) != 0 {
		t.Errorf("isolated home without a token file: %v, want none", got)
	}
	explicit := append(slices.Clone(base), agy.FileSignInEnv+"=0")
	if got := fileSignInValues(agyWarmProcessEnv(explicit, withToken)); !slices.Equal(got, []string{"0"}) {
		t.Errorf("explicit value: %v, want [0]", got)
	}
	if !slices.Contains(agyWarmProcessEnv(base, withToken), "HOME=/real-home") || !slices.Contains(agyWarmProcessEnv(base, without), "HOME="+without.Home()) {
		t.Error("HOME is replaced only for an agy without the folder flag")
	}
}

func TestAgyWarmShellLauncherKeepsFileSignIn(t *testing.T) {
	t.Setenv(agy.FileSignInEnv, "")
	os.Unsetenv(agy.FileSignInEnv)
	for _, token := range []bool{true, false} {
		cmd, err := newTestNode("").agyRuns().buildAgyWarmCmd(proto.ModelRunParams{Launcher: "agy"}, false, modelpool.Launch{}, t.TempDir(), agyTokenIso(t, token, token))
		if err != nil {
			t.Fatal(err)
		}
		script := strings.Join(cmd.Args, " ")
		if got := strings.Contains(script, agy.FileSignInEnv+`="${`); got != token {
			t.Errorf("token file %v: script sets %s: %v\n%s", token, agy.FileSignInEnv, got, script)
		}
	}
}
