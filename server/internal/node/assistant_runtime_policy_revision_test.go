//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/rpc"
)

const revisionSession = "agy-21111111-2222-4333-8444-555555555555"

type revisionRuntime struct {
	t             *testing.T
	n             *Node
	host          *fakeRuntime
	dir           string
	mu            sync.Mutex
	sentPolicies  []string
	receipt       json.RawMessage
	refuseRevised string // the policy text session.send refuses as busy, "" for none
}

func newRevisionRuntime(t *testing.T, policy, role string) *revisionRuntime {
	t.Helper()
	n, hub := runtimeNode(t)
	assistantHub(hub)
	host := dialRuntime(t, n, map[string]any{
		"runtime": "agy", "name": "Antigravity", "launcher": "agy",
		"caps": map[string]any{"start": true, "send": true, "interrupt": true, "assistant": true, "supervision_policy": true},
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
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			r.sentPolicies = append(r.sentPolicies, p.SupervisionInstructions)
			if r.refuseRevised != "" && p.SupervisionInstructions == r.refuseRevised {
				return nil, &rpc.Error{Code: "busy", Data: r.receipt, Message: "Wait for the current turn to finish before changing supervision policy"}
			}
		}
		return map[string]any{"ok": true}, nil
	}
	_, err := nodeCall(t, n, "assistant.send", map[string]any{
		"launcher": "agy", "cwd": r.dir, "text": "Start", "supervision_instructions": policy, "supervision_role": role,
	})
	st, _ := n.state.get(revisionSession)
	if err != nil || st.SupervisionInstructions != policy || string(st.SupervisionRole) != role {
		t.Fatalf("start: %v, stored %q / %q", err, st.SupervisionInstructions, st.SupervisionRole)
	}
	// A frozen opening becomes eligible for refresh after compaction.
	n.contextCompacted(revisionSession)
	return r
}

func (r *revisionRuntime) refuse(policy, receipt string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refuseRevised, r.receipt = policy, json.RawMessage(receipt)
}

func (r *revisionRuntime) sent() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sentPolicies)
}

func (r *revisionRuntime) status(s string) {
	r.t.Helper()
	_ = r.host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": revisionSession, "cwd": r.dir, "status": s},
	}})
	waitFor(r.t, "session "+s, func() bool { return listed(r.t, r.n)[revisionSession].Status == s })
}

