package codexdialog

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

type boundaryConn struct{ remembered []string }

func (*boundaryConn) Usable() (string, string, bool) { return "thr-1", "turn-1", true }
func (c *boundaryConn) RememberBoundaryApproval(_, _, _, command string, _ []string, _ proto.AssistantWriteBoundary, _ int64) {
	c.remembered = append(c.remembered, command)
}

// boundaryPolicy is a node's policy and its answers; it records what reached a check.
type boundaryPolicy struct {
	policy       proto.AssistantWriteBoundary
	known, gated bool
	main         bool
	decision     string
	commands     []string
	patches      int
}

func (g *boundaryPolicy) BoundarySnapshot(context.Context) (proto.AssistantWriteBoundary, int64, bool, bool) {
	return g.policy, 1, g.known, g.gated
}
func (*boundaryPolicy) ToolID(id, use string) string                  { return id + use }
func (*boundaryPolicy) Command(c string) string                       { return c }
func (g *boundaryPolicy) BoundaryMain(string) bool                    { return g.main }
func (*boundaryPolicy) WithOwner(ctx context.Context) context.Context { return ctx }
func (*boundaryPolicy) MainTitle(string, string) string               { return "title" }
func (g *boundaryPolicy) CheckCommand(_ context.Context, command string, _ proto.Interaction) (string, string, error) {
	g.commands = append(g.commands, command)
	return g.decision, "refused on the phone", nil
}
func (g *boundaryPolicy) CheckPaths(context.Context, proto.Interaction, []string) (proto.Resolution, bool, error) {
	g.patches++
	no := false
	return proto.Resolution{Allow: &no, Message: "outside the boundary"}, true, nil
}

func hookCall(t *testing.T, thread, tool string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{"Session": thread, "Cwd": "/work", "Tool": tool, "ToolUse": "call-1", "Turn": "turn-1",
		"Input": map[string]string{"command": "ex POST /videos --upload /tmp/a.mp4"}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A conversation that is not the main one has its gated Bash commands checked (#52458), and nothing else.
func TestCheckBoundaryGatesCommandsOutsideTheMainConversation(t *testing.T) {
	src := BoundarySource{Session: "s-1", Directory: "/work", Connection: &boundaryConn{}}
	for _, tc := range []struct {
		name, tool, decision string
		gated, want          bool
		checked              int
	}{
		{"denied command", "Bash", "deny", true, false, 1},
		{"confirmed command", "Bash", "allow", true, true, 1},
		{"no gates", "Bash", "deny", false, true, 0},
		{"patch", "apply_patch", "deny", true, true, 0},
		{"unknown tool", "other", "allow", true, false, 0},
	} {
		// A write boundary in force is the main conversation's alone.
		gate := &boundaryPolicy{policy: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}, known: true, gated: tc.gated, decision: tc.decision}
		got := CheckBoundary(t.Context(), src, hookCall(t, "thr-1", tc.tool), gate)
		if got.Allowed() != tc.want || len(gate.commands) != tc.checked || gate.patches != 0 {
			t.Errorf("%s: allowed=%v commands=%q patches=%d", tc.name, got.Allowed(), gate.commands, gate.patches)
		}
	}
}

// The main conversation keeps its write boundary, and its gates when the boundary is known to be off.
func TestCheckBoundaryHoldsTheMainConversation(t *testing.T) {
	enforce := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	for _, tc := range []struct {
		name, tool        string
		launched          proto.AssistantWriteBoundary
		gate              boundaryPolicy
		want              bool
		commands, patches int
	}{
		{"boundary checks a patch", "apply_patch", enforce, boundaryPolicy{policy: enforce, known: true, main: true}, false, 0, 1},
		{"boundary checks a command", "Bash", enforce, boundaryPolicy{policy: enforce, known: true, main: true, decision: "allow"}, true, 1, 0},
		{"unknown policy keeps the launched boundary", "apply_patch", enforce, boundaryPolicy{}, false, 0, 1},
		{"state does not vouch for it", "Bash", proto.AssistantWriteBoundary{}, boundaryPolicy{policy: enforce, known: true, decision: "allow"}, false, 0, 0},
		{"boundary off, gated command", "Bash", enforce, boundaryPolicy{known: true, gated: true, main: true, decision: "deny"}, false, 1, 0},
		{"boundary off, no gates", "Bash", enforce, boundaryPolicy{known: true, main: true, decision: "deny"}, true, 0, 0},
	} {
		src := BoundarySource{Session: "s-1", Directory: "/work", Main: true, Launched: tc.launched, Connection: &boundaryConn{}}
		got := CheckBoundary(t.Context(), src, hookCall(t, "thr-1", tc.tool), &tc.gate)
		if got.Allowed() != tc.want || len(tc.gate.commands) != tc.commands || tc.gate.patches != tc.patches {
			t.Errorf("%s: allowed=%v commands=%q patches=%d", tc.name, got.Allowed(), tc.gate.commands, tc.gate.patches)
		}
	}
}

// Visitors, guests, routers, Inbox conversations and another thread's calls never reach a check.
func TestCheckBoundaryRejectsCallsItDoesNotServe(t *testing.T) {
	for name, tc := range map[string]struct {
		src    BoundarySource
		thread string
	}{
		"restricted":   {BoundarySource{Session: "s-1", Restricted: true}, "thr-1"},
		"inbox":        {BoundarySource{Session: "s-1", Origin: "inbox"}, "thr-1"},
		"wrong thread": {BoundarySource{Session: "s-1"}, "thr-2"},
	} {
		tc.src.Connection = &boundaryConn{}
		gate := &boundaryPolicy{known: true, gated: true, decision: "allow"}
		got := CheckBoundary(t.Context(), tc.src, hookCall(t, tc.thread, "Bash"), gate)
		if got != nodeclient.NewCodexBoundaryReply(false, nodeclient.CodexBoundaryUnavailable) || len(gate.commands) != 0 {
			t.Errorf("%s: reply=%+v commands=%q", name, got, gate.commands)
		}
	}
}
