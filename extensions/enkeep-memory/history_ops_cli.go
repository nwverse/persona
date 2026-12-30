package main

// Repeatable, privacy-safe operational CLI commands for the History Lane:
//   - history-replay-undo: one-step undo of a replay-apply undo journal
//   - history-queue-clean: dry-run/apply filtered skip and terminal compaction
//   - history-watermark-reset: dry-run/apply per-chat or full watermark reset
//   - history-audit / history-audit-undo: read-only audit of era=history entries
//     with optional reversible -withdraw -apply and one-step undo.
//
// Every command prints structured JSON to stdout and NEVER prints rule bodies,
// chat text, evidence quotes, raw model answers, free-form caller reasons, or
// absolute filesystem paths.

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const maxReportedResetChats = 100

var safeQueueReasonRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)

// stringListFlag accepts repeatable or comma-separated flag values.
type stringListFlag []string

func (f *stringListFlag) String() string {
	return strings.Join(*f, ",")
}

func (f *stringListFlag) Set(val string) error {
	for _, part := range strings.Split(val, ",") {
		p := strings.TrimSpace(part)
		if p != "" {
			*f = append(*f, p)
		}
	}
	return nil
}

func normalizeChatFilter(chats []string) map[string]bool {
	if len(chats) == 0 {
		return nil
	}
	out := make(map[string]bool, len(chats))
	for _, c := range chats {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		out[c] = true
		out[strings.TrimPrefix(c, "chats/")] = true
		if !strings.HasPrefix(c, "chats/") && !strings.HasPrefix(c, "recordings/") {
			out["chats/"+c] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func chatMatchesFilter(ref string, filter map[string]bool) bool {
	if len(filter) == 0 {
		return true
	}
	r := strings.TrimSpace(ref)
	if filter[r] || filter[strings.TrimPrefix(r, "chats/")] {
		return true
	}
	return false
}

func checkDryRunApplyConflict(fs *flag.FlagSet, dryRun, apply bool) error {
	dryRunExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "dry-run" {
			dryRunExplicit = true
		}
	})
	if dryRunExplicit && dryRun && apply {
		return fmt.Errorf("conflicting flags: -dry-run=true and -apply=true cannot both be set")
	}
	return nil
}

func validateQueueReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	if r == "" {
		return "operator_clean", nil
	}
	if !safeQueueReasonRe.MatchString(r) {
		return "", fmt.Errorf("invalid -reason: must match %s (no free-form text)", safeQueueReasonRe.String())
	}
	return r, nil
}

func entryHasDailyOwnership(e *entry.Entry, evs []entry.Evidence) bool {
	if e == nil {
		return false
	}
	histCount := 0
	for _, ev := range evs {
		if ev.Era != entry.EraHistory {
			return true
		}
		histCount++
	}
	// Mirror internal/entry/claims.go:1991: all-history entry with Count > len(evs)
	// carries truncated live sightings that must never be physically deleted.
	if e.Count > histCount {
		return true
	}
	if e.Claims != nil {
		for _, g := range e.Claims.G {
			if g.Tr > 0 {
				return true
			}
			for _, p := range g.P {
				if p.Era != entry.EraHistory {
					return true
				}
			}
		}
	}
	return false
}

func isAuditProtectedEntry(st *store.Store, e *entry.Entry, pendingTombstones []entry.LineageTombstone) bool {
	if e == nil {
		return false
	}
	return history.IsProtectedHistoryEntry(e) ||
		store.IsEntrySuppressedByTombstones(e, e.ID, st.S.WrongLineages) ||
		store.IsEntrySuppressedByTombstones(e, e.ID, pendingTombstones)
}

func sidecarFileDigest(dir, name string) (existed bool, digest string, err error) {
	if name != curate.PeriodicEvidenceFile && name != curate.PeriodicSuggestionsFile {
		return false, "", fmt.Errorf("unexpected periodic sidecar %q", name)
	}
	raw, rerr := os.ReadFile(filepath.Join(dir, name))
	if rerr != nil {
		if os.IsNotExist(rerr) {
			return false, "", nil
		}
		return false, "", rerr
	}
	return true, history.ComputeBytesDigest(raw), nil
}

// --- history-replay-undo / history-audit-undo shared restore helper ---

type historyUndoReport struct {
	Command     string   `json:"command"`
	DryRun      bool     `json:"dry_run"`
	OpID        string   `json:"op_id"`
	JournalID   string   `json:"journal_id"`
	Op          string   `json:"op"`
	Month       string   `json:"month,omitempty"`
	Restored    int      `json:"restored"`
	Deleted     int      `json:"deleted"`
	RestoredIDs []string `json:"restored_ids"`
	DeletedIDs  []string `json:"deleted_ids"`
	Note        string   `json:"note,omitempty"`
}

