package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// S1BackfillCLIOptions configures RunS1BackfillCLI.
// Dry-run is the default: set Apply=true (and DryRun=false) to persist changes.
type S1BackfillCLIOptions struct {
	StateDir     string
	InputPath    string
	JournalPath  string
	RollbackPath string
	Apply        bool
	DryRun       bool
	JSON         bool
	Out          io.Writer
}

// S1BackfillCLIReport is the content-free before/after manifest printed by s1-backfill.
type S1BackfillCLIReport struct {
	Mode           string                         `json:"mode"`
	DryRun         bool                           `json:"dry_run"`
	AlreadyApplied bool                           `json:"already_applied,omitempty"`
	Written        bool                           `json:"written"`
	InputSHA256    string                         `json:"input_sha256,omitempty"`
	JournalPath    string                         `json:"journal_path,omitempty"`
	BackupDir      string                         `json:"backup_dir,omitempty"`
	Plan           *store.S1BackfillPlan          `json:"plan,omitempty"`
	BeforeFiles    map[string]store.S1TrackedFile `json:"before_files,omitempty"`
	AfterFiles     map[string]store.S1TrackedFile `json:"after_files,omitempty"`
	Rollback       *store.S1RollbackReport        `json:"rollback,omitempty"`
}

func s1BackfillCmd(args []string) error {
	fs := flag.NewFlagSet("s1-backfill", flag.ContinueOnError)
	stateDir := fs.String("state", "", "state directory holding state.json (and optional split/cold files)")
	inputPath := fs.String("input", "", "path to external S1 classification JSONL file (local data; never committed to git)")
	journalPath := fs.String("journal", "", "optional path to write signed rollback journal JSON on -apply")
	rollbackPath := fs.String("rollback", "", "path to signed s1-backfill journal JSON for byte-exact rollback")
	apply := fs.Bool("apply", false, "persist changes (default is read-only dry-run)")
	dryRun := fs.Bool("dry-run", false, "explicitly force read-only dry-run (overrides -apply)")
	asJSON := fs.Bool("json", false, "emit content-free JSON report")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		return errors.New("-state is required")
	}
	_, err := RunS1BackfillCLI(S1BackfillCLIOptions{
		StateDir:     *stateDir,
		InputPath:    *inputPath,
		JournalPath:  *journalPath,
		RollbackPath: *rollbackPath,
		Apply:        *apply,
		DryRun:       *dryRun,
		JSON:         *asJSON,
		Out:          os.Stdout,
	})
	return err
}

func uniqueS1JournalPath(stateDir, explicit string) (string, string, error) {
	if explicit != "" {
		jp := filepath.Clean(explicit)
		bdir := strings.TrimSuffix(jp, filepath.Ext(jp)) + ".files"
		if pathExists(jp) || pathExists(bdir) {
			return "", "", fmt.Errorf("journal or backup path already exists: %s", jp)
		}
		return jp, bdir, nil
	}
	base := filepath.Join(stateDir, "s1-backfill-journal-"+time.Now().UTC().Format("20060102T150405Z"))
	for i := 1; ; i++ {
		stem := base
		if i > 1 {
			stem = fmt.Sprintf("%s-%d", base, i)
		}
		jp := stem + ".json"
		bdir := stem + ".files"
		if !pathExists(jp) && !pathExists(bdir) {
			return jp, bdir, nil
		}
	}
}

