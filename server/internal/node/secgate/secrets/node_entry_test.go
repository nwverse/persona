//go:build !windows

package secrets_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/runtimehost"
	"github.com/nwverse/persona/server/internal/node/secgate/secrets"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The entries of a resident node that end in this package: secret.stage from its manager, secret.env from node.sock,
// and the PreToolUse hook of an Agent's Bash.

const entryTestValue = "synthetic-handoff-value-5b1e9d"

type residentNode struct {
	ctx     context.Context
	conns   chan net.Conn
	state   map[string]any // what its manager answers state.load with
	cards   atomic.Int32
	manager *rpc.Peer
}

// startResidentNode runs a resident node in a home of its own, a manager connected.
func startResidentNode(t *testing.T, state map[string]any) *residentNode {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "sec") // short: sun_path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_HOME", filepath.Join(home, "p"))
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "herdr.sock")) // none listens: never this computer's own
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	for _, k := range []string{"TMUX", "TMUX_PANE", "HERDR_PANE_ID", "CODEX_THREAD_ID", "OP_SERVICE_ACCOUNT_TOKEN"} {
		t.Setenv(k, "")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cfg := node.DefaultLocalConfig()
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	runtimes := runtimehost.New("test", cfg.RuntimePath, node.RuntimeConfig(cfg.DataDir))
	r := &residentNode{ctx: ctx, conns: make(chan net.Conn, 1), state: state}
	done := make(chan error, 1)
	go func() {
		done <- node.AttachWithTransport(ctx, func() (*node.Node, error) { return node.New("test") }, r.conns, runtimes, transport)
	}()
	t.Cleanup(func() {
		cancel()
		transport.Close()
		<-done
	})
	r.connect(t)
	return r
}

// connect has a manager connect, in place of the one before it.
func (r *residentNode) connect(t *testing.T) {
	t.Helper()
	theirs, ours := net.Pipe()
	t.Cleanup(func() { _ = ours.Close() })
	r.manager = rpc.New("manager", ours)
	loaded := make(chan struct{}, 1)
	r.manager.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case "state.load":
			select {
			case loaded <- struct{}{}:
			default:
			}
			return map[string]any{"sessions": r.state}, nil
		case "interaction.create":
			r.cards.Add(1)
			return proto.Resolution{Dismiss: true}, nil
		}
		return map[string]any{}, nil
	}
	go func() { _ = r.manager.Serve(r.ctx, ours) }()
	r.conns <- theirs
	r.call(t, "node.info", map[string]any{}, nil)
	select {
	case <-loaded:
	case <-time.After(10 * time.Second):
		t.Fatal("the node did not load its sessions")
	}
}

func (r *residentNode) call(t *testing.T, method string, params, out any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := r.manager.Call(ctx, method, params, out); err != nil {
		t.Fatalf("%s: %v", method, err)
	}
}

// stage hands the node env as a manager does, and has a start take the ticket.
func (r *residentNode) stage(t *testing.T, env ...proto.SecretEnvVar) string {
	t.Helper()
	var key, staged proto.SecretStageResult
	r.call(t, proto.MethodSecretStage, proto.SecretStageParams{Check: true}, &key)
	sealed, err := proto.SealSecretEnv(key.Key, key.KeyID, env)
	if err != nil {
		t.Fatal(err)
	}
	r.call(t, proto.MethodSecretStage, proto.SecretStageParams{KeyID: key.KeyID, Sealed: sealed}, &staged)
	if _, err := secrets.Process().Reserve(staged.Ticket, "claude", "", secrets.Local("claude", "", "", false)); err != nil {
		t.Fatal(err)
	}
	return staged.Ticket
}

// fetch is what personad launch --ticket does: ticket's values from the node's socket, with the launch key.
func fetch(t *testing.T, ticket string) ([]string, error) {
	t.Helper()
	key, _ := os.ReadFile(nodeclient.LaunchKeyPath())
	return secrets.FetchEnv(t.Context(), ticket, strings.TrimSpace(string(key)))
}

