package agy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/promptnotice"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/textlang"
)

// StepsHistory is the empty history of a conversation: its token names the projection, and a read appends the export's
// revision to it.
func StepsHistory(conversation string) agytranscript.AgyHistory {
	return *agytranscript.NewAgyHistory().SetToken("agy-pane:" + conversation + ":steps:context-resources-v3:lazy-media:checkpoints:wakes:file-links:full-text:tool-headers:projection-v5")
}

// Read returns a conversation's projected history, sharing the unadorned projection across the pane, its watch and the
// local RPC fallback; echo tags, tool views and external tool output are applied per call. previous is the file
// evidence of the caller's last read: an unchanged export answers an empty history with previous. One read at a time
// runs per stripe of conversations, and an export that changed under an append is read whole once.
func (l *Local) Read(store agytranscript.CheckpointStore, root *os.Root, key, conversation string, previous *agytranscript.PaneFiles) (agytranscript.AgyHistory, *agytranscript.PaneFiles, error) {
	mu := l.reads.For(conversation)
	mu.Lock()
	defer mu.Unlock()
	h, files, err := l.readSnapshot(store, root, key, conversation, previous, true)
	if errors.Is(err, agytranscript.ErrExportChanged) {
		return l.readSnapshot(store, root, key, conversation, previous, false)
	}
	return h, files, err
}

func (l *Local) readSnapshot(store agytranscript.CheckpointStore, root *os.Root, key, conversation string, previous *agytranscript.PaneFiles, allowAppend bool) (agytranscript.AgyHistory, *agytranscript.PaneFiles, error) {
	empty := StepsHistory(conversation)
	source := agytranscript.TranscriptPath
	info, err := root.Stat(source)
	fullFile, fullErr := root.Lstat(agytranscript.FullTranscriptPath)
	if errors.Is(err, os.ErrNotExist) {
		source = agytranscript.FullTranscriptPath
		info, err = fullFile, fullErr
		fullFile = nil
		empty.SetToken(empty.Token() + ":full-export")
	}
	if err != nil {
		l.forgetSnapshot(key)
		return empty, nil, err
	}
	if !info.Mode().IsRegular() {
		l.forgetSnapshot(key)
		return empty, nil, fmt.Errorf("%s is not a regular file", filepath.Base(source))
	}
	receiptsFile, _ := root.Lstat(agytranscript.WakeReceipts)
	if receiptsFile != nil && !receiptsFile.Mode().IsRegular() {
		receiptsFile = nil
	}
	noticesFile, steeredFile, retriesFile := promptnotice.Stat(root), agyinput.StatSteered(root), agyinput.StatRetries(root)
	if fullFile != nil && !fullFile.Mode().IsRegular() {
		fullFile = nil
	}
	screenErrs, screenVersion := l.screenErrs.Steps(conversation)
	files := agytranscript.NewPaneFiles(source, info, fullFile, receiptsFile, noticesFile, steeredFile, retriesFile, screenVersion)
	now := time.Now()
	if previous.Reusable(files, now) {
		return *agytranscript.NewAgyHistory(), previous, nil
	}

	revisionKey := key
	if source == agytranscript.FullTranscriptPath {
		revisionKey = filepath.Join(key, source)
	}
	cached, _ := l.snapshot(key)
	old, hasOld := l.revision(revisionKey)

	var lastPrimary, lastFull *agytranscript.Parsed
	var ckptSavedAt time.Time
	var ckptSavedSize int64
	if cached != nil && cached.Files.Source() == source {
		if cached.Files.Reusable(files, now) {
			return cached.History, cached.Files, nil
		}
		lastPrimary, lastFull, ckptSavedAt, ckptSavedSize = cached.Primary, cached.Full, cached.CkptSavedAt, cached.CkptSavedSize
	} else if cached != nil {
		l.forgetSnapshot(key)
	}
	if lastPrimary == nil && lastFull == nil {
		if p, f, cpRev := agytranscript.LoadCheckpoint(store, root, key, source, conversation, info, fullFile, now); p != nil {
			lastPrimary, lastFull = p, f
			if cpRev != nil {
				old, hasOld = *cpRev, true
			}
		}
	}
	primary, prefixChanged, primaryUnchanged, err := agytranscript.ReadExport(root, source, info, conversation, lastPrimary, old, now, allowAppend)
	if err != nil {
		return empty, nil, err
	}
	var full *agytranscript.Parsed
	var fullChecked, fullUnchanged bool
	if cached != nil && cached.Files.Source() == source && primaryUnchanged && cached.Files.ScreenVersion() == screenVersion &&
		agytranscript.SameExport(cached.Files.Primary(), files.Primary()) && agytranscript.SameExport(cached.Files.Full(), files.Full()) &&
		cached.Files.SameSettledSidecars(files, now) {
		switch {
		case fullFile == nil && cached.Full == nil:
			fullChecked, fullUnchanged = true, true
		case fullFile != nil && cached.Full == nil && !slices.ContainsFunc(primary.Fold().Steps(), agytranscript.NeedsFullText):
			fullChecked, fullUnchanged = true, true
		case fullFile != nil && cached.Full != nil:
			var fullErr error
			full, _, fullUnchanged, fullErr = agytranscript.ReadExport(root, agytranscript.FullTranscriptPath, fullFile, conversation, lastFull, *agytranscript.NewAgyRevision(), now, allowAppend)
			if fullErr == nil {
				fullChecked = true
			} else {
				full = nil
			}
		}
		if fullChecked && fullUnchanged {
			files.SetUnverifiedAppend(primary.UnverifiedAppend() || (full != nil && full.UnverifiedAppend()))
			l.commitSnapshot(key, snapshotEntry(files, primary, full, cached.History, ckptSavedAt, ckptSavedSize))
			return cached.History, files, nil
		}
	}
	steps := agytranscript.OwnSteps(primary.Fold().Steps())
	if !slices.ContainsFunc(steps, func(step agytranscript.AgyStep) bool { return step.Type() != "" }) && primary.HasData() {
		l.forgetSnapshot(key)
		return empty, nil, errors.New("unrecognized Antigravity transcript format")
	}
	rev := primary.Fold().Revision(primary.Length(), primary.DigestSum())
	if fullFile != nil && slices.ContainsFunc(steps, agytranscript.NeedsFullText) {
		if !fullChecked {
			full, _, _, err = agytranscript.ReadExport(root, agytranscript.FullTranscriptPath, fullFile, conversation, lastFull, *agytranscript.NewAgyRevision(), now, allowAppend)
		}
		if err != nil {
			files.SetFull(nil) // Retry the optional source on the next poll.
		} else if full != nil && agytranscript.RestoreFullText(steps, full.Fold().Steps(), rev.Steps()) {
			rev.SetFull(fullFile)
		}
	}
	files.SetUnverifiedAppend(primary.UnverifiedAppend() || (full != nil && full.UnverifiedAppend()))
	// errors Antigravity showed only on its screen, at the indexes its export skipped (agyscreenerror.go)
	steps = agytranscript.WithPromptNotices(root, agytranscript.WithScreenErrors(agytranscript.PrepareInputs(steps, agyinput.ReadSteered(root), agyinput.ReadRetries(root)), screenErrs))

	if hasOld && old.Branch() == rev.Branch() {
		rev.SetRewrite(old.Rewrite())
		fullChanged := !agytranscript.SameExport(old.Full(), rev.Full()) || (rev.Full() != nil && full != lastFull)
		if (prefixChanged || fullChanged) && agytranscript.StepsRewritten(old.Steps(), rev.Steps()) {
			rev.SetRewrite(agytranscript.Digest(fmt.Sprintf("%s:%x", old.Rewrite(), rev.Hash())))
		}
	}
	receipts, stableReceipts := readWakeReceipts(root, receiptsFile)
	if !stableReceipts {
		files.SetReceipts(nil)
	}
	h := agytranscript.MapHistory(steps, info.ModTime(), receipts)
	textlang.MarkItems(h.Items())
	h.SetToken(historyToken(empty.Token(), rev.Branch(), rev.Native(), rev.Rewrite(), h.ObservedWakeRevision()))

	saveCkpt := agytranscript.ShouldSaveCheckpoint(ckptSavedAt, ckptSavedSize, info.Size(), files.UnverifiedAppend(), now)
	if saveCkpt {
		ckptSavedAt, ckptSavedSize = now, info.Size()
	}
	l.commitRead(revisionKey, rev, key, snapshotEntry(files, primary, full, h, ckptSavedAt, ckptSavedSize))
	if saveCkpt {
		agytranscript.SaveCheckpoint(store, root, key, source, conversation, info, primary, files.Full(), full, rev)
	}
	return h, files, nil
}

