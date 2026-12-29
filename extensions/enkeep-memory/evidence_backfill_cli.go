package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type EvidenceBackfillCLIOptions struct {
	StateDir     string
	InputPath    string
	BackupRoot   string
	RestorePath  string
	DryRun, JSON bool
	Out          io.Writer
}

type EvidenceBackfillCLIReport struct {
	DryRun        bool                          `json:"dry_run"`
	InputSHA256   string                        `json:"input_sha256,omitempty"`
	InputRows     int                           `json:"input_rows,omitempty"`
	Matched       int                           `json:"matched_evidence,omitempty"`
	Owner         int                           `json:"owner_evidence,omitempty"`
	Unverified    int                           `json:"unverified_evidence,omitempty"`
	NonOwner      int                           `json:"non_owner_evidence,omitempty"`
	S1Evidence    int                           `json:"s1_evidence,omitempty"`
	S1Covered     int                           `json:"s1_covered,omitempty"`
	Changed       int                           `json:"changed,omitempty"`
	AlreadyTarget bool                          `json:"already_target,omitempty"`
	BackupRoot    string                        `json:"backup_root,omitempty"`
	ManifestPath  string                        `json:"pre_write_manifest,omitempty"`
	Updated       int                           `json:"updated,omitempty"`
	StoreCache    *store.ProvenanceCacheReport  `json:"store_cache,omitempty"`
	LedgerCache   *ledger.ProvenanceCacheReport `json:"ledger_cache,omitempty"`
}

func evidenceBackfillCmd(args []string) error {
	fs := flag.NewFlagSet("evidence-backfill", flag.ContinueOnError)
	stateDir := fs.String("state", "", "state directory holding state.json")
	inputPath := fs.String("input", "", "JSONL rows keyed by entry_id, qr, ref, day and n")
	backupRoot := fs.String("backup-root", "", "backup directory (default: sibling of state)")
	restorePath := fs.String("restore", "", "restore the exact state/ subdirectory from this backup root")
	apply := fs.Bool("apply", false, "write state (default is dry-run); with -restore, replace the live directory")
	asJSON := fs.Bool("json", false, "emit content-free JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		return errors.New("-state is required")
	}
	_, err := RunEvidenceBackfillCLI(EvidenceBackfillCLIOptions{
		StateDir: *stateDir, InputPath: *inputPath, BackupRoot: *backupRoot,
		RestorePath: *restorePath,
		DryRun:      !*apply, JSON: *asJSON, Out: os.Stdout,
	})
	return err
}

