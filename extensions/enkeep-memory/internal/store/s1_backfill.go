package store

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// S1BackfillJournalVersion is the schema version of S1BackfillJournal.
const S1BackfillJournalVersion = 1

// S1BackfillVerdict is one of the three externally audited S1 provenance classes.
// Classification rules and cutoffs live strictly outside resident code, in the
// one-off input data generator; this package only validates, applies, and reverts.
type S1BackfillVerdict string

const (
	S1VerdictNonOwner   S1BackfillVerdict = "non_owner"
	S1VerdictOwner      S1BackfillVerdict = "owner"
	S1VerdictUnverified S1BackfillVerdict = "unverified"
)

// S1BackfillRow is one content-free line of the external S1 classification JSONL input.
type S1BackfillRow struct {
	EntryID          string             `json:"entry_id"`
	EvidenceIndex    int                `json:"evidence_index"`
	Ref              string             `json:"ref"`
	Day              string             `json:"day"`
	Turn             int                `json:"turn,omitempty"`
	QuoteRef         string             `json:"qr,omitempty"`
	ExpectedOldClass entry.SessionClass `json:"expected_old_class,omitempty"`
	Verdict          S1BackfillVerdict  `json:"verdict"`
	Reason           string             `json:"reason"`
	Location         string             `json:"location,omitempty"`
	UTCTimestamp     string             `json:"utc_ts,omitempty"`
}

// S1EvidenceKey uniquely identifies one evidence row on an entry.
type S1EvidenceKey struct {
	EntryID       string
	EvidenceIndex int
}

// S1BackfillChange records one content-free evidence session_class transition.
type S1BackfillChange struct {
	EntryID       string             `json:"entry_id"`
	EvidenceIndex int                `json:"evidence_index"`
	Ref           string             `json:"ref"`
	Day           string             `json:"day"`
	BeforeClass   entry.SessionClass `json:"before_class"`
	AfterClass    entry.SessionClass `json:"after_class"`
	Verdict       S1BackfillVerdict  `json:"verdict"`
	Reason        string             `json:"reason"`
	Location      string             `json:"location,omitempty"`
}

// S1BackfillManifest summarizes S1 provenance counts before or after apply.
type S1BackfillManifest struct {
	TotalRows    int            `json:"total_rows"`
	ByVerdict    map[string]int `json:"by_verdict"`
	ByClass      map[string]int `json:"by_class"`
	ByReason     map[string]int `json:"by_reason"`
	EntriesTotal int            `json:"entries_total"`
}

// S1BackfillPlan is the validated, deterministic mutation plan produced before
// any state byte is modified.
type S1BackfillPlan struct {
	TotalInputRows      int                `json:"total_input_rows"`
	TotalLiveS1Rows     int                `json:"total_live_s1_rows"`
	RowsToChange        int                `json:"rows_to_change"`
	RowsAlreadyAtTarget int                `json:"rows_already_at_target"`
	EntriesAffected     int                `json:"entries_affected"`
	Before              S1BackfillManifest `json:"before"`
	After               S1BackfillManifest `json:"after"`
	Changes             []S1BackfillChange `json:"changes,omitempty"`
}

// S1TrackedFile records the byte-exact fingerprint of one persisted state file.
type S1TrackedFile struct {
	SHA256 string      `json:"sha256"`
	Size   int64       `json:"size"`
	Mode   fs.FileMode `json:"mode"`
}

// S1BackfillJournal is the signed, content-free manifest persisted alongside a
// byte-exact pre-apply backup directory so rollback can restore every state
// file byte-for-byte with CAS verification.
type S1BackfillJournal struct {
	Version       int                      `json:"version"`
	InputSHA256   string                   `json:"input_sha256"`
	BackupDir     string                   `json:"backup_dir"`
	Before        S1BackfillManifest       `json:"before"`
	After         S1BackfillManifest       `json:"after"`
	BeforeFiles   map[string]S1TrackedFile `json:"before_files"`
	AfterFiles    map[string]S1TrackedFile `json:"after_files"`
	Changes       []S1BackfillChange       `json:"changes,omitempty"`
	JournalSHA256 string                   `json:"journal_sha256"`
}

