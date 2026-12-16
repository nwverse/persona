package dispatchcontrol

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Config binds policy aliases to operator-owned collaboration roles. A plugin
// cannot supply launchers, commands, settings keys or model parameters.
type Config = assistantwire.DispatchPolicyConfig

func Parse(raw json.RawMessage) (Config, error) {
	var c Config
	if !decode(raw, &c) || c.Mode != "off" && c.Mode != "shadow" && c.Mode != "live" {
		return Config{}, ErrRejected
	}
	if c.Mode != "off" && c.Provider != "dispatch-policy" {
		return Config{}, ErrRejected
	}
	if c.Mode == "live" && len(c.Projects) == 0 {
		return Config{}, ErrRejected
	}
	for _, project := range c.Projects {
		if project == "" {
			return Config{}, ErrRejected
		}
	}
	for k, v := range c.Roles {
		if !identifier.MatchString(k) || !identifier.MatchString(v) {
			return Config{}, ErrRejected
		}
	}
	for kind, routes := range c.Routes {
		if !identifier.MatchString(kind) || len(routes) == 0 || len(routes) > 8 {
			return Config{}, ErrRejected
		}
		seen := map[string]bool{}
		for _, r := range routes {
			if !identifier.MatchString(r) || seen[r] || c.Mode == "live" && c.Roles[r] == "" {
				return Config{}, ErrRejected
			}
			seen[r] = true
		}
	}
	return c, nil
}
