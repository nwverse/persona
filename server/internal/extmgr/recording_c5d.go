package extmgr

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/moduleslot"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

// prepareRecordingCandidateTrial applies the selected candidate writer to the built-in. A rowless standard built-in
// follows EnabledByDefault and normally needs no write; this also upgrades a rowless registration created before the
// default flipped. A persisted disabled row is an explicit owner choice and is never overwritten: the candidate stays
// off and the runtime fails closed. Enabling here still goes through the normal registry permission/problem checks.
func (h *Manager) prepareRecordingCandidateTrial(ctx context.Context, reg *extension.Registry) {
	runtime := h.recordingRuntime()
	if runtime == nil || !h.recordingCandidateSelected() || reg == nil {
		return
	}
	p := reg.SnapshotExact(recordingExtensionID)
	if p == nil {
		runtime.FailSelection(errors.New("recording candidate is not registered"))
		return
	}
	if p.Record.Enabled {
		return
	}
	if !p.Record.MemoryOnlyBuiltin() {
		runtime.FailSelection(errors.New("recording candidate was explicitly disabled; enable it before a candidate trial"))
		return
	}
	if err := reg.SetEnabled(ctx, recordingExtensionID, true, "recording-writer-trial"); err != nil {
		runtime.FailSelection(fmt.Errorf("enable recording candidate for this trial: %w", err))
		return
	}
	h.logf("recording: explicit candidate trial enabled the rowless built-in for this Manager")
}

func (h *Manager) recordingRuntime() *meetingbook.RecordingRuntime {
	if h == nil {
		return nil
	}
	return h.opts.RecordingRuntime
}

// recordingSlot is what a package needs to supply recording.
var recordingSlot = moduleslot.Contract{ID: recordingExtensionID, Prefix: "recordings", Routes: assistantwire.MigratableRecordingRoutes,
	Hub: []string{extension.ScopeKBRead, extension.ScopeModels}}

// tellRecordingPackaged tells the shared runtime whether the slot holds the complete official package, switched on with
// what the module needs of it. marketSpec answers from the saved markets, so a start without a network knows it too.
func (h *Manager) tellRecordingPackaged(reg *extension.Registry) {
	p := reg.SnapshotExact(recordingExtensionID)
	h.recordingRuntime().SetPackaged(p != nil && recordingSlot.Complete(p.Full) && slices.ContainsFunc(modapi.ExtensionModules(), func(m modapi.ExtensionModule) bool {
		return approvedModuleProvider(m, p.Record, h.marketSpec) && h.moduleProviderOn(m, p)
	}))
}

// heldInstallRefusal is the registry's HeldInstall: only recording's package may go in while its module is off.
func (h *Manager) heldInstallRefusal(ctx context.Context, m *extension.Manifest, official bool) error {
	var saved db.ModuleSwitch
	if h.store == nil || h.opts.EnableModule == nil {
		return extension.ErrIdentity
	}
	if _, err := h.store.Setting(ctx, db.ModulesSettingKey, &saved); err != nil {
		return err
	}
	return moduleslot.InstallRefusal(moduleslot.InstallFacts{Compiled: h.recordingRuntime().Compiled(),
		SwitchedOff: slices.Contains(saved.Disabled, m.ID), Official: official && recordingSlot.Complete(m)}, i18n.Err("extension-identity.recording_off"))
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

func (h *Manager) switchRecordingWriter(ctx context.Context, req ExtensionDrainRequest) ExtensionDrainReport {
	report := ExtensionDrainReport{AllSafe: false, Drained: false, Extensions: []ExtensionDrainItem{}}
	fail := func(err error) ExtensionDrainReport {
		report.Extensions = append(report.Extensions, ExtensionDrainItem{ID: wireids.ExtensionID(recordingExtensionID), Error: err.Error()})
		return report
	}
	if len(req.ExtensionIDs) != 1 || string(req.ExtensionIDs[0]) != recordingExtensionID {
		return fail(errors.New("recording writer trial requires --id recording"))
	}
	target := meetingbook.WriterMode(req.RecordingWriter)
	if target != meetingbook.WriterLegacy && target != meetingbook.WriterCandidate {
		return fail(fmt.Errorf("unknown recording writer %q", req.RecordingWriter))
	}
	if h.opts.RestartManager == nil {
		return fail(errors.New("supervised Manager restart is unavailable; writer selection was not changed"))
	}
	store, ok := h.opts.Store.(meetingbook.WriterSettingStore)
	if !ok {
		return fail(errors.New("revisioned Manager settings are unavailable"))
	}
	result, err := h.recordingRuntime().SwitchWriter(ctx, target, store)
	if err != nil {
		return fail(err)
	}
	report.AllSafe, report.Drained = true, true
	report.RecordingTrial = &extwire.RecordingWriterTrial{
		Mode: string(result.Mode), Previous: string(result.Previous), Directory: string(result.DirectoryID),
		Receipt: result.Receipt, RestartRequired: result.RestartRequired, SavedRevision: result.SavedRevision,
	}
	restart := h.opts.RestartManager
	time.AfterFunc(500*time.Millisecond, restart)
	return report
}
