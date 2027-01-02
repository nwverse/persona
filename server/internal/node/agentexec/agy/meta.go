package agy

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agysubagent"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/promptnotice"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/transcript/diskindex"
)

// SessionMeta is a conversation's token usage and latest turn, with the background work and subagents its steps tell
// of. The zero value is a conversation that could not be read.
type SessionMeta struct {
	transcriptUsage
	background   BackgroundTasks
	subagents    agysubagent.Result
	completeRead bool
}

type transcriptUsage = agytranscript.AgyTranscriptUsage

// Usage returns the token usage and latest turn alone.
func (m SessionMeta) Usage() agytranscript.AgyTranscriptUsage { return m.transcriptUsage }

// Background returns the conversation's background tasks.
func (m SessionMeta) Background() BackgroundTasks { return m.background }

// Subagents returns the subagents the conversation started.
func (m SessionMeta) Subagents() agysubagent.Result { return m.subagents }

// CompleteRead reports whether the export was read to its end.
func (m SessionMeta) CompleteRead() bool { return m.completeRead }

// metaEntry is one export's metadata with the evidence it was read from.
type metaEntry struct {
	file    os.FileInfo
	notices os.FileInfo
	steered os.FileInfo
	retries os.FileInfo
	path    string
	meta    SessionMeta
	dirs    metaDirs

	needsFull bool // The turn depends on the full export even if it was missing.
	full      os.FileInfo
	fullInput *agytranscript.FullInputState
}

func (e *metaEntry) reusable(path string, info os.FileInfo, now time.Time) bool {
	return e != nil && info != nil && e.path == path && sameFile(info, e.file) && now.Sub(info.ModTime()) > time.Second &&
		(e.meta.background.NextExpiry().IsZero() || now.Before(e.meta.background.NextExpiry()))
}

func sameFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime() == b.ModTime()
}

// metaDirs records the data root and every directory below it down to the export's parent.
type metaDirs [5]os.FileInfo

// matches reports whether d and previous share identical directory inodes, modes, and ctimes.
func (d metaDirs) matches(previous metaDirs) bool {
	for i, info := range d {
		old := previous[i]
		if info == nil || old == nil || !os.SameFile(info, old) || info.Mode() != old.Mode() ||
			!diskindex.FileChangeTime(info).Equal(diskindex.FileChangeTime(old)) {
			return false
		}
	}
	return true
}

// metaFiles captures the stat probe results for a conversation's transcript and sidecar files.
type metaFiles struct {
	dirs                metaDirs
	file                os.FileInfo
	full                os.FileInfo
	notices             os.FileInfo
	steered             os.FileInfo
	retries             os.FileInfo
	path                string
	conversationMissing bool
}

// matches reports whether f's probed file matches path and info.
func (f metaFiles) matches(path string, info os.FileInfo) bool {
	return f.file != nil && info != nil && f.path == path && sameFile(f.file, info)
}

// otherTranscriptPath is the full export for the compact one, and the compact one for the full.
func otherTranscriptPath(path string) string {
	if path == agytranscript.FullTranscriptPath {
		return agytranscript.TranscriptPath
	}
	return agytranscript.FullTranscriptPath
}

