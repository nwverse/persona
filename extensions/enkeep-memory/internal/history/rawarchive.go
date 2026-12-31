package history

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
)

// RawEntry is one historical raw model answer packed into a monthly archive. The Text is
// the model response body (the same content the flat raw/<key> files hold for live days);
// metadata lets the history executor replay or audit without touching the KB.
type RawEntry struct {
	Key  string `json:"key"`
	Chat string `json:"chat,omitempty"`
	Day  string `json:"day"`
	At   string `json:"at,omitempty"`
	Step string `json:"step,omitempty"`
	// Prompt is the daily contract prompt version that produced this answer
	// (e.g. "daily/21"). Optional and omitempty: archive rows written before
	// this field existed decode with an empty Prompt; old lines are never rewritten.
	Prompt string `json:"prompt,omitempty"`
	Text   string `json:"text"`
	// Provenance (E2, daily/21) carries the same birth-context dimensions as the
	// live extraction input and the evidence stamping: system, space, workspace
	// and session class. Optional and omitempty: archive rows written before E2
	// have no block and decode with a nil pointer; replay only needs Key/Chat/Day/Text.
	Provenance *schema.Provenance `json:"provenance,omitempty"`
	// LineWho stores the privacy-filtered per-line speaker attribution map
	// (line N -> "self" | "person:<id>") verified at extraction time so zero-model
	// replay verifies fact evidence speakers identically without blindly trusting
	// model-returned speaker strings. Optional and omitempty so legacy archive
	// lines decode with nil and round-trip byte-for-byte unchanged.
	LineWho map[int]string `json:"line_who,omitempty"`
	// LineSpeaker stores the privacy-filtered actual input speaker label per line
	// number so zero-model replay restores the verified speaker label rather than
	// falling back to a model-claimed speaker string.
	LineSpeaker map[int]string `json:"line_speaker,omitempty"`
	// InputMeta snapshots the deduplicated chat/owner/known/who metadata tokens
	// actually sent to the model in this extraction so policy-change replays can
	// evaluate newly added privacy keywords or blocked senders against the exact
	// extraction-time metadata even after a chat/person/project is renamed or
	// removed. Optional and omitempty so legacy archive lines stay byte-identical.
	InputMeta []string `json:"input_meta,omitempty"`
	// VerifiedQuotes stores non-sensitive SHA-256 hex digests of (line, normalized
	// quote) pairs verified against LineBody during live extraction so zero-model
	// replay can confirm quote-to-line verification without storing raw line bodies.
	VerifiedQuotes []string `json:"verified_quotes,omitempty"`
	// PipelineVersion records the shared daily pipeline prompt+ruleset version
	// (e.g. "daily/25@rules/5") when this archive row was produced through
	// DailyPipeline (verify.Window + curate). Empty on legacy archives, which
	// continue to replay through ProjectUnitWithOptions (h3- IDs).
	PipelineVersion string `json:"pipeline_version,omitempty"`
	// VerifiedEntries stores the exact verify.Window + curate-verified entries
	// (preserving curate.EntryID, Era=history, Candidate, Count=0, cross-day
	// evidence rows, and Supply-added evidence rows) so zero-model replay
	// (shadow->pilot, crash recovery, and history-replay) restores the exact
	// verified projection without re-admitting rejected raw items or switching IDs.
	VerifiedEntries []*entry.Entry `json:"verified_entries,omitempty"`
	// SourceDays lists every contributing calendar day (YYYY-MM-DD, sorted unique)
	// from the composite pack and cross-day verified evidence rows so privacy policy
	// changes re-evaluate ALL contributing days fail-closed.
	SourceDays []string `json:"source_days,omitempty"`
	// SourceDayFingerprints maps each contributing calendar day (YYYY-MM-DD) in
	// SourceDays to its extraction-time canonical SHA-256 content fingerprint so
	// policy-change replays detect edited/drifted source days fail-closed (P0-2).
	SourceDayFingerprints map[string]string `json:"source_day_fingerprints,omitempty"`
	// SourceLineWho stores verified per-line speaker attribution keyed by
	// "YYYY-MM-DD#N" for cross-day evidence rows whose day differs from RawEntry.Day.
	SourceLineWho map[string]string `json:"source_line_who,omitempty"`
	// NonRealFiltered records how many hypothetical/quote/test/joke/fiction items
	// were filtered for this day so zero-model replays preserve accurate counts (P2-1).
	NonRealFiltered int `json:"non_real_filtered,omitempty"`
}

