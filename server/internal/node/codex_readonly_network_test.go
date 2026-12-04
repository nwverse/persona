package node

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexCapabilityMappingCoversUnifiedAndLegacyModes(t *testing.T) {
	memDir := filepath.Join(t.TempDir(), "memory")
	for _, tc := range []struct {
		mode          string
		level         codexCapability
		readOnly      bool
		approval      string
		threadSandbox string
		turnType      string
		network       bool
		wantRoots     bool
	}{
		{"readonly", codexCapReadOnly, true, "never", "read-only", "readOnly", true, false},
		{"read-only", codexCapReadOnly, true, "never", "read-only", "readOnly", true, false},
		{proto.ModePlan, codexCapReadOnly, true, "never", "read-only", "readOnly", true, false},
		{"workspace", codexCapWorkspace, false, "on-request", "workspace-write", "workspaceWrite", false, true},
		{"auto", codexCapWorkspace, false, "on-request", "workspace-write", "workspaceWrite", false, true},
		{proto.ModeDefault, codexCapWorkspace, false, "untrusted", "workspace-write", "workspaceWrite", true, true},
		{"acceptEdits", codexCapWorkspace, false, "untrusted", "workspace-write", "workspaceWrite", true, true},
		{"full", codexCapFull, false, "never", "danger-full-access", "dangerFullAccess", false, false},
		{proto.ModeBypass, codexCapFull, false, "never", "danger-full-access", "dangerFullAccess", false, false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			level, ok := codexCapabilityOfMode(tc.mode)
			if !ok || level != tc.level {
				t.Fatalf("codexCapabilityOfMode(%q) = (%q, %v), want (%q, true)", tc.mode, level, ok, tc.level)
			}
			if got := codexModeIsReadOnly(tc.mode); got != tc.readOnly {
				t.Fatalf("codexModeIsReadOnly(%q) = %v, want %v", tc.mode, got, tc.readOnly)
			}
			approval, sandbox := codexPolicy(tc.mode)
			if approval != tc.approval || sandbox != tc.threadSandbox {
				t.Fatalf("codexPolicy(%q) = (%q, %q), want (%q, %q)", tc.mode, approval, sandbox, tc.approval, tc.threadSandbox)
			}
			policy := codexSandboxPolicy(tc.mode, memDir)
			if policy["type"] != tc.turnType {
				t.Fatalf("sandboxPolicy type = %v, want %q", policy["type"], tc.turnType)
			}
			if tc.turnType != "dangerFullAccess" && policy["networkAccess"] != tc.network {
				t.Fatalf("sandboxPolicy networkAccess = %v, want %v", policy["networkAccess"], tc.network)
			}
			roots, hasRoots := policy["writableRoots"]
			if tc.wantRoots {
				if !hasRoots || !reflect.DeepEqual(roots, []string{memDir}) {
					t.Fatalf("sandboxPolicy writableRoots = %v (present=%v), want [%s]", roots, hasRoots, memDir)
				}
			} else if hasRoots {
				t.Fatalf("sandboxPolicy unexpectedly carried writableRoots: %v", roots)
			}
		})
	}

	if _, ok := codexCapabilityOfMode("unknown-mode"); ok || codexModeIsReadOnly("unknown-mode") {
		t.Fatal("unknown mode matched a capability")
	}

	wantCLI := []string{"--sandbox", "read-only", "--ask-for-approval", "never"}
	if got := codexCapabilitySpecFor(codexCapReadOnly).cliReadOnlyArgs(); !slices.Equal(got, wantCLI) {
		t.Fatalf("cliReadOnlyArgs() = %q, want %q", got, wantCLI)
	}

	n := codexTestNode(t)
	for _, mode := range []string{"readonly", "read-only", proto.ModePlan} {
		got, err := n.codexReadonlyArgs("codex", []string{"codex"}, mode)
		if err != nil || !slices.Equal(got, append([]string{"codex"}, wantCLI...)) {
			t.Fatalf("codexReadonlyArgs(%q) = (%q, %v)", mode, got, err)
		}
	}
	for _, mode := range []string{"workspace", "full", proto.ModeDefault} {
		got, err := n.codexReadonlyArgs("codex", []string{"codex"}, mode)
		if err != nil || !slices.Equal(got, []string{"codex"}) {
			t.Fatalf("codexReadonlyArgs(%q) mutated non-readonly args: (%q, %v)", mode, got, err)
		}
	}
}