// Through the real socket, with what personad launch --ticket sends.
func TestSecretEnvOverTheSocket(t *testing.T) {
	r := startResidentNode(t, nil)
	ticket := r.stage(t, proto.SecretEnvVar{Name: "GITHUB_TOKEN", Value: []byte(entryTestValue)},
		proto.SecretEnvVar{Name: "NPM_TOKEN", Value: []byte(entryTestValue + "-2")})
	if env, err := secrets.FetchEnv(t.Context(), ticket, ""); err == nil || len(env) != 0 {
		t.Fatalf("without the launch key: %v %v", env, err)
	}
	env, err := fetch(t, ticket)
	if err != nil || strings.Join(env, " ") != "GITHUB_TOKEN="+entryTestValue+" NPM_TOKEN="+entryTestValue+"-2" {
		t.Fatalf("fetched: %v %v", env, err)
	}
	if _, err := fetch(t, ticket); err == nil || !strings.Contains(err.Error(), "approve it again") {
		t.Fatalf("again: %v", err)
	}
}

// Every connection's Node of a process shares its hand-offs: a reconnect keeps the values hidden, and the ticket good.
func TestHandoffsOutliveAConnection(t *testing.T) {
	r := startResidentNode(t, nil)
	ticket := r.stage(t, proto.SecretEnvVar{Name: "GITHUB_TOKEN", Value: []byte(entryTestValue)})
	r.connect(t)
	if got := secrets.Process().Scrubber().Bytes([]byte("out: " + entryTestValue)); string(got) != "out: "+proto.Redacted {
		t.Fatalf("shown after a reconnect: %q", got)
	}
	if env, err := fetch(t, ticket); err != nil || strings.Join(env, " ") != "GITHUB_TOKEN="+entryTestValue {
		t.Fatalf("fetched after a reconnect: %v %v", env, err)
	}
}

// bashHook is what the node answers the PreToolUse hook of session's Bash call.
func bashHook(t *testing.T, session, command string) string {
	t.Helper()
	input, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "session_id": session, "tool_name": "Bash",
		"tool_use_id": "toolu_op", "tool_input": map[string]string{"command": command}})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	out, err := nodeclient.Dial(ctx, nodeclient.Request{Kind: "hook", Input: input, Attempt: nodeclient.NewAttempt()})
	if err != nil {
		t.Fatalf("hook of %q: %v", command, err)
	}
	return string(out)
}

// An Agent's ordinary Bash request must reach the op gate; the cua-only early return used to drop it first.
// The refusal comes before the content taint check, which would ask the owner about a command that must not run.
func TestOpGateHookReachesAgentBash(t *testing.T) {
	secrets.WithOpGateOS(t, "darwin")
	t.Setenv(execpolicy.EnvTaintExecPolicyMode, string(proto.TaintExecPolicyEnforce))
	const agent = "33333333-3333-4333-8333-333333333333"
	now := time.Now().UTC()
	r := startResidentNode(t, map[string]any{agent: map[string]any{"launcher": "claude", "cwd": "/tmp", "started_at": now,
		"content_taint": proto.NewContentTaint(proto.TaintSourceInbox, "inbox:item", "lin-op", 1, true, now)}})
	for _, command := range []string{"op vault list", "o'p' vault list", `\o\p vault list`, "op vault list && rm -rf /"} {
		out := bashHook(t, agent, command) // no output: dropped before the gate
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "1Password") || r.cards.Load() != 0 {
			t.Fatalf("%q: op Bash gate did not deny first: %s, %d cards", command, out, r.cards.Load())
		}
	}
	// The same session's other calls do reach the taint check, so its silence above says the gate came first.
	if bashHook(t, agent, "rm -rf /"); r.cards.Load() == 0 {
		t.Fatal("the taint check asked nothing about a destructive command")
	}
}

// The Claude Code PreToolUse hook (in the node) follows the switch at once.
func TestOpGuardSwitchReachesPreToolUseHook(t *testing.T) {
	secrets.WithOpGateOS(t, "darwin")
	const agent = "44444444-4444-4444-8444-444444444444"
	r := startResidentNode(t, nil)
	if out := bashHook(t, agent, "op vault list"); !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "1Password") {
		t.Fatalf("guard on: op vault list must be denied: %s", out)
	}
	r.call(t, "node.configure", map[string]any{"op_guard": false}, nil)
	if out := bashHook(t, agent, "op vault list"); strings.Contains(out, "1Password CLI") || strings.Contains(out, "could not follow") {
		t.Fatalf("guard off: the op gate still refused: %s", out)
	}
	r.call(t, "node.configure", map[string]any{"op_guard": true}, nil)
	if out := bashHook(t, agent, "op vault list"); !strings.Contains(out, `"permissionDecision":"deny"`) {
		t.Fatalf("guard back on: op vault list must be denied again: %s", out)
	}
}
