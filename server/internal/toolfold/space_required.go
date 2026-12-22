package toolfold

import "slices"

// spaceRequiredTools are the Persona tools every Space conversation starts with, on every runtime.
var spaceRequiredTools = [...]string{"kb_search", "kb_get", "decisions_query"}

// MissingSpaceTools returns the required Space tools absent from names, which may carry prefix.
func MissingSpaceTools(names []string, prefix string) []string {
	has := func(name string) bool {
		return slices.Contains(names, name) || slices.Contains(names, prefix+name)
	}
	// A leader or main catalog folds decisions_query behind the discovery pair.
	folded := has("persona_tools_search") && has("persona_tool_call")
	var missing []string
	for _, name := range spaceRequiredTools {
		if !has(name) && !(folded && name == "decisions_query") {
			missing = append(missing, name)
		}
	}
	return missing
}
