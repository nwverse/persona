//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Same-role wording revisions (#29571) go in on the running policy and persist once idle; a changed role waits, and a runtime refusing the revision as busy while its row says otherwise gets it on current policy.

const revisionSession = "agy-21111111-2222-4333-8444-555555555555"

type revisionRuntime struct {
	t             *testing.T
	n             *Node
	host          *fakeRuntime
	dir           string
	mu            sync.Mutex
	refuseRevised string // the policy text session.send refuses as busy, "" for none
}

func newRevisionRuntime(t *testing.T) *revisionRuntime {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	host := dialRuntime(t, n, map[string]any{
		"runtime":  "agy",
		"name":     "Antigravity",
		"launcher": "agy",
		"caps": map[string]any{
			"start":              true,
			"send":               true,
			"interrupt":          true,
			"assistant":          true,
			"supervision_policy": true,
		},
	})
	r := &revisionRuntime{t: t, n: n, host: host, dir: filepath.Join(n.home, ".persona", "assistant")}
	host.answer = func(method string, params json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{"session": map[string]any{"session_id": revisionSession, "cwd": r.dir, "status": "idle"}}, nil
		case "session.send":
			var p struct {
				SupervisionInstructions string `json:"supervision_instructions"`
			}
			_ = json.Unmarshal(params, &p)
			r.mu.Lock()
			refuse := r.refuseRevised != "" && p.SupervisionInstructions == r.refuseRevised
			r.mu.Unlock()
			if refuse {
				return nil, &rpc.Error{Code: "busy", Message: "Wait for the current turn to finish before changing supervision policy"}
			}
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	return r
}

func (r *revisionRuntime) send(text, policy, role string) error {
	r.t.Helper()
	p := map[string]any{"launcher": "agy", "cwd": r.dir, "text": text, "supervision_instructions": policy, "supervision_role": role}
	if _, ok := r.n.state.get(revisionSession); ok {
		p["session_id"] = revisionSession
	}
	_, err := nodeCall(r.t, r.n, "assistant.send", p)
	return err
}

func (r *revisionRuntime) status(s string) {
	r.t.Helper()
	_ = r.host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": revisionSession, "cwd": r.dir, "status": s},
	}})
	waitFor(r.t, "session "+s, func() bool { return listed(r.t, r.n)[revisionSession].Status == s })
}

// sent is the supervision policy each session.send carried, in order.
func (r *revisionRuntime) sent() []string {
	r.t.Helper()
	var out []string
	for _, raw := range r.host.got("session.send") {
		var p struct {
			SupervisionInstructions string `json:"supervision_instructions"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, p.SupervisionInstructions)
	}
	return out
}

func (r *revisionRuntime) stored() (string, string) {
	st, _ := r.n.state.get(revisionSession)
	return st.SupervisionInstructions, string(st.SupervisionRole)
}

func TestRuntimeSamePolicyRoleRevisionGoesInWhileWorking(t *testing.T) {
	r := newRevisionRuntime(t)
	policy := prompts.RenderSupervisionInstructions()
	revised := policy + "\n\nRevised wording for the same role."
	if err := r.send("Start", policy, "main"); err != nil {
		t.Fatalf("start: %v", err)
	}
	if got, role := r.stored(); got != policy || role != "main" {
		t.Fatalf("stored after start = %q / %q, want the policy and role main", got, role)
	}
	r.status("working")
	if err := r.send("While it works", revised, "main"); err != nil {
		t.Fatalf("same-role revision while working = %v, want delivered", err)
	}
	sent := r.sent()
	if len(sent) != 2 || sent[1] != policy {
		t.Fatalf("sends carried %d policies, last %q; want 2, the last on the policy the runtime runs", len(sent), sent[len(sent)-1])
	}
	if got, role := r.stored(); got != policy || role != "main" {
		t.Fatalf("stored after a deferred revision = %q / %q, want the running policy kept", got, role)
	}
	// A changed role still waits for the current work, and never reaches the runtime.
	if err := r.send("Role changed", revised, "leader"); refusalCode(err) != "busy" {
		t.Fatalf("role change while working = %v, want busy", err)
	}
	if got := len(r.sent()); got != 2 {
		t.Fatalf("a role change while working reached the runtime: %d sends", got)
	}
	// Once idle, the first message carries the new wording, and it is stored.
	r.status("idle")
	if err := r.send("Once idle", revised, "main"); err != nil {
		t.Fatalf("send once idle: %v", err)
	}
	if sent := r.sent(); len(sent) != 3 || sent[2] != revised {
		t.Fatalf("the first send once idle carried %q, want the revised policy", sent[len(sent)-1])
	}
	if got, role := r.stored(); got != revised || role != "main" {
		t.Fatalf("stored once idle = %q / %q, want the revised policy and role main", got, role)
	}
}

func TestRuntimeRefusingSameRoleRevisionGetsMessageOnCurrentPolicy(t *testing.T) {
	r := newRevisionRuntime(t)
	policy := prompts.RenderSupervisionInstructions()
	revised := policy + "\n\nRevised wording for the same role."
	if err := r.send("Start", policy, "main"); err != nil {
		t.Fatalf("start: %v", err)
	}
	// The row says idle but the runtime refuses the revision as busy: resend on the policy it runs.
	r.status("idle")
	r.mu.Lock()
	r.refuseRevised = revised
	r.mu.Unlock()
	if err := r.send("Row says idle", revised, "main"); err != nil {
		t.Fatalf("same-role revision refused by the runtime = %v, want delivered on the current policy", err)
	}
	sent := r.sent()
	if len(sent) != 3 || sent[1] != revised || sent[2] != policy {
		t.Fatalf("sends = %d (%q), want the revision tried, then the current policy", len(sent), sent)
	}
	if got, _ := r.stored(); got != policy {
		t.Fatalf("stored = %q, want the running policy kept", got)
	}
	// A changed role is not retried on the old policy: the runtime's refusal stands.
	r.status("idle")
	r.mu.Lock()
	r.refuseRevised = policy + "\n\nAnother role."
	r.mu.Unlock()
	if err := r.send("Role changed", policy+"\n\nAnother role.", "leader"); refusalCode(err) != "busy" {
		t.Fatalf("role change refused by the runtime = %v, want busy", err)
	}
	if got := len(r.sent()); got != 4 {
		t.Fatalf("a refused role change was sent %d times in all, want one try", got-3)
	}
}

// #41245: empty-baseline first registration while working; registered-role changes wait (see TestRuntimeSamePolicyRoleRevisionGoesInWhileWorking).
func TestRuntimeFirstIdentityRegistrationWhileWorking(t *testing.T) {
	for _, role := range []string{"main", "leader"} {
		t.Run(role, func(t *testing.T) {
			r := newRevisionRuntime(t)
			policy := prompts.RenderSupervisionInstructions()
			if err := r.send("Start ordinary", "", ""); err != nil {
				t.Fatal(err)
			}
			r.status("working")
			if err := r.send("Register identity", policy, role); err != nil {
				t.Fatalf("first %s registration while working: %v", role, err)
			}
			if sent := r.sent(); len(sent) != 2 || sent[1] != "" {
				t.Fatalf("registration carried %q, want the running empty policy", sent)
			}
			r.status("idle")
			if err := r.send("Settle identity", policy, role); err != nil {
				t.Fatal(err)
			}
			if got, stored := r.stored(); got != policy || stored != role {
				t.Fatalf("stored after idle = %q / %q, want %q / %q", got, stored, policy, role)
			}
		})
	}
}
