package extmgr

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

// A side panel opened from a conversation is listed with the kinds it may read, and is told the conversation beside it
// only for those: here Agent sessions (agents.read), not Persona conversations. A panel that did not ask is told nothing.
func TestExtensionConversationPanel(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	master := h.cfg.Token
	dir := uiPackage(t)
	file := filepath.Join(dir, extension.ManifestFile)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.NewReplacer(
		`{"id": "card", "title": "用量", "placement": "overview_card", "opens": "nav"}`,
		`{"id": "card", "title": "Files", "placement": "side_panel", "icon": "doc", "conversation": true}, {"id": "plain", "title": "Plain", "placement": "side_panel"}`,
		`"agents.attention"`, `"agents.read"`,
	).Replace(string(raw))
	if err := os.WriteFile(file, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	_, preview := call(t, mux, "POST", "/api/v1/extensions/-/preview", master, `{"source":"dir:`+dir+`"}`)
	code, installed := call(t, mux, "POST", "/api/v1/extensions/-/install", master,
		fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, preview["preview_id"], preview["permissions_digest"]))
	if code != 200 {
		t.Fatalf("install: %d %v (preview %v)", code, installed, preview)
	}
	waitLong(t, "conversation panel extension ready", func() bool {
		hp := h.extensions.get("example-ui")
		return hp != nil && hp.proc != nil && hp.proc.Ready()
	})
	_, listed := call(t, mux, "GET", "/api/v1/extensions/-/ui?placement=side_panel&platform=web", master, "")
	offered := map[string]string{}
	places, _ := listed["ui"].([]any)
	for _, p := range places {
		place := p.(map[string]any)
		offered[place["id"].(string)] = fmt.Sprint(place["conversations"], place["icon"])
	}
	if offered["card"] != "[agent]doc" || offered["plain"] != "<nil> <nil>" {
		t.Fatalf("offered in conversations: %v", offered)
	}
	const agent = `{"kind":"agent","id":"s1","machine_id":"m1"}`
	for name, c := range map[string]struct{ ui, beside, told string }{
		"an Agent session":           {"card", agent, `{"kind":"agent","id":"s1","machine_id":"m1"}`},
		"a Persona conversation":     {"card", `{"kind":"assistant","id":"c1"}`, "null"},
		"no computer":                {"card", `{"kind":"agent","id":"s1"}`, "null"},
		"an unknown kind":            {"card", `{"kind":"other","id":"s1"}`, "null"},
		"no conversation":            {"card", "null", "null"},
		"a panel that did not ask":   {"plain", agent, "null"},
		"a page that is not a panel": {"list", agent, "null"},
	} {
		body := `{"action":"beside","context":{"platform":"web","ui_version":18,"conversation":` + c.beside + `}}`
		if code, acted := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/"+c.ui, master, body); code != 200 || acted["toast"] != c.told {
			t.Errorf("%s: %d %v, want %s", name, code, acted, c.told)
		}
	}
}
