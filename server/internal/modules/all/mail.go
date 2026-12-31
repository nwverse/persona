//go:build !persona_without_mail && !persona_core_only

package all

import "github.com/nwverse/persona/server/internal/modapi"

// mailMetadata preserves the module.mail feature flag, reload policy, and
// Settings integration target after retiring the bundled server/extensions/mail
// program (#51770). Live Mail runs through the standalone official
// extensions/mail package (modapi.ExtensionModules and mailhost).
type mailMetadata struct{}

func (mailMetadata) Info() modapi.Info {
	return modapi.Info{
		ID: "mail", API: modapi.API, Origin: modapi.OriginBuiltin, Feature: "module.mail",
		Title: "Mail", Categories: []string{"data"}, Tier: modapi.TierFeatured, HotReload: false,
		HostTarget: &modapi.HostTarget{Kind: modapi.HostTargetService, ID: "mail"},
	}
}

func (mailMetadata) Register(modapi.Host) error { return nil }

func init() { modules = append(modules, mailMetadata{}) }