// #29571 and #41245: both a working row and a stale idle row must
// deliver on the running opening and leave the refresh for the next idle send.
func checkOpeningRefresh(t *testing.T, field, before, initialRole, role, status string) {
	t.Helper()
	r := newRevisionRuntime(t, before, initialRole)
	r.status(status)
	p := map[string]any{"launcher": "agy", "session_id": revisionSession, "cwd": r.dir, "text": "Refresh"}
	const update = "New opening"
	if field == "fixed" {
		if err := os.MkdirAll(r.dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := nodeassistant.WritePreparedInstructions(r.dir, "", update); err != nil {
			t.Fatal(err)
		}
	} else {
		p[field] = update
	}
	p["supervision_role"] = role
	want := []string{before}
	if status == "idle" {
		receipts := map[string]string{"style_instructions": `{"delivered":"none","retryable":true}`}
		r.refuse(update, receipts[field])
		want = append(want, update)
	}
	send := func() error {
		_, err := nodeCall(t, r.n, "assistant.send", p)
		return err
	}
	want = append(want, before)
	if err := send(); err != nil || !slices.Equal(r.sent(), want) {
		t.Fatalf("busy: %v, sends %q, want %q", err, r.sent(), want)
	}
	st, _ := r.n.state.get(revisionSession)
	if !st.Opening.NeedsRefresh() || string(st.SupervisionRole) != initialRole || st.StyleInstructions != "" || st.SystemPrompt != "" || st.SupervisionInstructions != before {
		t.Fatal("fallback advanced the opening")
	}
	if initialRole != "" && status == "working" {
		p["supervision_role"] = "leader"
		if err := send(); refusalCode(err) != "busy" || !slices.Equal(r.sent(), want) {
			t.Fatalf("role change: %v, sends %q", err, r.sent())
		}
		p["supervision_role"] = role
	}
	r.refuse("", "")
	r.status("idle")
	if err := send(); err != nil || !slices.Equal(r.sent(), append(want, update)) {
		t.Fatalf("idle: %v, sends %q", err, r.sent())
	}
	st, _ = r.n.state.get(revisionSession)
	if st.Opening.NeedsRefresh() || role != "" && (st.SupervisionInstructions != update || string(st.SupervisionRole) != role) {
		t.Fatalf("idle stored %q / %q", st.SupervisionInstructions, st.SupervisionRole)
	}
}

func TestRuntimeSamePolicyRoleRevisionGoesInWhileWorking(t *testing.T) {
	checkOpeningRefresh(t, "supervision_instructions", "Original", "main", "main", "working")
}

func TestRuntimeRefusingSameRoleRevisionGetsMessageOnCurrentPolicy(t *testing.T) {
	checkOpeningRefresh(t, "supervision_instructions", "Original", "main", "main", "idle")
}

func TestRuntimeFirstIdentityRegistrationWhileWorking(t *testing.T) {
	for _, role := range []string{"main", "leader"} {
		for _, status := range []string{"working", "idle"} {
			t.Run(role+"/"+status, func(t *testing.T) { checkOpeningRefresh(t, "supervision_instructions", "", "", role, status) })
		}
	}
}

func TestRuntimeBusyOpeningRefresh(t *testing.T) {
	for _, field := range []string{"fixed", "style_instructions", "system_prompt"} {
		for _, status := range []string{"working", "idle"} {
			t.Run(field+"/"+status, func(t *testing.T) { checkOpeningRefresh(t, field, "", "", "", status) })
		}
	}
}

func TestRuntimeBusyRetryPreservesDeliveryEvidence(t *testing.T) {
	for _, tc := range []struct{ method, role, receipt string }{
		{"assistant.send", "leader", ""},
		{"session.send", "leader", ""},
		{"assistant.send", "main", `{"delivered":"unknown"}`},
		{"session.send", "main", `{"delivered":"unknown"}`},
		{"assistant.send", "main", `{"delivered":"yes"}`},
	} {
		t.Run(tc.method+"/receipt="+tc.receipt, func(t *testing.T) {
			r := newRevisionRuntime(t, "Original", "main")
			r.status("idle")
			r.refuse("Update", tc.receipt)
			// A real role change must wait for idle. A same-role revision
			// with uncertain delivery must never trigger an immediate resend.
			p := map[string]any{
				"launcher": "agy", "session_id": revisionSession, "cwd": r.dir, "text": "Follow up",
				"client_msg_id": "same-id", "supervision_instructions": "Update", "supervision_role": tc.role,
			}
			if _, err := nodeCall(t, r.n, tc.method, p); refusalCode(err) != "busy" || len(r.sent()) != 2 {
				t.Fatalf("expected one busy refusal, err=%v sends=%q", err, r.sent())
			}
			r.refuse("", "")
			r.status("idle")
			_, err := nodeCall(t, r.n, tc.method, p)
			if tc.receipt == "" {
				if err != nil || len(r.sent()) != 3 {
					t.Fatalf("idle retry err=%v sends=%q", err, r.sent())
				}
			} else if err == nil || len(r.sent()) != 2 {
				t.Fatalf("possible duplicate: err=%v sends=%q", err, r.sent())
			}
		})
	}
}

// After a compaction only the tools or the skills changed. A runtime that is still busy gets the message again on the
// stored lists and revision, and the next idle message takes the current ones.
func TestRuntimeBusyRefusalKeepsTheStoredLists(t *testing.T) {
	type sent struct {
		Policy  string `json:"supervision_instructions"`
		Opening struct {
			Revision   int64    `json:"revision"`
			HideSkills []string `json:"hide_skills"`
		} `json:"opening"`
	}
	for _, changed := range []string{"tools", "skills"} {
		for _, status := range []string{"idle", "working"} {
			t.Run(changed+"/"+status, func(t *testing.T) {
				n, hub := runtimeNode(t)
				assistantHub(hub)
				host := dialRuntime(t, n, map[string]any{
					"runtime": "agy", "name": "Antigravity", "launcher": "agy",
					"caps": map[string]any{"start": true, "send": true, "interrupt": true, "assistant": true, "supervision_policy": true, "opening_record": true},
				})
				r := &revisionRuntime{t: t, n: n, host: host, dir: filepath.Join(n.home, ".persona", "assistant")}
				skill := func(description string) {
					t.Helper()
					dir := filepath.Join(r.dir, ".agents", "skills", "alpha")
					if err := os.MkdirAll(dir, 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: alpha\ndescription: "+description+"\n---\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				var sends []sent
				var refuseAfter int64 // a later revision is refused as busy
				host.answer = func(method string, params json.RawMessage) (any, error) {
					switch method {
					case "session.start":
						return map[string]any{"session": map[string]any{"session_id": revisionSession, "cwd": r.dir, "status": "idle"}}, nil
					case "session.send":
						var p sent
						if err := json.Unmarshal(params, &p); err != nil {
							return nil, err
						}
						r.mu.Lock()
						defer r.mu.Unlock()
						sends = append(sends, p)
						if refuseAfter > 0 && p.Opening.Revision > refuseAfter {
							return nil, &rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":"none","retryable":true}`), Message: "busy"}
						}
					}
					return map[string]any{"ok": true}, nil
				}
				send := func() []sent {
					t.Helper()
					r.mu.Lock()
					sends = nil
					r.mu.Unlock()
					p := map[string]any{"launcher": "agy", "cwd": r.dir, "text": "Hello", "supervision_instructions": "Policy", "supervision_role": "main"}
					if _, ok := n.state.get(revisionSession); ok {
						p["session_id"] = revisionSession
					}
					if _, err := nodeCall(t, n, "assistant.send", p); err != nil {
						t.Fatal(err)
					}
					r.mu.Lock()
					defer r.mu.Unlock()
					return slices.Clone(sends)
				}
				rt := func() *runtimeConn {
					h, _, _ := n.runtimes.belongs(revisionSession)
					return h
				}

				skill("First")
				first := send()[0]
				n.openingTools(revisionSession, rt(), "tools one")
				st, _ := n.state.get(revisionSession)
				if !strings.Contains(first.Policy, "First") || first.Opening.Revision == 0 || st.Opening.ToolList() != "tools one" {
					t.Fatalf("start: %+v, stored tools %q", first, st.Opening.ToolList())
				}
				n.contextCompacted(revisionSession)
				if changed == "skills" {
					skill("Second")
				}
				r.status(status)
				refuseAfter = first.Opening.Revision
				got := send()
				if status == "idle" { // a stale row: the runtime is the one to say it is busy
					if len(got) != 2 || got[0].Opening.Revision <= first.Opening.Revision || strings.Contains(got[0].Policy, "Second") != (changed == "skills") {
						t.Fatalf("the refused send: %+v", got)
					}
					got = got[1:]
				}
				if len(got) != 1 || !reflect.DeepEqual(got[0], first) {
					t.Fatalf("while busy: %+v\nwant %+v", got, first)
				}
				// Its MCP servers may start again before the turn ends.
				if list, pinned := n.openingTools(revisionSession, rt(), "tools two"); list != "tools one" || !pinned {
					t.Fatalf("tools while busy: %q, pinned %v", list, pinned)
				}
				if st, _ = n.state.get(revisionSession); !st.Opening.NeedsRefresh() || st.Opening.Revision() != first.Opening.Revision ||
					st.Opening.ToolList() != "tools one" || !strings.Contains(st.Opening.SkillList(), "First") {
					t.Fatalf("the record advanced: revision %d, tools %q, skills %q", st.Opening.Revision(), st.Opening.ToolList(), st.Opening.SkillList())
				}

				refuseAfter = 0
				r.status("idle")
				got = send()
				if len(got) != 1 || got[0].Opening.Revision <= first.Opening.Revision || strings.Contains(got[0].Policy, "Second") != (changed == "skills") {
					t.Fatalf("once idle: %+v", got)
				}
				if list, pinned := n.openingTools(revisionSession, rt(), "tools two"); list != "tools two" || !pinned {
					t.Fatalf("tools once idle: %q, pinned %v", list, pinned)
				}
				if st, _ = n.state.get(revisionSession); st.Opening.NeedsRefresh() || st.Opening.Revision() != got[0].Opening.Revision || st.Opening.ToolList() != "tools two" {
					t.Fatalf("stored once idle: revision %d, tools %q", st.Opening.Revision(), st.Opening.ToolList())
				}
			})
		}
	}
}
