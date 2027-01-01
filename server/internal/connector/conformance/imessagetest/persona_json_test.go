package imessagetest

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The read tools' JSON answers for subscriptions (connector.catalog.call), pinned in testdata/readjson
// (UPDATE_GOLDEN=1 writes them): codes masked as in the text, refused while Hand to Persona is off.
// server/internal/subscriptions dry-runs the same files item by item.
func TestReadToolsAnswerJSON(t *testing.T) {
	ctx := context.Background()
	c, n := personaRemote(t, map[string]string{
		"connector.chats": chatsPage(time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)),
		"connector.older": olderPage,
		"connector.search": `{"hits":[{"chat":{"id":"imessage-000000000001","name":"张三","members":[],"services":[],"last":"2026-10-30T08:00:00Z"},
		  "message":{"id":"21","at":"2026-10-30T07:59:00Z","kind":"message","sender":` + zhangJSON + `,"text":"示例：周五见"}}]}`,
	})
	for _, tc := range []struct{ file, tool, args string }{
		{"chats", "chats", `{}`},
		{"read", "read", `{"chat":"imessage-000000000001","limit":5}`},
		{"search", "search", `{"query":"周五"}`},
	} {
		out, err := c.CatalogCall(ctx, connectorwire.CatalogQuery{
			Source: ID, Tool: tc.tool, Args: json.RawMessage(tc.args),
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.file, err)
		}
		if strings.Contains(out, "123456") {
			t.Errorf("%s: a code was not masked: %s", tc.file, out)
		}
		golden(t, filepath.Join("testdata", "readjson", tc.file+".json"), json.RawMessage(out))
	}
	// The same arguments go to the Mac as for the text.
	if got := n.sent("connector.older"); len(got) != 1 || !strings.Contains(got[0], `"limit":5`) || !strings.Contains(got[0], `"keep":"contacts"`) {
		t.Errorf("older %v", got)
	}
	if _, err := c.CatalogCall(ctx, connectorwire.CatalogQuery{
		Source: ID, Tool: "read", Args: json.RawMessage(`{"chat":"+15550100"}`),
	}); err == nil {
		t.Errorf("a bad chat id was accepted")
	}
	if _, err := c.CatalogCall(ctx, connectorwire.CatalogQuery{
		Source: ID, Tool: "send", Args: json.RawMessage(`{}`),
	}); err == nil {
		t.Errorf("not a read tool was accepted")
	}

	n.setHanded(false)
	if _, err := c.CatalogCall(ctx, connectorwire.CatalogQuery{
		Source: ID, Tool: "chats", Args: json.RawMessage(`{}`),
	}); err == nil {
		t.Errorf("read while off succeeded")
	}
}

// golden compares got, indented, with the file at path; UPDATE_GOLDEN=1 writes it.
func golden(t *testing.T, path string, got json.RawMessage) {
	t.Helper()
	var b bytes.Buffer
	if err := json.Indent(&b, got, "", "  "); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	b.WriteString("\n")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil || b.String() != string(want) {
		t.Errorf("%s: got\n%s\nwant (%v)\n%s", path, b.String(), err, want)
	}
}

// The standalone program cannot import the host's MCP templates. Keep its embedded read tool
// descriptors aligned with the host prompts and reject drift in names, descriptions or schemas.
func TestPackagedToolDescriptors(t *testing.T) {
	tool := func(name string) wire.ConnectorTool {
		def := prompts.Tool("imessage_" + name)
		return wire.ConnectorTool{Name: def.Name, Description: def.Description, InputSchema: def.InputSchema}
	}
	wantRead := []wire.ConnectorTool{tool("chats"), tool("read"), tool("search")}
	data, err := json.MarshalIndent(wantRead, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(RepoRoot(t), "extensions", "imessage", "internal", "hubconn", "tools.json")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(bytes.TrimSpace(got), bytes.TrimSpace(data)) {
		t.Fatalf("%s differs from the MCP prompts (%v), regenerate with UPDATE_GOLDEN=1", path, err)
	}
}