func runHistoryUndo(cmdName, expectedOp, stateDir, journalRef string, dryRun bool) (*historyUndoReport, error) {
	dir := strings.TrimSpace(stateDir)
	hs, err := history.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open history sidecar: %w", err)
	}
	jp := strings.TrimSpace(journalRef)
	var j *history.UndoJournal
	if jp == "" {
		jp, j, err = history.LatestPendingUndoJournal(hs, expectedOp)
		if err != nil {
			return nil, fmt.Errorf("find pending undo journal: %w", err)
		}
	} else {
		jp, err = history.ResolveUndoJournalPath(hs, jp)
		if err != nil {
			return nil, err
		}
		j, err = history.ReadUndoJournal(jp)
		if err != nil {
			return nil, fmt.Errorf("read undo journal: %w", err)
		}
	}
	if j.Op != expectedOp {
		return nil, fmt.Errorf("%w: got %q, want %q", history.ErrUndoJournalOpMismatch, j.Op, expectedOp)
	}
	if j.Phase == history.UndoPhaseConsumed || strings.TrimSpace(j.UndoneAt) != "" {
		return nil, fmt.Errorf("%w: consumed at %s", history.ErrUndoJournalConsumed, j.UndoneAt)
	}
	if j.Phase != history.UndoPhaseCommitted {
		return nil, fmt.Errorf("%w: current phase is %q", history.ErrUndoJournalNotCommitted, j.Phase)
	}

	payload, err := history.ReadUndoPayload(hs, j)
	if err != nil {
		return nil, fmt.Errorf("read sealed undo payload: %w", err)
	}

	st, err := store.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open state: %w", err)
	}
	wantStoreID := history.ComputeStoreID(st.S.Installed, dir)
	if j.StoreID == "" || j.StoreID != wantStoreID {
		return nil, fmt.Errorf("refusing %s: undo journal store_id does not match target state store", cmdName)
	}
	if !dryRun {
		if err := checkHistoryWriteGuards(st, cmdName); err != nil {
			return nil, err
		}
	}

	// Whole-batch drift and conflict verification BEFORE mutating any entry or sidecar.
	st.Lock()
	var pendingTombstones []entry.LineageTombstone
	if snap := st.LiveDelta().Snapshot(); snap != nil {
		pendingTombstones = snap.ActiveTombstones
	}
	digestByID := make(map[string]history.EntryDigest, len(j.PostDigests))
	for _, pd := range j.PostDigests {
		digestByID[pd.ID] = pd
	}
	if len(digestByID) != len(payload.Snapshots) {
		st.Unlock()
		return nil, fmt.Errorf("refusing %s: missing post-apply digests in undo journal", cmdName)
	}
	for _, snap := range payload.Snapshots {
		pd, ok := digestByID[snap.ID]
		if !ok {
			st.Unlock()
			return nil, fmt.Errorf("refusing %s: missing post-apply digest for %s", cmdName, snap.ID)
		}
		cur := st.S.Entries[snap.ID]
		if !pd.Existed {
			if cur != nil {
				st.Unlock()
				return nil, fmt.Errorf("refusing %s: entry %s exists now but was absent post-apply", cmdName, snap.ID)
			}
			continue
		}
		if cur == nil {
			st.Unlock()
			return nil, fmt.Errorf("refusing %s: entry %s is missing now (state drifted since apply)", cmdName, snap.ID)
		}
		fullCur, herr := st.HydrateEntryFullStrictLocked(snap.ID)
		if herr != nil {
			st.Unlock()
			return nil, fmt.Errorf("refusing %s: hydrate entry %s failed: %w", cmdName, snap.ID, herr)
		}
		curEv, evErr := st.S.EntryEvidenceStrict(fullCur)
		if evErr != nil {
			st.Unlock()
			return nil, fmt.Errorf("refusing %s: read evidence for %s failed: %w", cmdName, snap.ID, evErr)
		}
		curCopy := fullCur.Clone()
		curCopy.Evidence = curEv
		curDig, derr := history.ComputeEntryDigest(curCopy)
		if derr != nil {
			st.Unlock()
			return nil, fmt.Errorf("refusing %s: compute digest for %s failed: %w", cmdName, snap.ID, derr)
		}
		if curDig != pd.Digest {
			st.Unlock()
			return nil, fmt.Errorf("refusing %s: entry %s drifted after apply (refusing to overwrite subsequent changes)", cmdName, snap.ID)
		}
		// Never resurrect a tombstoned entry or overwrite a subsequently protected entry.
		if snap.Existed && isAuditProtectedEntry(st, curCopy, pendingTombstones) {
			st.Unlock()
			return nil, fmt.Errorf("refusing %s: entry %s is currently protected (edited/pinned/retired/tombstoned)", cmdName, snap.ID)
		}
	}
	st.Unlock()

	for _, sd := range j.SidecarDigests {
		existed, dig, serr := sidecarFileDigest(dir, sd.File)
		if serr != nil {
			return nil, fmt.Errorf("refusing %s: check sidecar %s failed: %w", cmdName, sd.File, serr)
		}
		if existed != sd.Existed || dig != sd.Digest {
			return nil, fmt.Errorf("refusing %s: periodic sidecar %s drifted after apply", cmdName, sd.File)
		}
	}

	rep := &historyUndoReport{
		Command:     cmdName,
		DryRun:      dryRun,
		OpID:        j.OpID,
		JournalID:   filepath.Base(jp),
		Op:          j.Op,
		Month:       j.Month,
		RestoredIDs: []string{},
		DeletedIDs:  []string{},
	}
	for _, snap := range payload.Snapshots {
		if snap.Existed {
			rep.RestoredIDs = append(rep.RestoredIDs, snap.ID)
		} else {
			rep.DeletedIDs = append(rep.DeletedIDs, snap.ID)
		}
	}
	sort.Strings(rep.RestoredIDs)
	sort.Strings(rep.DeletedIDs)
	rep.Restored = len(rep.RestoredIDs)
	rep.Deleted = len(rep.DeletedIDs)

	if dryRun {
		rep.Note = "dry run: drift checks passed; no state was written and undo journal was not consumed"
		return rep, nil
	}

	if uerr := history.MarkUndoJournalUndoing(hs, jp, j); uerr != nil {
		return nil, fmt.Errorf("mark undo journal undoing: %w", uerr)
	}

	now := time.Now().UTC()
	atStr := now.Format(time.RFC3339)
	touched := make([]string, 0, len(payload.Snapshots))
	deletedSet := make(map[string]bool)
	var evs []entry.Event

	st.Lock()
	for _, snap := range payload.Snapshots {
		touched = append(touched, snap.ID)
		if snap.Existed {
			cp := snap.Entry.Clone()
			if snap.Entry.Evidence != nil {
				cp.Evidence = slices.Clone(snap.Entry.Evidence)
			}
			st.PutNewEntry(cp)
			evs = append(evs, entry.Event{
				V:      entry.EventVersionV2,
				At:     atStr,
				Run:    cmdName,
				Kind:   entry.EvObserve,
				Entry:  snap.ID,
				Detail: cmdName + " restore",
				Patch:  entry.MarshalPatch(&entry.EventPatch{Entry: cp.Clone()}),
			})
		} else {
			delete(st.S.Entries, snap.ID)
			deletedSet[snap.ID] = true
		}
	}
	if len(touched) > 0 {
		st.MarkColdDirty(touched...)
	}
	if len(evs) > 0 {
		if aerr := st.AppendEvents(evs...); aerr != nil {
			st.Unlock()
			return nil, fmt.Errorf("append undo events: %w", aerr)
		}
	}
	if serr := st.Save(); serr != nil {
		st.Unlock()
		return nil, fmt.Errorf("save state after undo: %w", serr)
	}
	st.Unlock()

	if len(payload.SidecarSnapshots) > 0 {
		curateSnaps := make([]curate.PeriodicSidecarSnapshot, 0, len(payload.SidecarSnapshots))
		for _, ss := range payload.SidecarSnapshots {
			curateSnaps = append(curateSnaps, curate.PeriodicSidecarSnapshot{
				File:      ss.File,
				Existed:   ss.Existed,
				BeforeRaw: ss.Content,
			})
		}
		if rerr := curate.RestorePeriodicSidecars(dir, curateSnaps); rerr != nil {
			return nil, fmt.Errorf("restore periodic sidecars: %w", rerr)
		}
	} else if expectedOp == history.UndoOpReplay && len(deletedSet) > 0 {
		// Replay-undo: clean any periodic sidecar citations referencing entries
		// newly added by the replay that are now being removed.
		if _, serr := curate.ScrubPeriodicSidecarsTargeted(dir, nil, deletedSet); serr != nil {
			return nil, fmt.Errorf("clean periodic sidecars for undone replay entries: %w", serr)
		}
	}

	if cerr := history.ConsumeUndoJournal(hs, jp, j, now); cerr != nil {
		return nil, fmt.Errorf("consume undo journal: %w", cerr)
	}
	rep.Note = "restored pre-change snapshots, removed sealed payload, and marked undo journal consumed; run with the extension stopped"
	return rep, nil
}

