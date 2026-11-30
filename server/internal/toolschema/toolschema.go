// Package toolschema keeps MCP tool input schemas within what every model API Persona's agents use accepts. Gemini
// checks each function declaration more strictly than Claude or Codex: one tool with an empty string in an enum
// ("enum": ["", "recent", "role"]) or a required field missing from that node's properties (such as a oneOf/anyOf
// branch referencing sibling properties) makes every request of the session fail with HTTP 400 / INVALID_ARGUMENT, so
// a Gemini session with Persona's MCP tools cannot call its model at all. Problems names what a schema must not
// contain (the tool tests assert none); Portable removes it from a schema on its way out (internal/mcpserver), so a
// tool an extension or older hub declares this way still cannot take a Gemini session down.
package toolschema

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
)

// Problems lists the places in schema a Gemini function declaration rejects:
//   - an empty enum, or an enum containing an empty string;
//   - a required field not defined in that schema node's own properties.
//
// A schema that is not JSON is one problem. (A boolean enum such as task_review's ready: [true] is left alone.)
func Problems(schema json.RawMessage) []string {
	if len(schema) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(schema, &v); err != nil {
		return []string{"not JSON: " + err.Error()}
	}
	var out []string
	walkSchema(v, "", &out)
	return out
}

// Portable returns schema without what Problems names: empty strings leave an enum (and an enum left empty is dropped),
// combinators (oneOf / anyOf / allOf) on a node with properties whose branches reference undefined properties in
// required are dropped along with any such not subschema, and undefined keys are pruned from remaining required lists.
// A schema with nothing to change, or that is not JSON, comes back byte-for-byte as it was.
func Portable(schema json.RawMessage) json.RawMessage {
	if len(Problems(schema)) == 0 {
		return schema
	}
	var v any
	if json.Unmarshal(schema, &v) != nil {
		return schema
	}
	fixSchema(v)
	b, err := json.Marshal(v)
	if err != nil {
		return schema
	}
	return b
}

func walkSchema(v any, path string, out *[]string) {
	switch n := v.(type) {
	case map[string]any:
		props, _ := n["properties"].(map[string]any)
		for _, k := range sortedKeys(n) {
			switch k {
			case "enum":
				if list, ok := n[k].([]any); ok {
					if len(list) == 0 {
						*out = append(*out, path+".enum is empty")
					}
					for i, e := range list {
						if s, ok := e.(string); ok && s == "" {
							*out = append(*out, fmt.Sprintf("%s.enum[%d] is an empty string", path, i))
						}
					}
					continue
				}
			case "required":
				if list, ok := n[k].([]any); ok {
					for i, e := range list {
						if name, ok := e.(string); ok {
							if _, defined := props[name]; !defined {
								*out = append(*out, fmt.Sprintf("%s.required[%d] %q is not defined in properties", path, i, name))
							}
						}
					}
					continue
				}
			case "properties", "$defs", "definitions", "patternProperties":
				if m, ok := n[k].(map[string]any); ok {
					for _, pk := range sortedKeys(m) {
						walkSchema(m[pk], path+"."+k+"."+pk, out)
					}
					continue
				}
			}
			walkSchema(n[k], path+"."+k, out)
		}
	case []any:
		for i, e := range n {
			walkSchema(e, fmt.Sprintf("%s[%d]", path, i), out)
		}
	}
}

func hasUndefinedRequired(v any) bool {
	switch n := v.(type) {
	case map[string]any:
		props, _ := n["properties"].(map[string]any)
		if list, ok := n["required"].([]any); ok {
			for _, e := range list {
				if name, ok := e.(string); ok {
					if _, defined := props[name]; !defined {
						return true
					}
				}
			}
		}
		for k, child := range n {
			switch k {
			case "enum", "required":
				continue
			case "properties", "$defs", "definitions", "patternProperties":
				if m, ok := child.(map[string]any); ok {
					for _, prop := range m {
						if hasUndefinedRequired(prop) {
							return true
						}
					}
					continue
				}
			}
			if hasUndefinedRequired(child) {
				return true
			}
		}
	case []any:
		for _, e := range n {
			if hasUndefinedRequired(e) {
				return true
			}
		}
	}
	return false
}

func fixSchema(v any) {
	switch n := v.(type) {
	case map[string]any:
		props, _ := n["properties"].(map[string]any)
		if len(props) > 0 {
			for _, comb := range []string{"oneOf", "anyOf", "allOf"} {
				if list, ok := n[comb].([]any); ok && slices.ContainsFunc(list, hasUndefinedRequired) {
					delete(n, comb)
				}
			}
		}
		if notSub, ok := n["not"]; ok && hasUndefinedRequired(notSub) {
			delete(n, "not")
		}
		if list, ok := n["enum"].([]any); ok {
			kept := slices.DeleteFunc(slices.Clone(list), func(e any) bool { s, ok := e.(string); return ok && s == "" })
			if len(kept) == 0 {
				delete(n, "enum")
			} else {
				n["enum"] = kept
			}
		}
		if list, ok := n["required"].([]any); ok {
			kept := slices.DeleteFunc(slices.Clone(list), func(e any) bool {
				name, ok := e.(string)
				if !ok {
					return false
				}
				_, defined := props[name]
				return !defined
			})
			if len(kept) == 0 {
				delete(n, "required")
			} else {
				n["required"] = kept
			}
		}
		for k, child := range n {
			switch k {
			case "enum", "required":
				continue
			case "properties", "$defs", "definitions", "patternProperties":
				if m, ok := child.(map[string]any); ok {
					for _, prop := range m {
						fixSchema(prop)
					}
					continue
				}
			}
			fixSchema(child)
		}
	case []any:
		for _, e := range n {
			fixSchema(e)
		}
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
