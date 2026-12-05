package reconcile

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// PRFact is an already cached forge observation. PRProbe implementations must never fetch from GitHub or another
// network service; an absent, stale, open, pending, or otherwise unknown fact makes the whole probe inconclusive.
type PRFact = db.TodoPRCacheFact

func mergedPRFact(f PRFact) bool {
	return f.Merged || strings.EqualFold(strings.TrimSpace(f.State), "merged")
}

type PRProbe func(ctx context.Context, row db.TodoRow) (facts []PRFact, applicable bool, err error)
type MachineProbe func(ctx context.Context, machineID string) (online bool, err error)

type Protection = assistantwire.ReconcileProtection

type ProtectProbe func(ctx context.Context, row db.TodoRow) (Protection, error)

// CloseFunc is the root's existing autoDoneTodo path, which writes DoneByAuto and DoneReason. workSince lets its
// existing reopened-at guard reject an observation older than the current open round.
type CloseFunc func(ctx context.Context, todoID, doneReason string, workSince time.Time) (bool, error)

// probe evaluates all applicable built-ins before selecting evidence. Any applicable probe's error, timeout, pending or
// unknown result makes the entire row C-level, even if another probe saw a hard fact; there is no partial-close shortcut.
func (r *Reconciler) probe(ctx context.Context, row db.TodoRow) (Evidence, bool) {
	var found []Evidence
	if r.pr != nil {
		facts, applicable, err := r.pr(ctx, row)
		if err != nil {
			return Evidence{Grade: GradeC}, false
		}
		if applicable {
			evidence, ok := mergedPREvidence(row, facts)
			if !ok {
				return Evidence{Grade: GradeC}, false
			}
			found = append(found, evidence)
		}
	}

	persisted, err := r.store.ListTodoPRMergeObservations(ctx, row.ID)
	if err != nil {
		return Evidence{Grade: GradeC}, false
	}
	if len(persisted) > 0 {
		facts := make([]PRFact, 0, len(persisted))
		for _, p := range persisted {
			fact := PRFact{URL: p.URL, State: p.State}
			if p.ObservedAt != nil {
				fact.ObservedAt = *p.ObservedAt
			}
			facts = append(facts, fact)
		}
		evidence, ok := mergedPREvidence(row, facts)
		if !ok {
			return Evidence{Grade: GradeC}, false
		}
		found = append(found, evidence)
	}

	blockers, err := r.store.ListTodoBlockersByTodo(ctx, row.ID)
	if err != nil {
		return Evidence{Grade: GradeC}, false
	}
	if len(blockers) > 0 {
		evidence, ok := resolvedBlockerEvidence(row, blockers)
		if !ok {
			return Evidence{Grade: GradeC}, false
		}
		found = append(found, evidence)
	}

	if machineID, bound := machineOfflineWatch(row); bound {
		if r.machine == nil {
			return Evidence{Grade: GradeC}, false
		}
		online, err := r.machine(ctx, machineID)
		if err != nil || !online {
			return Evidence{Grade: GradeC}, false
		}
		found = append(found, Evidence{Grade: GradeA, Kind: KindMachineOnline, Source: "machines", ExternalRef: machineID,
			Summary: "The machine explicitly bound to this machine-offline watch is online", ObservedAt: r.now().UTC()})
	}
	if len(found) == 0 {
		return Evidence{Grade: GradeC}, false
	}
	return found[0], true
}

func mergedPREvidence(row db.TodoRow, facts []PRFact) (Evidence, bool) {
	if len(facts) == 0 {
		return Evidence{Grade: GradeC}, false
	}
	refs := make([]string, 0, len(facts))
	observed := time.Time{}
	proof := ""
	for _, fact := range facts {
		ref := strings.TrimSpace(fact.URL)
		if ref == "" || !mergedPRFact(fact) || fact.ObservedAt.IsZero() || fact.ObservedAt.Before(row.CreatedAt) {
			return Evidence{Grade: GradeC}, false
		}
		refs = append(refs, ref)
		if fact.ObservedAt.After(observed) {
			observed = fact.ObservedAt
		}
		if proof == "" && validHTTPSProof(ref) {
			proof = ref
		}
	}
	return Evidence{Grade: GradeA, Kind: KindPRMerged, Source: "forge_cache", ExternalRef: strings.Join(refs, ","),
		ProofURL: proof, Summary: fmt.Sprintf("All %d associated PR(s) are merged in cached forge state", len(facts)),
		ObservedAt: observed}, true
}

func resolvedBlockerEvidence(row db.TodoRow, blockers []db.TodoBlockerRow) (Evidence, bool) {
	ids := make([]string, 0, len(blockers))
	observed := time.Time{}
	for _, blocker := range blockers {
		// Cancelled is not proof of completion, and active/pending/unknown states are deliberately not skipped.
		if blocker.State != db.TodoBlockerStateSatisfied || blocker.ResolvedAt == nil || blocker.ResolvedAt.Before(row.CreatedAt) {
			return Evidence{Grade: GradeC}, false
		}
		ids = append(ids, blocker.ID)
		if blocker.ResolvedAt.After(observed) {
			observed = *blocker.ResolvedAt
		}
	}
	return Evidence{Grade: GradeA, Kind: KindBlockerResolved, Source: "todo_blockers", ExternalRef: strings.Join(ids, ","),
		Summary: fmt.Sprintf("All %d persisted blocker(s) are resolved", len(blockers)), ObservedAt: observed}, true
}

// machineOfflineWatch is intentionally narrower than Responsible.MachineID or a title containing "offline". Only an
// external session's explicit waiting_on=machine_offline condition opts a todo into the in-memory machine probe.
func machineOfflineWatch(row db.TodoRow) (string, bool) {
	if row.WaitingKind != db.WaitingKindExternal || strings.TrimSpace(row.WaitingOn) != "machine_offline" ||
		row.Responsible == nil || row.Responsible.Kind != db.ResponsibleSession {
		return "", false
	}
	id := strings.TrimSpace(row.Responsible.MachineID)
	return id, id != ""
}

func permanentRecipientCode(code int) bool {
	switch code {
	case 311176, 230006, 230013:
		return true
	}
	return false
}
