package kbhistory

// Anchor persistence is a compact snapshot line followed by append-only delta lines:
//
//	{"format":1,"source":"...","years":[...],"anchors":[...],...}\n
//	{"v":1,"updated_at":"...","years":[...],"anchors":[...]}\n
//	...
//
// A page save writes only the years whose small cursor/period state changed and the anchor merges from that page.
// When the delta area reaches historyAnchorCompactAfter, the next save atomically replaces the file with one fresh
// snapshot. A process or machine failure can leave a partial final line; loading ignores the unreadable tail without
// touching the file and asks the next writer to compact, because loading also happens before the import lock is held.
// The previous whole-file JSON (Format 0) is read as-is and rewritten once as a snapshot by the first save; there is
// no second write path afterwards.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

const (
	historyAnchorFormat       = 1
	historyAnchorDeltaVersion = 1
	// historyAnchorCompactAfter bounds the delta area, and therefore replay work and the bytes appended between
	// full snapshots. It is independent of the total number of anchors.
	historyAnchorCompactAfter int64 = 8 << 20
)

// historyAnchorDelta is one save's changes. Years are complete year/period records, keyed by Year on replay, so a
// cursor, hit count, split or completion flag is restored exactly. Anchors are merge operations, the same operation
// addAnchor applies in memory. Done and Since are small enough to repeat in every record.
type historyAnchorDelta struct {
	V         int                     `json:"v"`
	UpdatedAt time.Time               `json:"updated_at"`
	Done      bool                    `json:"done,omitempty"`
	Since     time.Time               `json:"since,omitzero"`
	LocalSeed *historyLocalAnchorSeed `json:"local_seed,omitempty"`
	Years     []historyAnchorYear     `json:"years,omitempty"`
	Anchors   []history.HistoryAnchor `json:"anchors,omitempty"`
}

// historyAnchorMeta is the non-anchor metadata of a snapshot record.
type historyAnchorMeta struct {
	Format    int
	Source    string
	Years     []historyAnchorYear
	Done      bool
	LocalSeed *historyLocalAnchorSeed
	Since     time.Time
	UpdatedAt time.Time
}

// historyAnchorSnapshot is the exact on-disk JSON shape of a Format 1 snapshot line.
type historyAnchorSnapshot struct {
	Format    int                     `json:"format,omitempty"`
	Source    string                  `json:"source"`
	Years     []historyAnchorYear     `json:"years"`
	Anchors   []history.HistoryAnchor `json:"anchors,omitempty"`
	Done      bool                    `json:"done,omitempty"`
	LocalSeed *historyLocalAnchorSeed `json:"local_seed,omitempty"`
	Since     time.Time               `json:"since,omitzero"`
	UpdatedAt time.Time               `json:"updated_at"`
}

func (c *historyAnchorsCache) compactThreshold() int64 {
	if c.compactAfter > 0 {
		return c.compactAfter
	}
	return historyAnchorCompactAfter
}

func unsupportedAnchorFormat(path string, format int) error {
	return fmt.Errorf("%s: unsupported anchor format %d", filepath.Base(path), format)
}

