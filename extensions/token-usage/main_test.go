package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/mcp"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/ui"
)

type manifestDoc struct {
	Contributes struct {
		UI []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"ui"`
		MCP []struct {
			ID       string   `json:"id"`
			Requires []string `json:"requires"`
			Allow    []string `json:"allow"`
		} `json:"mcp_servers"`
	} `json:"contributes"`
}

func TestConformance(t *testing.T) {
	// exttest gives Init a temporary data directory, so the loop pulls against a hub it cannot reach and stores
	// nothing; both contributions must still draw.
	exttest.Check(t, manifest, exttest.Serve(t, program()))
}

func TestManifest(t *testing.T) {
	if err := wire.ValidateJSON("Manifest", manifest); err != nil {
		t.Fatal(err)
	}
}

// The hub's settings page lists every UI contribution by its title: the page carries the extension's name, the
// overview card the name and 「 · 概况」, so the two never read as a duplicate.
func TestUITitlesDiffer(t *testing.T) {
	var d manifestDoc
	if err := json.Unmarshal(manifest, &d); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"token-usage": ui.PageTitle, "token-usage-card": ui.CardTitle}
	if ui.CardTitle != "Token 用量 · 概况" {
		t.Errorf("card title %q", ui.CardTitle)
	}
	seen := map[string]string{}
	for _, u := range d.Contributes.UI {
		if u.Title != want[u.ID] {
			t.Errorf("ui %s title %q, want %q", u.ID, u.Title, want[u.ID])
		}
		if other, ok := seen[u.Title]; ok {
			t.Errorf("%s and %s are both titled %q", other, u.ID, u.Title)
		}
		seen[u.Title] = u.ID
	}
	if len(seen) != len(want) {
		t.Errorf("ui contributions %v, want %v", seen, want)
	}
}

func TestReadOnlyToolsAreAllowed(t *testing.T) {
	var d manifestDoc
	if err := json.Unmarshal(manifest, &d); err != nil {
		t.Fatal(err)
	}
	var read []string
	for _, tool := range mcp.Tools() {
		if tool.Read {
			read = append(read, tool.Name)
		}
	}
	allow := slices.Clone(d.Contributes.MCP[0].Allow)
	slices.Sort(read)
	slices.Sort(allow)
	if !slices.Equal(read, allow) {
		t.Fatalf("read-only tools %v, manifest allow %v", read, allow)
	}
}

func TestUsageNamesEveryRequirement(t *testing.T) {
	var d manifestDoc
	if err := json.Unmarshal(manifest, &d); err != nil {
		t.Fatal(err)
	}
	for _, s := range d.Contributes.MCP {
		for _, word := range s.Requires {
			if !strings.Contains(usage, word) {
				t.Errorf("the help text does not contain %q", word)
			}
		}
	}
}

func TestDispatch(t *testing.T) {
	var out bytes.Buffer
	handled, err := dispatch([]string{"help"}, strings.NewReader(""), &out)
	if err != nil || !handled || !strings.Contains(out.String(), "mcp") {
		t.Fatalf("help: handled %v err %v out %q", handled, err, out.String())
	}
	handled, err = dispatch(nil, strings.NewReader(""), &out)
	if err != nil || handled {
		t.Fatalf("no command should belong to ext.Main, handled %v err %v", handled, err)
	}
}

// A rejected tool call must leave the session usable for a corrected request.
func TestBudgetScopeRetry(t *testing.T) {
	dir := t.TempDir()
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_set","arguments":{"span":"day","limit":1000}}}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"budget_set","arguments":{"span":"day","model_name":"alpha","limit":50}}}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"budget_set","arguments":{"span":"day","model":"alpha","limit":50}}}
`
	var out bytes.Buffer
	if err := runMCP([]string{"--data", dir}, strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(&out)
	for id := 1; id <= 3; id++ {
		var reply struct {
			ID     int
			Result *struct{ IsError bool }
		}
		if err := dec.Decode(&reply); err != nil || reply.ID != id || reply.Result == nil || reply.Result.IsError != (id == 2) {
			t.Fatalf("unexpected reply for call %d: %+v (%v)", id, reply, err)
		}
	}
	want := []budget.Budget{{Span: budget.Daily, Limit: 1000}, {Span: budget.Daily, Model: "alpha", Limit: 50}}
	if got, err := budget.Open(dir).List(); err != nil || !slices.Equal(got, want) {
		t.Fatalf("saved budgets %v, want %v (err %v)", got, want, err)
	}
}