// snapshotEntry computes the decoded-memory charge of a read snapshot.
// A watch retains only file evidence, never a projection.
func snapshotEntry(files *agytranscript.PaneFiles, primary, full *agytranscript.Parsed, h agytranscript.AgyHistory, ckptSavedAt time.Time, ckptSavedSize int64) *paneSnapshot {
	var fullSize int64
	var fullStepsCap int
	if full != nil {
		fullSize, fullStepsCap = full.File().Size(), cap(full.Fold().Steps())
	}
	weight := snapshotWeight(primary.File().Size(), cap(primary.Fold().Steps()), cap(h.Items()), fullSize, fullStepsCap, full != nil)
	return &paneSnapshot{
		Files:         files,
		Primary:       primary,
		Full:          full,
		History:       h,
		Weight:        weight,
		CkptSavedAt:   ckptSavedAt,
		CkptSavedSize: ckptSavedSize,
	}
}

// readWakeReceipts reads the line-delimited wake receipt sidecar file, reporting whether the file identity remained stable.
func readWakeReceipts(root *os.Root, receiptsFile os.FileInfo) (receipts map[string]bool, stable bool) {
	if receiptsFile == nil {
		return nil, true
	}
	data, readErr := root.ReadFile(agytranscript.WakeReceipts)
	latest, statErr := root.Lstat(agytranscript.WakeReceipts)
	stable = readErr == nil && statErr == nil && agytranscript.SameExport(receiptsFile, latest)
	if readErr == nil {
		receipts = make(map[string]bool)
		for row := range strings.SplitSeq(string(data), "\n") {
			if row = strings.TrimRight(row, "\r"); row != "" {
				receipts[row] = true
			}
		}
	}
	return receipts, stable
}

// historyToken appends revision and observed-wake suffixes onto the base history token.
func historyToken(base, branch, native, rewrite, wakeRev string) string {
	tok := base
	if branch != "" || native != "" || rewrite != "" {
		tok += ":" + branch + ":" + native + ":" + rewrite
	}
	if wakeRev != "" {
		tok += ":wake:" + wakeRev
	}
	return tok
}

// snapshotWeight estimates LRU memory weight for a primary and optional full Antigravity export snapshot.
func snapshotWeight(primaryBytes int64, primaryStepsCap, itemsCap int, fullBytes int64, fullStepsCap int, hasFull bool) int64 {
	weight := 2*primaryBytes + 1024*int64(primaryStepsCap+itemsCap)
	if hasFull {
		weight += 2*fullBytes + 1024*int64(fullStepsCap)
	}
	return weight
}