// streamAnchorFile streams a Format 1 append log or legacy Format 0 whole-file JSON document
// without loading the entire file into a single byte slice or holding every anchor in memory.
func streamAnchorFile(
	path string,
	onSnapshotMeta func(historyAnchorMeta),
	onDeltaMeta func(historyAnchorDelta),
	onAnchor func(history.HistoryAnchor),
) (deltaBytes int64, needsCompact bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return 0, false, err
	}
	fileSize := info.Size()

	br := bufio.NewReaderSize(f, 64*1024)
	dec := json.NewDecoder(br)

	tok, err := dec.Token()
	if err != nil {
		return 0, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return 0, false, fmt.Errorf("%s: expected JSON object", filepath.Base(path))
	}

	var meta historyAnchorMeta
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return 0, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return 0, false, fmt.Errorf("%s: expected object field name", filepath.Base(path))
		}
		switch key {
		case "format":
			if err := dec.Decode(&meta.Format); err != nil {
				return 0, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		case "source":
			if err := dec.Decode(&meta.Source); err != nil {
				return 0, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		case "years":
			if err := dec.Decode(&meta.Years); err != nil {
				return 0, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		case "done":
			if err := dec.Decode(&meta.Done); err != nil {
				return 0, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		case "local_seed":
			if err := dec.Decode(&meta.LocalSeed); err != nil {
				return 0, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		case "since":
			if err := dec.Decode(&meta.Since); err != nil {
				return 0, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		case "updated_at":
			if err := dec.Decode(&meta.UpdatedAt); err != nil {
				return 0, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		case "anchors":
			arrTok, err := dec.Token()
			if err != nil {
				return 0, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
			if arrTok == nil {
				continue // JSON null
			}
			if delim, ok := arrTok.(json.Delim); !ok || delim != '[' {
				return 0, false, fmt.Errorf("%s: expected anchors array", filepath.Base(path))
			}
			for dec.More() {
				var a history.HistoryAnchor
				if err := dec.Decode(&a); err != nil {
					return 0, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
				}
				onAnchor(a)
			}
			endTok, err := dec.Token()
			if err != nil {
				return 0, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
			if delim, ok := endTok.(json.Delim); !ok || delim != ']' {
				return 0, false, fmt.Errorf("%s: expected anchors array end", filepath.Base(path))
			}
		default:
			var discard json.RawMessage
			if err := dec.Decode(&discard); err != nil {
				return 0, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return 0, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return 0, false, fmt.Errorf("%s: expected object end", filepath.Base(path))
	}

	if meta.Format > historyAnchorFormat {
		return 0, false, unsupportedAnchorFormat(path, meta.Format)
	}
	onSnapshotMeta(meta)

	// Format 0 is a legacy complete (usually indented) JSON document; the first save rewrites it once as Format 1.
	if meta.Format != historyAnchorFormat {
		if _, err := dec.Token(); err != io.EOF {
			if err == nil {
				return 0, false, fmt.Errorf("%s: trailing data after legacy snapshot", filepath.Base(path))
			}
			return 0, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		return 0, true, nil
	}

	snapEnd := dec.InputOffset()
	if snapEnd >= fileSize {
		// Complete snapshot line with no trailing newline: accept its state and ask the next writer to compact.
		return 0, fileSize > 0, nil
	}
	if _, err := f.Seek(snapEnd, io.SeekStart); err != nil {
		return 0, false, err
	}
	lr := bufio.NewReaderSize(f, 64*1024)

	rest, readErr := lr.ReadBytes('\n')
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return 0, false, readErr
	}
	if len(bytes.TrimSpace(rest)) > 0 {
		// Unexpected trailing data on the snapshot line: treat as a damaged tail and ask the next writer to compact.
		return 0, true, nil
	}
	baseEnd := snapEnd + int64(len(rest))
	valid := baseEnd
	lastEndedWithNewline := len(rest) > 0 && rest[len(rest)-1] == '\n'

	if !errors.Is(readErr, io.EOF) {
		for {
			line, lerr := lr.ReadBytes('\n')
			if lerr != nil && !errors.Is(lerr, io.EOF) {
				return 0, false, lerr
			}
			if len(line) == 0 && errors.Is(lerr, io.EOF) {
				break
			}
			hasNL := len(line) > 0 && line[len(line)-1] == '\n'
			if len(bytes.TrimSpace(line)) > 0 {
				var d historyAnchorDelta
				if err := json.Unmarshal(line, &d); err != nil {
					// A partial final write ends at the last complete line. The same recovery is safe for a damaged
					// middle line: dropping later deltas only makes the next scan repeat pages and merge their anchors
					// again; no year state is advanced without its record.
					break
				}
				if d.V != historyAnchorDeltaVersion {
					return 0, false, fmt.Errorf("%s: unsupported anchor delta version %d", filepath.Base(path), d.V)
				}
				onDeltaMeta(d)
				for _, a := range d.Anchors {
					onAnchor(a)
				}
			}
			valid += int64(len(line))
			lastEndedWithNewline = hasNL
			if errors.Is(lerr, io.EOF) {
				break
			}
		}
	}

	if valid < fileSize || (fileSize > 0 && !lastEndedWithNewline) {
		// Never truncate here: this read also happens before the run lock is taken, while another process may be
		// appending. The next save holds the writer lock and atomically compacts the accepted state instead.
		needsCompact = true
	}
	deltaBytes = max(0, valid-baseEnd)
	return deltaBytes, needsCompact, nil
}

// readHistoryAnchors reads either the append log or a legacy whole-file JSON document with default LRU bounds.
func readHistoryAnchors(path, source string) (*historyAnchorsCache, error) {
	return readHistoryAnchorsWithLimits(path, source, defaultHistoryAnchorMaxEntries, defaultHistoryAnchorMaxBytes)
}

func readHistoryAnchorsWithLimits(path, source string, maxEntries int, maxBytes int64) (*historyAnchorsCache, error) {
	c := &historyAnchorsCache{
		Source:      source,
		Format:      historyAnchorFormat,
		backingPath: path,
		maxEntries:  maxEntries,
		maxBytes:    maxBytes,
		anchorIndex: make(map[historyAnchorKey]int),
		lru:         newAnchorChatLRU(),
	}
	evictedChats := make(map[string]bool)
	onEvict := func(chat string) {
		evictedChats[chat] = true
	}

	deltaBytes, needsCompact, err := streamAnchorFile(
		path,
		func(meta historyAnchorMeta) {
			c.Format = historyAnchorFormat
			c.Source = meta.Source
			c.Years = meta.Years
			c.Done = meta.Done
			c.LocalSeed = meta.LocalSeed
			c.Since = meta.Since
			c.UpdatedAt = meta.UpdatedAt
		},
		func(d historyAnchorDelta) {
			c.applyDeltaMeta(d)
		},
		func(a history.HistoryAnchor) {
			c.ingestLoadedAnchor(a, evictedChats, onEvict)
		},
	)
	if errors.Is(err, fs.ErrNotExist) {
		c.needsCompact = true
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	c.deltaBytes = deltaBytes
	c.needsCompact = needsCompact || c.deltaBytes >= c.compactThreshold()
	return c, nil
}

func loadHistoryAnchorsWithLimits(data, source string, maxEntries int, maxBytes int64) (*historyAnchorsCache, error) {
	c, err := readHistoryAnchorsWithLimits(historyAnchorsPath(data, source), source, maxEntries, maxBytes)
	if err != nil {
		return nil, err
	}
	c.savedYears = cloneHistoryAnchorYears(c.Years)
	c.pendingAnchors = nil
	c.pendingAnchorIndex = make(map[historyAnchorKey]int)
	return c, nil
}

// loadHistoryAnchorsSummary streams only metadata and distinct (chat, source) pairs without
// retaining anchors or message bodies, keeping periodic completion and job-snapshot polls tiny.
func loadHistoryAnchorsSummary(data, source string) (*historyAnchorsSummary, error) {
	path := historyAnchorsPath(data, source)
	s := &historyAnchorsSummary{
		Source: source,
		Format: historyAnchorFormat,
	}
	_, _, err := streamAnchorFile(
		path,
		func(meta historyAnchorMeta) {
			s.Format = historyAnchorFormat
			s.Source = meta.Source
			s.Years = meta.Years
			s.Done = meta.Done
			s.LocalSeed = meta.LocalSeed
			s.Since = meta.Since
			s.UpdatedAt = meta.UpdatedAt
		},
		func(d historyAnchorDelta) {
			s.Done = d.Done
			s.Since = d.Since
			s.UpdatedAt = d.UpdatedAt
			if d.LocalSeed != nil {
				cp := *d.LocalSeed
				s.LocalSeed = &cp
			}
			for _, y := range d.Years {
				i := slices.IndexFunc(s.Years, func(old historyAnchorYear) bool { return old.Year == y.Year })
				if i >= 0 {
					s.Years[i] = y
				} else {
					s.Years = append(s.Years, y)
				}
			}
			sort.SliceStable(s.Years, func(i, j int) bool { return s.Years[i].Year > s.Years[j].Year })
		},
		func(a history.HistoryAnchor) {
			s.recordChat(a.Chat, a.Source)
		},
	)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (c *historyAnchorsCache) applyDeltaMeta(d historyAnchorDelta) {
	c.Done = d.Done
	c.Since = d.Since
	c.UpdatedAt = d.UpdatedAt
	if d.LocalSeed != nil {
		cp := *d.LocalSeed
		c.LocalSeed = &cp
	}
	for _, y := range d.Years {
		i := slices.IndexFunc(c.Years, func(old historyAnchorYear) bool { return old.Year == y.Year })
		if i >= 0 {
			c.Years[i] = y
		} else {
			c.Years = append(c.Years, y)
		}
	}
	sort.SliceStable(c.Years, func(i, j int) bool { return c.Years[i].Year > c.Years[j].Year })
}

func (c *historyAnchorsCache) ingestLoadedAnchor(a history.HistoryAnchor, evictedChats map[string]bool, onEvict func(string)) {
	if a.Chat == "" || a.Position == "" {
		if !c.evicted {
			c.Anchors = append(c.Anchors, a)
		}
		return
	}
	c.recordChat(a.Chat, a.Source)
	if !c.evicted {
		k := historyAnchorKey{chat: a.Chat, position: a.Position}
		if i, ok := c.anchorIndex[k]; ok {
			mergeHistoryAnchor(&c.Anchors[i], a)
		} else {
			c.anchorIndex[k] = len(c.Anchors)
			c.Anchors = append(c.Anchors, a)
		}
		c.lru.merge(a, true)
		c.enforceBounds(onEvict)
		return
	}
	// Once eviction has occurred, never insert a partial bucket for a chat whose earlier anchors
	// were already evicted during this stream; an on-demand miss will reload all of its anchors.
	if evictedChats[a.Chat] {
		return
	}
	c.lru.merge(a, true)
	c.enforceBounds(onEvict)
}

func cloneHistoryAnchorYears(years []historyAnchorYear) map[int]historyAnchorYear {
	out := make(map[int]historyAnchorYear, len(years))
	for _, y := range years {
		y.Periods = append([]historyAnchorPeriod(nil), y.Periods...)
		out[y.Year] = y
	}
	return out
}

func historyAnchorPeriodEqual(a, b historyAnchorPeriod) bool {
	return a.CursorPeak == b.CursorPeak && a.Pages == b.Pages && a.Descending == b.Descending &&
		a.MinSeenAt.Equal(b.MinSeenAt) && a.MaxSeenAt.Equal(b.MaxSeenAt) &&
		a.Cursor == b.Cursor && a.Done == b.Done && a.Hits == b.Hits && a.Partial == b.Partial &&
		a.Since.Equal(b.Since) && a.Until.Equal(b.Until)
}

func historyAnchorYearEqual(a, b historyAnchorYear) bool {
	if a.Split != b.Split || a.Year != b.Year || a.Cursor != b.Cursor || a.Done != b.Done || a.Hits != b.Hits ||
		a.Partial != b.Partial || !a.Since.Equal(b.Since) || !a.Until.Equal(b.Until) ||
		len(a.Periods) != len(b.Periods) {
		return false
	}
	for i := range a.Periods {
		if !historyAnchorPeriodEqual(a.Periods[i], b.Periods[i]) {
			return false
		}
	}
	return true
}

func (c *historyAnchorsCache) changedYears() []historyAnchorYear {
	var out []historyAnchorYear
	for _, y := range c.Years {
		old, ok := c.savedYears[y.Year]
		if !ok || !historyAnchorYearEqual(old, y) {
			out = append(out, y)
		}
	}
	return out
}

func (c *historyAnchorsCache) clearPending() {
	c.pendingAnchors = nil
	c.pendingAnchorIndex = make(map[historyAnchorKey]int)
}

func appendSynced(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	n, werr := f.Write(raw)
	if werr == nil && n != len(raw) {
		werr = io.ErrShortWrite
	}
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

func saveHistoryAnchors(data, source string, c *historyAnchorsCache, now time.Time) error {
	c.UpdatedAt = now.UTC()
	path := historyAnchorsPath(data, source)
	c.backingPath = path
	if c.savedYears == nil {
		// A cache built in memory rather than loaded has no baseline; its first save must create the snapshot.
		c.needsCompact = true
	}
	if c.needsCompact || c.deltaBytes >= c.compactThreshold() {
		return compactHistoryAnchors(path, c)
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return compactHistoryAnchors(path, c)
		}
		return err
	}

	var seed *historyLocalAnchorSeed
	if c.LocalSeed != nil {
		cp := *c.LocalSeed
		seed = &cp
	}
	d := historyAnchorDelta{
		V:         historyAnchorDeltaVersion,
		UpdatedAt: c.UpdatedAt,
		Done:      c.Done,
		Since:     c.Since,
		LocalSeed: seed,
		Years:     c.changedYears(),
		Anchors:   c.pendingAnchors,
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := os.MkdirAll(Dir(data), 0o700); err != nil {
		return err
	}
	if err := appendSynced(path, raw); err != nil {
		// The append may have left a partial line. A retry in this process must replace the whole log rather than
		// append behind a damaged record; load performs the same truncation after a restart.
		c.needsCompact = true
		return err
	}

	n := int64(len(raw))
	c.writeBytes += n
	c.appendBytes += n
	c.maxAppendBytes = max(c.maxAppendBytes, n)
	c.deltaBytes += n
	c.savedYears = cloneHistoryAnchorYears(c.Years)
	c.clearPending()
	c.needsCompact = c.deltaBytes >= c.compactThreshold()
	c.enforceBounds(nil)
	return nil
}

func compactHistoryAnchors(path string, c *historyAnchorsCache) error {
	c.Format = historyAnchorFormat
	c.backingPath = path
	var raw []byte
	var err error
	if c.evicted {
		raw, err = marshalEvictedCompactionSnapshot(path, c)
	} else {
		raw, err = json.Marshal(c)
	}
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := writeFileAtomic(path, raw); err != nil {
		return err
	}
	n := int64(len(raw))
	c.writeBytes += n
	c.fullBytes += n
	c.fullWrites++
	c.deltaBytes = 0
	c.needsCompact = false
	c.savedYears = cloneHistoryAnchorYears(c.Years)
	c.clearPending()
	c.enforceBounds(nil)
	return nil
}

// marshalEvictedCompactionSnapshot rebuilds the full deduplicated Format 1 snapshot from the
// existing on-disk journal plus uncommitted pendingAnchors so evicted in-memory entries are
// never lost during compaction, without pinning the full anchor slice back onto c.
func marshalEvictedCompactionSnapshot(path string, c *historyAnchorsCache) ([]byte, error) {
	idx := make(map[historyAnchorKey]int)
	var all []history.HistoryAnchor
	merge := func(a history.HistoryAnchor) {
		if a.Chat == "" || a.Position == "" {
			all = append(all, a)
			return
		}
		k := historyAnchorKey{chat: a.Chat, position: a.Position}
		if i, ok := idx[k]; ok {
			mergeHistoryAnchor(&all[i], a)
			return
		}
		idx[k] = len(all)
		all = append(all, a)
	}
	_, _, err := streamAnchorFile(
		path,
		func(historyAnchorMeta) {},
		func(historyAnchorDelta) {},
		merge,
	)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, a := range c.pendingAnchors {
		sanitizeHistoryAnchor(&a)
		merge(a)
	}
	snap := historyAnchorSnapshot{
		Format:    historyAnchorFormat,
		Source:    c.Source,
		Years:     c.Years,
		Anchors:   all,
		Done:      c.Done,
		LocalSeed: c.LocalSeed,
		Since:     c.Since,
		UpdatedAt: c.UpdatedAt,
	}
	return json.Marshal(snap)
}
