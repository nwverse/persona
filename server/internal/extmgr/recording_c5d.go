package extmgr

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/moduleslot"
)

// recordingSlot is what a package needs to supply recording.
var recordingSlot = moduleslot.Contract{ID: recordingExtensionID, Prefix: "recordings", Routes: assistantwire.MigratableRecordingRoutes,
	Hub: []string{extension.ScopeKBRead, extension.ScopeModels}}

// heldInstallRefusal is the registry's HeldInstall: only recording's package may go in while its module is off.
func (h *Manager) heldInstallRefusal(ctx context.Context, m *extension.Manifest, official bool) error {
	var saved db.ModuleSwitch
	if h.store == nil || h.opts.EnableModule == nil {
		return extension.ErrIdentity
	}
	if _, err := h.store.Setting(ctx, db.ModulesSettingKey, &saved); err != nil {
		return err
	}
	turnOn := h.withheld(m.ID)
	if turnOn == nil { // switched off since the manager started
		turnOn = extension.ErrIdentity
	}
	_, compiled := builtinext.LookupProgram(m.ID)
	return moduleslot.InstallRefusal(moduleslot.InstallFacts{Compiled: compiled,
		SwitchedOff: slices.Contains(saved.Disabled, m.ID), Official: official && recordingSlot.Complete(m)}, turnOn)
}

// openHeldModules turns on the modules whose packages the owner confirmed while they were off. It runs before the
// install commits: a module left on without a package is harmless, a package its module holds back is not.
func (h *Manager) openHeldModules(ctx context.Context, previewID string, refs []bundleRef) error {
	reg := h.extensions.reg
	for _, ref := range append([]bundleRef{{PreviewID: previewID}}, refs...) {
		pv := reg.PreviewOf(ref.PreviewID)
		if pv == nil || !reg.ModuleHeld(pv.Manifest.ID) {
			continue
		}
		// A held id has a preview only from the official market; the owner may have switched the module off since.
		if err := h.heldInstallRefusal(ctx, pv.Manifest, true); err != nil {
			return err
		}
		if err := h.opts.EnableModule(ctx, pv.Manifest.ID); err != nil {
			return err
		}
		reg.HoldModule(pv.Manifest.ID, false)
	}
	return nil
}