func TestCodexReadOnlyThreadPayloadAndReporting(t *testing.T) {
	for _, tc := range []struct {
		mode          string
		readOnly      bool
		approval      string
		threadSandbox string
		turnType      string
		network       bool
	}{
		{"readonly", true, "never", "read-only", "readOnly", true},
		{"read-only", true, "never", "read-only", "readOnly", true},
		{proto.ModePlan, true, "never", "read-only", "readOnly", true},
		{"workspace", false, "on-request", "workspace-write", "workspaceWrite", false},
		{"full", false, "never", "danger-full-access", "dangerFullAccess", false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			for _, resume := range []bool{false, true} {
				n := codexTestNode(t)
				fh := withFakeHub(t, n)
				cwd := t.TempDir()
				n.noteModes(testThread, tc.mode, "")
				p, c, f := newFakeCodex(t, n, cwd)
				p.id = testThread
				c.memDir = filepath.Join(cwd, "memory")
				method := "thread/start"
				if resume {
					method = "thread/resume"
				}
				f.results[method] = map[string]any{"thread": map[string]any{"id": testThread}}
				if err := c.start(context.Background(), testThread, cwd, resume); err != nil {
					t.Fatal(err)
				}
				var start struct{ ApprovalPolicy, Sandbox string }
				if err := json.Unmarshal(f.sent(method)[0].Params, &start); err != nil {
					t.Fatal(err)
				}
				if start.ApprovalPolicy != tc.approval || start.Sandbox != tc.threadSandbox {
					t.Fatalf("%s: got %+v, want approval=%q sandbox=%q", method, start, tc.approval, tc.threadSandbox)
				}
				if err := c.deliver(context.Background(), "", "research the topic", nil); err != nil {
					t.Fatal(err)
				}
				var turn map[string]any
				if err := json.Unmarshal(f.sent("turn/start")[0].Params, &turn); err != nil {
					t.Fatal(err)
				}
				if turn["approvalPolicy"] != tc.approval {
					t.Fatalf("turn/start approvalPolicy = %v, want %q", turn["approvalPolicy"], tc.approval)
				}
				sb, ok := turn["sandboxPolicy"].(map[string]any)
				if !ok || sb["type"] != tc.turnType {
					t.Fatalf("turn/start sandboxPolicy = %v, want type %q", turn["sandboxPolicy"], tc.turnType)
				}
				if tc.turnType != "dangerFullAccess" && sb["networkAccess"] != tc.network {
					t.Fatalf("turn/start networkAccess = %v, want %v", sb["networkAccess"], tc.network)
				}
				if tc.readOnly {
					if _, hasRoots := sb["writableRoots"]; hasRoots {
						t.Fatalf("readOnly turn/start leaked writableRoots: %v", sb)
					}
					if !resume {
						// Loopback reporting to Persona MCP succeeds unasked without raising a card.
						res := f.request(1, "mcpServer/elicitation/request", map[string]any{
							"threadId":        testThread,
							"turnId":          "turn-1",
							"serverName":      "persona",
							"mode":            "form",
							"message":         "Report progress?",
							"requestedSchema": map[string]any{"type": "object"},
							"_meta": map[string]any{
								"codex_approval_kind": "mcp_tool_call",
								"tool_params":         map[string]any{"kind": "progress"},
							},
						})
						if res["action"] != "accept" || len(fh.interactions()) != 0 {
							t.Fatalf("persona MCP report in %s mode: reply=%v cards=%d", tc.mode, res, len(fh.interactions()))
						}
						// File edits under memDir are NOT auto-accepted in read-only mode.
						deny := false
						fh.mu.Lock()
						fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &deny} }
						fh.mu.Unlock()
						memFile := filepath.Join(c.memDir, "MEMORY.md")
						f.push(map[string]any{
							"method": "item/started",
							"params": map[string]any{
								"threadId": testThread,
								"item": map[string]any{
									"type":    "fileChange",
									"id":      "fc-ro",
									"changes": []any{map[string]any{"path": memFile}},
								},
							},
						})
						waitFor(t, "read-only fileChange recorded", func() bool {
							c.mu.Lock()
							defer c.mu.Unlock()
							return len(c.files["fc-ro"]) == 1
						})
						fcRes := f.request(2, "item/fileChange/requestApproval", map[string]any{
							"threadId": testThread,
							"turnId":   "turn-1",
							"itemId":   "fc-ro",
						})
						if fcRes["decision"] != "decline" || len(fh.interactions()) != 1 {
							t.Fatalf("read-only fileChange auto-accepted or skipped guard: reply=%v cards=%d", fcRes, len(fh.interactions()))
						}
					}
				}
			}
		})
	}

	t.Run("aside uses unified readonly networked sandbox", func(t *testing.T) {
		n := codexTestNode(t)
		withFakeHub(t, n)
		cwd := t.TempDir()
		p, c, f := newFakeCodex(t, n, cwd)
		p.origin = originAside
		f.results["thread/start"] = map[string]any{"thread": map[string]any{"id": testThread}}
		if err := c.start(context.Background(), "", cwd, false); err != nil {
			t.Fatal(err)
		}
		var start struct{ ApprovalPolicy, Sandbox string }
		if err := json.Unmarshal(f.sent("thread/start")[0].Params, &start); err != nil {
			t.Fatal(err)
		}
		if start.ApprovalPolicy != "never" || start.Sandbox != "read-only" {
			t.Fatalf("aside thread/start = %+v, want never/read-only", start)
		}
		if err := c.deliver(context.Background(), "", "side question", nil); err != nil {
			t.Fatal(err)
		}
		var turn map[string]any
		if err := json.Unmarshal(f.sent("turn/start")[0].Params, &turn); err != nil {
			t.Fatal(err)
		}
		sb, _ := turn["sandboxPolicy"].(map[string]any)
		if turn["approvalPolicy"] != "never" || sb["type"] != "readOnly" || sb["networkAccess"] != true {
			t.Fatalf("aside turn/start = %v", turn)
		}
	})
}

