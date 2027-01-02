package extension

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
)

// RetiredBackfillFacts are the persisted facts the one-time backfill reads
// before writing the row a removed default-on built-in would have had. They are
// built by the store from one transaction and read only by the pure decision.
type RetiredBackfillFacts struct {
	evidence  bool
	switchOff bool
	moduleOff bool
	occupied  bool
	retained  bool
	stopShell bool
}

// NewRetiredBackfillFacts assembles the six facts the backfill decision needs.
func NewRetiredBackfillFacts(evidence, switchOff, moduleOff, occupied, retained, stopShell bool) RetiredBackfillFacts {
	return RetiredBackfillFacts{
		evidence: evidence, switchOff: switchOff, moduleOff: moduleOff,
		occupied: occupied, retained: retained, stopShell: stopShell,
	}
}

// RetiredBackfillShouldWrite is the single decision for the one-time missing-row
// backfill. It writes only for a server that would have received the default-on built-in
// and where no owner choice, module switch, slot occupant or uninstall trace
// forbids the row. Evidence that cannot be read is an error from the store, not
// a decision here; the next start retries.
func RetiredBackfillShouldWrite(f RetiredBackfillFacts) bool {
	return f.evidence && !f.switchOff && !f.moduleOff && !f.occupied && !f.retained && !f.stopShell
}

// RetiredEvidenceKind is the closed set of durable proofs that a server
// qualifies for a missing installation after retirement. Core knows only
// these kinds; the composition root supplies the concrete setting key,
// connector or table reference in the data list. The values are plain strings
// (an untyped const set) rather than a named primitive type, which the
// application-layer ratchet keeps at zero.
const (
	// RetiredEvidenceDefaultOnReceipt is the migrations.default_on_builtin.<id>
	// boolean the old default-on bootstrap claimed when it ran.
	RetiredEvidenceDefaultOnReceipt = "default_on_receipt"
	// RetiredEvidencePriorManager covers defaults an older manager would
	// have received by upgrading through the built-in releases.
	RetiredEvidencePriorManager = "prior_manager"
	// RetiredEvidenceSettingKey proves use through a settings row the owner
	// configured (the store checks existence only, never the value).
	RetiredEvidenceSettingKey = "setting_key"
	// RetiredEvidenceConnectorSecret proves a connector login through a row in
	// the connector credential store (existence only; credential columns are
	// never read).
	RetiredEvidenceConnectorSecret = "connector_secret"
	// RetiredEvidenceAccountTable proves use through non-empty account rows.
	RetiredEvidenceAccountTable = "account_table"
	// RetiredEvidenceModuleEnabled proves an opt-in built-in ran through the
	// modules setting's enabled list. The composition root names the module
	// id; Core knows only the proof kind, not the module.
	RetiredEvidenceModuleEnabled = "module_enabled"
)

// RetiredEvidence is one proof. Ref is the composition-root reference the
// store validates against its own fixed allowlist: a setting key for
// RetiredEvidenceSettingKey, a connector id for
// RetiredEvidenceConnectorSecret, a table name for
// RetiredEvidenceAccountTable, or a module id for
// RetiredEvidenceModuleEnabled. Neither boolean marker needs a reference.
type RetiredEvidence struct {
	kind string
	ref  string
}

// NewRetiredEvidence assembles one proof. The store rejects a table ref outside
// its fixed allowlist rather than interpreting arbitrary names.
func NewRetiredEvidence(kind, ref string) RetiredEvidence {
	return RetiredEvidence{kind: kind, ref: ref}
}

// Kind reports the proof kind.
func (e RetiredEvidence) Kind() string { return e.kind }

// Ref reports the setting key, connector id, table name or module id. The
// store validates the reference according to Kind; table names pass a fixed
// allowlist and the module id is compared with the saved enabled list.
func (e RetiredEvidence) Ref() string { return e.ref }

// RetiredBuiltin pairs the frozen manifest with either backfill evidence
// or an explicit request to run the existing importer after retirement.
type RetiredBuiltin struct {
	manifest            json.RawMessage
	evidence            []RetiredEvidence
	importLegacy        bool
	moduleContributions []string
	requireConsent      bool
}