// historyReplayUndoCmd: enkeep-memory history-replay-undo -state <dir> [-journal <name>] [-dry-run]
func historyReplayUndoCmd(args []string) error {
	fs := flag.NewFlagSet("history-replay-undo", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing state.json and history/undo/")
	journal := fs.String("journal", "", "optional journal filename inside history/undo/ (default: latest pending)")
	dryRun := fs.Bool("dry-run", false, "preview undo without writing state.json or consuming the journal")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir := strings.TrimSpace(*stateDir)
	if dir == "" {
		return fmt.Errorf("-state is required (the extension data directory)")
	}
	rep, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, *journal, *dryRun)
	if err != nil {
		return err
	}
	return printHistoryJSON(rep)
}

// --- history-queue-clean ---

type historyQueueCleanOptions struct {
	Apply   bool
	Compact bool
	Reason  string
	Chats   []string
	Era     string
	Before  string
}

type historyQueueCleanReport struct {
	Command        string `json:"command"`
	DryRun         bool   `json:"dry_run"`
	Apply          bool   `json:"apply"`
	Compact        bool   `json:"compact"`
	Reason         string `json:"reason,omitempty"`
	Era            string `json:"era,omitempty"`
	Before         string `json:"before,omitempty"`
	ChatsFilterCnt int    `json:"chats_filter_count,omitempty"`
	PendingBefore  int    `json:"pending_before"`
	PendingAfter   int    `json:"pending_after"`
	LinesBefore    int    `json:"lines_before"`
	SkippedCount   int    `json:"skipped_count"`
	CompactedLines int    `json:"compacted_lines"`
	Note           string `json:"note,omitempty"`
}

