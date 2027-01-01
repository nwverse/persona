package assistant

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// An approval the hook remembered stands only under the policy it was decided under, at that generation: a policy
// changed and changed back meanwhile has the approval Codex asks for checked afresh.
func TestCodexBoundaryApprovalStaysWithItsPolicyGeneration(t *testing.T) {
	c := &CodexConn{}
	enforce := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	c.RememberBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, enforce, 1)
	if c.TakeBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, enforce, 2) {
		t.Fatal("an approval outlived a change of the policy")
	}
	c.RememberBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, enforce, 1)
	if c.TakeBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, proto.AssistantWriteBoundary{Mode: proto.AssistantWriteConfirm}, 1) {
		t.Fatal("an approval stood under another policy")
	}
	c.RememberBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, enforce, 1)
	if !c.TakeBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, enforce, 1) {
		t.Fatal("an approval under the same policy and generation was not taken")
	}
}

func TestOwnerNativeCodexGateAndPreToolHook(t *testing.T) {
	var owner Owner
	cwd := t.TempDir()
	nativeProc := NewProcess(agentexec.ProcessStart{Agent: "codex", Cwd: cwd}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	nativeConn := NewCodexConn(nativeProc, agentexec.CodexLink{Key: "proc-native"}, nil)
	nativeConn.Opened("thr-1", codex.ThreadPermissions{}, nodekit.CodexPolicy{}, "", "", "", false)
	owner.Register("", "proc-native", nativeProc)

	if owner.NativeCodexGate("proc-native", false) != nil {
		t.Fatal("provisional key must not match when allowProvisional is false")
	}
	if owner.NativeCodexGate("proc-native", true) != nativeProc {
		t.Fatal("provisional key must match native codex when allowProvisional is true")
	}
	// Startup window: Named(id) has run, but ThreadOpened has not formally registered bySession[id] yet.
	nativeProc.Named("thr-1")
	if owner.NativeCodexGate("thr-1", true) != nativeProc {
		t.Fatal("named provisional native codex must match during startup discovery (allowProvisional=true)")
	}
	if owner.NativeCodexGate("thr-1", false) != nil {
		t.Fatal("named provisional native codex must still require formal registration for calls (allowProvisional=false)")
	}
	owner.Register("thr-1", "proc-native", nativeProc)
	if owner.NativeCodexGate("thr-1", false) != nativeProc || owner.NativeCodexCwd("thr-1") != cwd {
		t.Fatalf("named native codex lookup failed: proc=%v cwd=%q", owner.NativeCodexGate("thr-1", false), owner.NativeCodexCwd("thr-1"))
	}

	// Guests, visitors, inbox, routers, and non-Codex local processes must be excluded.
	for name, start := range map[string]agentexec.ProcessStart{
		"claude":  {ID: "s-claude", Agent: "claude", Cwd: cwd},
		"guest":   {ID: "s-guest", Agent: "codex", Cwd: cwd, Guest: true},
		"visitor": {ID: "s-visitor", Agent: "codex", Cwd: cwd, Visitor: true},
		"inbox":   {ID: "s-inbox", Agent: "codex", Cwd: cwd, Origin: modelswitch.OriginInbox},
	} {
		p := NewProcess(start, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
		if start.Agent == "codex" {
			NewCodexConn(p, agentexec.CodexLink{Key: "k-" + name}, nil)
		}
		owner.Register(string(start.ID), "k-"+name, p)
		if owner.NativeCodexGate(string(start.ID), true) != nil {
			t.Errorf("%s unexpectedly admitted by NativeCodexGate", name)
		}
	}
	routerProc := NewProcess(agentexec.ProcessStart{ID: "s-router", Agent: "codex", Cwd: cwd}, agentexec.ProcessRun{}, (modelswitch.Execution{}).WithSessionProfile(assistantwire.SessionProfileRouter), nil)
	NewCodexConn(routerProc, agentexec.CodexLink{Key: "k-router"}, nil)
	owner.Register("s-router", "k-router", routerProc)
	if owner.NativeCodexGate("s-router", true) != nil {
		t.Fatal("router unexpectedly admitted by NativeCodexGate")
	}

	// HandlePreToolHook admits non-main native Codex sessions and rejects visitors/guests/routers/inbox/wrong-thread.
	rawPayload := func(thread, dir, tool, cmd string) json.RawMessage {
		in, _ := json.Marshal(map[string]string{"command": cmd})
		b, _ := json.Marshal(map[string]any{
			"Session": thread, "Cwd": dir, "Tool": tool, "ToolUse": "call-1", "Turn": "turn-1", "Input": json.RawMessage(in),
		})
		return b
	}
	var seenCmd string
	var seenMain bool
	reply := nativeConn.HandlePreToolHook(rawPayload("thr-1", cwd, "Bash", "ex POST /videos --upload /tmp/a.mp4"),
		func(id, launchDir, hookCwd, tool, toolUse, turn, command string, _ json.RawMessage, _ proto.AssistantWriteBoundary, isMain bool) nodeclient.CodexBoundaryReply {
			seenCmd, seenMain = command, isMain
			return nodeclient.NewCodexBoundaryReply(true, "")
		})
	if !reply.Allowed() || seenCmd != "ex POST /videos --upload /tmp/a.mp4" || seenMain {
		t.Fatalf("HandlePreToolHook non-main = (%+v, %q, isMain=%v)", reply, seenCmd, seenMain)
	}
	if bad := nativeConn.HandlePreToolHook(rawPayload("wrong-thread", cwd, "Bash", "ls"), func(string, string, string, string, string, string, string, json.RawMessage, proto.AssistantWriteBoundary, bool) nodeclient.CodexBoundaryReply {
		t.Fatal("wrong thread reached decide")
		return nodeclient.NewCodexBoundaryReply(true, "")
	}); bad.Allowed() {
		t.Fatal("wrong thread was allowed")
	}
	routerConn := routerProc.NativeCodex()
	routerConn.Opened("s-router", codex.ThreadPermissions{}, nodekit.CodexPolicy{}, "", "", "", false)
	if bad := routerConn.HandlePreToolHook(rawPayload("s-router", cwd, "Bash", "ls"), func(string, string, string, string, string, string, string, json.RawMessage, proto.AssistantWriteBoundary, bool) nodeclient.CodexBoundaryReply {
		t.Fatal("router reached decide")
		return nodeclient.NewCodexBoundaryReply(true, "")
	}); bad.Allowed() {
		t.Fatal("router was allowed")
	}
	// Ensure GateMatcher matches the Bash-only hook contract.
	if codexhooks.GateMatcher != "^Bash$" {
		t.Fatalf("GateMatcher = %q", codexhooks.GateMatcher)
	}
	_ = context.Background()
}

func TestOwnerNativeCodexGateConcurrentTakenFor(t *testing.T) {
	var owner Owner
	cwd := t.TempDir()
	proc := NewProcess(agentexec.ProcessStart{Agent: "codex", Cwd: cwd}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	NewCodexConn(proc, agentexec.CodexLink{Key: "proc-spare"}, nil)
	owner.Register("", "proc-spare", proc)

	const iters = 200
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range iters {
			proc.TakenFor(modelswitch.OriginInbox)
			proc.TakenFor("")
		}
	}()
	go func() {
		defer wg.Done()
		for range iters {
			_ = owner.NativeCodexGate("proc-spare", true)
		}
	}()
	wg.Wait()

	proc.TakenFor(modelswitch.OriginInbox)
	if owner.NativeCodexGate("proc-spare", true) != nil {
		t.Fatal("warm spare adopted by inbox must be rejected by NativeCodexGate")
	}
}
