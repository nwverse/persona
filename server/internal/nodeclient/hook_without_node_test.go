package nodeclient_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

func TestHookWithoutNodeLeavesItToTheTUI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows
	start := time.Now()
	if out := nodeclient.Hook(context.Background(), json.RawMessage(`{}`), ""); out != nil {
		t.Fatalf("output %s", out)
	}
	if time.Since(start) > time.Second {
		t.Fatal("no node: no waiting")
	}
}