func runHistoryQueueClean(stateDir string, opts historyQueueCleanOptions) (*historyQueueCleanReport, error) {
	dir := strings.TrimSpace(stateDir)
	era := strings.TrimSpace(opts.Era)
	before := strings.TrimSpace(opts.Before)
	if before != "" {
		if _, err := time.Parse("2006-01-02", before); err != nil {
			return nil, fmt.Errorf("-before must be YYYY-MM-DD: %w", err)
		}
	}
	chatFilter := normalizeChatFilter(opts.Chats)
	hasFilter := len(chatFilter) > 0 || era != "" || before != ""
	if !hasFilter && !opts.Compact {
		return nil, fmt.Errorf("specify at least one filter (-chat, -era, -before) or -compact")
	}
	reason, err := validateQueueReason(opts.Reason)
	if err != nil {
		return nil, err
	}

	hs, err := history.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open history sidecar: %w", err)
	}
	var match func(history.QueueItem) bool
	if hasFilter {
		match = func(it history.QueueItem) bool {
			if len(chatFilter) > 0 && !chatMatchesFilter(it.Chat, chatFilter) {
				return false
			}
			if era != "" && it.Era != era {
				return false
			}
			if before != "" && (it.Day == "" || it.Day >= before) {
				return false
			}
			return true
		}
	}
	qrep, err := hs.TypedQueue().Clean(history.CleanQueueOptions{
		Apply:   opts.Apply,
		Compact: opts.Compact,
		Reason:  reason,
		Match:   match,
	})
	if err != nil {
		return nil, fmt.Errorf("clean queue: %w", err)
	}
	note := "dry run: queue.jsonl was not modified"
	if opts.Apply {
		note = "updated queue.jsonl durably"
	}
	return &historyQueueCleanReport{
		Command:        "history-queue-clean",
		DryRun:         !opts.Apply,
		Apply:          opts.Apply,
		Compact:        opts.Compact,
		Reason:         reason,
		Era:            era,
		Before:         before,
		ChatsFilterCnt: len(opts.Chats),
		PendingBefore:  qrep.PendingBefore,
		PendingAfter:   qrep.PendingAfter,
		LinesBefore:    qrep.LinesBefore,
		SkippedCount:   qrep.SkippedCount,
		CompactedLines: qrep.CompactedLines,
		Note:           note,
	}, nil
}

// historyQueueCleanCmd: enkeep-memory history-queue-clean -state <dir> [-apply] [-dry-run] [-reason <reason>] [-chat <chat_id>] [-era <era>] [-before YYYY-MM-DD] [-compact]
func historyQueueCleanCmd(args []string) error {
	fs := flag.NewFlagSet("history-queue-clean", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing the history/ sidecar")
	apply := fs.Bool("apply", false, "write skip/compaction changes to history/queue.jsonl")
	dryRun := fs.Bool("dry-run", false, "preview counts without modifying history/queue.jsonl (default)")
	reason := fs.String("reason", "operator_clean", "skip reason identifier (lowercase alnum, _ or -)")
	era := fs.String("era", "", "optional era filter (history|current) for skipping pending items")
	before := fs.String("before", "", "optional exclusive day filter (YYYY-MM-DD) for skipping pending items")
	compact := fs.Bool("compact", false, "compact terminal (acked/skipped) lines without dropping pending items")
	var chats stringListFlag
	fs.Var(&chats, "chat", "optional chat ID filter (repeatable or comma-separated)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkDryRunApplyConflict(fs, *dryRun, *apply); err != nil {
		return err
	}
	dir := strings.TrimSpace(*stateDir)
	if dir == "" {
		return fmt.Errorf("-state is required (the extension data directory)")
	}
	rep, err := runHistoryQueueClean(dir, historyQueueCleanOptions{
		Apply:   *apply,
		Compact: *compact,
		Reason:  *reason,
		Chats:   chats,
		Era:     *era,
		Before:  *before,
	})
	if err != nil {
		return err
	}
	return printHistoryJSON(rep)
}

// --- history-watermark-reset ---

type historyWatermarkResetOptions struct {
	Chats []string
	All   bool
	Apply bool
}

type historyWatermarkResetReport struct {
	Command        string   `json:"command"`
	DryRun         bool     `json:"dry_run"`
	Apply          bool     `json:"apply"`
	All            bool     `json:"all"`
	ChatsBefore    int      `json:"chats_before"`
	ChatsAfter     int      `json:"chats_after"`
	ResetCount     int      `json:"reset_count"`
	ResetChats     []string `json:"reset_chats,omitempty"`
	ResetTruncated bool     `json:"reset_truncated,omitempty"`
	MissingChats   []string `json:"missing_chats,omitempty"`
	Note           string   `json:"note,omitempty"`
}

func runHistoryWatermarkReset(stateDir string, opts historyWatermarkResetOptions) (*historyWatermarkResetReport, error) {
	dir := strings.TrimSpace(stateDir)
	var cleanChats []string
	seen := make(map[string]bool)
	for _, c := range opts.Chats {
		c = strings.TrimSpace(c)
		if c != "" && !seen[c] {
			seen[c] = true
			cleanChats = append(cleanChats, c)
		}
	}
	if !opts.All && len(cleanChats) == 0 {
		return nil, fmt.Errorf("require either -chat <chat_id> or -all (refusing ambiguous watermark reset)")
	}
	if opts.All && len(cleanChats) > 0 {
		return nil, fmt.Errorf("conflicting flags: -all and -chat cannot both be set")
	}

	hs, err := history.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open history sidecar: %w", err)
	}
	wmStore := hs.Watermarks()
	cur, err := wmStore.Load()
	if err != nil {
		return nil, fmt.Errorf("load watermarks: %w", err)
	}
	rep := &historyWatermarkResetReport{
		Command:     "history-watermark-reset",
		DryRun:      !opts.Apply,
		Apply:       opts.Apply,
		All:         opts.All,
		ChatsBefore: len(cur),
	}

	var resetIDs []string
	var missingIDs []string
	next := make(map[string]history.ChatWatermark, len(cur))
	if opts.All {
		for k := range cur {
			resetIDs = append(resetIDs, k)
		}
	} else {
		for k, v := range cur {
			next[k] = v
		}
		for _, c := range cleanChats {
			if _, ok := cur[c]; ok {
				delete(next, c)
				resetIDs = append(resetIDs, c)
			} else {
				missingIDs = append(missingIDs, c)
			}
		}
	}
	sort.Strings(resetIDs)
	sort.Strings(missingIDs)
	rep.ResetCount = len(resetIDs)
	rep.ChatsAfter = len(next)
	if len(resetIDs) > maxReportedResetChats {
		rep.ResetChats = resetIDs[:maxReportedResetChats]
		rep.ResetTruncated = true
	} else if len(resetIDs) > 0 {
		rep.ResetChats = resetIDs
	}
	if len(missingIDs) > 0 {
		rep.MissingChats = missingIDs
	}

	if !opts.Apply {
		rep.Note = "dry run: watermark.json was not modified"
		return rep, nil
	}
	if err := wmStore.Save(next); err != nil {
		return nil, fmt.Errorf("save watermarks: %w", err)
	}
	rep.Note = "reset selected watermark(s) atomically; discovery will re-scan them on the next run"
	return rep, nil
}

