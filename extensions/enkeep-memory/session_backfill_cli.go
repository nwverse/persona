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
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// SessionBackfillCLIOptions configures RunSessionBackfillCLI.
type SessionBackfillCLIOptions struct {
	StateDir                    string
	ObservationsPath            string
	RulesPath                   string
	JournalPath                 string
	RollbackPath                string
	DryRun                      bool
	RecomputeProvenance         bool
	RevokeUnverifiedDirectHuman bool
	JSON                        bool
	Out                         io.Writer
	Logf                        func(string, ...any)
}

// SessionBackfillCLIReport is the strictly content-free report printed by
// `enkeep-memory session-backfill` (zero quotes, titles, paths, or bodies).
type SessionBackfillCLIReport struct {
	Backfill    store.SessionBackfillReport   `json:"backfill"`
	Rollback    *store.SessionRollbackReport  `json:"rollback,omitempty"`
	JournalPath string                        `json:"journal_path,omitempty"`
	StoreCache  *store.ProvenanceCacheReport  `json:"store_cache,omitempty"`
	Ledger      *ledger.ProvenanceCacheReport `json:"ledger_cache,omitempty"`
}

func sessionBackfillCmd(args []string) error {
	fs := flag.NewFlagSet("session-backfill", flag.ContinueOnError)
	stateDir := fs.String("state", "", "state directory holding state.json (and optional ledger-state.json)")
	obsPath := fs.String("observations", "", "optional JSON file mapping '<machine>/<session>' -> SessionBackfillObservation")
	rulesPath := fs.String("rules", "", "optional path to local session-provenance-rules.json (defaults to <state>/session-provenance-rules.json)")
	journalPath := fs.String("journal", "", "optional path to write content-free rollback journal on apply")
	rollbackPath := fs.String("rollback", "", "conflict-safe rollback from a prior session-backfill journal JSON")
	dryRun := fs.Bool("dry-run", false, "preview changes without writing state.json or ledger-state.json")
	dryAlias := fs.Bool("dry", false, "alias for -dry-run")
	recompute := fs.Bool("recompute-provenance", true, "recompute store and ledger provenance caches when backfill or cache version requires it")
	revokeUnverified := fs.Bool("revoke-unverified-direct-human", true, "reclassify/revoke legacy unverified direct_human sessions")
	asJSON := fs.Bool("json", false, "emit content-free JSON report")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		return errors.New("-state is required")
	}
	_, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{
		StateDir:                    *stateDir,
		ObservationsPath:            *obsPath,
		RulesPath:                   *rulesPath,
		JournalPath:                 *journalPath,
		RollbackPath:                *rollbackPath,
		DryRun:                      *dryRun || *dryAlias,
		RecomputeProvenance:         *recompute,
		RevokeUnverifiedDirectHuman: *revokeUnverified,
		JSON:                        *asJSON,
		Out:                         os.Stdout,
	})
	return err
}

