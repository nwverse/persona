//go:build !persona_without_recording && !persona_core_only

package all

import (
	recordingext "github.com/nwverse/persona/server/extensions/recording"
	recordingkbport "github.com/nwverse/persona/server/extensions/recording/kbport"
	recordingsessionport "github.com/nwverse/persona/server/extensions/recording/sessionport"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Compile-time binding of the Core kbdocadapt forwarder to the recording
// extension's narrow store port. kbdocadapt lives in Core and must not import
// the extension port, so the composition root asserts the structural match
// (Wave B2-3a.5, Tracking #34719).
var _ recordingkbport.Store = (*kbdocadapt.Adapter)(nil)

// Compile-time binding of the recordingwire-side domain-neutral port to the
// extension kbport.Store.
var _ recordingkbport.Store = (recordingwire.KBDocStore)(nil)
var _ recordingwire.KBDocStore = (*kbdocadapt.Adapter)(nil)

// Compile-time binding of the resident meeting-session service's scalar adapter
// to the recording extension's domain-neutral session port (Wave B3, S2).
var _ recordingsessionport.Port = (*meetingsessionapp.PortAdapter)(nil)

// recordingMetadata preserves the module.recording feature flag, opt-in default,
// and catalog metadata after Wave C7 retired the legacy in-process module
// (server/internal/modules/recording). Native client capture shells across
// Web/Apple/Android/Harmony continue gating on module.recording seamlessly.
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

	// Standard extension registration for recording (Tracking #34719, #36339 Wave C6/C7).
	// The standalone official marketplace package lives under top-level extensions/recording/
	// and controlled built-in-to-market handoff (AutoHandoff: true) is active.
	builtinext.RegisterStandard(builtinext.StandardExtension{
		Module:           "recording",
		Subcommand:       "recording",
		Summary:          "Run the recording standard extension",
		Manifest:         recordingext.Manifest,
		Run:              recordingext.Run,
		EnabledByDefault: true,
		AutoHandoff:      true,
	})
}