// RunS1BackfillCLI validates, previews, applies, or byte-identically reverts an
// external S1 provenance classification file against StateDir.
// Dry-run is strictly read-only (zero locks, zero directory creation, zero disk writes).
func RunS1BackfillCLI(opts S1BackfillCLIOptions) (S1BackfillCLIReport, error) {
	var rep S1BackfillCLIReport
	if opts.StateDir == "" {
		return rep, errors.New("state directory is required")
	}
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	isDryRun := opts.DryRun || !opts.Apply
	rep.DryRun = isDryRun

	if opts.RollbackPath != "" && opts.InputPath != "" {
		return rep, errors.New("-input and -rollback are mutually exclusive")
	}
	if opts.RollbackPath == "" && opts.InputPath == "" {
		return rep, errors.New("one of -input or -rollback is required")
	}

	if opts.RollbackPath != "" {
		rep.Mode = "rollback"
		raw, err := os.ReadFile(opts.RollbackPath)
		if err != nil {
			return rep, fmt.Errorf("read s1-backfill journal: %w", err)
		}
		var journal store.S1BackfillJournal
		if err := json.Unmarshal(raw, &journal); err != nil {
			return rep, fmt.Errorf("parse s1-backfill journal: %w", err)
		}
		if !isDryRun {
			lockFile, err := acquireServeExclusiveLock(opts.StateDir)
			if err != nil {
				return rep, fmt.Errorf("refusing s1-backfill rollback: %w", err)
			}
			defer releaseServeLock(lockFile)
		}
		rb, err := store.RollbackS1BackfillFiles(opts.StateDir, journal, isDryRun)
		if err != nil {
			return rep, err
		}
		rep.Rollback = &rb
		rep.Written = rb.Written
		rep.JournalPath = opts.RollbackPath
		rep.BackupDir = journal.BackupDir
		rep.BeforeFiles = rb.BeforeFiles
		rep.AfterFiles = rb.AfterFiles
		return rep, emitS1BackfillReport(opts.Out, opts.JSON, rep)
	}

	rep.Mode = "apply"
	rawInput, err := os.ReadFile(opts.InputPath)
	if err != nil {
		return rep, fmt.Errorf("read s1-backfill input: %w", err)
	}
	rows, inputSHA, err := store.ParseS1BackfillInput(rawInput)
	if err != nil {
		return rep, err
	}
	rep.InputSHA256 = inputSHA

	if isDryRun {
		beforeFiles, err := store.TrackedStateFiles(opts.StateDir)
		if err != nil {
			return rep, fmt.Errorf("scan tracked state files: %w", err)
		}
		st, err := store.Load(filepath.Join(opts.StateDir, "state.json"))
		if err != nil {
			return rep, fmt.Errorf("load state read-only: %w", err)
		}
		plan, err := store.ValidateS1BackfillAgainstState(st, rows)
		if err != nil {
			return rep, err
		}
		rep.Plan = &plan
		rep.BeforeFiles = beforeFiles
		rep.AlreadyApplied = plan.RowsToChange == 0
		return rep, emitS1BackfillReport(opts.Out, opts.JSON, rep)
	}

	lockFile, err := acquireServeExclusiveLock(opts.StateDir)
	if err != nil {
		return rep, fmt.Errorf("refusing s1-backfill apply: %w", err)
	}
	defer releaseServeLock(lockFile)

	beforeFiles, err := store.TrackedStateFiles(opts.StateDir)
	if err != nil {
		return rep, fmt.Errorf("scan pre-apply state files: %w", err)
	}
	rep.BeforeFiles = beforeFiles

	stStore, err := store.Open(opts.StateDir)
	if err != nil {
		return rep, fmt.Errorf("open state: %w", err)
	}
	closed := false
	closeStore := func() error {
		if closed {
			return nil
		}
		closed = true
		return stStore.Close()
	}
	defer func() { _ = closeStore() }()

	if pending, _ := stStore.LiveDelta().PendingUpTo(); len(pending) > 0 {
		return rep, fmt.Errorf("refusing s1-backfill apply: %d pending event(s) in live-delta.jsonl; drain before backfilling", len(pending))
	}

	stStore.Lock()
	if err := stStore.EnsureColdFor(); err != nil {
		stStore.Unlock()
		return rep, fmt.Errorf("load cold tier: %w", err)
	}
	plan, err := store.ValidateS1BackfillAgainstState(stStore.S, rows)
	if err != nil {
		stStore.Unlock()
		return rep, err
	}
	rep.Plan = &plan

	// Idempotent re-run: zero writes, zero journal/backup created.
	if plan.RowsToChange == 0 {
		stStore.Unlock()
		rep.AlreadyApplied = true
		rep.AfterFiles = beforeFiles
		return rep, emitS1BackfillReport(opts.Out, opts.JSON, rep)
	}

	journalFile, backupDir, err := uniqueS1JournalPath(opts.StateDir, opts.JournalPath)
	if err != nil {
		stStore.Unlock()
		return rep, err
	}
	if err := store.BackupTrackedFiles(opts.StateDir, backupDir, beforeFiles); err != nil {
		stStore.Unlock()
		return rep, fmt.Errorf("create byte-exact pre-apply backup: %w", err)
	}

	updated, err := store.ApplyS1BackfillToStore(stStore, plan)
	if err != nil {
		stStore.Unlock()
		return rep, fmt.Errorf("apply s1-backfill in memory: %w", err)
	}
	if updated != plan.RowsToChange {
		stStore.Unlock()
		return rep, fmt.Errorf("apply s1-backfill count mismatch (updated=%d planned=%d)", updated, plan.RowsToChange)
	}
	if err := stStore.Save(); err != nil {
		stStore.Unlock()
		return rep, fmt.Errorf("save state after s1-backfill (pre-apply backup kept at %s): %w", backupDir, err)
	}
	stStore.Unlock()

	if err := closeStore(); err != nil {
		return rep, fmt.Errorf("close state after s1-backfill: %w", err)
	}

	afterFiles, err := store.TrackedStateFiles(opts.StateDir)
	if err != nil {
		return rep, fmt.Errorf("scan post-apply state files: %w", err)
	}
	rep.AfterFiles = afterFiles

	journal := store.S1BackfillJournal{
		InputSHA256: inputSHA,
		BackupDir:   backupDir,
		Before:      plan.Before,
		After:       plan.After,
		BeforeFiles: beforeFiles,
		AfterFiles:  afterFiles,
		Changes:     plan.Changes,
	}
	if err := store.FinalizeS1BackfillJournal(&journal); err != nil {
		return rep, fmt.Errorf("finalize s1-backfill journal: %w", err)
	}
	jraw, err := json.MarshalIndent(journal, "", "  ")
	if err != nil {
		return rep, fmt.Errorf("marshal s1-backfill journal: %w", err)
	}
	if err := writeFileAtomic0600(journalFile, append(jraw, '\n')); err != nil {
		return rep, fmt.Errorf("write s1-backfill journal: %w", err)
	}

	rep.Written = true
	rep.JournalPath = journalFile
	rep.BackupDir = backupDir
	return rep, emitS1BackfillReport(opts.Out, opts.JSON, rep)
}

