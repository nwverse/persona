package extension

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/toolschema"
)

// Assistant tools declared in the manifest's mcp_tools point (docs/extensions/extensions.md "Assistant tools
// (`mcp_tools`, #13401)"): a package declares, in persona-extension.json, the tools its program serves to the
// assistant — name, description, JSON Schema input, access (read or write) and whether coding Agents get them. This
// slice only reads and checks the declaration (strict decoding, the name prefix, the limits and the schema rules the
// stricter model APIs need) and generates the wire types for every language. Nothing is shown at install, offered to
// a conversation or called yet: consent comes in the following #13401 slices and serving later. It ports the
// mcp_tools half of draft #16326 onto current main.

// MCPToolItem is a contribution to mcp_tools: one tool, its id the tool's name.
type MCPToolItem = wire.MCPToolItem

const (
	// mcpToolSchemaMost is the largest input_schema (bytes as written).
	mcpToolSchemaMost = 16 << 10
	// MCPToolsMost is the largest number of tools one manifest may declare, the same as manifest.schema.json's maxItems.
	MCPToolsMost = 16
)

var mcpToolID = lazyre.New(`^[a-z][a-z0-9_]{0,63}$`)

func init() {
	Points["mcp_tools"] = Point{Name: "mcp_tools", Namespace: "mcp_tools", Version: 1, NeedsRPC: true, Item: func(raw json.RawMessage) (string, error) {
		var t MCPToolItem
		if err := strict(raw, &t); err != nil {
			return "", err
		}
		return string(t.ID), checkMCPTool(t)
	}}
	catalogItemTypes["mcp_tools"] = reflect.TypeFor[MCPToolItem]()
}

// checkMCPTool holds one tool to what every runtime's model API takes (the Point's Item). What depends on the rest of
// the manifest (its name's prefix and the hub's reserved names) is checkMCPTools.
func checkMCPTool(t MCPToolItem) error {
	id := string(t.ID)
	if !mcpToolID.MatchString(id) {
		return fmt.Errorf("mcp_tools id %q: a-z0-9_, a letter first, at most 64", id)
	}
	if n := utf8.RuneCountInString(t.Description); strings.TrimSpace(t.Description) == "" || n > StringMost {
		return fmt.Errorf("mcp_tools %s: a description of 1 to %d characters", id, StringMost)
	}
	if !slices.Contains(wire.MCPToolAccesses, t.Access) {
		return fmt.Errorf("mcp_tools %s: access is read or write", id)
	}
	schemaRaw := json.RawMessage(t.InputSchema)
	if len(schemaRaw) > mcpToolSchemaMost {
		return fmt.Errorf("mcp_tools %s: input_schema larger than %d KB", id, mcpToolSchemaMost>>10)
	}
	var root struct {
		Type json.RawMessage `json:"type"`
	}
	if err := json.Unmarshal(schemaRaw, &root); err != nil || !bytes.Equal(bytes.TrimSpace(root.Type), []byte(`"object"`)) {
		return fmt.Errorf("mcp_tools %s: input_schema is a JSON Schema object with type object", id)
	}
	// Refused here rather than mended on the way out (toolschema.Portable): a Gemini session would otherwise get a
	// schema other than the one the extension declared.
	if problems := toolschema.Problems(schemaRaw); len(problems) > 0 {
		return fmt.Errorf("mcp_tools %s: input_schema: %s (Gemini refuses it)", id, strings.Join(problems, "; "))
	}
	return nil
}

// MCPTools are the manifest's contributions to mcp_tools.
func (m *Manifest) MCPTools() []MCPToolItem {
	if m == nil {
		return nil
	}
	var out []MCPToolItem
	_ = json.Unmarshal(m.Contributes["mcp_tools"], &out)
	return out
}

// MCPToolPrefix is what each of an extension id's tools' names starts with: the id without '-' and then '_'
// (example-notes -> examplenotes_). The hub's own tools never start with an installed extension's prefix.
func MCPToolPrefix(id string) string { return strings.ReplaceAll(id, "-", "") + "_" }

// checkMCPTools are the mcp_tools rules that read the rest of the manifest (Validate): every name starts with the
// extension's prefix and has something after it, there are at most MCPToolsMost tools, and no name is one the hub
// answers to under its current or an older name (including a fully qualified MCP name that resolves to one).
func (m *Manifest) checkMCPTools() []error {
	var errs []error
	tools := m.MCPTools()
	if len(tools) > MCPToolsMost {
		errs = append(errs, fmt.Errorf("contributes.mcp_tools: at most %d tools", MCPToolsMost))
	}
	prefix := MCPToolPrefix(m.ID)
	for _, t := range tools {
		name := string(t.ID)
		rest, ok := strings.CutPrefix(name, prefix)
		switch {
		case !ok || rest == "":
			errs = append(errs, fmt.Errorf("contributes.mcp_tools: %s: the tool's name must start with the extension prefix %s and have at least one more character", name, prefix))
		case compat.MCPToolIdentity(name) != name || compat.Tool(name) != name || compat.LegacyTool(name) != name:
			errs = append(errs, fmt.Errorf("contributes.mcp_tools: %s is the name of one of the hub's tools or an older name", name))
		}
	}
	return errs
}

// mcpToolText is a tool's text in one language (Translation.MCPTools).
type mcpToolText struct {
	Description string `json:"description,omitempty"`
}

// MCPToolDescription is the description of tool name (own) in l, following the translation chain.
func (ts Translations) MCPToolDescription(l i18n.Lang, name, own string) string {
	var texts []string
	for _, t := range ts.chain(l) {
		if tt := t.MCPTools[name]; tt != nil {
			texts = append(texts, tt.Description)
		}
	}
	return firstText(own, texts...)
}