// S1RollbackReport summarizes a byte-exact rollback dry-run or execution.
type S1RollbackReport struct {
	DryRun            bool                     `json:"dry_run"`
	AlreadyRolledBack bool                     `json:"already_rolled_back"`
	Written           bool                     `json:"written"`
	FilesRestored     int                      `json:"files_restored"`
	FilesRemoved      int                      `json:"files_removed"`
	BeforeFiles       map[string]S1TrackedFile `json:"before_files,omitempty"`
	AfterFiles        map[string]S1TrackedFile `json:"after_files,omitempty"`
}

func validS1BackfillVerdict(v S1BackfillVerdict) bool {
	return v == S1VerdictNonOwner || v == S1VerdictOwner || v == S1VerdictUnverified
}

func validS1SessionClass(c entry.SessionClass) bool {
	switch c {
	case "", entry.SessionDirectHuman, entry.SessionCodingAgent,
		entry.SessionDispatchedTask, entry.SessionScheduled, entry.SessionMetaDev:
		return true
	default:
		return false
	}
}

func isManagedS1Class(c entry.SessionClass) bool {
	return c == entry.SessionDispatchedTask || c == entry.SessionScheduled || c == entry.SessionMetaDev
}

// TargetS1SessionClass maps a validated external classification row to the
// target Evidence.SessionClass stored on disk.
func TargetS1SessionClass(row S1BackfillRow) entry.SessionClass {
	switch row.Verdict {
	case S1VerdictOwner:
		return entry.SessionDirectHuman
	case S1VerdictUnverified:
		return ""
	case S1VerdictNonOwner:
		if isManagedS1Class(row.ExpectedOldClass) {
			return row.ExpectedOldClass
		}
		return entry.SessionDispatchedTask
	default:
		return ""
	}
}

// ParseS1BackfillInput parses and validates a JSONL classification file.
// It rejects malformed JSON, unknown fields, invalid verdicts/classes, missing
// required metadata, and duplicate (entry_id, evidence_index) keys.
func ParseS1BackfillInput(raw []byte) ([]S1BackfillRow, string, error) {
	sum := sha256.Sum256(raw)
	inputSHA := hex.EncodeToString(sum[:])

	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	seen := make(map[S1EvidenceKey]int)
	var rows []S1BackfillRow
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var row S1BackfillRow
		dec := json.NewDecoder(strings.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&row); err != nil {
			return nil, "", fmt.Errorf("s1-backfill input line %d: %w", lineNo, err)
		}
		if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			return nil, "", fmt.Errorf("s1-backfill input line %d: trailing tokens", lineNo)
		}
		row.EntryID = strings.TrimSpace(row.EntryID)
		row.Ref = strings.TrimSpace(row.Ref)
		row.Day = strings.TrimSpace(row.Day)
		row.Reason = strings.TrimSpace(row.Reason)
		if row.EntryID == "" {
			return nil, "", fmt.Errorf("s1-backfill input line %d: entry_id is required", lineNo)
		}
		if row.EvidenceIndex < 0 {
			return nil, "", fmt.Errorf("s1-backfill input line %d: evidence_index must be >= 0", lineNo)
		}
		if row.Ref == "" {
			return nil, "", fmt.Errorf("s1-backfill input line %d: ref is required", lineNo)
		}
		if row.Day == "" {
			return nil, "", fmt.Errorf("s1-backfill input line %d: day is required", lineNo)
		}
		if !validS1BackfillVerdict(row.Verdict) {
			return nil, "", fmt.Errorf("s1-backfill input line %d: invalid verdict %q", lineNo, row.Verdict)
		}
		if row.Reason == "" {
			return nil, "", fmt.Errorf("s1-backfill input line %d: reason is required", lineNo)
		}
		if !validS1SessionClass(row.ExpectedOldClass) {
			return nil, "", fmt.Errorf("s1-backfill input line %d: invalid expected_old_class %q", lineNo, row.ExpectedOldClass)
		}
		key := S1EvidenceKey{EntryID: row.EntryID, EvidenceIndex: row.EvidenceIndex}
		if prevLine, dup := seen[key]; dup {
			return nil, "", fmt.Errorf("s1-backfill input line %d: duplicate key (%s, %d) first seen at line %d", lineNo, row.EntryID, row.EvidenceIndex, prevLine)
		}
		seen[key] = lineNo
		rows = append(rows, row)
	}
	if err := sc.Err(); err != nil {
		return nil, "", fmt.Errorf("scan s1-backfill input: %w", err)
	}
	if len(rows) == 0 {
		return nil, "", errors.New("s1-backfill input contains zero classification rows")
	}
	return rows, inputSHA, nil
}

