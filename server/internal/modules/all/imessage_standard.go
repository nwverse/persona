//go:build !persona_without_imessage && !persona_core_only

package all

import "github.com/nwverse/persona/server/internal/modapi"

// messagesMetadata preserves the module.imessage feature flag and Settings integration
// target after retiring the bundled server/extensions/imessage program (#51770).
// Live Messages runs through the standalone official extensions/imessage package
// (modapi.ExtensionModules).
type messagesMetadata struct{}

func (messagesMetadata) Info() modapi.Info {
	return modapi.Info{
		ID: "imessage", API: modapi.API, Origin: modapi.OriginBuiltin, Feature: "module.imessage",
		Title: "Messages (iMessage)", Categories: []string{"channels"}, Tier: modapi.TierFeatured,
		HostTarget: &modapi.HostTarget{Kind: modapi.HostTargetExtension, ID: "imessage"},
	}
}

func (messagesMetadata) Register(modapi.Host) error { return nil }

func init() { modules = append(modules, messagesMetadata{}) }