// RunSessionBackfillCLI executes the offline SeenSessions backfill and
// optional provenance-cache recompute against StateDir. It never mutates
// entry.Evidence and never writes any quote, title, or message body to Out.
// In DryRun mode it loads state.json strictly read-only via store.Load with
// zero directory creation or disk writes.
func RunSessionBackfillCLI(opts SessionBackfillCLIOptions) (SessionBackfillCLIReport, error) {
	var cliRep SessionBackfillCLIReport
	if opts.StateDir == "" {
		return cliRep, errors.New("state directory is required")
	}
	if opts.Out == nil {
		opts.Out = io.Discard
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

	if opts.Logf == nil {
		opts.Logf = log.Printf
	}

	var (
		stStore *store.Store
		st      *store.State
		err     error
	)
	if opts.DryRun {
		st, err = store.Load(filepath.Join(opts.StateDir, "state.json"))
		if err != nil {
			return cliRep, fmt.Errorf("load state: %w", err)
		}
	} else {
		stStore, err = store.Open(opts.StateDir)
		if err != nil {
			return cliRep, fmt.Errorf("open state: %w", err)
		}
		defer stStore.Close()
		st = stStore.S
	}

	var mutated int
	var stateDirty bool
	if opts.RollbackPath != "" {
		raw, rerr := os.ReadFile(opts.RollbackPath)
		if rerr != nil {
			return cliRep, fmt.Errorf("read rollback journal: %w", rerr)
		}
		var journal store.SessionBackfillJournal
		if jerr := json.Unmarshal(raw, &journal); jerr != nil {
			return cliRep, fmt.Errorf("parse rollback journal: %w", jerr)
		}
		rb := store.RollbackSeenSessions(st, journal, opts.DryRun)
		cliRep.Rollback, mutated, stateDirty = &rb, rb.Restored, !opts.DryRun && rb.Restored > 0
	} else {
		rules := entry.LoadSessionProvenanceRules(opts.StateDir, opts.RulesPath, opts.Logf)
		bfRep := store.BackfillSeenSessions(st, store.SessionBackfillOptions{
			DryRun: opts.DryRun, Observations: observations, Rules: rules, RevokeUnverifiedDirectHuman: opts.RevokeUnverifiedDirectHuman,
		})
		cliRep.Backfill, mutated = bfRep, bfRep.Updated
		stateDirty = !opts.DryRun && (bfRep.Updated > 0 || bfRep.VersionFrom != bfRep.VersionTo)
		if !opts.DryRun && bfRep.Journal != nil {
			jp := opts.JournalPath
			if jp == "" {
				jp = filepath.Join(opts.StateDir, "session-backfill-journal-"+time.Now().UTC().Format("20060102T150405Z")+".json")
			}
			jraw, err := json.MarshalIndent(bfRep.Journal, "", "  ")
			if err != nil {
				return cliRep, fmt.Errorf("marshal journal: %w", err)
			}
			if err := os.WriteFile(jp, append(jraw, '\n'), 0o600); err != nil {
				return cliRep, fmt.Errorf("write journal: %w", err)
			}
			cliRep.JournalPath = jp
		}
	}

	if opts.RecomputeProvenance {
		if opts.DryRun {
			sc := store.ProvenanceCacheReport{
				Skipped:            mutated == 0 && st.ProvenanceCacheVersion >= store.CurrentProvenanceCacheVersion,
				VersionFrom:        st.ProvenanceCacheVersion,
				VersionTo:          store.CurrentProvenanceCacheVersion,
				EntriesScanned:     len(st.Entries),
				OwnerQuotesDefault: cliRep.Backfill.OwnerQuotesDefault,
				OwnerQuotesStrict:  cliRep.Backfill.OwnerQuotesStrict,
			}
			cliRep.StoreCache = &sc
		} else {
			var sc store.ProvenanceCacheReport
			if mutated > 0 {
				sc = store.RecomputeProvenanceCache(st)
			} else {
				sc = store.EnsureProvenanceCache(st)
			}
			cliRep.StoreCache = &sc
			if !sc.Skipped {
				stateDirty = true
			}
		}

		ledgerPath := filepath.Join(opts.StateDir, ledger.File)
		if _, statErr := os.Stat(ledgerPath); statErr == nil {
			ls, lerr := ledger.LoadState(opts.StateDir)
			if lerr != nil {
				return cliRep, fmt.Errorf("load ledger state: %w", lerr)
			}
			if opts.DryRun {
				lr := ledger.ProvenanceCacheReport{
					Skipped:      mutated == 0 && ls.ProvenanceCacheVersion >= ledger.CurrentProvenanceCacheVersion,
					VersionFrom:  ls.ProvenanceCacheVersion,
					VersionTo:    ledger.CurrentProvenanceCacheVersion,
					RulesScanned: len(ls.Rules),
				}
				cliRep.Ledger = &lr
			} else {
				var lr ledger.ProvenanceCacheReport
				if mutated > 0 {
					lr = ledger.RecomputeProvenanceCache(ls, st)
				} else {
					lr = ledger.EnsureProvenanceCache(ls, st)
				}
				cliRep.Ledger = &lr
				if !lr.Skipped {
					if err := ledger.SaveState(opts.StateDir, ls); err != nil {
						return cliRep, fmt.Errorf("save ledger state: %w", err)
					}
				}
			}
		}
	}

	if stateDirty {
		if err := stStore.Save(); err != nil {
			return cliRep, fmt.Errorf("save state: %w", err)
		}
	}

	if opts.JSON {
		enc := json.NewEncoder(opts.Out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(cliRep); err != nil {
			return cliRep, err
		}
		return cliRep, nil
	}

	writeSessionBackfillSummary(opts.Out, cliRep)
	return cliRep, nil
}

func writeSessionBackfillSummary(w io.Writer, rep SessionBackfillCLIReport) {
	mode := "apply"
	if (rep.Rollback != nil && rep.Rollback.DryRun) || (rep.Rollback == nil && rep.Backfill.DryRun) {
		mode = "dry-run"
	}
	if rep.Rollback != nil {
		fmt.Fprintf(w, "session-backfill rollback (%s): entries=%d restored=%d already_rolled_back=%d skipped_conflict=%d skipped_missing=%d\n",
			mode, rep.Rollback.JournalEntries, rep.Rollback.Restored, rep.Rollback.AlreadyRolledBack,
			rep.Rollback.SkippedConflict, rep.Rollback.SkippedMissing)
		for _, sid := range rep.Rollback.ConflictSessionIDs {
			fmt.Fprintf(w, "  conflict: %s\n", sid)
		}
		return
	}
	fmt.Fprintf(w, "session-backfill (%s): scanned=%d updated=%d corrected_from_valid=%d version=%d->%d\n",
		mode, rep.Backfill.Scanned, rep.Backfill.Updated, rep.Backfill.CorrectedFromValid,
		rep.Backfill.VersionFrom, rep.Backfill.VersionTo)
	if len(rep.Backfill.ByTransition) > 0 {
		keys := make([]string, 0, len(rep.Backfill.ByTransition))
		for k := range rep.Backfill.ByTransition {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(w, "  transition %s: %d\n", k, rep.Backfill.ByTransition[k])
		}
	}
	fmt.Fprintf(w, "  owner_quotes_default: direct=%d legacy_unknown=%d automated=%d not_owner=%d\n",
		rep.Backfill.OwnerQuotesDefault.Direct, rep.Backfill.OwnerQuotesDefault.LegacyUnknown,
		rep.Backfill.OwnerQuotesDefault.Automated, rep.Backfill.OwnerQuotesDefault.NotOwner)
	fmt.Fprintf(w, "  owner_quotes_strict: direct=%d legacy_unknown=%d automated=%d not_owner=%d\n",
		rep.Backfill.OwnerQuotesStrict.Direct, rep.Backfill.OwnerQuotesStrict.LegacyUnknown,
		rep.Backfill.OwnerQuotesStrict.Automated, rep.Backfill.OwnerQuotesStrict.NotOwner)
	if rep.StoreCache != nil {
		fmt.Fprintf(w, "  store_cache: skipped=%t version=%d->%d entries_updated=%d weeks_removed=%d scenes_removed=%d summaries_rebuilt=%d summaries_scrubbed=%d\n",
			rep.StoreCache.Skipped, rep.StoreCache.VersionFrom, rep.StoreCache.VersionTo,
			rep.StoreCache.EntriesUpdated, rep.StoreCache.WeeksRemoved, rep.StoreCache.ScenesRemoved,
			rep.StoreCache.SummariesRebuilt, rep.StoreCache.SummariesScrubbed)
	}
	if rep.Ledger != nil {
		fmt.Fprintf(w, "  ledger_cache: skipped=%t version=%d->%d rules_updated=%d weeks_removed=%d scenes_removed=%d promotion_bases_updated=%d\n",
			rep.Ledger.Skipped, rep.Ledger.VersionFrom, rep.Ledger.VersionTo,
			rep.Ledger.RulesUpdated, rep.Ledger.HydratedWeeksRemoved, rep.Ledger.HydratedScenesRemoved,
			rep.Ledger.PromotionBasesUpdated)
	}
}
