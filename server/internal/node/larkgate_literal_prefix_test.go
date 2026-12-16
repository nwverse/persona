package node

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Literal command prefixes are expanded for classification only. A prefix may contain an interpreter and its flags,
// not only one executable path. Unknown expansions and every write shape keep their approval cards (#11307).
func TestLarkLiteralPrefixPermissionModes(t *testing.T) {
	const read = `REQUEST=/tmp/example/scripts/ex.sh; ls "$HOME"; $REQUEST GET /health`
	const write = `REQUEST=/tmp/example/scripts/ex.sh; ls "$HOME"; $REQUEST POST /messages/example/recall`
	for _, tc := range []struct {
		name, origin, mode, command, want string
		health                            bool
		cards                             int
	}{
		{name: "ordinary default keeps normal read flow", mode: proto.ModeDefault, command: read, want: ""},
		{name: "inbox default keeps normal read flow", origin: originInbox, mode: proto.ModeDefault, command: read, want: ""},
		{name: "health keeps normal read flow", mode: proto.ModeBypass, command: read, health: true, want: ""},
		{name: "ordinary default write confirms", mode: proto.ModeDefault, command: write, want: "deny", cards: 1},
		{name: "inbox write is refused", origin: originInbox, mode: proto.ModeBypass, command: write, want: "deny"},
		{name: "health write confirms", mode: proto.ModeBypass, command: write, health: true, want: "deny", cards: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			fh := withFakeHub(t, n)
			cwd := t.TempDir()
			n.larkCfg, n.larkCfgAt = olCfg(), time.Now().Add(time.Hour)
			n.larkCfg.Gates = []proto.CommandGate{exampleGate("")}
			n.procs[testThread] = &assistantProc{id: testThread, agent: "claude", origin: tc.origin, cwd: cwd, exited: make(chan struct{})}
			n.persistModes(testThread, tc.mode, "")
			if tc.health {
				n.gates().markSpace(testThread)
			}
			fh.answer = func(proto.Interaction) proto.Resolution { no := false; return proto.Resolution{Allow: &no} }
			decision, reason, err := n.larkCheck(context.Background(), testThread, cwd, tc.command,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil || decision != tc.want || len(fh.interactions()) != tc.cards {
				t.Fatalf("decision=%q reason=%q cards=%d err=%v; want %q/%d", decision, reason, len(fh.interactions()), err, tc.want, tc.cards)
			}
		})
	}
}

func TestLarkContactSearchIsARead(t *testing.T) {
	assertAssistantBypassClassification(t, `lark-cli contact +search-user --as user --query example`, 0)
	// Risk metadata remains authoritative when it says a same-named command writes.
	v := classifyLark(`lark-cli contact +search-user --as user --query example`, nil, "", func([]string) string { return "write" })
	if len(v.calls) != 1 || v.calls[0].Risk != "write" || !v.cliWrite {
		t.Fatalf("reported write risk was lost: %+v", v)
	}
}

func TestLarkLiteralConcatSubshellPermissionModes(t *testing.T) {
	const read = `D=/tmp/example/scripts; rm -f /tmp/unused; (cd /tmp && "$D/ex.sh" GET /health)`
	const write = `D=/tmp/example/scripts; rm -f /tmp/unused; (cd /tmp && "$D/ex.sh" POST /messages/example/recall)`
	for _, tc := range []struct {
		name, origin, mode, command, want string
		health                            bool
		cards                             int
	}{
		{name: "ordinary default keeps normal read flow", mode: proto.ModeDefault, command: read, want: ""},
		{name: "plan mode keeps normal read flow", mode: proto.ModePlan, command: read, want: ""},
		{name: "inbox default keeps normal read flow", origin: originInbox, mode: proto.ModeDefault, command: read, want: ""},
		{name: "health keeps normal read flow", mode: proto.ModeBypass, command: read, health: true, want: ""},
		{name: "ordinary default write confirms", mode: proto.ModeDefault, command: write, want: "deny", cards: 1},
		{name: "plan mode write confirms", mode: proto.ModePlan, command: write, want: "deny", cards: 1},
		{name: "inbox write is refused", origin: originInbox, mode: proto.ModeBypass, command: write, want: "deny"},
		{name: "health write confirms", mode: proto.ModeBypass, command: write, health: true, want: "deny", cards: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			fh := withFakeHub(t, n)
			cwd := t.TempDir()
			n.larkCfg, n.larkCfgAt = olCfg(), time.Now().Add(time.Hour)
			n.larkCfg.Gates = []proto.CommandGate{exampleGate("")}
			n.procs[testThread] = &assistantProc{id: testThread, agent: "claude", origin: tc.origin, cwd: cwd, exited: make(chan struct{})}
			n.persistModes(testThread, tc.mode, "")
			if tc.health {
				n.gates().markSpace(testThread)
			}
			fh.answer = func(proto.Interaction) proto.Resolution { no := false; return proto.Resolution{Allow: &no} }
			decision, reason, err := n.larkCheck(context.Background(), testThread, cwd, tc.command,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil || decision != tc.want || len(fh.interactions()) != tc.cards {
				t.Fatalf("decision=%q reason=%q cards=%d err=%v; want %q/%d", decision, reason, len(fh.interactions()), err, tc.want, tc.cards)
			}
		})
	}
}

