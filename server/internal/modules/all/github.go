//go:build !persona_without_github && !persona_core_only

package all

import "github.com/nwverse/persona/server/internal/modapi"

// githubMetadata preserves the module.github feature flag, live switch, and Settings
// integration target after retiring the bundled server/extensions/github program (#51770).
// Live GitHub runs through the standalone official extensions/github package.
type githubMetadata struct{}

func (githubMetadata) Info() modapi.Info {
	return modapi.Info{
		ID: "github", API: modapi.API, Origin: modapi.OriginBuiltin, Feature: "module.github",
		Title: "GitHub", Categories: []string{"data"}, Tier: modapi.TierFeatured, HotReload: true,
		HostTarget: &modapi.HostTarget{Kind: modapi.HostTargetConnector, ID: "github"},
	}
}

func (githubMetadata) Register(modapi.Host) error { return nil }

func init() { modules = append(modules, githubMetadata{}) }