func RunEvidenceBackfillCLI(opts EvidenceBackfillCLIOptions) (EvidenceBackfillCLIReport, error) {
	var rep EvidenceBackfillCLIReport
	rep.DryRun = opts.DryRun
	if opts.StateDir == "" {
		return rep, errors.New("state directory is required")
	}
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	if opts.RestorePath != "" {
		if err := restoreEvidenceBackup(opts.StateDir, opts.RestorePath, opts.DryRun); err != nil {
			return rep, err
		}
		if opts.JSON {
			return rep, json.NewEncoder(opts.Out).Encode(rep)
		}
		fmt.Fprintf(opts.Out, "evidence-backfill restore (%s): %s\n", modeName(opts.DryRun), opts.RestorePath)
		return rep, nil
	}
	if opts.InputPath == "" {
		return rep, errors.New("-input is required unless -restore is used")
	}
	raw, err := os.ReadFile(opts.InputPath)
	if err != nil {
		return rep, fmt.Errorf("read input: %w", err)
	}
	rows, inputSHA, err := store.ParseEvidenceBackfillInput(raw)
	if err != nil {
		return rep, err
	}
	rep.InputSHA256, rep.InputRows = inputSHA, len(rows)

	var lockFile *os.File
	if !opts.DryRun {
		lockFile, err = acquireServeExclusiveLock(opts.StateDir)
		if err != nil {
			return rep, err
		}
		defer releaseServeLock(lockFile)
	}

	var stStore *store.Store
	var st *store.State
	if opts.DryRun {
		st, err = store.LoadHotReadOnlyForEvidenceBackfill(filepath.Join(opts.StateDir, "state.json"))
		if err != nil {
			return rep, fmt.Errorf("open read-only state: %w", err)
		}
	} else {
		if stStore, err = store.OpenWithOptions(opts.StateDir, store.OpenOptions{LazyLedgers: true}); err != nil {
			return rep, fmt.Errorf("open state: %w", err)
		}
		defer stStore.Close()
		stStore.NoEvents = true
		stStore.SetColdKeep(tierColdKeep(opts.StateDir))
		if pending, _ := stStore.LiveDelta().PendingUpTo(); len(pending) > 0 {
			return rep, fmt.Errorf("live delta has %d pending event(s); drain before backfill", len(pending))
		}
		if err := stStore.EnsureColdFor(); err != nil {
			return rep, fmt.Errorf("load cold tier: %w", err)
		}
		st = stStore.S
	}

	var ls *ledger.State
	if _, statErr := os.Stat(filepath.Join(opts.StateDir, ledger.File)); statErr == nil {
		if ls, err = ledger.LoadState(opts.StateDir); err != nil {
			return rep, fmt.Errorf("load ledger: %w", err)
		}
	}

	plan, err := store.PlanEvidenceBackfill(st, rows)
	if err != nil {
		return rep, err
	}
	rep.Matched, rep.Owner, rep.Unverified, rep.NonOwner = plan.MatchedEvidence, plan.OwnerEvidence, plan.Unverified, plan.NonOwner
	rep.S1Evidence, rep.S1Covered = plan.S1Evidence, plan.S1Covered
	rep.AlreadyTarget = plan.AllTarget && !plan.AllExpected
	rep.Changed = len(plan.Changes)
	if opts.DryRun {
		if opts.JSON {
			return rep, json.NewEncoder(opts.Out).Encode(rep)
		}
		writeEvidenceBackfillSummary(opts.Out, rep)
		return rep, nil
	}

	backupRoot := opts.BackupRoot
	if backupRoot == "" {
		backupRoot = uniquePath(opts.StateDir + ".evidence-backfill-" + time.Now().UTC().Format("20060102T150405Z"))
	}
	if err := ensureOutsideState(opts.StateDir, backupRoot); err != nil {
		return rep, err
	}
	if err := os.MkdirAll(backupRoot, 0o700); err != nil {
		return rep, fmt.Errorf("create backup root: %w", err)
	}
	backupState := filepath.Join(backupRoot, "state")
	if err := copyDirectory(opts.StateDir, backupState); err != nil {
		return rep, fmt.Errorf("whole-directory backup: %w", err)
	}
	if err := writeTreeSHA256(backupState, filepath.Join(backupRoot, "files.sha256")); err != nil {
		return rep, fmt.Errorf("hash backup: %w", err)
	}
	if err := os.WriteFile(filepath.Join(backupRoot, "input.jsonl"), raw, 0o600); err != nil {
		return rep, fmt.Errorf("preserve input: %w", err)
	}
	manifestPath := filepath.Join(backupRoot, "pre-write.jsonl")
	if err := writeChangesManifest(manifestPath, plan.Changes); err != nil {
		return rep, err
	}
	rep.BackupRoot, rep.ManifestPath = backupRoot, manifestPath

	updated, err := store.ApplyEvidenceBackfill(stStore, plan)
	if err != nil {
		return rep, err
	}
	rep.Updated = updated
	sc, _, _ := store.RecomputeProvenanceCacheForEntries(st, plan.AffectedEntries)
	rep.StoreCache = &sc
	var lr ledger.ProvenanceCacheReport
	if ls != nil {
		lr, _ = ledger.RecomputeProvenanceCacheForSessions(ls, st, nil, plan.AffectedEntries)
		rep.LedgerCache = &lr
	}
	// Event suppression must not disable Save's normal cold retier and member-summary rebuild.
	stStore.NoEvents = false
	if err := stStore.Save(); err != nil {
		return rep, fmt.Errorf("save state (backup at %s): %w", backupRoot, err)
	}
	if ls != nil {
		if err := ledger.SaveState(opts.StateDir, ls); err != nil {
			return rep, fmt.Errorf("save ledger (state saved; backup at %s): %w", backupRoot, err)
		}
	}
	if err := os.WriteFile(filepath.Join(backupRoot, "apply-complete.json"),
		[]byte(fmt.Sprintf(`{"completed_at":%q}`+"\n", time.Now().UTC().Format(time.RFC3339Nano))), 0o600); err != nil {
		return rep, fmt.Errorf("write apply receipt: %w", err)
	}
	if opts.JSON {
		return rep, json.NewEncoder(opts.Out).Encode(rep)
	}
	writeEvidenceBackfillSummary(opts.Out, rep)
	return rep, nil
}

func modeName(dry bool) string {
	if dry {
		return "dry-run"
	}
	return "apply"
}

func writeEvidenceBackfillSummary(w io.Writer, rep EvidenceBackfillCLIReport) {
	fmt.Fprintf(w, "evidence-backfill (%s): input=%d matched=%d owner=%d unverified=%d non_owner=%d s1=%d/%d changed=%d updated=%d already_target=%t\n",
		modeName(rep.DryRun), rep.InputRows, rep.Matched, rep.Owner, rep.Unverified, rep.NonOwner,
		rep.S1Covered, rep.S1Evidence, rep.Changed, rep.Updated, rep.AlreadyTarget)
	if rep.BackupRoot != "" {
		fmt.Fprintf(w, "  backup=%s\n  pre_write_manifest=%s\n", rep.BackupRoot, rep.ManifestPath)
	}
	if sc := rep.StoreCache; sc != nil {
		fmt.Fprintf(w, "  store_cache: entries_updated=%d weeks_removed=%d scenes_removed=%d summaries_rebuilt=%d\n",
			sc.EntriesUpdated, sc.WeeksRemoved, sc.ScenesRemoved, sc.SummariesRebuilt)
	}
	if lr := rep.LedgerCache; lr != nil {
		fmt.Fprintf(w, "  ledger_cache: rules_updated=%d weeks_removed=%d scenes_removed=%d promotion_bases_updated=%d\n",
			lr.RulesUpdated, lr.HydratedWeeksRemoved, lr.HydratedScenesRemoved, lr.PromotionBasesUpdated)
	}
}

