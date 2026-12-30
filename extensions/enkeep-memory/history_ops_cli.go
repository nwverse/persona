package main

// Repeatable, privacy-safe operational CLI commands for the History Lane:
//   - history-replay-undo: one-step undo of a replay-apply undo journal
//   - history-queue-clean: dry-run/apply filtered skip and terminal compaction
//   - history-watermark-reset: dry-run/apply per-chat or full watermark reset
//   - history-audit / history-audit-undo: read-only audit of era=history entries
//     with optional reversible -withdraw -apply and one-step undo.
//
// Every command prints structured JSON to stdout and NEVER prints rule bodies,
// chat text, evidence quotes, or raw model answers.

import (
	"flag"
	"fmt"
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

// --- history-replay-undo / history-audit-undo shared restore helper ---

type historyUndoReport struct {
	Command     string   `json:"command"`
	DryRun      bool     `json:"dry_run"`
	Journal     string   `json:"journal"`
	Op          string   `json:"op"`
	Month       string   `json:"month,omitempty"`
	Restored    int      `json:"restored"`
	Deleted     int      `json:"deleted"`
	RestoredIDs []string `json:"restored_ids"`
	DeletedIDs  []string `json:"deleted_ids"`
	Note        string   `json:"note,omitempty"`
}

func runHistoryUndo(cmdName, expectedOp, stateDir, journalPath string, dryRun bool) (*historyUndoReport, error) {
	dir := strings.TrimSpace(stateDir)
	hs, err := history.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open history sidecar: %w", err)
	}
	jp := strings.TrimSpace(journalPath)
	var j *history.UndoJournal
	if jp == "" {
		jp, j, err = history.LatestPendingUndoJournal(hs, expectedOp)
		if err != nil {
			return nil, fmt.Errorf("find pending undo journal: %w", err)
		}
	} else {
		j, err = history.ReadUndoJournal(jp)
		if err != nil {
			return nil, fmt.Errorf("read undo journal: %w", err)
		}
	}
	if j.Op != expectedOp {
		return nil, fmt.Errorf("%w: got %q, want %q", history.ErrUndoJournalOpMismatch, j.Op, expectedOp)
	}
	if strings.TrimSpace(j.UndoneAt) != "" {
		return nil, fmt.Errorf("%w: consumed at %s", history.ErrUndoJournalConsumed, j.UndoneAt)
	}

	st, err := store.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open state: %w", err)
	}
	if !dryRun {
		if err := checkHistoryWriteGuards(st, cmdName); err != nil {
			return nil, err
		}
	}

	rep := &historyUndoReport{
		Command:     cmdName,
		DryRun:      dryRun,
		Journal:     jp,
		Op:          j.Op,
		Month:       j.Month,
		RestoredIDs: []string{},
		DeletedIDs:  []string{},
	}
	for _, snap := range j.Snapshots {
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
		rep.Note = "dry run: no state was written and undo journal was not consumed"
		return rep, nil
	}

	now := time.Now().UTC()
	atStr := now.Format(time.RFC3339)
	touched := make([]string, 0, len(j.Snapshots))
	var evs []entry.Event

	st.Lock()
	for _, snap := range j.Snapshots {
		touched = append(touched, snap.ID)
		if snap.Existed {
			if snap.Entry == nil {
				continue
			}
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

	if merr := history.MarkUndoJournalConsumed(jp, j, now); merr != nil {
		return nil, fmt.Errorf("mark undo journal consumed: %w", merr)
	}
	rep.Note = "restored pre-change snapshots and marked undo journal consumed; run with the extension stopped"
	return rep, nil
}

// historyReplayUndoCmd: enkeep-memory history-replay-undo -state <dir> [-journal <path>] [-dry-run]
func historyReplayUndoCmd(args []string) error {
	fs := flag.NewFlagSet("history-replay-undo", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing state.json and history/undo/")
	journal := fs.String("journal", "", "optional path to a replay undo journal (default: latest pending)")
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
	reason := strings.TrimSpace(opts.Reason)
	if reason == "" {
		reason = "operator_clean"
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
	reason := fs.String("reason", "operator_clean", "skip reason recorded on skipped terminal events")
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
	UndoJournal         string         `json:"undo_journal,omitempty"`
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
		removeIdx  map[int]bool
		origSnap   history.EntrySnapshot
		updatedEnt *entry.Entry
		frozeLeg   bool
		evRemoved  int
	}
	var actions []withdrawAction

	st.Lock()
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

		isPure := nonHistCount == 0
		risks := classifyHistoryEvidenceRisks(histEvs)
		// Determine which history evidence rows match optional filters.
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
				// Without explicit filters, withdraw only targets risk-flagged rows;
				// read-only audit still counts and classifies every history entry.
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
		if isPure {
			rep.PureHistoryIDs = append(rep.PureHistoryIDs, id)
			rep.ByCategory["pure_history"]++
		} else {
			rep.MixedEraIDs = append(rep.MixedEraIDs, id)
			rep.ByCategory["mixed_era"]++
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
			// Mirror PurgeHistoryEraEntries: freeze legacy claims before stripping
			// era=history rows so birth-channel widening cannot occur.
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
			removeIdx:  matchedIdx,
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

	hs, herr := history.Open(dir)
	if herr != nil {
		st.Unlock()
		return nil, fmt.Errorf("open history sidecar: %w", herr)
	}
	now := time.Now().UTC()
	journalPath := strings.TrimSpace(opts.Journal)
	if journalPath == "" {
		journalPath = history.DefaultUndoJournalPath(hs, "audit-withdraw", "era-history", now)
	}
	appliedIDs := make([]string, 0, len(actions))
	snaps := make([]history.EntrySnapshot, 0, len(actions))
	for _, a := range actions {
		appliedIDs = append(appliedIDs, a.id)
		snaps = append(snaps, a.origSnap)
	}
	journal := &history.UndoJournal{
		Op:         history.UndoOpWithdraw,
		CreatedAt:  now.Format(time.RFC3339Nano),
		AppliedIDs: appliedIDs,
		Snapshots:  snaps,
	}
	if jerr := history.WriteUndoJournal(journalPath, journal); jerr != nil {
		st.Unlock()
		return nil, fmt.Errorf("write pre-write undo journal: %w", jerr)
	}

	atStr := now.Format(time.RFC3339)
	droppedIDs := make(map[string]bool)
	var evs []entry.Event
	for _, a := range actions {
		if a.pureDrop {
			delete(st.S.Entries, a.id)
			droppedIDs[a.id] = true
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
			st.Unlock()
			return nil, fmt.Errorf("append audit withdraw events: %w", aerr)
		}
	}
	if serr := st.Save(); serr != nil {
		st.Unlock()
		return nil, fmt.Errorf("save state after audit withdraw: %w", serr)
	}
	st.Unlock()

	if len(droppedIDs) > 0 {
		if serr := curate.ScrubPeriodicSidecarsForHistoryPurge(dir, droppedIDs); serr != nil {
			return nil, fmt.Errorf("scrub periodic sidecars: %w", serr)
		}
	}

	rep.UndoJournal = journalPath
	rep.Note = "withdrew matched era=history entries/evidence with pre-write undo journal; run with the extension stopped"
	return rep, nil
}

// historyAuditCmd: enkeep-memory history-audit -state <dir> [-withdraw] [-apply] [-dry-run] [-undo] [-journal <path>] [-chat <chat_id>] [-before YYYY-MM-DD]
func historyAuditCmd(args []string) error {
	fs := flag.NewFlagSet("history-audit", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing state.json")
	withdraw := fs.Bool("withdraw", false, "reversibly withdraw matched era=history entries/evidence (dry-run unless -apply)")
	apply := fs.Bool("apply", false, "write withdrawal changes to state.json with a pre-write undo journal (requires -withdraw)")
	dryRun := fs.Bool("dry-run", false, "preview without writing state.json")
	undo := fs.Bool("undo", false, "undo a previous history-audit -withdraw operation from its undo journal")
	journal := fs.String("journal", "", "optional undo journal path (for -withdraw -apply output or -undo input)")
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

// historyAuditUndoCmd: enkeep-memory history-audit-undo -state <dir> [-journal <path>] [-dry-run]
func historyAuditUndoCmd(args []string) error {
	fs := flag.NewFlagSet("history-audit-undo", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing state.json and history/undo/")
	journal := fs.String("journal", "", "optional path to an audit-withdraw undo journal (default: latest pending)")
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