func classLabel(c entry.SessionClass) string {
	if c == "" {
		return "unverified"
	}
	return string(c)
}

func clipDay10(d string) string {
	d = strings.TrimSpace(d)
	if len(d) >= 10 {
		return d[:10]
	}
	return d
}

// ValidateS1BackfillAgainstState verifies EVERY input row against the live
// state (and verifies every live S1 row is covered by input). Any single
// mismatch rejects the entire batch with an explicit error and zero mutations.
func ValidateS1BackfillAgainstState(st *State, rows []S1BackfillRow) (S1BackfillPlan, error) {
	var plan S1BackfillPlan
	if st == nil {
		return plan, errors.New("nil state")
	}
	if len(rows) == 0 {
		return plan, errors.New("empty classification input")
	}

	// Enumerate every S1 evidence row present in the live state (hot + cold).
	liveS1 := make(map[S1EvidenceKey]entry.Evidence)
	liveEntries := make(map[string]struct{})
	for id, e := range st.Entries {
		if e == nil {
			continue
		}
		evs := st.EntryEvidence(e)
		for idx, ev := range evs {
			if strings.TrimSpace(ev.Source) == entry.SrcAssistant {
				liveS1[S1EvidenceKey{EntryID: id, EvidenceIndex: idx}] = ev
				liveEntries[id] = struct{}{}
			}
		}
	}

	plan.TotalInputRows = len(rows)
	plan.TotalLiveS1Rows = len(liveS1)
	plan.Before = S1BackfillManifest{
		TotalRows:    len(rows),
		ByVerdict:    map[string]int{},
		ByClass:      map[string]int{},
		ByReason:     map[string]int{},
		EntriesTotal: len(liveEntries),
	}
	plan.After = S1BackfillManifest{
		TotalRows:    len(rows),
		ByVerdict:    map[string]int{},
		ByClass:      map[string]int{},
		ByReason:     map[string]int{},
		EntriesTotal: len(liveEntries),
	}

	var mismatches []string
	recordMismatch := func(msg string) {
		if len(mismatches) < 20 {
			mismatches = append(mismatches, msg)
		}
	}
	mismatchTotal := 0
	fail := func(msg string) {
		mismatchTotal++
		recordMismatch(msg)
	}

	covered := make(map[S1EvidenceKey]bool, len(rows))
	affectedEntries := make(map[string]struct{})
	var changes []S1BackfillChange

	for _, row := range rows {
		key := S1EvidenceKey{EntryID: row.EntryID, EvidenceIndex: row.EvidenceIndex}
		covered[key] = true

		e := st.Entries[row.EntryID]
		if e == nil {
			fail(fmt.Sprintf("missing entry %s", row.EntryID))
			continue
		}
		evs := st.EntryEvidence(e)
		if row.EvidenceIndex < 0 || row.EvidenceIndex >= len(evs) {
			fail(fmt.Sprintf("%s[%d]: evidence index out of bounds (len=%d)", row.EntryID, row.EvidenceIndex, len(evs)))
			continue
		}
		ev := evs[row.EvidenceIndex]
		if strings.TrimSpace(ev.Source) != entry.SrcAssistant {
			fail(fmt.Sprintf("%s[%d]: source=%q want %q", row.EntryID, row.EvidenceIndex, ev.Source, entry.SrcAssistant))
			continue
		}
		if strings.TrimSpace(ev.Ref) != row.Ref {
			fail(fmt.Sprintf("%s[%d]: ref mismatch (live=%q input=%q)", row.EntryID, row.EvidenceIndex, ev.Ref, row.Ref))
			continue
		}
		if clipDay10(ev.Day) != clipDay10(row.Day) {
			fail(fmt.Sprintf("%s[%d]: day mismatch (live=%q input=%q)", row.EntryID, row.EvidenceIndex, ev.Day, row.Day))
			continue
		}
		if ev.N != row.Turn {
			fail(fmt.Sprintf("%s[%d]: turn mismatch (live=%d input=%d)", row.EntryID, row.EvidenceIndex, ev.N, row.Turn))
			continue
		}
		if strings.TrimSpace(ev.QuoteRef) != strings.TrimSpace(row.QuoteRef) {
			fail(fmt.Sprintf("%s[%d]: qr mismatch (live=%q input=%q)", row.EntryID, row.EvidenceIndex, ev.QuoteRef, row.QuoteRef))
			continue
		}

		target := TargetS1SessionClass(row)
		cur := ev.SessionClass
		if cur != row.ExpectedOldClass && cur != target {
			fail(fmt.Sprintf("%s[%d]: session_class drifted (live=%q expected_old=%q target=%q)", row.EntryID, row.EvidenceIndex, cur, row.ExpectedOldClass, target))
			continue
		}

		plan.Before.ByVerdict[string(row.Verdict)]++
		plan.Before.ByClass[classLabel(cur)]++
		plan.Before.ByReason[row.Reason]++

		plan.After.ByVerdict[string(row.Verdict)]++
		plan.After.ByClass[classLabel(target)]++
		plan.After.ByReason[row.Reason]++

		if cur == target {
			plan.RowsAlreadyAtTarget++
		} else {
			plan.RowsToChange++
			affectedEntries[row.EntryID] = struct{}{}
			changes = append(changes, S1BackfillChange{
				EntryID:       row.EntryID,
				EvidenceIndex: row.EvidenceIndex,
				Ref:           row.Ref,
				Day:           clipDay10(row.Day),
				BeforeClass:   cur,
				AfterClass:    target,
				Verdict:       row.Verdict,
				Reason:        row.Reason,
				Location:      row.Location,
			})
		}
	}

	// Whole-batch coverage guard: reject if live state has any S1 row absent from input.
	var uncovered []S1EvidenceKey
	for k := range liveS1 {
		if !covered[k] {
			uncovered = append(uncovered, k)
		}
	}
	sort.Slice(uncovered, func(i, j int) bool {
		if uncovered[i].EntryID != uncovered[j].EntryID {
			return uncovered[i].EntryID < uncovered[j].EntryID
		}
		return uncovered[i].EvidenceIndex < uncovered[j].EvidenceIndex
	})
	for _, k := range uncovered {
		fail(fmt.Sprintf("live S1 row %s[%d] not present in input", k.EntryID, k.EvidenceIndex))
	}

	if mismatchTotal > 0 {
		return plan, fmt.Errorf("s1-backfill whole-batch rejected: %d snapshot/live mismatch(es): %s", mismatchTotal, strings.Join(mismatches, "; "))
	}

	sort.Slice(changes, func(i, j int) bool {
		if changes[i].EntryID != changes[j].EntryID {
			return changes[i].EntryID < changes[j].EntryID
		}
		return changes[i].EvidenceIndex < changes[j].EvidenceIndex
	})
	plan.EntriesAffected = len(affectedEntries)
	plan.Changes = changes
	return plan, nil
}