func writeChangesManifest(path string, changes []store.EvidenceChange) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create pre-write manifest: %w", err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, ch := range changes {
		if err := enc.Encode(ch); err != nil {
			return fmt.Errorf("write pre-write manifest: %w", err)
		}
	}
	return f.Close()
}

func uniquePath(path string) string {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s-%d", path, i)
		if _, err := os.Stat(cand); os.IsNotExist(err) {
			return cand
		}
	}
}

func ensureOutsideState(stateDir, path string) error {
	absState, err := filepath.Abs(stateDir)
	if err != nil {
		return err
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(absState, absPath)
	if err != nil {
		return err
	}
	if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return fmt.Errorf("backup path must be outside the state directory: %s", path)
	}
	return nil
}

func copyDirectory(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported non-regular file in state: %s", rel)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

func writeTreeSHA256(root, manifest string) error {
	var lines []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		sum, err := evidenceFileSHA256(path)
		if err != nil {
			return err
		}
		lines = append(lines, sum+"  "+filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(lines)
	return os.WriteFile(manifest, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

func verifyTreeSHA256(root, manifest string) error {
	raw, err := os.ReadFile(manifest)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		sum, rel, ok := strings.Cut(line, "  ")
		if !ok {
			return errors.New("invalid backup hash manifest")
		}
		got, err := evidenceFileSHA256(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		if got != sum {
			return fmt.Errorf("backup checksum mismatch: %s", rel)
		}
	}
	return nil
}

func evidenceFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func rejectWritesAfterApply(stateDir, backupRoot string) error {
	raw, err := os.ReadFile(filepath.Join(backupRoot, "apply-complete.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil // backups created before receipts remain usable in the same stopped pass
	}
	if err != nil {
		return err
	}
	var receipt struct{ CompletedAt time.Time `json:"completed_at"` }
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return fmt.Errorf("invalid apply receipt: %w", err)
	}
	cutoff := receipt.CompletedAt.Add(2 * time.Second)
	return filepath.WalkDir(stateDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		if info, err := d.Info(); err == nil && info.ModTime().After(cutoff) {
			return fmt.Errorf("state has writes after backfill apply; refusing restore: %s", path)
		}
		return nil
	})
}

var copyDirectoryForEvidenceRestore = copyDirectory

func restoreEvidenceBackup(stateDir, backupRoot string, dryRun bool) error {
	backupState := filepath.Join(backupRoot, "state")
	if _, err := os.Stat(filepath.Join(backupState, "state.json")); err != nil {
		return fmt.Errorf("invalid backup state: %w", err)
	}
	if err := verifyTreeSHA256(backupState, filepath.Join(backupRoot, "files.sha256")); err != nil {
		return fmt.Errorf("verify backup: %w", err)
	}
	if dryRun {
		return nil
	}
	if err := rejectWritesAfterApply(stateDir, backupRoot); err != nil {
		return err
	}
	staging := uniquePath(stateDir + ".restore-stage-" + time.Now().UTC().Format("20060102T150405Z"))
	if err := copyDirectoryForEvidenceRestore(backupState, staging); err != nil {
		_ = os.RemoveAll(staging)
		return fmt.Errorf("stage backup copy: %w", err)
	}
	if err := verifyTreeSHA256(staging, filepath.Join(backupRoot, "files.sha256")); err != nil {
		_ = os.RemoveAll(staging)
		return fmt.Errorf("verify staged backup: %w", err)
	}
	lock, err := acquireServeExclusiveLock(stateDir)
	if err != nil {
		_ = os.RemoveAll(staging)
		return err
	}
	defer releaseServeLock(lock)
	preserved := uniquePath(stateDir + ".before-restore-" + time.Now().UTC().Format("20060102T150405Z"))
	if err := os.Rename(stateDir, preserved); err != nil {
		_ = os.RemoveAll(staging)
		return fmt.Errorf("move current state aside: %w", err)
	}
	if err := os.Rename(staging, stateDir); err != nil {
		if rollbackErr := os.Rename(preserved, stateDir); rollbackErr != nil {
			return fmt.Errorf("restore rename: %w (rollback also failed: %v; preserved at %s)", err, rollbackErr, preserved)
		}
		return fmt.Errorf("restore rename failed; original state restored: %w", err)
	}
	return nil
}
