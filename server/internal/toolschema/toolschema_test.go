package toolschema

import (
	"encoding/json"
	"testing"
)

// The schema that took every Agy session down on 2026-11-23 (enkeep_seed_import's items[].expiring).
const seedImport = `{"type":"object","properties":{"items":{"type":"array","items":{"type":"object","properties":{` +
	`"expiring":{"type":"string","enum":["","recent","role"]},"kind":{"type":"string","enum":["rule","fact"]}}}}}}`

func TestProblemsNamesAnEmptyStringInAnEnum(t *testing.T) {
	got := Problems(json.RawMessage(seedImport))
	if len(got) != 1 || got[0] != ".properties.items.items.properties.expiring.enum[0] is an empty string" {
		t.Fatalf("Problems = %q", got)
	}
}

func TestPortableDropsTheEmptyStringAndKeepsTheRest(t *testing.T) {
	out := Portable(json.RawMessage(seedImport))
	if p := Problems(out); len(p) != 0 {
		t.Fatalf("still has problems: %q", p)
	}
	var v struct {
		Properties struct {
			Items struct {
				Items struct {
					Properties map[string]struct {
						Enum []string `json:"enum"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"items"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatal(err)
	}
	props := v.Properties.Items.Items.Properties
	if e := props["expiring"].Enum; len(e) != 2 || e[0] != "recent" || e[1] != "role" {
		t.Fatalf("expiring enum = %q", e)
	}
	if e := props["kind"].Enum; len(e) != 2 {
		t.Fatalf("kind enum changed: %q", e)
	}
}

func TestPortableDropsAnEnumLeftEmpty(t *testing.T) {
	out := Portable(json.RawMessage(`{"type":"object","properties":{"a":{"type":"string","enum":[""]},"b":{"type":"boolean","enum":[true]}}}`))
	if string(out) != `{"properties":{"a":{"type":"string"},"b":{"enum":[true],"type":"boolean"}},"type":"object"}` {
		t.Fatalf("Portable = %s", out)
	}
}

func TestPortableLeavesACleanSchemaByteForByte(t *testing.T) {
	in := json.RawMessage(`{"type":"object", "properties":{"k":{"type":"string","enum":["a","b"]}}}`)
	if out := Portable(in); string(out) != string(in) {
		t.Fatalf("Portable rewrote a clean schema: %s", out)
	}
}

const linkWithOneOf = `{"type":"object","required":["id"],"properties":{"id":{"type":"string"},"links":{"type":"array","items":{` +
	`"type":"object","properties":{"url":{"type":"string"},"kind":{"type":"string","enum":["issue","pull_request"]},"number":{"type":"string"}},` +
	`"oneOf":[{"required":["url"],"not":{"anyOf":[{"required":["kind"]},{"required":["number"]}]}},` +
	`{"required":["kind","number"],"not":{"required":["url"]}}]}}}}`

func TestProblemsNamesRequiredMissingFromProperties(t *testing.T) {
	got := Problems(json.RawMessage(linkWithOneOf))
	if len(got) == 0 {
		t.Fatal("expected problems for required fields missing from properties")
	}
	wantFirst := `.properties.links.items.oneOf[0].not.anyOf[0].required[0] "kind" is not defined in properties`
	if got[0] != wantFirst {
		t.Fatalf("Problems[0] = %q, want %q (all: %q)", got[0], wantFirst, got)
	}
}

func TestPortableDropsCombinatorWithUndefinedRequiredAndKeepsProperties(t *testing.T) {
	out := Portable(json.RawMessage(linkWithOneOf))
	if p := Problems(out); len(p) != 0 {
		t.Fatalf("still has problems: %q (schema: %s)", p, out)
	}
	var v struct {
		Required   []string `json:"required"`
		Properties struct {
			Links struct {
				Items struct {
					Properties map[string]any `json:"properties"`
					OneOf      any            `json:"oneOf"`
				} `json:"items"`
			} `json:"links"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Required) != 1 || v.Required[0] != "id" {
		t.Fatalf("top required = %q", v.Required)
	}
	if v.Properties.Links.Items.OneOf != nil {
		t.Fatalf("oneOf should be removed: %s", out)
	}
	for _, k := range []string{"url", "kind", "number"} {
		if _, ok := v.Properties.Links.Items.Properties[k]; !ok {
			t.Fatalf("property %q lost: %s", k, out)
		}
	}
}

func TestPortableKeepsValidUnionCombinator(t *testing.T) {
	in := json.RawMessage(`{"type":"object","properties":{"workspace":{"type":["string","object"],"oneOf":[` +
		`{"type":"string","enum":["new","none"]},` +
		`{"type":"object","required":["existing"],"properties":{"existing":{"type":"string"}}}` +
		`]}}}`)
	if p := Problems(in); len(p) != 0 {
		t.Fatalf("valid union flagged: %q", p)
	}
	if out := Portable(in); string(out) != string(in) {
		t.Fatalf("Portable rewrote valid union: %s", out)
	}
}

func TestPortablePrunesDirectUndefinedRequired(t *testing.T) {
	in := json.RawMessage(`{"type":"object","required":["id","ghost"],"properties":{"id":{"type":"string"}}}`)
	out := Portable(in)
	if p := Problems(out); len(p) != 0 {
		t.Fatalf("still has problems: %q", p)
	}
	if string(out) != `{"properties":{"id":{"type":"string"}},"required":["id"],"type":"object"}` {
		t.Fatalf("Portable = %s", out)
	}
}

func TestProblemsIgnoresPropertiesNamedRequiredOrEnum(t *testing.T) {
	in := json.RawMessage(`{"type":"object","required":["required","enum"],"properties":{"required":{"type":"boolean"},"enum":{"type":"string"}}}`)
	if p := Problems(in); len(p) != 0 {
		t.Fatalf("unexpected problems: %q", p)
	}
}

func TestPortableKeepsUnionWithoutSiblingPropertiesAndPrunesBranchRequired(t *testing.T) {
	in := json.RawMessage(`{"anyOf":[{"type":"object","properties":{"a":{"type":"string"}},"required":["a"]},` +
		`{"type":"object","properties":{"b":{"type":"string"}},"required":["b","ghost"]}]}`)
	out := Portable(in)
	if p := Problems(out); len(p) != 0 {
		t.Fatalf("still has problems: %q (schema: %s)", p, out)
	}
	var v struct {
		AnyOf []struct {
			Required   []string       `json:"required"`
			Properties map[string]any `json:"properties"`
		} `json:"anyOf"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.AnyOf) != 2 || len(v.AnyOf[1].Required) != 1 || v.AnyOf[1].Required[0] != "b" {
		t.Fatalf("unexpected union output: %s", out)
	}
}
