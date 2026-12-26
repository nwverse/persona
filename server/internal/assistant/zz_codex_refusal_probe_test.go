package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// What a read-only session's Codex is told when it asks to run Persona's own tool from a shell, by how it names the program.
func TestProbeReadonlyCodexPersonaToolByShell(t *testing.T) {
	f, d := newFakeHub().withMachine(), newFleetDevs()
	d.add("box", "Box")
	d.setSessions("box", []proto.Session{{MachineID: "box", SessionID: "reader", Agent: "codex", PermissionMode: proto.ModePlan, Cwd: "/work/project"}})
	st := todoTestDB(t)
	s := withSettings(t, f, New(Options{Hub: f, Devices: d, Store: func() Store { return st }, Logf: testLogf(t)}))
	setSettings(t, s, func(v *Settings) { v.Main = "main" })
	if err := s.ensureTodosLoaded(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := st.PutCustody(t.Context(), db.CustodyRow{ChildMachine: "box", ChildSession: "reader", ParentKind: db.CustodyParentConversation, ParentSession: "main", Origin: "todo",
		ResolvedLaunch: json.RawMessage(`{"machine":"box","runtime":"codex","capability":"readonly","legacy_mode":"plan"}`)}); err != nil {
		t.Fatal(err)
	}
	for name, command := range map[string]string{
		"absolute path": `/opt/persona/bin/personad tool todo_decisions '{}'`,
		"bare name":     `personad tool todo_decisions '{}'`,
		"a write":       `touch made`,
	} {
		t.Run(name, func(t *testing.T) {
			input, _ := json.Marshal(map[string]string{"command": command})
			now := time.Now().UTC()
			ix := proto.Interaction{ID: "codex-probe-" + name[:1], MachineID: "box", SessionID: "reader", Agent: "codex", Kind: proto.IxPermission, ToolName: "Bash",
				Summary: command, ToolInput: input, Cwd: "/work/project", CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			out, handled, err := s.NodeRequest(ctx, "box", "interaction.create", mustJSON(map[string]any{"interaction": ix}))
			s.fleet.mu.Lock()
			held := s.fleet.interactions[ix.ID] != nil
			s.fleet.mu.Unlock()
			t.Logf("PROBE %s: handled=%v err=%v reply=%s held=%v", name, handled, err, mustJSON(out), held)
		})
	}
}