// probeMetaFiles is a symlink-safe stat of the directory chain, the export and its sidecars, for fast revalidation of
// cached metadata. includeFull also stats the full export beside a compact one.
func probeMetaFiles(dir, conversation, preferred string, includeFull bool) metaFiles {
	if conversation == "" || conversation == "." || conversation == ".." ||
		strings.ContainsAny(conversation, "/\\") ||
		(runtime.GOOS != "darwin" && runtime.GOOS != "linux") || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir ||
		(preferred != agytranscript.TranscriptPath && preferred != agytranscript.FullTranscriptPath) {
		return metaFiles{}
	}
	var files metaFiles
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || diskindex.FileChangeTime(info).IsZero() {
		return metaFiles{}
	}
	files.dirs[0] = info
	parent := dir
	for i, component := range [...]string{"brain", conversation, ".system_generated", "logs"} {
		parent = filepath.Join(parent, component)
		info, err := os.Lstat(parent)
		if i < 2 && errors.Is(err, os.ErrNotExist) {
			return metaFiles{conversationMissing: true}
		}
		if err != nil || !info.IsDir() || diskindex.FileChangeTime(info).IsZero() {
			return metaFiles{}
		}
		files.dirs[i+1] = info
	}
	files.path = preferred
	info, err = os.Lstat(filepath.Join(parent, filepath.Base(files.path)))
	if errors.Is(err, os.ErrNotExist) {
		files.path = otherTranscriptPath(preferred)
		info, err = os.Lstat(filepath.Join(parent, filepath.Base(files.path)))
	}
	if err != nil || !info.Mode().IsRegular() {
		return metaFiles{}
	}
	files.file = info
	if includeFull && files.path == agytranscript.TranscriptPath {
		if fullInfo, err := os.Lstat(filepath.Join(parent, filepath.Base(agytranscript.FullTranscriptPath))); err == nil && fullInfo.Mode().IsRegular() {
			files.full = fullInfo
		}
	}
	if notices, err := os.Lstat(filepath.Join(dir, "brain", conversation, promptnotice.FileName)); err == nil && notices.Mode().IsRegular() {
		files.notices = notices
	}
	if steered, err := os.Lstat(filepath.Join(dir, "brain", conversation, agyinput.SteeredFileName)); err == nil && steered.Mode().IsRegular() {
		files.steered = steered
	}
	if retries, err := os.Lstat(filepath.Join(dir, "brain", conversation, agyinput.RetryFileName)); err == nil && retries.Mode().IsRegular() {
		files.retries = retries
	}
	return files
}

// metaKey is the cache key of a conversation's metadata: the full export has its own entry.
func metaKey(dir, conversation, rel string) string {
	base := filepath.Join(dir, conversation)
	if rel == agytranscript.FullTranscriptPath {
		return filepath.Join(base, rel)
	}
	return base
}

// ReadMeta reads the metadata of a conversation under the data directory dir from its rel export, or from the other
// export when that one is missing. An unchanged export answers from the cache.
func (l *Local) ReadMeta(dir, conversation string, now time.Time, rel string) (SessionMeta, bool) {
	if dir == "" || conversation == "" || !bgUUIDRe.MatchString(conversation) {
		return SessionMeta{}, false
	}
	key := metaKey(dir, conversation, rel)
	cached := l.cachedMeta(key)
	files := probeMetaFiles(dir, conversation, rel, cached != nil && cached.needsFull)
	if files.conversationMissing {
		l.forgetMissingMeta(key, cached, os.ErrNotExist)
		return SessionMeta{}, false
	}
	if cached.reusable(files.path, files.file, now) && (!cached.needsFull || agytranscript.SameExport(cached.full, files.full) && agytranscript.ExportReusable(files.full, now)) &&
		files.dirs.matches(cached.dirs) && agytranscript.SameExport(cached.notices, files.notices) && agytranscript.SameExport(cached.steered, files.steered) && agytranscript.SameExport(cached.retries, files.retries) {
		return cached.meta, true
	}
	return l.readMeta(dir, conversation, now, rel, key, cached, files)
}

func (l *Local) cachedMeta(key string) *metaEntry {
	cached, _ := l.metaGet(key)
	return cached
}

func (l *Local) forgetMissingMeta(key string, cached *metaEntry, err error) {
	if cached == nil || !errors.Is(err, os.ErrNotExist) {
		return
	}
	if current, _ := l.metaPeek(key); current == cached {
		l.metaDelete(key)
	}
	l.metaFoldCache().Delete(key)
}

func (l *Local) verifiedSnapshot(snapKey, rel string) *agytranscript.Parsed {
	snap, ok := l.snapshotPeek(snapKey)
	if !ok || snap == nil || snap.Files == nil {
		return nil
	}
	if p := snap.Primary; snap.Files.Source() == rel && p != nil && !p.UnverifiedAppend() {
		return p
	}
	if p := snap.Full; rel == agytranscript.FullTranscriptPath && p != nil && !p.UnverifiedAppend() {
		return p
	}
	return nil
}

func (e *metaEntry) fullUnchanged(root *os.Root, now time.Time, settled bool) bool {
	if !e.needsFull {
		return true
	}
	info, _ := root.Lstat(agytranscript.FullTranscriptPath)
	return agytranscript.SameExport(info, e.full) && (!settled || agytranscript.ExportReusable(info, now)) && e.fullInput.Unchanged(root, info, now)
}

