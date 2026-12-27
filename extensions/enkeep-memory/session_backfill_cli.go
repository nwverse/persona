package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type SessionBackfillCLIOptions struct {
	StateDir, ObservationsPath, RulesPath, JournalPath, RollbackPath string
	DryRun, JSON                                                     bool
	Out                                                              io.Writer
	Logf                                                             func(string, ...any)
}

type SessionBackfillCLIReport struct {
	Backfill    *store.SessionBackfillReport  `json:"backfill,omitempty"`
	Rollback    *store.SessionRollbackReport  `json:"rollback,omitempty"`
	Replayed    *store.SessionRollbackReport  `json:"replayed,omitempty"`
	JournalPath string                        `json:"journal_path,omitempty"`
	StoreCache  *store.ProvenanceCacheReport  `json:"store_cache,omitempty"`
	Ledger      *ledger.ProvenanceCacheReport `json:"ledger_cache,omitempty"`
}

// sessionBackfillTestHook lets tests simulate process kills between write steps.
var sessionBackfillTestHook func(step string) error

func sessionBackfillCmd(args []string) error {
	fs := flag.NewFlagSet("session-backfill", flag.ContinueOnError)
	stateDir := fs.String("state", "", "state directory holding state.json (and optional ledger-state.json)")
	obsPath := fs.String("observations", "", "optional JSON file mapping '<machine>/<session>' -> SessionBackfillObservation")
	rulesPath := fs.String("rules", "", "optional path to local session-provenance-rules.json (defaults to <state>/session-provenance-rules.json)")
	journalPath := fs.String("journal", "", "optional path to write rollback journal on apply")
	rollbackPath := fs.String("rollback", "", "conflict-safe rollback from a prior session-backfill journal JSON")
	dryRun := fs.Bool("dry-run", false, "preview changes without writing state.json or ledger-state.json")
	asJSON := fs.Bool("json", false, "emit content-free JSON report")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		return errors.New("-state is required")
	}
	_, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{
		StateDir: *stateDir, ObservationsPath: *obsPath, RulesPath: *rulesPath,
		JournalPath: *journalPath, RollbackPath: *rollbackPath,
		DryRun: *dryRun, JSON: *asJSON, Out: os.Stdout,
	})
	return err
}

func applyJournalToStates(st *store.State, ls *ledger.State, path string, reverse, dryRun bool) (store.SessionRollbackReport, bool, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return store.SessionRollbackReport{}, false, false, fmt.Errorf("read journal: %w", err)
	}
	var journal store.SessionBackfillJournal
	if err := json.Unmarshal(raw, &journal); err != nil {
		return store.SessionRollbackReport{}, false, false, fmt.Errorf("parse journal: %w", err)
	}
	stVerBefore, stCacheBefore := st.SessionBackfillVersion, st.ProvenanceCacheVersion
	rb, err := store.ApplySessionBackfillJournal(st, journal, reverse, dryRun)
	if err != nil {
		return rb, false, false, err
	}
	lsCacheBefore := 0
	if ls != nil {
		lsCacheBefore = ls.ProvenanceCacheVersion
		rb.RulesRestored, rb.RulesAlreadyRolledBack, rb.RulesSkippedConflict, rb.RulesSkippedMissing,
			rb.ConflictRuleIDs, rb.MissingRuleIDs = ledger.ApplyProvenanceCacheJournal(ls, journal, reverse, dryRun)
	}
	stDirty := !dryRun && (rb.Restored > 0 || rb.EntriesRestored > 0 || st.SessionBackfillVersion != stVerBefore || st.ProvenanceCacheVersion != stCacheBefore)
	lsDirty := !dryRun && ls != nil && (rb.RulesRestored > 0 || ls.ProvenanceCacheVersion != lsCacheBefore)
	return rb, stDirty, lsDirty, nil
}

func findExistingJournal(stateDir, explicit string) string {
	if explicit != "" {
		if _, err := os.Stat(explicit); err == nil {
			return explicit
		}
		return ""
	}
	if m, _ := filepath.Glob(filepath.Join(stateDir, "session-backfill-journal-*.json")); len(m) > 0 {
		sort.Strings(m)
		return m[len(m)-1]
	}
	return ""
}

func uniqueJournalPath(stateDir, explicit string) string {
	base := explicit
	if base == "" {
		base = filepath.Join(stateDir, "session-backfill-journal-"+time.Now().UTC().Format("20060102T150405Z")+".json")
	}
	if _, err := os.Stat(base); err != nil {
		return base
	}
	ext := filepath.Ext(base)
	for i := 2; ; i++ {
		if cand := fmt.Sprintf("%s-%d%s", strings.TrimSuffix(base, ext), i, ext); func() bool { _, err := os.Stat(cand); return err != nil }() {
			return cand
		}
	}
}

