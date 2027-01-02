package assistant_test

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestResolveAssistantKey(t *testing.T) {
	const testThread = "01a19300-7e92-7073-9bb8-d2ad3126f328"
	var owner nodeassistant.Owner
	p := nodeassistant.NewProcess(agentexec.ProcessStart{ID: testThread}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	owner.Register("", "proc-1", p)
	for key, want := range map[string]string{"proc-1": testThread, "proc-unknown": "proc-unknown", testThread: testThread} {
		if got := owner.ResolveKey(key); got != want {
			t.Errorf("%s -> %s, want %s", key, got, want)
		}
	}
}

func TestExternalAdapterStderrIsSanitized(t *testing.T) {
	p := nodeassistant.NewProcess(
		agentexec.ProcessStart{
			ID:       "11111111-2222-4333-8444-555555555555",
			Launcher: proto.ExternalLauncherName("example", "target"),
			Born:     time.Now(),
		},
		agentexec.ProcessRun{},
		modelswitch.Execution{},
		nil,
	)
	p.WatchedOn(nil, nil, false)
	var mu sync.Mutex
	var logs strings.Builder
	logf := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(&logs, format+"\n", args...)
	}
	p.WatchStderr(logf, io.NopCloser(strings.NewReader("error: synthetic-private-credential\nadapter_source_options_ignored\nadapter_revision_mismatch\n")))
	mu.Lock()
	logged := logs.String()
	mu.Unlock()
	if strings.Contains(logged, "synthetic-private-credential") || strings.Contains(strings.Join(p.LastState().Stderr, " "), "synthetic-private-credential") {
		t.Fatal("adapter stderr leaked a credential to logs or session state")
	}
	if len(p.LastState().Stderr) != 2 || p.LastState().Stderr[1] != "adapter_revision_mismatch" {
		t.Fatalf("safe failure code was not retained: %v", p.LastState().Stderr)
	}
}
