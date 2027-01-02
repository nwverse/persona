package tools

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

type knownThreads map[string][]string

func (t knownThreads) ThreadSessions(thread string) []string { return t[thread] }
func (knownThreads) SessionThread(string) string             { return "" }
func (knownThreads) ThreadHomes() (string, []string)         { return "", nil }

type testSessions struct{}

func (testSessions) AwaitStateLoaded(context.Context) error { return nil }
func (testSessions) GuestPeer(net.Conn) bool                { return false }

func TestCLICallRequiresOneVerifiedSession(t *testing.T) {
	const thread = "10000000-0000-0000-0000-000000000001"
	sessions := knownThreads{thread: {"first", "second"}}
	// A stale pane must never supply a fallback. The terminal and delivery ports
	// are deliberately absent, so reaching either would fail this test.
	cli := CLI[hostID]{agents: Agents[hostID]{codices: sessions}, sessionData: testSessions{},
		callerTools: []string{"task_spawn", "secret_store", "onepassword_item", "resource_acquire"}}
	ask := func(name string, expected string) {
		t.Helper()
		res := cli.Call(t.Context(), nil, nodeclient.Request{Name: name, CodexThreadID: thread, SessionID: "first", Pane: "stale", Assistant: true})
		if !res.IsError || res.ErrorKind != proto.ToolErrorUnavailable || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, expected) {
			t.Fatalf("%s: %+v", name, res)
		}
	}
	ask("task_spawn", "no Agent session is known")
	sessions[thread] = []string{"first"}
	if got := cli.agents.TaskCodexCaller(thread); got != "first" {
		t.Fatalf("unique thread resolved to %q", got)
	}
	for _, name := range []string{"secret_store", "onepassword_item", "resource_acquire"} {
		ask(name, "requires a verified local Persona session")
	}
}
