package testkit

import (
	"reflect"
	"strings"
)

// JSONSchemaNode holds the structure used in schema parity checks.
type JSONSchemaNode struct {
	Type       any                       `json:"type"`
	Const      any                       `json:"const"`
	Enum       []string                  `json:"enum"`
	Required   []string                  `json:"required"`
	Properties map[string]JSONSchemaNode `json:"properties"`
	Items      *JSONSchemaNode           `json:"items"`
	OneOf      []JSONSchemaNode          `json:"oneOf"`
}

// CollectJSONStructFields returns every JSON field name accepted when unmarshaling into t,
// flattening anonymous embedded structs with the same shallow-field precedence as encoding/json.
func CollectJSONStructFields(t reflect.Type) map[string]bool {
	out := map[string]bool{}
	var walk func(rt reflect.Type)
	walk = func(rt reflect.Type) {
		for rt.Kind() == reflect.Pointer {
			rt = rt.Elem()
		}
		if rt.Kind() != reflect.Struct {
			return
		}
		for i := range rt.NumField() {
			f := rt.Field(i)
			tag := f.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name, _, _ := strings.Cut(tag, ",")
			if f.Anonymous && name == "" {
				walk(f.Type)
				continue
			}
			if !f.IsExported() {
				continue
			}
			if name == "" {
				name = f.Name
			}
			out[name] = true
		}
	}
	walk(t)
	return out
}