// ApplyS1BackfillToStore applies a validated S1BackfillPlan to an open Store
// whose lock is held and whose cold tier is already loaded. Returns the count
// of updated evidence rows (0 for an idempotent re-run).
func ApplyS1BackfillToStore(stStore *Store, plan S1BackfillPlan) (int, error) {
	if stStore == nil || stStore.S == nil {
		return 0, errors.New("nil store")
	}
	if len(plan.Changes) == 0 {
		return 0, nil
	}
	// Pre-verify every target entry and index exists before mutating anything.
	byEntry := make(map[string][]S1BackfillChange)
	var ids []string
	for _, ch := range plan.Changes {
		if _, ok := byEntry[ch.EntryID]; !ok {
			ids = append(ids, ch.EntryID)
		}
		byEntry[ch.EntryID] = append(byEntry[ch.EntryID], ch)
	}
	sort.Strings(ids)
	for _, id := range ids {
		e := stStore.S.Entries[id]
		if e == nil {
			return 0, fmt.Errorf("s1-backfill apply: entry %s missing", id)
		}
		evs := stStore.S.EntryEvidence(e)
		for _, ch := range byEntry[id] {
			if ch.EvidenceIndex < 0 || ch.EvidenceIndex >= len(evs) {
				return 0, fmt.Errorf("s1-backfill apply: %s[%d] out of bounds", id, ch.EvidenceIndex)
			}
			if evs[ch.EvidenceIndex].SessionClass != ch.BeforeClass {
				return 0, fmt.Errorf("s1-backfill apply: %s[%d] CAS mismatch (%q != %q)", id, ch.EvidenceIndex, evs[ch.EvidenceIndex].SessionClass, ch.BeforeClass)
			}
		}
	}

	updated := 0
	for _, id := range ids {
		e := stStore.MutateEntry(id)
		if e == nil {
			return updated, fmt.Errorf("s1-backfill apply: MutateEntry(%s) returned nil", id)
		}
		for _, ch := range byEntry[id] {
			e.Evidence[ch.EvidenceIndex].SessionClass = ch.AfterClass
			updated++
		}
	}
	return updated, nil
}