func TestCodexRemoteReadOnlyTurnAppliesNetworkedReadOnlySandbox(t *testing.T) {
	for _, mode := range []string{proto.ModePlan, "readonly", "read-only"} {
		t.Run(mode, func(t *testing.T) {
			n, _, f, _, id := codexRemoteAskFixture(t)
			n.state.put(id, sessionState{AppMode: mode})
			if err := n.sendCodex(t.Context(), id, "inspect the docs", nil); err != nil {
				t.Fatal(err)
			}
			turns := f.sent("turn/start")
			if len(turns) != 1 {
				t.Fatalf("turn/start count = %d, want 1", len(turns))
			}
			sb, ok := turns[0]["sandboxPolicy"].(map[string]any)
			if turns[0]["approvalPolicy"] != "never" || !ok || sb["type"] != "readOnly" || sb["networkAccess"] != true {
				t.Fatalf("remote readonly turn/start = %v", turns[0])
			}
			if _, hasRoots := sb["writableRoots"]; hasRoots {
				t.Fatalf("remote readonly turn/start carried writableRoots: %v", sb)
			}
		})
	}

	t.Run("non-readonly remote session keeps default turn parameters", func(t *testing.T) {
		n, _, f, _, id := codexRemoteAskFixture(t)
		n.state.put(id, sessionState{AppMode: proto.ModeDefault})
		if err := n.sendCodex(t.Context(), id, "regular turn", nil); err != nil {
			t.Fatal(err)
		}
		turns := f.sent("turn/start")
		if len(turns) != 1 {
			t.Fatalf("turn/start count = %d, want 1", len(turns))
		}
		if _, hasPolicy := turns[0]["sandboxPolicy"]; hasPolicy {
			t.Fatalf("non-readonly turn unexpectedly overrode sandboxPolicy: %v", turns[0])
		}
		if _, hasApproval := turns[0]["approvalPolicy"]; hasApproval {
			t.Fatalf("non-readonly turn unexpectedly overrode approvalPolicy: %v", turns[0])
		}
	})

	t.Run("plan revision keeps networked readonly sandbox", func(t *testing.T) {
		n, hub, f, c, id := codexRemoteAskFixture(t)
		n.state.put(id, sessionState{AppMode: proto.ModePlan, PlanThen: proto.ModeDefault})
		no := false
		answers := make(chan proto.Resolution, 1)
		t.Cleanup(func() { close(answers) })
		hub.mu.Lock()
		hub.answer = func(proto.Interaction) proto.Resolution { return <-answers }
		hub.mu.Unlock()
		f.mu.Lock()
		f.response = func(method string, p map[string]any) (any, bool) {
			if method == "thread/read" && p["includeTurns"] == true {
				return codexRemotePlanRead("idle", "planning"), true
			}
			return nil, false
		}
		f.mu.Unlock()
		codexRemotePendingPlan(t, c, hub)
		answers <- proto.Resolution{Approve: &no, Feedback: "Dig deeper before proposing edits."}
		waitFor(t, "plan revision turn", func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			return f.count("turn/start") == 1 && !c.threads[remoteRaw].startingPersonaTurn
		})
		turn := f.sent("turn/start")[0]
		sb, ok := turn["sandboxPolicy"].(map[string]any)
		if turn["approvalPolicy"] != "never" || !ok || sb["type"] != "readOnly" || sb["networkAccess"] != true {
			t.Fatalf("plan revision turn lost networked readonly sandbox: %v", turn)
		}
	})
}

func TestNodeAnnouncesCodexReadOnlyNetworkCapability(t *testing.T) {
	caps := (&Node{}).capabilities()
	if !slices.Contains(caps, nodeproto.CodexReadOnlyNetwork) {
		t.Fatalf("node capabilities lack %q: %v", nodeproto.CodexReadOnlyNetwork, caps)
	}
	if proto.FeatureCodexReadOnlyNetwork != nodeproto.CodexReadOnlyNetwork {
		t.Fatalf("proto feature %q != node capability %q", proto.FeatureCodexReadOnlyNetwork, nodeproto.CodexReadOnlyNetwork)
	}
	if !slices.Contains(proto.Features, proto.FeatureCodexReadOnlyNetwork) {
		t.Fatalf("proto.Features lacks %q", proto.FeatureCodexReadOnlyNetwork)
	}
	raw, err := json.Marshal(proto.NodeInfo{
		Protocol:     nodeproto.Version,
		ProtocolMin:  nodeproto.MinManagerVersion,
		Capabilities: caps,
	})
	if err != nil {
		t.Fatal(err)
	}
	var decoded proto.NodeInfo
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(decoded.Capabilities, nodeproto.CodexReadOnlyNetwork) {
		t.Fatalf("round-tripped NodeInfo lost %q: %+v", nodeproto.CodexReadOnlyNetwork, decoded.Capabilities)
	}
}