// NewRetiredImport leaves the decision to persist a row to the slot's importer.
func NewRetiredImport(manifest json.RawMessage) RetiredBuiltin {
	return RetiredBuiltin{manifest: manifest, importLegacy: true}
}

// NewRetiredBuiltin assembles one data entry.
func NewRetiredBuiltin(manifest json.RawMessage, evidence ...RetiredEvidence) RetiredBuiltin {
	return RetiredBuiltin{manifest: manifest, evidence: evidence}
}

// WithModuleContributions declares the contributions an official standalone replacement must provide to
// claim the retired built-in module's catalog slot (composition root metadata).
func (b RetiredBuiltin) WithModuleContributions(contributions ...string) RetiredBuiltin {
	b.moduleContributions = slices.Clone(contributions)
	return b
}

// WithConsentRequired declares that the official standalone replacement may take
// the retired built-in's orphan slot only after the owner confirms it. The
// default is false: existing retired entries keep their current unattended
// takeover. It is a declaration for future retirements whose old installation
// carried an explicit confirmation guard, so an orphan must never be silently
// adopted by the automatic handoff.
func (b RetiredBuiltin) WithConsentRequired() RetiredBuiltin {
	b.requireConsent = true
	return b
}

// RequiresConsent reports whether the entry's orphan takeover needs the owner's
// explicit confirmation.
func (b RetiredBuiltin) RequiresConsent() bool {
	return b.requireConsent
}

// Manifest returns the frozen last manifest bytes.
func (b RetiredBuiltin) Manifest() json.RawMessage {
	return append(json.RawMessage(nil), b.manifest...)
}

// Evidence returns a copy of the entry's proofs.
func (b RetiredBuiltin) Evidence() []RetiredEvidence {
	return append([]RetiredEvidence(nil), b.evidence...)
}

// ModuleContributions returns a copy of the contributions required for an official package to supply
// this retired built-in module.
func (b RetiredBuiltin) ModuleContributions() []string {
	return slices.Clone(b.moduleContributions)
}

// RetiredBuiltinBackfillStore is the persistence seam the registry uses before
// Load reads its rows. The production implementation is *db.DB; a store that
// does not implement it (an in-memory test registry) simply skips the step.
type RetiredBuiltinBackfillStore interface {
	// BackfillRetiredBuiltin writes the missing built-in row for id in one
	// transaction when one of evidence holds and all guards allow it. moduleOff
	// carries the registry's effective module hold. It returns
	// written=false, nil when no row was due (no evidence or a guard blocked it).
	BackfillRetiredBuiltin(ctx context.Context, id string, manifest json.RawMessage,
		evidence []RetiredEvidence, moduleOff bool) (written bool, err error)
}

var (
	retiredBuiltinsMu sync.RWMutex
	retiredBuiltins   = map[string]RetiredBuiltin{}
	retiredHasProgram func(string) bool
)

// SetRetiredBuiltins replaces the retirement list and its build lookup.
// Programs may register after the list, so query their presence at use time.
func SetRetiredBuiltins(entries map[string]RetiredBuiltin, hasProgram func(string) bool) {
	retiredBuiltinsMu.Lock()
	defer retiredBuiltinsMu.Unlock()
	retiredHasProgram = hasProgram
	retiredBuiltins = make(map[string]RetiredBuiltin, len(entries))
	for id, entry := range entries {
		entry.manifest, entry.evidence = entry.Manifest(), entry.Evidence()
		entry.moduleContributions = entry.ModuleContributions()
		retiredBuiltins[id] = entry
	}
}

