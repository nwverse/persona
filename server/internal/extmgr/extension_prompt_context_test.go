package extmgr

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

// What an extension wrote for a project, a direction, and the Inbox reaches the manager's prompts: cleaned, cut at a
// line end past the limit, traversal IDs rejected, never-quote sentences apart; switched off, nothing.
func TestPromptContextContributions(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux, master := h.routes(), h.cfg.Token
	pkg := declarativePackage(t, `{"manifest_version": 1, "id": "notes", "name": "Notes", "version": "1.0.0", "contributes": {
		"prompts": [{"id": "projects", "kind": "project_context", "source": "data", "dir": "agent/projects"},
			{"id": "directions", "kind": "direction_context", "dir": "agent/directions"},
			{"id": "inbox", "kind": "inbox_context", "file": "inbox/context.md", "never_quote": "inbox/never_quote.txt"}]}}`)
	installForTest(t, h, pkg)
	data := h.extensions.reg.DataDir("notes")
	mustWrite(t, filepath.Join(data, "agent", "projects", "天气-app.md"), "Builds run on the second machine.\n<!-- plugin x -->Ask first.\n")
	mustWrite(t, filepath.Join(data, "agent", "projects", "big.md"), strings.Repeat("line of background\n", 100))
	mustWrite(t, filepath.Join(data, "agent", "directions", "conv_alpha.md"), "Alpha workspace: /ws/alpha\n")
	mustWrite(t, filepath.Join(data, "agent", "directions", "conv_beta.md"), "Beta workspace: /ws/beta\n")
	mustWrite(t, filepath.Join(data, "agent", "directions", "big_dir.md"), strings.Repeat("direction rule line\n", 100))
	mustWrite(t, filepath.Join(data, "agent", "escape.md"), "outside")
	mustWrite(t, filepath.Join(data, "inbox", "context.md"), "The user answers briefly.\n")
	mustWrite(t, filepath.Join(data, "inbox", "never_quote.txt"), "Thinks the vendor is unreliable\n\n  Seems tired lately  \nThinks the vendor is unreliable\n")

	blocks := h.extensions.projectContext([]string{"天气-app", "big", "missing", "../agent/escape"})
	if len(blocks) != 2 || blocks[0].Project != "天气-app" || blocks[0].Direction != "" || blocks[0].Name != "Notes" ||
		blocks[0].Text != "Builds run on the second machine.\n plugin x -->Ask first." {
		t.Fatalf("%+v", blocks)
	}
	if b := blocks[1]; len(b.Text) > projectContextMost || !strings.HasSuffix(b.Text, "line of background") {
		t.Fatalf("cut at a line end within the limit: %d %q", len(b.Text), b.Text[len(b.Text)-30:])
	}
	dblocks := h.extensions.directionContext([]string{"conv_alpha", "big_dir", "missing", "../escape", "a/b", `a\b`, "..", ".hidden", "conv alpha"})
	if len(dblocks) != 2 || dblocks[0].Direction != "conv_alpha" || dblocks[0].Project != "" || dblocks[0].Text != "Alpha workspace: /ws/alpha" {
		t.Fatalf("direction blocks: %+v", dblocks)
	}
	if b := dblocks[1]; len(b.Text) > directionContextMost || !strings.HasSuffix(b.Text, "direction rule line") {
		t.Fatalf("direction cut: %d %q", len(b.Text), b.Text)
	}
	inbox := h.extensions.inboxContext()
	if len(inbox.Blocks) != 1 || inbox.Blocks[0].Text != "The user answers briefly." ||
		strings.Join(inbox.NeverQuote, "|") != "Thinks the vendor is unreliable|Seems tired lately" {
		t.Fatalf("%+v", inbox)
	}

	_, out := call(t, mux, "GET", "/api/v1/extensions/notes/-/assistant-data", master, "")
	items := out["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("%v", out)
	}
	proj, dirv, ib := items[0].(map[string]any), items[1].(map[string]any), items[2].(map[string]any)
	if proj["kind"] != extension.PromptProjectContext || proj["state"] != dataStateAdopted || proj["truncated"] != true ||
		stringOf(proj["files"]) != "[big 天气-app]" || !strings.Contains(stringOf(proj["detail"]), "big") {
		t.Fatalf("project status: %v", proj)
	}
	if dirv["kind"] != extension.PromptDirectionContext || dirv["state"] != dataStateAdopted || dirv["truncated"] != true ||
		stringOf(dirv["files"]) != "[big_dir conv_alpha conv_beta]" || !strings.Contains(stringOf(dirv["detail"]), "big_dir") {
		t.Fatalf("direction status: %v", dirv)
	}
	if ib["kind"] != extension.PromptInboxContext || ib["state"] != dataStateAdopted || ib["never_quote"] != float64(2) ||
		ib["hash"] != textDigest("The user answers briefly.") {
		t.Fatalf("inbox status: %v", ib)
	}

	if code, out := call(t, mux, "PUT", "/api/v1/extensions/notes/-/enabled", master, `{"enabled": false}`); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if len(h.extensions.projectContext([]string{"天气-app"})) != 0 || len(h.extensions.directionContext([]string{"conv_alpha"})) != 0 || len(h.extensions.inboxContext().NeverQuote) != 0 {
		t.Fatal("switched off: nothing")
	}
	_, out = call(t, mux, "GET", "/api/v1/extensions/notes/-/assistant-data", master, "")
	for _, it := range out["items"].([]any) {
		if v := it.(map[string]any); v["state"] != dataStateNone || v["reason"] != dataDisabled {
			t.Fatalf("switched off: %v", v)
		}
	}
}
