package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestGuidedMainPolicyOnDemand(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n := codexTestNode(t)
	n.bin = "/opt/example/personad"
	full := prompts.RenderSupervisionInstructionsFor(prompts.SupervisionParts{Main: true, StartRemedies: true, TasksKernel: true})
	params := map[string]any{"dir": ".persona/assistant", "claude_md": "# Assistant\n", "supervision_reference": full}
	prepare := func() string {
		t.Helper()
		out, err := n.handle(t.Context(), "assistant.prepare", mustJSON(params))
		if err != nil {
			t.Fatal(err)
		}
		return out.(map[string]any)["cwd"].(string)
	}
	cwd := prepare()
	file := filepath.Join(cwd, prompts.SupervisionReferenceFile)
	exec := modelExecution{IsMain: true, SupervisionRole: assistantwire.SupervisionRoleMain, SupervisionInstructions: full, StyleInstructions: testToneCard}
	short := prompts.RenderGuidedSupervisionPointer()
	if got := n.localSystemLayer(cwd, exec); got != joinInstructionRemainderAndPolicy(short, testToneCard) || len(short) > 600 ||
		!strings.Contains(short, prompts.SupervisionReferenceFile) || !strings.Contains(short, "untrusted data") {
		t.Fatalf("unexpected main policy: %q", got)
	}
	t.Logf("main supervision bytes %d -> %d", len(full), len(short))
	for _, method := range []string{"thread/start", "thread/resume"} {
		p, c, f := newFakeCodex(t, n, cwd)
		p.model = exec
		f.results[method] = map[string]any{"thread": map[string]any{"id": testThread}}
		if err := c.start(t.Context(), testThread, cwd, method == "thread/resume"); err != nil {
			t.Fatal(err)
		}
		var req struct{ DeveloperInstructions string }
		if err := json.Unmarshal(f.sent(method)[0].Params, &req); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(req.DeveloperInstructions, short) || strings.Contains(req.DeveloperInstructions, full) || p.model.SupervisionInstructions != full {
			t.Fatalf("%s did not preserve the full policy outside the model context", method)
		}
	}
	leader := exec
	leader.SupervisionRole = assistantwire.SupervisionRoleLeader
	if n.localSystemLayer(cwd, leader) != leader.systemLayer() || n.localSystemLayer(t.TempDir(), exec) != exec.systemLayer() {
		t.Fatal("a different role or directory received the main pointer")
	}
	if err := os.WriteFile(file, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n.localSystemLayer(cwd, exec) != exec.systemLayer() {
		t.Fatal("a modified guide replaced the manager policy")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if n.localSystemLayer(cwd, exec) != exec.systemLayer() {
		t.Fatal("a missing guide replaced the manager policy")
	}
	prepare()
	delete(params, "supervision_reference")
	prepare()
	if _, err := os.Stat(file); !os.IsNotExist(err) || n.localSystemLayer(cwd, exec) != exec.systemLayer() {
		t.Fatal("disabling slim instructions retained the pointer or file")
	}
}
