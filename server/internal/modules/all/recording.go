//go:build !persona_without_recording && !persona_core_only

package all

import (
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Compile-time bindings of the Core kbdocadapt forwarder and resident
// meeting-session scalar adapter to the recordingwire contract ports mirrored
// one-for-one by the standalone extensions/recording package (kbport.Store and
// sessionport.Port).
var (
	_ recordingwire.KBDocStore  = (*kbdocadapt.Adapter)(nil)
	_ recordingwire.SessionPort = (*meetingsessionapp.PortAdapter)(nil)
)

// recordingMetadata preserves the module.recording feature flag, opt-in default,
// and catalog metadata after retiring the bundled server/extensions/recording
// program (#51770). Live recording runs through the standalone official
// extensions/recording package (modapi.ExtensionModules and recordinghost).
type recordingMetadata struct{}

func (recordingMetadata) Info() modapi.Info {
	return modapi.Info{
		ID:         "recording",
		API:        modapi.API,
		Origin:     modapi.OriginBuiltin,
		Default:    modapi.DefaultOff,
		Title:      "Meeting recording",
		Categories: []string{"apps", "voice_media"},
		Tier:       modapi.TierFeatured,
		HotReload:  false,
		Feature:    "module.recording",
		HostTarget: &modapi.HostTarget{Kind: modapi.HostTargetExtension, ID: "recording"},
	}
}

func (recordingMetadata) Register(modapi.Host) error { return nil }

func init() {
	modules = append(modules, recordingMetadata{})
}