// RunSessionBackfillCLI runs offline SeenSessions backfill or rollback against StateDir.
// Write modes acquire acquireServeExclusiveLock and persist strictly in order:
// atomic journal -> stStore.Save() -> ledger.SaveState().
func RunSessionBackfillCLI(opts SessionBackfillCLIOptions) (SessionBackfillCLIReport, error) {
	var cliRep SessionBackfillCLIReport
	if opts.StateDir == "" {
		return cliRep, errors.New("state directory is required")
	}
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	if opts.Logf == nil {
		opts.Logf = log.Printf
	}

	var observations map[string]store.SessionBackfillObservation
	if opts.ObservationsPath != "" {
		raw, err := os.ReadFile(opts.ObservationsPath)
		if err != nil {
			return cliRep, fmt.Errorf("read observations: %w", err)
		}
		if err := json.Unmarshal(raw, &observations); err != nil {
			return cliRep, fmt.Errorf("parse observations: %w", err)
		}
	}

	var rules *entry.SessionProvenanceRules
	var err error
	if opts.RollbackPath == "" {
		if opts.RulesPath != "" {
			if rules, err = entry.LoadSessionProvenanceRulesStrict(opts.RulesPath); err != nil {
				return cliRep, err
			}
		} else {
			rules = entry.LoadSessionProvenanceRules(opts.StateDir, "", opts.Logf)
		}
	}

	if !opts.DryRun {
		lockFile, lerr := acquireServeExclusiveLock(opts.StateDir)
		if lerr != nil {
			return cliRep, lerr
		}
		defer releaseServeLock(lockFile)
	}

	var stStore *store.Store
	var st *store.State
	if opts.DryRun {
		st, err = store.LoadHotReadOnly(filepath.Join(opts.StateDir, "state.json"))
	} else if stStore, err = store.Open(opts.StateDir); err == nil {
		defer stStore.Close()
		st = stStore.S
	}
	if err != nil {
		return cliRep, fmt.Errorf("open state: %w", err)
	}

	var ls *ledger.State
	if _, statErr := os.Stat(filepath.Join(opts.StateDir, ledger.File)); statErr == nil {
		if ls, err = ledger.LoadState(opts.StateDir); err != nil {
			return cliRep, fmt.Errorf("load ledger state: %w", err)
		}
	}

	var stateDirty, ledgerDirty bool
	if opts.RollbackPath != "" {
		rb, stD, lsD, rerr := applyJournalToStates(st, ls, opts.RollbackPath, true, opts.DryRun)
		if rerr != nil {
			return cliRep, rerr
		}
		cliRep.Rollback, stateDirty, ledgerDirty = &rb, stD, lsD
	} else {
		if !opts.DryRun {
			if existing := findExistingJournal(opts.StateDir, opts.JournalPath); existing != "" {
				rb, stD, lsD, rerr := applyJournalToStates(st, ls, existing, false, false)
				if rerr != nil {
					return cliRep, rerr
				}
				stateDirty, ledgerDirty = stD, lsD
				if stD || lsD || rb.SkippedConflict > 0 || rb.EntriesSkippedConflict > 0 || rb.RulesSkippedConflict > 0 {
					cliRep.Replayed, cliRep.JournalPath = &rb, existing
				}
			}
		}

		stCacheFrom, lsCacheFrom := st.ProvenanceCacheVersion, 0
		if ls != nil {
			lsCacheFrom = ls.ProvenanceCacheVersion
		}
		// DryRun operates on a detached store.Load copy (never saved), so both dry-run and apply
		// execute the exact same in-memory computation and report identical real counts.
		bfRep := store.BackfillSeenSessions(st, store.SessionBackfillOptions{
			DryRun: false, Observations: observations, Rules: rules,
		})
		bfRep.DryRun = opts.DryRun
		cliRep.Backfill = &bfRep
		if !opts.DryRun && (bfRep.Updated > 0 || bfRep.VersionFrom != bfRep.VersionTo) {
			stateDirty = true
		}

		changedSessions := map[string]bool{}
		if bfRep.Journal != nil {
			for _, je := range bfRep.Journal.Entries {
				changedSessions[je.SessionID] = true
			}
		}
		sc, entryChanges, affectedEntries := store.RecomputeProvenanceCacheForSessions(st, changedSessions)
		cliRep.StoreCache = &sc
		if !opts.DryRun && !sc.Skipped && (sc.EntriesUpdated > 0 || sc.SummariesRebuilt > 0 || sc.SummariesScrubbed > 0 || sc.VersionFrom != sc.VersionTo) {
			stateDirty = true
		}
		var ruleChanges []store.ProvenanceChange
		if ls != nil {
			var lr ledger.ProvenanceCacheReport
			lr, ruleChanges = ledger.RecomputeProvenanceCacheForSessions(ls, st, changedSessions, affectedEntries)
			cliRep.Ledger = &lr
			if !opts.DryRun && !lr.Skipped && (lr.RulesUpdated > 0 || lr.VersionFrom != lr.VersionTo) {
				ledgerDirty = true
			}
		}

		if !opts.DryRun && bfRep.Journal != nil {
			bfRep.Journal.StoreCacheFrom, bfRep.Journal.StoreCacheTo = stCacheFrom, st.ProvenanceCacheVersion
			if ls != nil {
				bfRep.Journal.LedgerCacheFrom, bfRep.Journal.LedgerCacheTo = lsCacheFrom, ls.ProvenanceCacheVersion
			}
			bfRep.Journal.EntryChanges, bfRep.Journal.RuleChanges = entryChanges, ruleChanges
			store.FinalizeSessionBackfillJournal(bfRep.Journal)
			jp := uniqueJournalPath(opts.StateDir, opts.JournalPath)
			jraw, err := json.MarshalIndent(bfRep.Journal, "", "  ")
			if err != nil {
				return cliRep, fmt.Errorf("marshal journal: %w", err)
			}
			if err := writeFileAtomic0600(jp, append(jraw, '\n')); err != nil {
				return cliRep, fmt.Errorf("write journal: %w", err)
			}
			cliRep.JournalPath = jp
			if sessionBackfillTestHook != nil {
				if err := sessionBackfillTestHook("after_journal"); err != nil {
					return cliRep, err
				}
			}
		}
	}

	if stateDirty {
		if err := stStore.Save(); err != nil {
			return cliRep, fmt.Errorf("save state: %w", err)
		}
		if sessionBackfillTestHook != nil {
			if err := sessionBackfillTestHook("after_state"); err != nil {
				return cliRep, err
			}
		}
	}
	if ledgerDirty {
		if err := ledger.SaveState(opts.StateDir, ls); err != nil {
			return cliRep, fmt.Errorf("save ledger state: %w", err)
		}
	}

	if opts.JSON {
		enc := json.NewEncoder(opts.Out)
		enc.SetIndent("", "  ")
		return cliRep, enc.Encode(cliRep)
	}
	writeSessionBackfillSummary(opts.Out, cliRep)
	return cliRep, nil
}