// TrackedStateFiles returns a deterministic map of relative path -> byte-exact
// fingerprint for every persisted state/sidecar/cold file in stateDir that
// Store.Save may read or modify.
func TrackedStateFiles(stateDir string) (map[string]S1TrackedFile, error) {
	out := make(map[string]S1TrackedFile)
	addFile := func(rel string) error {
		full := filepath.Join(stateDir, filepath.FromSlash(rel))
		fi, err := os.Lstat(full)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !fi.Mode().IsRegular() {
			return nil
		}
		sum, size, err := hashFileSHA256(full)
		if err != nil {
			return err
		}
		out[rel] = S1TrackedFile{SHA256: sum, Size: size, Mode: fi.Mode().Perm()}
		return nil
	}

	for _, rootName := range []string{
		"state.json",
		"split-manifest.json",
		"quotes-v3.jsonl",
		"items-v3.json",
		"done-index.jsonl",
		"events.jsonl",
		"READY",
		"COLD_READY",
	} {
		if err := addFile(rootName); err != nil {
			return nil, err
		}
	}
	if baks, err := filepath.Glob(filepath.Join(stateDir, "state.json.bak-*")); err == nil {
		sort.Strings(baks)
		for _, p := range baks {
			if err := addFile(filepath.Base(p)); err != nil {
				return nil, err
			}
		}
	}

	for _, sub := range []string{"entries", "evidence", "cold"} {
		subDir := filepath.Join(stateDir, sub)
		entries, err := os.ReadDir(subDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		for _, de := range entries {
			if de.IsDir() {
				continue
			}
			name := de.Name()
			if strings.HasSuffix(name, ".tmp") || strings.Contains(name, ".tmp.") || strings.HasSuffix(name, ".lock") {
				continue
			}
			rel := sub + "/" + name
			if err := addFile(rel); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func hashFileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// BackupTrackedFiles copies every tracked file byte-for-byte into backupDir
// and verifies each backup copy's SHA-256 matches the expected fingerprint.
func BackupTrackedFiles(stateDir, backupDir string, files map[string]S1TrackedFile) error {
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return fmt.Errorf("create backup dir: %w", err)
	}
	rels := sortedFileKeys(files)
	for _, rel := range rels {
		src := filepath.Join(stateDir, filepath.FromSlash(rel))
		dst := filepath.Join(backupDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return fmt.Errorf("create backup subdir for %s: %w", rel, err)
		}
		if err := copyFileAtomic(src, dst, 0o600); err != nil {
			return fmt.Errorf("backup %s: %w", rel, err)
		}
		gotHash, gotSize, err := hashFileSHA256(dst)
		if err != nil {
			return fmt.Errorf("verify backup %s: %w", rel, err)
		}
		want := files[rel]
		if gotHash != want.SHA256 || gotSize != want.Size {
			return fmt.Errorf("backup hash mismatch for %s (got=%s/%d want=%s/%d)", rel, gotHash, gotSize, want.SHA256, want.Size)
		}
	}
	return nil
}

func copyFileAtomic(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".s1bf-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if _, err := io.Copy(tmp, in); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if df, err := os.Open(dir); err == nil {
		_ = df.Sync()
		_ = df.Close()
	}
	return nil
}

func computeS1JournalSHA256(j S1BackfillJournal) (string, error) {
	j.JournalSHA256 = ""
	raw, err := json.Marshal(j)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// FinalizeS1BackfillJournal sets Version and computes JournalSHA256.
func FinalizeS1BackfillJournal(j *S1BackfillJournal) error {
	if j == nil {
		return errors.New("nil journal")
	}
	j.Version = S1BackfillJournalVersion
	sum, err := computeS1JournalSHA256(*j)
	if err != nil {
		return err
	}
	j.JournalSHA256 = sum
	return nil
}

// ValidateS1BackfillJournal verifies journal schema version and SHA-256 digest.
func ValidateS1BackfillJournal(j S1BackfillJournal) error {
	if j.Version != S1BackfillJournalVersion {
		return fmt.Errorf("unsupported s1-backfill journal version %d (want %d)", j.Version, S1BackfillJournalVersion)
	}
	if strings.TrimSpace(j.BackupDir) == "" {
		return errors.New("s1-backfill journal missing backup_dir")
	}
	if len(j.BeforeFiles) == 0 || len(j.AfterFiles) == 0 {
		return errors.New("s1-backfill journal missing before_files or after_files")
	}
	want, err := computeS1JournalSHA256(j)
	if err != nil {
		return fmt.Errorf("hash s1-backfill journal: %w", err)
	}
	if j.JournalSHA256 == "" || j.JournalSHA256 != want {
		return fmt.Errorf("s1-backfill journal sha256 mismatch (got=%q want=%q)", j.JournalSHA256, want)
	}
	return nil
}

func sameTrackedFiles(a, b map[string]S1TrackedFile) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || va.SHA256 != vb.SHA256 || va.Size != vb.Size {
			return false
		}
	}
	return true
}

func diffTrackedFiles(cur, want map[string]S1TrackedFile) []string {
	seen := map[string]bool{}
	var all []string
	for k := range cur {
		seen[k] = true
		all = append(all, k)
	}
	for k := range want {
		if !seen[k] {
			all = append(all, k)
		}
	}
	sort.Strings(all)
	var diffs []string
	for _, k := range all {
		vc, okC := cur[k]
		vw, okW := want[k]
		switch {
		case !okC:
			diffs = append(diffs, fmt.Sprintf("missing %s", k))
		case !okW:
			diffs = append(diffs, fmt.Sprintf("unexpected %s", k))
		case vc.SHA256 != vw.SHA256 || vc.Size != vw.Size:
			diffs = append(diffs, fmt.Sprintf("modified %s", k))
		}
	}
	return diffs
}

func sortedFileKeys(m map[string]S1TrackedFile) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// RollbackS1BackfillFiles verifies journal + backup integrity and live-state CAS
// against AfterFiles, then byte-identically restores BeforeFiles (and removes
// files created during apply). Any drift refuses the whole rollback with zero writes.
func RollbackS1BackfillFiles(stateDir string, j S1BackfillJournal, dryRun bool) (S1RollbackReport, error) {
	rep := S1RollbackReport{
		DryRun:      dryRun,
		BeforeFiles: j.BeforeFiles,
		AfterFiles:  j.AfterFiles,
	}
	if err := ValidateS1BackfillJournal(j); err != nil {
		return rep, err
	}

	// Verify every backup file matches BeforeFiles SHA-256 before touching stateDir.
	for _, rel := range sortedFileKeys(j.BeforeFiles) {
		want := j.BeforeFiles[rel]
		bp := filepath.Join(j.BackupDir, filepath.FromSlash(rel))
		gotHash, gotSize, err := hashFileSHA256(bp)
		if err != nil {
			return rep, fmt.Errorf("rollback backup missing or unreadable for %s: %w", rel, err)
		}
		if gotHash != want.SHA256 || gotSize != want.Size {
			return rep, fmt.Errorf("rollback backup corrupted for %s (got=%s/%d want=%s/%d)", rel, gotHash, gotSize, want.SHA256, want.Size)
		}
	}

	curFiles, err := TrackedStateFiles(stateDir)
	if err != nil {
		return rep, fmt.Errorf("scan state files for rollback: %w", err)
	}
	if sameTrackedFiles(curFiles, j.BeforeFiles) {
		rep.AlreadyRolledBack = true
		return rep, nil
	}
	if !sameTrackedFiles(curFiles, j.AfterFiles) {
		diffs := diffTrackedFiles(curFiles, j.AfterFiles)
		return rep, fmt.Errorf("s1-backfill rollback refused: live state drifted from post-apply manifest (%s)", strings.Join(diffs, ", "))
	}

	var toRemove []string
	for _, rel := range sortedFileKeys(j.AfterFiles) {
		if _, keep := j.BeforeFiles[rel]; !keep {
			toRemove = append(toRemove, rel)
		}
	}
	rep.FilesRestored = len(j.BeforeFiles)
	rep.FilesRemoved = len(toRemove)
	if dryRun {
		return rep, nil
	}

	// Restore every pre-apply file byte-for-byte with original file mode.
	for _, rel := range sortedFileKeys(j.BeforeFiles) {
		want := j.BeforeFiles[rel]
		src := filepath.Join(j.BackupDir, filepath.FromSlash(rel))
		dst := filepath.Join(stateDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return rep, fmt.Errorf("create dir for %s: %w", rel, err)
		}
		mode := want.Mode
		if mode == 0 {
			mode = 0o600
		}
		if err := copyFileAtomic(src, dst, mode); err != nil {
			return rep, fmt.Errorf("restore %s: %w", rel, err)
		}
	}
	// Remove files newly introduced during apply (e.g. rotated generation sidecars).
	for _, rel := range toRemove {
		dst := filepath.Join(stateDir, filepath.FromSlash(rel))
		if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
			return rep, fmt.Errorf("remove post-apply file %s: %w", rel, err)
		}
	}

	// Final byte-exact post-condition check.
	verified, err := TrackedStateFiles(stateDir)
	if err != nil {
		return rep, fmt.Errorf("re-verify restored state: %w", err)
	}
	if !sameTrackedFiles(verified, j.BeforeFiles) {
		diffs := diffTrackedFiles(verified, j.BeforeFiles)
		return rep, fmt.Errorf("post-rollback byte verification failed (%s)", strings.Join(diffs, ", "))
	}
	rep.Written = true
	return rep, nil
}