// RetiredBuiltinIDs returns the registered ids in sorted order.
func RetiredBuiltinIDs() []string {
	retiredBuiltinsMu.RLock()
	defer retiredBuiltinsMu.RUnlock()
	ids := make([]string, 0, len(retiredBuiltins))
	for id := range retiredBuiltins {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// RetiredBuiltinsSnapshotForTest returns the registered entries by value,
// retaining every field (including importer and consent metadata that the
// public accessors rebuild). Tests that replace the global list restore the
// exact snapshot through SetRetiredBuiltins instead of reconstructing entries
// from the accessors. It is a read-only test/composition seam, not a query
// clients should depend on.
func RetiredBuiltinsSnapshotForTest() map[string]RetiredBuiltin {
	retiredBuiltinsMu.RLock()
	defer retiredBuiltinsMu.RUnlock()
	out := make(map[string]RetiredBuiltin, len(retiredBuiltins))
	for id, entry := range retiredBuiltins {
		out[id] = entry
	}
	return out
}

func retiredBuiltin(id string) (RetiredBuiltin, bool) {
	retiredBuiltinsMu.RLock()
	defer retiredBuiltinsMu.RUnlock()
	entry, ok := retiredBuiltins[id]
	return entry, ok
}

// RetiredBuiltinManifest returns the frozen last manifest for id.
func RetiredBuiltinManifest(id string) (json.RawMessage, bool) {
	entry, ok := retiredBuiltin(id)
	return entry.Manifest(), ok
}

// RetiredModuleContributions returns the required contributions declared by the composition root for a
// retired built-in module that fuses onto its standalone official extension.
func RetiredModuleContributions(id string) ([]string, bool) {
	entry, ok := retiredBuiltin(id)
	if !ok || len(entry.moduleContributions) == 0 {
		return nil, false
	}
	return entry.ModuleContributions(), true
}

// A failed or held registration does not remove a program from the build.
func hasBuiltinProgram(id string) bool {
	retiredBuiltinsMu.RLock()
	hasProgram := retiredHasProgram
	retiredBuiltinsMu.RUnlock()
	return hasProgram != nil && hasProgram(id)
}

// RetiredBuiltinNeedsStopShell covers independent market installations.
// For an import slot, retained settings already block the import. A stop
// shell would also suppress a pending import on rollback to an older build.
func RetiredBuiltinNeedsStopShell(id string, keepData bool) bool {
	entry, ok := retiredBuiltin(id)
	return ok && (!entry.importLegacy || !keepData && !hasBuiltinProgram(id))
}

// RetiredBuiltinEvidence returns the prior-use proofs for row backfill.
func RetiredBuiltinEvidence(id string) ([]RetiredEvidence, bool) {
	entry, ok := retiredBuiltin(id)
	return entry.Evidence(), ok
}

// RetiredBuiltinRequiresConsent reports whether the registered retired entry's
// orphan takeover is reserved for explicit owner confirmation. It is false for
// an unregistered id and for every entry that does not declare the marker.
func RetiredBuiltinRequiresConsent(id string) bool {
	entry, ok := retiredBuiltin(id)
	return ok && entry.RequiresConsent()
}

func (r *Registry) builtinPresence(id string) (compiled, moduleOff bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	hold := r.moduleHolds[id]
	return hasBuiltinProgram(id) || r.extensions[id] != nil || hold.compiled || hold.builtin != nil, hold.off
}

// backfillRetiredBuiltins writes the row a removed default-on built-in would
// have had, before Load reads the plugins table, so the normal dormant/orphan
// path and the official package takeover (#45088) handle it unchanged. A failure
// is logged and retried at the next start; it never fails Load.
func (r *Registry) backfillRetiredBuiltins(ctx context.Context, store RetiredBuiltinBackfillStore) {
	for _, id := range RetiredBuiltinIDs() {
		entry, ok := retiredBuiltin(id)
		if !ok || entry.importLegacy {
			continue
		}
		compiled, off := r.builtinPresence(id)
		if compiled {
			continue
		}
		written, err := store.BackfillRetiredBuiltin(ctx, id, entry.Manifest(), entry.Evidence(), off)
		if err != nil {
			r.logf("retired built-in %s backfill skipped: %v", id, err)
			continue
		}
		if written {
			r.logf("retired built-in %s: restored the row it would have had for takeover", id)
		}
	}
}