func writeSessionBackfillSummary(w io.Writer, rep SessionBackfillCLIReport) {
	mode := "apply"
	if (rep.Rollback != nil && rep.Rollback.DryRun) || (rep.Backfill != nil && rep.Backfill.DryRun) {
		mode = "dry-run"
	}
	if rb := rep.Rollback; rb != nil {
		fmt.Fprintf(w, "session-backfill rollback (%s): entries=%d restored=%d already=%d conflict=%d missing=%d entries_restored=%d entries_missing=%d rules_restored=%d rules_missing=%d\n",
			mode, rb.JournalEntries, rb.Restored, rb.AlreadyRolledBack, rb.SkippedConflict, rb.SkippedMissing,
			rb.EntriesRestored, rb.EntriesSkippedMissing, rb.RulesRestored, rb.RulesSkippedMissing)
		for _, p := range []struct {
			k   string
			ids []string
		}{{"conflict session", rb.ConflictSessionIDs}, {"missing session", rb.MissingSessionIDs}, {"conflict entry", rb.ConflictEntryIDs}, {"missing entry", rb.MissingEntryIDs}, {"conflict rule", rb.ConflictRuleIDs}, {"missing rule", rb.MissingRuleIDs}} {
			for _, id := range p.ids {
				fmt.Fprintf(w, "  %s: %s\n", p.k, id)
			}
		}
		return
	}
	bf := rep.Backfill
	if bf == nil {
		return
	}
	fmt.Fprintf(w, "session-backfill (%s): scanned=%d updated=%d corrected_from_valid=%d version=%d->%d\n",
		mode, bf.Scanned, bf.Updated, bf.CorrectedFromValid, bf.VersionFrom, bf.VersionTo)
	keys := make([]string, 0, len(bf.ByTransition))
	for k := range bf.ByTransition {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(w, "  transition %s: %d\n", k, bf.ByTransition[k])
	}
	fmt.Fprintf(w, "  owner_quotes_default: direct=%d legacy_unknown=%d automated=%d not_owner=%d\n  owner_quotes_strict: direct=%d legacy_unknown=%d automated=%d not_owner=%d\n",
		bf.OwnerQuotesDefault.Direct, bf.OwnerQuotesDefault.LegacyUnknown, bf.OwnerQuotesDefault.Automated, bf.OwnerQuotesDefault.NotOwner,
		bf.OwnerQuotesStrict.Direct, bf.OwnerQuotesStrict.LegacyUnknown, bf.OwnerQuotesStrict.Automated, bf.OwnerQuotesStrict.NotOwner)
	if sc := rep.StoreCache; sc != nil {
		fmt.Fprintf(w, "  store_cache: skipped=%t version=%d->%d entries_updated=%d weeks_removed=%d scenes_removed=%d summaries_rebuilt=%d summaries_scrubbed=%d\n",
			sc.Skipped, sc.VersionFrom, sc.VersionTo, sc.EntriesUpdated, sc.WeeksRemoved, sc.ScenesRemoved, sc.SummariesRebuilt, sc.SummariesScrubbed)
	}
	if lr := rep.Ledger; lr != nil {
		fmt.Fprintf(w, "  ledger_cache: skipped=%t version=%d->%d rules_updated=%d weeks_removed=%d scenes_removed=%d promotion_bases_updated=%d\n",
			lr.Skipped, lr.VersionFrom, lr.VersionTo, lr.RulesUpdated, lr.HydratedWeeksRemoved, lr.HydratedScenesRemoved, lr.PromotionBasesUpdated)
	}
}
