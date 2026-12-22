package modelswitch

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/modelhttp"
)

// BuildClaudeSourceSettings merges Persona's generated Claude settings with the
// effective launcher environment layers, injecting X-Persona-* attribution
// headers into ANTHROPIC_CUSTOM_HEADERS only when ANTHROPIC_BASE_URL is allowed
// by modelhttp.SourceAllowed. It returns applied == false when the destination
// is not allowlisted.
func BuildClaudeSourceSettings(
	own, mine map[string]any,
	guest bool,
	merge func(theirs, mine map[string]any) map[string]any,
	layers []map[string]string,
	shell map[string]string,
	adminCount int,
	source modelhttp.Source,
) (raw []byte, applied bool, err error) {
	var merged map[string]any
	env := map[string]any{}
	if guest {
		merged = make(map[string]any, len(mine)+1)
		for k, v := range mine {
			merged[k] = v
		}
		if vars, ok := mine["env"].(map[string]any); ok {
			for key, value := range vars {
				env[key] = value
			}
		}
	} else {
		merged = merge(own, mine)
		for _, settings := range []map[string]any{own, mine} {
			if vars, ok := settings["env"].(map[string]any); ok {
				for key, value := range vars {
					env[key] = value
				}
			}
		}
	}
	ours := map[string]string{}
	for key, value := range env {
		if text, ok := value.(string); ok {
			ours[key] = text
		}
	}
	ordered := make([]map[string]string, 0, len(layers)+1)
	ordered = append(ordered, layers[:adminCount]...)
	ordered = append(ordered, ours)
	ordered = append(ordered, layers[adminCount:]...)
	get := func(key string) string {
		for _, layer := range ordered {
			if value, ok := layer[key]; ok {
				return value
			}
		}
		return shell[key]
	}
	base, headers := get("ANTHROPIC_BASE_URL"), get("ANTHROPIC_CUSTOM_HEADERS")
	if !modelhttp.SourceAllowed(base) {
		return nil, false, nil
	}
	env["ANTHROPIC_CUSTOM_HEADERS"] = source.MergeClaudeForURL(headers, base)
	env["ANTHROPIC_BASE_URL"] = base
	merged["env"] = env
	raw, err = json.Marshal(merged)
	if err != nil {
		return nil, false, errors.New("cannot encode generated model-source settings")
	}
	return raw, true, nil
}
