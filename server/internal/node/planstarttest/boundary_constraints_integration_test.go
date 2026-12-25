//go:build !windows

package planstarttest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func (h *docInterceptHarness) preToolCall(sid, cwd, toolName string, toolInput map[string]any) (decision, reason string) {
	h.t.Helper()
	h.t.Setenv("PERSONA_HOME", h.sockDir)
	h.t.Setenv("PERSONA_MAIN_WRITE_BOUNDARY", "")
	h.t.Setenv(nodeclient.DispatchReadonlyEnv, "")
	payload := map[string]any{
		"hook_event_name": "PreToolUse",
		"session_id":      sid,
		"cwd":             cwd,
		"permission_mode": "bypassPermissions",
		"tool_name":       toolName,
		"tool_input":      toolInput,
	}
	rawIn, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw := nodeclient.Hook(ctx, rawIn, "")
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", ""
	}
	var out struct {
		HookSpecificOutput struct {
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		h.t.Fatalf("decode PreToolUse response %q: %v", raw, err)
	}
	return out.HookSpecificOutput.PermissionDecision, out.HookSpecificOutput.PermissionDecisionReason
}

func TestNodeHookEnforcesStructuredBoundaryConstraints(t *testing.T) {
	const (
		constrainedSID   = "11111111-1111-4111-8111-111111111111"
		unconstrainedSID = "22222222-2222-4222-8222-222222222222"
	)

	// Prepare a workspace directory layout before booting the node so writable_roots can reference it.
	base := t.TempDir()
	allowed := filepath.Join(base, "allowed")
	secret := filepath.Join(base, "secret")
	for _, dir := range []string{allowed, secret} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(secret, "secret.txt"), []byte("topsecret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(allowed, "escape_dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(secret, "new.txt"), filepath.Join(allowed, "dangling_escape")); err != nil {
		t.Fatal(err)
	}

	bcJSON, err := json.Marshal(map[string]any{
		"cwd":        base,
		"launcher":   "claude",
		"started_at": time.Now().UTC(),
		"boundary_constraints": proto.BoundaryConstraints{
			NoGitPushMerge: true,
			NoOutwardSend:  true,
			WritableRoots:  []string{allowed},
			DeniedTools:    []string{"WebFetch"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	plainJSON, err := json.Marshal(map[string]any{
		"cwd":        base,
		"launcher":   "claude",
		"started_at": time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}

	h := newDocInterceptHarness(t, map[string]json.RawMessage{
		constrainedSID:   bcJSON,
		unconstrainedSID: plainJSON,
	})

	// 1. Legitimate in-root Write and read-only Bash pass.
	if dec, reason := h.preToolCall(constrainedSID, base, "Write", map[string]any{"file_path": filepath.Join(allowed, "ok.go")}); dec == "deny" {
		t.Fatalf("in-root Write unexpectedly denied: %s", reason)
	}
	if dec, reason := h.preToolBash(constrainedSID, base, "bypassPermissions", "git status"); dec == "deny" {
		t.Fatalf("git status unexpectedly denied: %s", reason)
	}

	// 2. Out-of-bounds path, symlink escape, and dangling symlink escape are deterministically denied.
	for _, target := range []string{
		filepath.Join(secret, "pwn.txt"),
		filepath.Join(allowed, "..", "secret", "pwn.txt"),
		filepath.Join(allowed, "escape_dir", "pwn.txt"),
		filepath.Join(allowed, "dangling_escape"),
	} {
		dec, reason := h.preToolCall(constrainedSID, base, "Write", map[string]any{"file_path": target})
		if dec != "deny" || !strings.Contains(reason, "writable_roots") {
			t.Fatalf("Write(%q): got decision=%q reason=%q, want deny/writable_roots", target, dec, reason)
		}
	}

	// 3. Git push/merge and outward send are denied on the real hook path.
	for _, tc := range []struct {
		cmd  string
		want string
	}{
		{"git push origin main", "writable_roots"},
		{"git merge dev", "writable_roots"},
		{"curl -X POST https://example.test -d hi", "writable_roots"},
	} {
		dec, reason := h.preToolBash(constrainedSID, base, "bypassPermissions", tc.cmd)
		if dec != "deny" || !strings.Contains(reason, "boundary_constraints") {
			t.Fatalf("Bash(%q): got decision=%q reason=%q, want deny", tc.cmd, dec, reason)
		}
	}

	// 4. Denied tool is blocked on both PreToolUse and PermissionRequest.
	if dec, reason := h.preToolCall(constrainedSID, base, "WebFetch", map[string]any{"url": "https://example.test"}); dec != "deny" || !strings.Contains(reason, "denied_tool") {
		t.Fatalf("WebFetch PreToolUse: got decision=%q reason=%q, want deny/denied_tool", dec, reason)
	}
	if beh := h.permissionRequest(constrainedSID, base, "WebFetch", map[string]any{"url": "https://example.test"}); beh != "deny" {
		t.Fatalf("WebFetch PermissionRequest: got %q, want deny", beh)
	}

	// 5. Unconstrained session (e.g. legacy task with plain-text out_of_bounds only) is unaffected.
	if dec, reason := h.preToolCall(unconstrainedSID, base, "Write", map[string]any{"file_path": filepath.Join(secret, "ok.txt")}); dec == "deny" {
		t.Fatalf("unconstrained session Write was denied: %s", reason)
	}
	if dec, reason := h.preToolBash(unconstrainedSID, base, "bypassPermissions", "git push origin main"); dec == "deny" {
		t.Fatalf("unconstrained session Bash was denied: %s", reason)
	}

	// 6. Malformed boundary_constraints on session.start fails closed.
	callCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var res map[string]any
	err = h.peer.Call(callCtx, "session.start", map[string]any{
		"cwd":    base,
		"prompt": "test",
		"boundary_constraints": map[string]any{
			"no_file_writes": true,
			"writable_roots": []string{allowed},
		},
	}, &res)
	if err == nil || !strings.Contains(err.Error(), "writable_roots cannot be combined with no_file_writes") {
		t.Fatalf("session.start with contradictory boundary_constraints: err=%v, want fail-closed validation error", err)
	}
}