func emitS1BackfillReport(w io.Writer, asJSON bool, rep S1BackfillCLIReport) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	mode := rep.Mode
	if rep.DryRun {
		mode += " (dry-run)"
	}
	if rep.Rollback != nil {
		_, err := fmt.Fprintf(w, "s1-backfill %s: already_rolled_back=%v written=%v files_restored=%d files_removed=%d journal=%s\n",
			mode, rep.Rollback.AlreadyRolledBack, rep.Rollback.Written,
			rep.Rollback.FilesRestored, rep.Rollback.FilesRemoved, rep.JournalPath)
		return err
	}
	p := rep.Plan
	if p == nil {
		_, err := fmt.Fprintf(w, "s1-backfill %s: written=%v\n", mode, rep.Written)
		return err
	}
	_, err := fmt.Fprintf(w,
		"s1-backfill %s: input=%d live_s1=%d to_change=%d already=%d entries=%d already_applied=%v written=%v before_class=%v after_class=%v journal=%s\n",
		mode, p.TotalInputRows, p.TotalLiveS1Rows, p.RowsToChange, p.RowsAlreadyAtTarget,
		p.EntriesAffected, rep.AlreadyApplied, rep.Written,
		p.Before.ByClass, p.After.ByClass, rep.JournalPath)
	return err
}
