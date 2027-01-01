package codexhandoff

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCodexTakeoverRefusesPartialOrChangingTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "partial.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"event_msg"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := codextakeover.SettledTranscript(context.Background(), path, codexdaemon.TakeoverRefusal("writer_busy")); refusalCode(err) != "codex_takeover_writer_busy" {
		t.Fatalf("partial transcript accepted: %v", err)
	}
}

func refusalCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}