// A literal stdout/stderr file redirect changes no shell variable, so a proven command prefix survives it (#21575).
// Dynamic, relative or special targets, descriptor variables, input and here-documents, and any binding the write
// may replace keep clearing bindings; writes later executed stay visible to larkTextRuns.
func TestLarkLiteralFileOutputPermissionModes(t *testing.T) {
	const read = "REQUEST=/tmp/example/scripts/ex.sh\n$REQUEST GET /health > /tmp/example/health.json; $REQUEST GET /health"
	const write = "REQUEST=/tmp/example/scripts/ex.sh\n$REQUEST GET /health > /tmp/example/health.json; $REQUEST POST /messages/example/recall"
	t.Run("bypass read", func(t *testing.T) { assertAssistantBypassClassification(t, read, 0, exampleGate("")) })
	t.Run("bypass write", func(t *testing.T) { assertAssistantBypassClassification(t, write, 1, exampleGate("")) })
	for _, tc := range []struct {
		name, origin, mode, command, want string
		health                            bool
		cards                             int
	}{
		// Every gated call is resolved and classified, so the ordinary read flow allows them.
		{name: "ordinary default allows classified reads", mode: proto.ModeDefault, command: read, want: "allow"},
		{name: "plan mode allows classified reads", mode: proto.ModePlan, command: read, want: "allow"},
		{name: "inbox default allows classified reads", origin: originInbox, mode: proto.ModeDefault, command: read, want: "allow"},
		{name: "health allows classified reads", mode: proto.ModeBypass, command: read, health: true, want: "allow"},
		{name: "ordinary default write confirms", mode: proto.ModeDefault, command: write, want: "deny", cards: 1},
		{name: "plan mode write confirms", mode: proto.ModePlan, command: write, want: "deny", cards: 1},
		{name: "inbox write is refused", origin: originInbox, mode: proto.ModeBypass, command: write, want: "deny"},
		{name: "health write confirms", mode: proto.ModeBypass, command: write, health: true, want: "deny", cards: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			fh := withFakeHub(t, n)
			cwd := t.TempDir()
			n.larkCfg, n.larkCfgAt = olCfg(), time.Now().Add(time.Hour)
			n.larkCfg.Gates = []proto.CommandGate{exampleGate("")}
			n.procs[testThread] = &assistantProc{id: testThread, agent: "claude", origin: tc.origin, cwd: cwd, exited: make(chan struct{})}
			n.persistModes(testThread, tc.mode, "")
			if tc.health {
				n.gates().markSpace(testThread)
			}
			fh.answer = func(proto.Interaction) proto.Resolution { no := false; return proto.Resolution{Allow: &no} }
			decision, reason, err := n.larkCheck(context.Background(), testThread, cwd, tc.command,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil || decision != tc.want || len(fh.interactions()) != tc.cards {
				t.Fatalf("decision=%q reason=%q cards=%d err=%v; want %q/%d", decision, reason, len(fh.interactions()), err, tc.want, tc.cards)
			}
		})
	}
}