// historyWatermarkResetCmd: enkeep-memory history-watermark-reset -state <dir> [-chat <chat_id>] [-all] [-apply] [-dry-run]
func historyWatermarkResetCmd(args []string) error {
	fs := flag.NewFlagSet("history-watermark-reset", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing the history/ sidecar")
	all := fs.Bool("all", false, "reset all chat watermarks in history/watermark.json")
	apply := fs.Bool("apply", false, "persist watermark removal atomically")
	dryRun := fs.Bool("dry-run", false, "preview reset counts without modifying history/watermark.json (default)")
	var chats stringListFlag
	fs.Var(&chats, "chat", "chat ID to reset (repeatable or comma-separated)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkDryRunApplyConflict(fs, *dryRun, *apply); err != nil {
		return err
	}
	dir := strings.TrimSpace(*stateDir)
	if dir == "" {
		return fmt.Errorf("-state is required (the extension data directory)")
	}
	rep, err := runHistoryWatermarkReset(dir, historyWatermarkResetOptions{
		Chats: chats,
		All:   *all,
		Apply: *apply,
	})
	if err != nil {
		return err
	}
	return printHistoryJSON(rep)
}

// --- history-audit / history-audit-undo ---

type historyAuditOptions struct {
	Withdraw bool
	Apply    bool
	Journal  string
	Chats    []string
	Before   string
}

type historyAuditReport struct {
	Command             string         `json:"command"`
	Mode                string         `json:"mode"` // audit | withdraw
	DryRun              bool           `json:"dry_run"`
	ScannedEntries      int            `json:"scanned_entries"`
	HistoryEntries      int            `json:"history_entries"`
	MatchedEntries      int            `json:"matched_entries"`
	SkippedProtected    int            `json:"skipped_protected,omitempty"`
	ByCategory          map[string]int `json:"by_category"`
	ByFacet             map[string]int `json:"by_facet"`
	ByStatus            map[string]int `json:"by_status"`
	MatchedIDs          []string       `json:"matched_ids"`
	PureHistoryIDs      []string       `json:"pure_history_ids"`
	MixedEraIDs         []string       `json:"mixed_era_ids"`
	WithdrawnEntries    int            `json:"withdrawn_entries,omitempty"`
	WithdrawnIDs        []string       `json:"withdrawn_ids,omitempty"`
	TrimmedMixedEntries int            `json:"trimmed_mixed_entries,omitempty"`
	TrimmedMixedIDs     []string       `json:"trimmed_mixed_ids,omitempty"`
	TrimmedEvidence     int            `json:"trimmed_evidence,omitempty"`
	OpID                string         `json:"op_id,omitempty"`
	JournalID           string         `json:"journal_id,omitempty"`
	Note                string         `json:"note,omitempty"`
}

func classifyHistoryEvidenceRisks(histEvs []entry.Evidence) []string {
	cats := make(map[string]bool)
	speakers := make(map[string]bool)
	whos := make(map[string]bool)
	sawSelf := false
	sawOther := false
	for _, ev := range histEvs {
		if sp := strings.TrimSpace(ev.Speaker); sp != "" {
			speakers[strings.ToLower(sp)] = true
		}
		if w := strings.TrimSpace(ev.Who); w != "" {
			whos[w] = true
			if w == entry.WhoSelf {
				sawSelf = true
			} else if strings.HasPrefix(w, "person:") {
				sawOther = true
				cats["other_speaker"] = true
			}
		} else if ev.Role != "assistant" {
			cats["legacy_unverified_who"] = true
		}
		if ev.Reported || ev.Authority == entry.AuthReportedByOther {
			sawOther = true
			cats["other_speaker"] = true
		}
		if ev.Role == "other" {
			sawOther = true
		}
	}
	if len(speakers) > 1 || len(whos) > 1 || (sawSelf && sawOther) {
		cats["multi_speaker"] = true
	}
	out := make([]string, 0, len(cats))
	for k := range cats {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func withdrawCitationKey(entryID, ref, day string) string {
	return entryID + "\x00" + strings.TrimSpace(ref) + "\x00" + strings.TrimSpace(day)
}

func runHistoryAudit(stateDir string, opts historyAuditOptions) (*historyAuditReport, error) {
	dir := strings.TrimSpace(stateDir)
	before := strings.TrimSpace(opts.Before)
	if before != "" {
		if _, err := time.Parse("2006-01-02", before); err != nil {
			return nil, fmt.Errorf("-before must be YYYY-MM-DD: %w", err)
		}
	}
	chatFilter := normalizeChatFilter(opts.Chats)
	hasFilter := len(chatFilter) > 0 || before != ""

	st, err := store.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open state: %w", err)
	}
	if opts.Withdraw && opts.Apply {
		if err := checkHistoryWriteGuards(st, "history-audit"); err != nil {
			return nil, err
		}
	}

	var hs *history.Store
	var resolvedJournalPath string
	if opts.Withdraw && opts.Apply {
		hs, err = history.Open(dir)
		if err != nil {
			return nil, fmt.Errorf("open history sidecar: %w", err)
		}
		if strings.TrimSpace(opts.Journal) != "" {
			resolvedJournalPath, err = history.ResolveUndoJournalPath(hs, opts.Journal)
			if err != nil {
				return nil, err
			}
		}
	}

	mode := "audit"
	dryRun := true
	if opts.Withdraw {
		mode = "withdraw"
		dryRun = !opts.Apply
	}

	rep := &historyAuditReport{
		Command:        "history-audit",
		Mode:           mode,
		DryRun:         dryRun,
		ByCategory:     map[string]int{},
		ByFacet:        map[string]int{},
		ByStatus:       map[string]int{},
		MatchedIDs:     []string{},
		PureHistoryIDs: []string{},
		MixedEraIDs:    []string{},
	}

	type withdrawAction struct {
		id         string
		pureDrop   bool
		origSnap   history.EntrySnapshot
		updatedEnt *entry.Entry
		frozeLeg   bool
		evRemoved  int
	}
	var actions []withdrawAction
	targetedCitations := make(map[string]bool)
	droppedIDs := make(map[string]bool)

	st.Lock()
	var pendingTombstones []entry.LineageTombstone
	if snap := st.LiveDelta().Snapshot(); snap != nil {
		pendingTombstones = snap.ActiveTombstones
	}
	ids := make([]string, 0, len(st.S.Entries))
	for id, e := range st.S.Entries {
		if e != nil {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)

	for _, id := range ids {
		e := st.S.Entries[id]
		rep.ScannedEntries++
		evs, evErr := st.S.EntryEvidenceStrict(e)
		if evErr != nil {
			st.Unlock()
			return nil, fmt.Errorf("read evidence for %s: %w", id, evErr)
		}
		var histIdx []int
		var histEvs []entry.Evidence
		var nonHistCount int
		for idx, ev := range evs {
			if ev.Era == entry.EraHistory {
				histIdx = append(histIdx, idx)
				histEvs = append(histEvs, ev)
			} else {
				nonHistCount++
			}
		}
		if len(histEvs) == 0 {
			continue
		}
		rep.HistoryEntries++

		hasDaily := entryHasDailyOwnership(e, evs)
		isProtected := isAuditProtectedEntry(st, e, pendingTombstones)
		isPure := nonHistCount == 0 && !hasDaily && !isProtected
		risks := classifyHistoryEvidenceRisks(histEvs)

		matchedIdx := make(map[int]bool)
		var matchedHistEvs []entry.Evidence
		for j, idx := range histIdx {
			ev := histEvs[j]
			if hasFilter {
				if len(chatFilter) > 0 && !chatMatchesFilter(ev.Ref, chatFilter) {
					continue
				}
				if before != "" && (ev.Day == "" || ev.Day >= before) {
					continue
				}
				matchedIdx[idx] = true
				matchedHistEvs = append(matchedHistEvs, ev)
			} else {
				if !opts.Withdraw || len(risks) > 0 {
					matchedIdx[idx] = true
					matchedHistEvs = append(matchedHistEvs, ev)
				}
			}
		}
		if hasFilter && len(matchedHistEvs) == 0 {
			continue
		}
		if opts.Withdraw && len(matchedHistEvs) == 0 {
			continue
		}

		rep.MatchedIDs = append(rep.MatchedIDs, id)
		if nonHistCount == 0 && !hasDaily {
			rep.PureHistoryIDs = append(rep.PureHistoryIDs, id)
			rep.ByCategory["pure_history"]++
		} else {
			rep.MixedEraIDs = append(rep.MixedEraIDs, id)
			rep.ByCategory["mixed_era"]++
		}
		if isProtected {
			rep.ByCategory["protected"]++
		}
		rep.ByFacet[string(e.Facet)]++
		rep.ByStatus[string(e.Status)]++
		if len(risks) == 0 {
			rep.ByCategory["verified_self"]++
		} else {
			for _, cat := range risks {
				rep.ByCategory[cat]++
			}
		}

		if !opts.Withdraw {
			continue
		}
		if isProtected {
			// P0-04: never delete or modify protected entries (user-edited,
			// pinned, retired/deleted, or tombstoned).
			rep.SkippedProtected++
			continue
		}

		for _, ev := range matchedHistEvs {
			targetedCitations[withdrawCitationKey(id, ev.Ref, ev.Day)] = true
		}

		pureDrop := isPure && len(matchedIdx) == len(evs)
		if pureDrop {
			fullEx, herr := st.HydrateEntryFullStrictLocked(id)
			if herr != nil {
				st.Unlock()
				return nil, fmt.Errorf("hydrate entry %s: %w", id, herr)
			}
			snap := fullEx.Clone()
			snap.Evidence = slices.Clone(evs)
			actions = append(actions, withdrawAction{
				id:       id,
				pureDrop: true,
				origSnap: history.EntrySnapshot{ID: id, Existed: true, Entry: snap},
			})
			droppedIDs[id] = true
			rep.WithdrawnIDs = append(rep.WithdrawnIDs, id)
			rep.TrimmedEvidence += len(evs)
			continue
		}

		fullEx, herr := st.HydrateEntryFullStrictLocked(id)
		if herr != nil {
			st.Unlock()
			return nil, fmt.Errorf("hydrate entry %s: %w", id, herr)
		}
		snap := fullEx.Clone()
		snap.Evidence = slices.Clone(evs)

		updated := fullEx.Clone()
		updated.Evidence = slices.Clone(evs)
		frozeLeg := false
		if updated.Claims == nil {
			if lc, lerr := entry.LegacyClaimsWithEvidence(updated, evs, entry.ClaimBirthChannel(updated)); lerr == nil {
				updated.Claims = lc
				frozeLeg = true
			}
		}
		keptEv := make([]entry.Evidence, 0, len(evs)-len(matchedIdx))
		removedHistCount := 0
		remainingHistCount := 0
		for idx, ev := range evs {
			if matchedIdx[idx] {
				removedHistCount++
				continue
			}
			if ev.Era == entry.EraHistory {
				remainingHistCount++
			}
			keptEv = append(keptEv, ev)
		}
		updated.Evidence = keptEv
		if updated.Claims != nil && updated.Claims.V >= 1 && updated.Claims.V <= entry.ClaimsVersion {
			if remainingHistCount == 0 {
				_, _ = updated.Claims.ForgetEra(entry.EraHistory)
			}
			updated.Claims.SetSeen(updated.Evidence)
		}
		actions = append(actions, withdrawAction{
			id:         id,
			pureDrop:   false,
			origSnap:   history.EntrySnapshot{ID: id, Existed: true, Entry: snap},
			updatedEnt: updated,
			frozeLeg:   frozeLeg,
			evRemoved:  removedHistCount,
		})
		rep.TrimmedMixedIDs = append(rep.TrimmedMixedIDs, id)
		rep.TrimmedEvidence += removedHistCount
	}

	sort.Strings(rep.MatchedIDs)
	sort.Strings(rep.PureHistoryIDs)
	sort.Strings(rep.MixedEraIDs)
	sort.Strings(rep.WithdrawnIDs)
	sort.Strings(rep.TrimmedMixedIDs)
	rep.MatchedEntries = len(rep.MatchedIDs)
	rep.WithdrawnEntries = len(rep.WithdrawnIDs)
	rep.TrimmedMixedEntries = len(rep.TrimmedMixedIDs)

	if !opts.Withdraw || !opts.Apply {
		st.Unlock()
		if opts.Withdraw {
			rep.Note = "dry run: withdrawal preview only; state.json was not modified"
		} else {
			rep.Note = "read-only audit: counts and entry IDs only; no entry text or quotes emitted"
		}
		return rep, nil
	}

	if len(actions) == 0 {
		st.Unlock()
		rep.Note = "apply mode: no matching era=history entries to withdraw"
		return rep, nil
	}

	now := time.Now().UTC()
	if resolvedJournalPath == "" {
		resolvedJournalPath = history.DefaultUndoJournalPath(hs, "audit-withdraw", "era-history", now)
	}
	appliedIDs := make([]string, 0, len(actions))
	snaps := make([]history.EntrySnapshot, 0, len(actions))
	postDigests := make([]history.EntryDigest, 0, len(actions))
	for _, a := range actions {
		appliedIDs = append(appliedIDs, a.id)
		snaps = append(snaps, a.origSnap)
		if a.pureDrop {
			postDigests = append(postDigests, history.EntryDigest{ID: a.id, Existed: false})
			continue
		}
		dig, derr := history.ComputeEntryDigest(a.updatedEnt)
		if derr != nil {
			st.Unlock()
			return nil, fmt.Errorf("digest entry %s: %w", a.id, derr)
		}
		postDigests = append(postDigests, history.EntryDigest{ID: a.id, Existed: true, Digest: dig})
	}

	// Capture targeted periodic sidecar changes inside the sealed payload BEFORE committing.
	dropCit := func(c curate.PeriodicCitation) bool {
		if droppedIDs[c.EntryID] {
			return true
		}
		return c.Era == entry.EraHistory && targetedCitations[withdrawCitationKey(c.EntryID, c.Ref, c.Day)]
	}
	sidecarSnaps, scErr := curate.ScrubPeriodicSidecarsTargeted(dir, dropCit, droppedIDs)
	if scErr != nil {
		st.Unlock()
		return nil, fmt.Errorf("scrub periodic sidecars: %w", scErr)
	}
	var sealedSidecars []history.SidecarSnapshot
	var sidecarDigests []history.SidecarDigest
	for _, ss := range sidecarSnaps {
		sealedSidecars = append(sealedSidecars, history.SidecarSnapshot{
			File:    ss.File,
			Existed: ss.Existed,
			Content: ss.BeforeRaw,
		})
		dig := ""
		if ss.AfterExist {
			dig = history.ComputeBytesDigest(ss.AfterRaw)
		}
		sidecarDigests = append(sidecarDigests, history.SidecarDigest{
			File:    ss.File,
			Existed: ss.AfterExist,
			Digest:  dig,
		})
	}

	opID := history.NewUndoOpID("withdraw", now)
	journal := &history.UndoJournal{
		OpID:       opID,
		Op:         history.UndoOpWithdraw,
		StoreID:    history.ComputeStoreID(st.S.Installed, dir),
		CreatedAt:  now.Format(time.RFC3339Nano),
		AppliedIDs: appliedIDs,
	}
	payload := &history.UndoPayload{
		OpID:             opID,
		Snapshots:        snaps,
		SidecarSnapshots: sealedSidecars,
	}
	journalPath, jerr := history.CreatePreparedUndoJournal(hs, resolvedJournalPath, journal, payload)
	if jerr != nil {
		_ = curate.RestorePeriodicSidecars(dir, sidecarSnaps)
		st.Unlock()
		return nil, fmt.Errorf("create prepared undo journal: %w", jerr)
	}

	atStr := now.Format(time.RFC3339)
	var evs []entry.Event
	for _, a := range actions {
		if a.pureDrop {
			delete(st.S.Entries, a.id)
			continue
		}
		st.PutNewEntry(a.updatedEnt)
		p := &entry.EventPatch{KeepUpdated: true}
		if a.frozeLeg && a.updatedEnt.Claims != nil {
			p.ClSet = a.updatedEnt.Claims.Clone()
		} else if a.updatedEnt.Claims != nil {
			p.ClForget = []entry.ClaimForget{{Era: entry.EraHistory}}
		}
		if len(a.updatedEnt.Evidence) == 0 {
			p.EvClear = true
		} else {
			p.EvSet = slices.Clone(a.updatedEnt.Evidence)
		}
		evs = append(evs, entry.Event{
			V:      entry.EventVersionV2,
			At:     atStr,
			Run:    "history-audit-withdraw",
			Kind:   entry.EvObserve,
			Entry:  a.id,
			Detail: "history audit withdraw",
			Patch:  entry.MarshalPatch(p),
		})
	}
	st.MarkColdDirty(appliedIDs...)
	if len(evs) > 0 {
		if aerr := st.AppendEvents(evs...); aerr != nil {
			_ = curate.RestorePeriodicSidecars(dir, sidecarSnaps)
			st.Unlock()
			return nil, fmt.Errorf("append audit withdraw events: %w", aerr)
		}
	}
	if serr := st.Save(); serr != nil {
		_ = curate.RestorePeriodicSidecars(dir, sidecarSnaps)
		st.Unlock()
		return nil, fmt.Errorf("save state after audit withdraw: %w", serr)
	}
	st.Unlock()

	if cerr := history.CommitUndoJournal(hs, journalPath, journal, time.Now().UTC(), postDigests, sidecarDigests); cerr != nil {
		return nil, fmt.Errorf("commit undo journal: %w", cerr)
	}

	rep.OpID = opID
	rep.JournalID = filepath.Base(journalPath)
	rep.Note = "withdrew matched era=history entries/evidence with sealed pre-write undo journal; run with the extension stopped"
	return rep, nil
}

// historyAuditCmd: enkeep-memory history-audit -state <dir> [-withdraw] [-apply] [-dry-run] [-undo] [-journal <name>] [-chat <chat_id>] [-before YYYY-MM-DD]
func historyAuditCmd(args []string) error {
	fs := flag.NewFlagSet("history-audit", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing state.json")
	withdraw := fs.Bool("withdraw", false, "reversibly withdraw matched era=history entries/evidence (dry-run unless -apply)")
	apply := fs.Bool("apply", false, "write withdrawal changes to state.json with a pre-write undo journal (requires -withdraw)")
	dryRun := fs.Bool("dry-run", false, "preview without writing state.json")
	undo := fs.Bool("undo", false, "undo a previous history-audit -withdraw operation from its undo journal")
	journal := fs.String("journal", "", "optional journal filename inside history/undo/")
	before := fs.String("before", "", "optional exclusive day filter (YYYY-MM-DD) on era=history evidence")
	var chats stringListFlag
	fs.Var(&chats, "chat", "optional chat ID filter on era=history evidence (repeatable or comma-separated)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkDryRunApplyConflict(fs, *dryRun, *apply); err != nil {
		return err
	}
	dir := strings.TrimSpace(*stateDir)
	if dir == "" {
		return fmt.Errorf("-state is required (the extension data directory)")
	}
	if *undo {
		if *withdraw || *apply {
			return fmt.Errorf("conflicting flags: -undo cannot be combined with -withdraw or -apply")
		}
		rep, err := runHistoryUndo("history-audit-undo", history.UndoOpWithdraw, dir, *journal, *dryRun)
		if err != nil {
			return err
		}
		return printHistoryJSON(rep)
	}
	if *apply && !*withdraw {
		return fmt.Errorf("-apply requires -withdraw")
	}
	rep, err := runHistoryAudit(dir, historyAuditOptions{
		Withdraw: *withdraw,
		Apply:    *apply,
		Journal:  *journal,
		Chats:    chats,
		Before:   *before,
	})
	if err != nil {
		return err
	}
	return printHistoryJSON(rep)
}

// historyAuditUndoCmd: enkeep-memory history-audit-undo -state <dir> [-journal <name>] [-dry-run]
func historyAuditUndoCmd(args []string) error {
	fs := flag.NewFlagSet("history-audit-undo", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing state.json and history/undo/")
	journal := fs.String("journal", "", "optional journal filename inside history/undo/ (default: latest pending)")
	dryRun := fs.Bool("dry-run", false, "preview undo without writing state.json or consuming the journal")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir := strings.TrimSpace(*stateDir)
	if dir == "" {
		return fmt.Errorf("-state is required (the extension data directory)")
	}
	rep, err := runHistoryUndo("history-audit-undo", history.UndoOpWithdraw, dir, *journal, *dryRun)
	if err != nil {
		return err
	}
	return printHistoryJSON(rep)
}