func (l *Local) readMeta(dir, conversation string, now time.Time, rel, key string, cached *metaEntry, files metaFiles) (SessionMeta, bool) {
	folds := l.metaFoldCache()
	defer folds.LockKey(key)()
	cached = l.cachedMeta(key)
	root, err := agytranscript.Brain(dir, conversation)
	if err != nil {
		l.forgetMissingMeta(key, cached, err)
		return SessionMeta{}, false
	}
	defer root.Close()
	noticesFile, steeredFile, retriesFile := promptnotice.Stat(root), agyinput.StatSteered(root), agyinput.StatRetries(root)
	info, err := root.Stat(rel)
	if errors.Is(err, os.ErrNotExist) {
		rel = otherTranscriptPath(rel)
		info, err = root.Stat(rel)
	}
	if err != nil || !info.Mode().IsRegular() {
		l.forgetMissingMeta(key, cached, err)
		return SessionMeta{}, false
	}
	var dirs metaDirs
	if files.matches(rel, info) {
		dirs = files.dirs
	}
	reuseCached := func() (SessionMeta, bool) {
		if dirs[0] != nil {
			updated := *cached
			updated.dirs = dirs
			l.metaPut(key, &updated)
		}
		return cached.meta, true
	}
	sidecarsOK := cached != nil && agytranscript.SameExport(cached.notices, noticesFile) && agytranscript.SameExport(cached.steered, steeredFile) && agytranscript.SameExport(cached.retries, retriesFile)
	if cached.reusable(rel, info, now) && sidecarsOK && cached.fullUnchanged(root, now, true) {
		return reuseCached()
	}
	snapKey := filepath.Join(dir, conversation)
	steps, nextFold, completeRead, unchanged, err := agytranscript.ReadMetaExport(root, rel, info, conversation, folds.Get(key), l.verifiedSnapshot(snapKey, rel), now)
	if err != nil {
		return SessionMeta{}, false
	}
	folds.Put(key, nextFold)
	if unchanged && cached != nil && cached.path == rel && agytranscript.SameExport(info, cached.file) && sidecarsOK &&
		agytranscript.ExportReusable(noticesFile, now) && agytranscript.ExportReusable(steeredFile, now) && agytranscript.ExportReusable(retriesFile, now) &&
		(cached.meta.background.NextExpiry().IsZero() || now.Before(cached.meta.background.NextExpiry())) && cached.fullUnchanged(root, now, false) {
		return reuseCached()
	}
	steps = agytranscript.WithPromptNotices(root, agytranscript.PrepareInputs(steps, agyinput.ReadSteered(root), agyinput.ReadRetries(root)))
	usage := agytranscript.ExtractUsage(steps)
	var prevFull *agytranscript.FullInputState
	if cached != nil {
		prevFull = cached.fullInput
	}
	turnSteps, needsFull, fullFile, fullInput := agytranscript.PrepareTurnSteps(root, rel, conversation, steps, l.verifiedSnapshot(snapKey, agytranscript.FullTranscriptPath), prevFull, now)
	entry := &metaEntry{file: info, notices: noticesFile, steered: steeredFile, retries: retriesFile, path: rel, dirs: dirs, needsFull: needsFull, full: fullFile, fullInput: fullInput}
	usage.SetTurn(agytranscript.SummarizeTurn(turnSteps))
	usage.SetModTime(info.ModTime().UTC())
	usage.SetSize(info.Size())
	subs := agysubagent.Extract(conversation, agysubagent.StepsFromTranscript(steps), agysubagent.ExternalReader(root), now)
	meta := SessionMeta{transcriptUsage: usage, background: BackgroundAt(steps, conversation, dir, root, now), subagents: subs, completeRead: completeRead}
	ownUsageStrings(&meta.transcriptUsage)
	entry.meta = meta
	l.metaPut(key, entry)
	return meta, true
}

// ownUsageStrings detaches cached transcript summary strings from backing step buffers.
func ownUsageStrings(u *agytranscript.AgyTranscriptUsage) {
	u.SetFirst(strings.Clone(u.First()))
	u.SetSystemPrompt(strings.Clone(u.SystemPrompt()))
	turn := u.Turn()
	turn.SetLastText(strings.Clone(turn.LastText()))
	turn.SetActivity(strings.Clone(turn.Activity()))
	turn.SetActivityWords(strings.Clone(turn.ActivityWords()))
	turn.SetTurnError(strings.Clone(turn.TurnError()))
	u.SetTurn(turn)
}