// ArchiveDigest returns a deterministic 32-hex SHA-256 revision digest binding
// an ExtractDoneRecord to the exact RawEntry written by the same extraction
// (key, timestamp, prompt, pipeline version, text, source days, and source-day
// fingerprints) so an older done marker can never vouch for a newer uncommitted
// RawEntry appended under the same ArchiveKey (R3-P0-1).
func ArchiveDigest(e RawEntry) string {
	h := sha256.New()
	writePart := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	writePart(e.Key)
	writePart(e.At)
	writePart(e.Prompt)
	writePart(e.PipelineVersion)
	writePart(e.Text)
	days := append([]string(nil), e.SourceDays...)
	sort.Strings(days)
	for _, d := range days {
		writePart("d:" + d)
	}
	if len(e.SourceDayFingerprints) > 0 {
		fpKeys := make([]string, 0, len(e.SourceDayFingerprints))
		for k := range e.SourceDayFingerprints {
			fpKeys = append(fpKeys, k)
		}
		sort.Strings(fpKeys)
		for _, k := range fpKeys {
			writePart("fp:" + k + "=" + e.SourceDayFingerprints[k])
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// MonthlyRawArchive appends historical raw answers to history/raw/YYYY-MM.jsonl.gz.
// Each Append writes a fresh, fully flushed gzip member at the file tail; gzip readers
// (Go's gzip.Reader with default multistream, and standard gzip tools) read the
// concatenated members transparently. This gives O(1) append without rewriting a whole
// month and avoids tens of thousands of small raw files for the history era.
type MonthlyRawArchive struct {
	dir string
	mu  sync.Mutex
	// writeMemberHook is an optional test seam that overrides writing+syncing
	// the compressed gzip member to f so write/sync failures and Truncate
	// rollback can be tested deterministically.
	writeMemberHook func(f *os.File, data []byte) error
}

// NewMonthlyRawArchive roots the archive under <historyRoot>/raw.
func NewMonthlyRawArchive(historyRoot string) (*MonthlyRawArchive, error) {
	dir := filepath.Join(historyRoot, "raw")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &MonthlyRawArchive{dir: dir}, nil
}

// NewMonthlyRawArchiveReadOnly roots a read-only archive handle under
// <historyRoot>/raw without creating directories on disk.
func NewMonthlyRawArchiveReadOnly(historyRoot string) *MonthlyRawArchive {
	return &MonthlyRawArchive{dir: filepath.Join(historyRoot, "raw")}
}

// Dir returns the archive directory.
func (a *MonthlyRawArchive) Dir() string { return a.dir }

func (a *MonthlyRawArchive) path(month string) (string, error) {
	if !validMonth(month) {
		return "", ErrBadMonth
	}
	return filepath.Join(a.dir, month+".jsonl.gz"), nil
}

// Append packs one entry into the month's gzip archive as a new member.
// Rejects uncompressed records exceeding maxLogLine (16 MiB) before touching
// disk, and truncates the archive back to its pre-append size on any write or
// sync failure so a partial gzip member can never corrupt the stream (P1-6).
func (a *MonthlyRawArchive) Append(month string, e RawEntry) error {
	p, err := a.path(month)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var line bytes.Buffer
	enc := json.NewEncoder(&line)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(e); err != nil {
		return err
	}
	if line.Len() > maxLogLine {
		return fmt.Errorf("history: raw archive record exceeds %d bytes (%d)", maxLogLine, line.Len())
	}
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	if _, err := gz.Write(line.Bytes()); err != nil {
		_ = gz.Close()
		return err
	}
	// Closing the member flushes its trailer into gzBuf so the file receives
	// one complete self-contained gzip member in a single write.
	if err := gz.Close(); err != nil {
		return err
	}
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	origSize := fi.Size()

	writeAndSync := func() error {
		if a.writeMemberHook != nil {
			return a.writeMemberHook(f, gzBuf.Bytes())
		}
		n, werr := f.Write(gzBuf.Bytes())
		if werr != nil {
			return werr
		}
		if n != gzBuf.Len() {
			return io.ErrShortWrite
		}
		return f.Sync()
	}
	if werr := writeAndSync(); werr != nil {
		// R3-P1-4: never silently discard rollback Truncate/Sync/Close errors.
		rollbackErr := errors.Join(f.Truncate(origSize), f.Sync(), f.Close())
		if rollbackErr != nil {
			return fmt.Errorf("%w (archive rollback failed: %v)", werr, rollbackErr)
		}
		return werr
	}
	return f.Close()
}

// hasValidGzipMemberAfter scans data[start:] for any complete, valid gzip
// member carrying a valid RawEntry JSON line. Used by RepairCorruptTail to
// distinguish genuine tail tears from mid-archive corruption (R3-P1-4).
func hasValidGzipMemberAfter(data []byte, start int64) (int64, bool) {
	if start < 0 || int(start) >= len(data) {
		return 0, false
	}
	for off := int(start); off+10 <= len(data); off++ {
		if data[off] != 0x1f || data[off+1] != 0x8b || data[off+2] != 0x08 {
			continue
		}
		rd := bytes.NewReader(data[off:])
		gz, err := gzip.NewReader(rd)
		if err != nil {
			continue
		}
		gz.Multistream(false)
		line, rerr := readLineBounded(bufio.NewReaderSize(gz, 64*1024))
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			_ = gz.Close()
			continue
		}
		if _, derr := io.Copy(io.Discard, gz); derr != nil {
			_ = gz.Close()
			continue
		}
		if cerr := gz.Close(); cerr != nil {
			continue
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var probe RawEntry
		if json.Unmarshal(trimmed, &probe) == nil && probe.Key != "" {
			return int64(off), true
		}
	}
	return 0, false
}

// RepairCorruptTail inspects a monthly gzip archive member-by-member and
// truncates ONLY a proven torn/corrupt trailing member back to the exact byte
// offset of the last intact gzip member, preserving all earlier valid members
// (P1-6 & R3-P1-4). If any valid gzip member exists after the corrupt offset
// (mid-archive corruption, e.g. valid A -> corrupt B -> valid C), it refuses
// destructive truncation and returns an error.
func (a *MonthlyRawArchive) RepairCorruptTail(month string) (bool, error) {
	p, err := a.path(month)
	if err != nil {
		return false, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) || len(data) == 0 {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var validEnd int64
	rd := bytes.NewReader(data)
	br := bufio.NewReader(rd)
	var gz *gzip.Reader
	for {
		consumed := int64(len(data)) - int64(rd.Len()) - int64(br.Buffered())
		if consumed >= int64(len(data)) {
			break
		}
		if gz == nil {
			gz, err = gzip.NewReader(br)
		} else {
			err = gz.Reset(br)
		}
		if err != nil {
			break
		}
		gz.Multistream(false)
		line, rerr := readLineBounded(bufio.NewReaderSize(gz, 64*1024))
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			break
		}
		// Drain member trailer / verify gzip CRC32 & ISIZE.
		if _, derr := io.Copy(io.Discard, gz); derr != nil {
			break
		}
		if cerr := gz.Close(); cerr != nil {
			break
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var probe RawEntry
			if uerr := json.Unmarshal(trimmed, &probe); uerr != nil {
				break
			}
		}
		validEnd = int64(len(data)) - int64(rd.Len()) - int64(br.Buffered())
	}
	if validEnd >= int64(len(data)) {
		return false, nil
	}
	// R3-P1-4: prove this is strictly a trailing tear, not mid-file corruption.
	if laterOff, hasLater := hasValidGzipMemberAfter(data, validEnd+1); hasLater {
		return false, fmt.Errorf("history: mid-archive corruption in %s at offset %d followed by valid member at offset %d; refusing destructive truncation", month, validEnd, laterOff)
	}
	if err := os.Truncate(p, validEnd); err != nil {
		return false, err
	}
	if rf, err := os.OpenFile(p, os.O_RDWR, 0o600); err == nil {
		if serr := rf.Sync(); serr != nil {
			_ = rf.Close()
			return true, serr
		}
		if cerr := rf.Close(); cerr != nil {
			return true, cerr
		}
	}
	return true, syncDir(a.dir)
}

// StreamMonth reads every entry of one month across all concatenated gzip members. A
// missing month is not an error.
func (a *MonthlyRawArchive) StreamMonth(month string, fn func(RawEntry) error) error {
	p, err := a.path(month)
	if err != nil {
		return err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open raw archive %s: %w", month, err)
	}
	defer gz.Close()
	br := bufio.NewReaderSize(gz, 256*1024)
	for {
		line, err := readLineBounded(br)
		// Process a final newline-less record before treating io.EOF as end-of-stream.
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var e RawEntry
				if err := json.Unmarshal(trimmed, &e); err != nil {
					return fmt.Errorf("decode raw archive %s line: %w", month, err)
				}
				if fnErr := fn(e); fnErr != nil {
					if errors.Is(fnErr, ErrStopStream) {
						return nil
					}
					return fnErr
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// Months returns the sorted list of months that have an archive file.
func (a *MonthlyRawArchive) Months() ([]string, error) {
	matches, err := filepath.Glob(filepath.Join(a.dir, "[0-9][0-9][0-9][0-9]-[0-9][0-9].jsonl.gz"))
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		base := filepath.Base(m)
		out = append(out, strings.TrimSuffix(base, ".jsonl.gz"))
	}
	sort.Strings(out)
	return out, nil
}

// CountMonth returns the number of packed entries in one month.
func (a *MonthlyRawArchive) CountMonth(month string) (int, error) {
	n := 0
	err := a.StreamMonth(month, func(RawEntry) error { n++; return nil })
	return n, err
}
