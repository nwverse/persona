package kb

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// One-time startup reconciliation of item metadata written before body_state
// and source signals existed. The pass only fills missing fields: it never
// removes signals, replaces an explicit body state, or rewrites newer source
// metadata. A versioned marker makes a clean pass scan once per store version.
const (
	legacyItemReconcileMarker  = ".item-metadata-reconciled"
	legacyItemReconcileVersion = 2

	legacyItemKeyMaxBytes   = 4 << 10
	legacyItemFieldMaxBytes = 1 << 20
	legacyItemMaxJSONDepth  = 512
)

// legacyItemReconcileKinds are the file-backed item kinds whose metadata this
// pass reconciles. Recordings, chats, people and projects use directories and
// their own metadata shapes.
var legacyItemReconcileKinds = []string{KindDoc, KindMeeting, KindEvent}

// ErrLegacyItemReconcile wraps the per-record errors of a failed pass. The
// completion marker stays absent so a later start retries the whole archive.
var ErrLegacyItemReconcile = errors.New("legacy item metadata reconciliation failed")

var errLegacyFieldTooLarge = errors.New("metadata field exceeds bound")

// legacyItemReconcileReport summarizes one pass. Skipped means the durable
// marker already covered this version, so no archive scan ran.
type legacyItemReconcileReport struct {
	Skipped       bool
	Scanned       int
	BodyStatesSet int
	AuthoredAdded int
	Writes        int
}

type legacyItemReconcileMarkerFile struct {
	Version     int       `json:"version"`
	CompletedAt time.Time `json:"completed_at"`
}

// ReconcileLegacyItemMetadata fills missing complete-body state and derives
// the authored signal for owner-proven legacy document records. It is safe to
// run repeatedly: a successful pass records a durable versioned marker, the
// scan streams each record with O(1) memory relative to body size, and every
// update rereads the current file under the item write lock before a
// conditional, field-preserving write.
func (e *Engine) ReconcileLegacyItemMetadata(ctx context.Context) (legacyItemReconcileReport, error) {
	var report legacyItemReconcileReport
	s := e.Store
	if s == nil || s.ReadOnly() {
		return report, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	markerPath := filepath.Join(s.Dir, legacyItemReconcileMarker)
	marker, ok, err := readLegacyItemReconcileMarker(markerPath)
	if err != nil {
		return report, fmt.Errorf("read %s marker: %w", legacyItemReconcileMarker, err)
	}
	if ok && marker.Version >= legacyItemReconcileVersion {
		report.Skipped = true
		return report, nil
	}

	var passErrs []error
	for _, kind := range legacyItemReconcileKinds {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		dir := filepath.Join(s.Dir, kind)
		dirInfo, statErr := os.Lstat(dir)
		if errors.Is(statErr, fs.ErrNotExist) {
			continue
		}
		if statErr != nil {
			passErrs = append(passErrs, statErr)
			continue
		}
		if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
			passErrs = append(passErrs, fmt.Errorf("%s dir: not a regular directory", kind))
			continue
		}
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			// The directory itself is unreadable: no item can be proven complete.
			passErrs = append(passErrs, err)
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") || filepath.Ext(name) != ".json" {
				continue
			}
			id := strings.TrimSuffix(name, ".json")
			if err := ctx.Err(); err != nil {
				return report, err
			}
			path := filepath.Join(dir, name)
			needsRepair, exists, probeErr := s.probeLegacyItemFile(ctx, kind, path)
			if probeErr != nil {
				if ctx.Err() != nil {
					return report, ctx.Err()
				}
				// Keep scanning siblings, but never claim completion while one
				// record is unreadable or malformed.
				passErrs = append(passErrs, fmt.Errorf("%s/%s: %w", kind, id, probeErr))
				continue
			}
			if !exists {
				continue
			}
			if !needsRepair {
				report.Scanned++
				continue
			}
			bodySet, authoredSet, err := s.reconcileLegacyItemFile(kind, name, id)
			if err != nil {
				// Keep scanning siblings, but never claim completion while one
				// record is unreadable or its write failed.
				passErrs = append(passErrs, fmt.Errorf("%s/%s: %w", kind, id, err))
				continue
			}
			report.Scanned++
			if bodySet {
				report.BodyStatesSet++
			}
			if authoredSet {
				report.AuthoredAdded++
			}
			if bodySet || authoredSet {
				report.Writes++
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	if len(passErrs) > 0 {
		return report, errors.Join(append([]error{ErrLegacyItemReconcile}, passErrs...)...)
	}

	nextMarker := legacyItemReconcileMarkerFile{Version: legacyItemReconcileVersion, CompletedAt: e.now().UTC()}
	if err := writeJSON(markerPath, nextMarker); err != nil {
		return report, fmt.Errorf("write %s marker: %w", legacyItemReconcileMarker, err)
	}
	return report, nil
}

// readLegacyItemReconcileMarker returns the marker when it is a regular file
// that parses cleanly with a positive version. Missing or malformed markers
// return ok=false so the pass runs again; symlink or permission errors fail.
func readLegacyItemReconcileMarker(path string) (legacyItemReconcileMarkerFile, bool, error) {
	raw, exists, err := readRegularFileStrict(path)
	if err != nil {
		return legacyItemReconcileMarkerFile{}, false, err
	}
	if !exists {
		return legacyItemReconcileMarkerFile{}, false, nil
	}
	var marker legacyItemReconcileMarkerFile
	if err := json.Unmarshal(raw, &marker); err != nil || marker.Version <= 0 {
		return legacyItemReconcileMarkerFile{}, false, nil
	}
	return marker, true, nil
}

// reconcileLegacyItemFile rereads one item under metaMu and applies only the
// missing fields the current content proves. The raw JSON object is the write
// base, so locked fields, provenance, content and every unknown key survive.
func (s *Store) reconcileLegacyItemFile(kind, fileName, id string) (bodySet, authoredSet bool, err error) {
	bodySet, authoredSet, wrote, err := s.writeLegacyItemReconcile(kind, fileName, id)
	if err != nil || !wrote {
		return bodySet, authoredSet, err
	}
	// Notify only after releasing the metadata lock: the change callback may
	// read the store itself, and putEntity follows the same lock ordering.
	s.notify(kind, id, "metadata")
	s.notifyContextPut(kind, id, nil, "", false)
	return bodySet, authoredSet, nil
}

func (s *Store) writeLegacyItemReconcile(kind, fileName, id string) (bodySet, authoredSet, wrote bool, err error) {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()

	path := filepath.Join(s.Dir, kind, fileName)
	rawBytes, exists, err := readRegularFileStrict(path)
	if err != nil {
		return false, false, false, err
	}
	if !exists {
		// Removed concurrently after enumeration: nothing to reconcile.
		return false, false, false, nil
	}
	rawBytes, err = s.openFileIfSealed(path, rawBytes)
	if err != nil {
		return false, false, false, err
	}
	s.legacyItemFullReads.Add(1)

	var current map[string]json.RawMessage
	if err := json.Unmarshal(rawBytes, &current); err != nil {
		return false, false, false, err
	}
	if current == nil {
		return false, false, false, errors.New("item JSON must be an object")
	}
	var it Item
	if err := json.Unmarshal(rawBytes, &it); err != nil {
		return false, false, false, err
	}
	if it.Kind == "" {
		it.Kind = kind
	}

	updates, clearTaggedAt := legacyItemReconcileUpdates(&it)
	if len(updates) == 0 && !clearTaggedAt {
		return false, false, false, nil
	}
	if s.legacyItemWriteFault != nil {
		if faultErr := s.legacyItemWriteFault(kind, id); faultErr != nil {
			return false, false, false, faultErr
		}
	}
	for key, value := range updates {
		rawValue, marshalErr := json.Marshal(value)
		if marshalErr != nil {
			return false, false, false, marshalErr
		}
		current[key] = rawValue
	}
	if clearTaggedAt {
		delete(current, "tagged_at")
	}
	if err := s.writeEntityJSON(kind, id, path, current); err != nil {
		return false, false, false, err
	}
	s.bumpMutationVersion()
	s.itemMeta.drop(path)
	if _, ok := updates["body_state"]; ok {
		bodySet = true
	}
	if _, ok := updates["signals"]; ok {
		authoredSet = true
	}
	return bodySet, authoredSet, true, nil
}

// legacyItemReconcileUpdates computes the additive metadata repairs one record
// needs and whether an unlocked item's stale tagged_at must be cleared after
// adding authored. It returns nil, false when the stored record already carries
// every field the pass could derive.
func legacyItemReconcileUpdates(it *Item) (map[string]any, bool) {
	updates := map[string]any{}
	clearTaggedAt := false
	// Stored non-blank content proves the complete body is present. An explicit
	// body_state (including a terminal failure state) is never replaced.
	if strings.TrimSpace(it.BodyState) == "" && strings.TrimSpace(it.Content) != "" {
		updates["body_state"] = kbwire.BodyComplete
		if it.BodyBytes <= 0 {
			updates["body_bytes"] = len(it.Content)
		}
	}
	if legacyItemOwnershipProven(it) && !slices.Contains(it.Signals, kbwire.SignalAuthored) {
		updates["signals"] = addSignalPreservingExisting(it.Signals, kbwire.SignalAuthored)
		// Match taggingSignalUpgrade: adding authored invalidates an unlocked stale
		// tag result so TagItems re-evaluates with owner evidence and score floor,
		// while locked items keep all tagging fields untouched.
		if !it.Locked && !it.TaggedAt.IsZero() {
			clearTaggedAt = true
		}
	}
	if len(updates) == 0 {
		return nil, false
	}
	return updates, clearTaggedAt
}

// addSignalPreservingExisting merges signal into existing, placing known
// signals in canonical rank order while keeping any unknown/future signals in
// their original relative order without dropping them.
func addSignalPreservingExisting(existing []string, signal string) []string {
	merged := make([]string, 0, len(existing)+1)
	merged = append(merged, existing...)
	if !slices.Contains(merged, signal) {
		merged = append(merged, signal)
	}
	out := kbwire.CanonicalSignals(merged)
	for _, s := range existing {
		if s == "" || slices.Contains(out, s) {
			continue
		}
		out = append(out, s)
	}
	if signal != "" && !slices.Contains(out, signal) {
		out = append(out, signal)
	}
	return out
}

// legacyItemOwnershipProven reports whether stored document metadata proves
// owner authorship: user writer/source records or connector personal document
// sources (personal drive or wiki entries). Other connector sources, extension
// writers, and non-document kinds do not establish document authorship.
func legacyItemOwnershipProven(it *Item) bool {
	if it == nil || it.Kind != KindDoc {
		return false
	}
	if it.Writer != nil && it.Writer.By == UserWriter {
		return true
	}
	if it.Source == UserWriter {
		return true
	}
	for _, ref := range it.Sources {
		channel := ref.Channel
		if channel == "" {
			channel = it.Source
		}
		if channel != larksyncwire.ConnectorID {
			continue
		}
		switch ref.Entry {
		case larksyncwire.EntryDrive, larksyncwire.EntryWiki:
			return true
		}
	}
	return false
}

type legacyItemProbe struct {
	kind            string
	bodyState       string
	source          string
	writer          *kbwire.DocWriter
	signals         []string
	sources         []kbwire.SourceRef
	contentNonBlank bool
}

// probeLegacyItemFile streams an item JSON file with O(1) memory relative to
// the body size when plaintext, or opens through BlobCodec when configured,
// validating JSON syntax and inspecting only the metadata needed to decide
// whether a conditional repair write is required.
func (s *Store) probeLegacyItemFile(ctx context.Context, kind, path string) (needsRepair, exists bool, err error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, false, nil
		}
		return false, false, err
	}
	if !info.Mode().IsRegular() {
		return false, false, &fs.PathError{Op: "read legacy item", Path: path, Err: errors.New("not a regular file")}
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, false, nil
		}
		return false, false, err
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil {
		return false, false, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(info, finfo) {
		return false, false, &fs.PathError{Op: "read legacy item", Path: path, Err: errors.New("not a regular file")}
	}

	var reader io.Reader = ctxReader{ctx: ctx, r: f}
	if codec, _ := s.blobCodecConfig(); codec != nil {
		raw, readErr := io.ReadAll(reader)
		if readErr != nil {
			return false, true, readErr
		}
		plain, openErr := s.openFileIfSealed(path, raw)
		if openErr != nil {
			return false, true, openErr
		}
		reader = bytes.NewReader(plain)
	}
	probe, err := scanLegacyItemJSON(ctx, bufio.NewReaderSize(reader, 4096))
	if errors.Is(err, errLegacyFieldTooLarge) {
		// Fall back to the full write-path reader so valid oversized metadata
		// never fails the scan while malformed files still surface as errors.
		return true, true, nil
	}
	if err != nil {
		return false, true, err
	}
	probeKind := probe.kind
	if probeKind == "" {
		probeKind = kind
	}
	probeItem := &Item{
		Kind:      probeKind,
		BodyState: probe.bodyState,
		Source:    probe.source,
		Writer:    probe.writer,
		Signals:   probe.signals,
		Sources:   probe.sources,
	}
	needBodyState := strings.TrimSpace(probe.bodyState) == "" && probe.contentNonBlank
	needAuthored := legacyItemOwnershipProven(probeItem) && !slices.Contains(probe.signals, kbwire.SignalAuthored)
	return needBodyState || needAuthored, true, nil
}

func scanLegacyItemJSON(ctx context.Context, r *bufio.Reader) (legacyItemProbe, error) {
	var probe legacyItemProbe
	if err := skipLegacyJSONSpace(r); err != nil {
		return probe, err
	}
	ch, err := r.ReadByte()
	if err != nil {
		return probe, err
	}
	if ch != '{' {
		return probe, errors.New("expected JSON object")
	}
	if err := skipLegacyJSONSpace(r); err != nil {
		return probe, err
	}
	next, err := r.Peek(1)
	if err != nil {
		return probe, err
	}
	if next[0] == '}' {
		_, _ = r.ReadByte()
		return probe, expectLegacyJSONEOF(r)
	}
	for {
		if err := ctx.Err(); err != nil {
			return probe, err
		}
		key, err := readLegacyJSONString(r, legacyItemKeyMaxBytes)
		if err != nil {
			return probe, err
		}
		if err := skipLegacyJSONSpace(r); err != nil {
			return probe, err
		}
		colon, err := r.ReadByte()
		if err != nil {
			return probe, err
		}
		if colon != ':' {
			return probe, errors.New("expected ':' after object key")
		}
		if err := skipLegacyJSONSpace(r); err != nil {
			return probe, err
		}
		switch key {
		case "kind":
			raw, err := readLegacyJSONValue(ctx, r, legacyItemFieldMaxBytes)
			if err != nil {
				return probe, err
			}
			var v string
			if err := json.Unmarshal(raw, &v); err != nil {
				return probe, err
			}
			probe.kind = v
		case "content":
			nonBlank, err := scanLegacyContentValue(ctx, r)
			if err != nil {
				return probe, err
			}
			probe.contentNonBlank = nonBlank
		case "body_state":
			raw, err := readLegacyJSONValue(ctx, r, legacyItemFieldMaxBytes)
			if err != nil {
				return probe, err
			}
			var v string
			if err := json.Unmarshal(raw, &v); err != nil {
				return probe, err
			}
			probe.bodyState = v
		case "source":
			raw, err := readLegacyJSONValue(ctx, r, legacyItemFieldMaxBytes)
			if err != nil {
				return probe, err
			}
			var v string
			if err := json.Unmarshal(raw, &v); err != nil {
				return probe, err
			}
			probe.source = v
		case "writer":
			raw, err := readLegacyJSONValue(ctx, r, legacyItemFieldMaxBytes)
			if err != nil {
				return probe, err
			}
			var v *kbwire.DocWriter
			if err := json.Unmarshal(raw, &v); err != nil {
				return probe, err
			}
			probe.writer = v
		case "signals":
			raw, err := readLegacyJSONValue(ctx, r, legacyItemFieldMaxBytes)
			if err != nil {
				return probe, err
			}
			var v []string
			if err := json.Unmarshal(raw, &v); err != nil {
				return probe, err
			}
			probe.signals = v
		case "sources":
			raw, err := readLegacyJSONValue(ctx, r, legacyItemFieldMaxBytes)
			if err != nil {
				return probe, err
			}
			var v []kbwire.SourceRef
			if err := json.Unmarshal(raw, &v); err != nil {
				return probe, err
			}
			probe.sources = v
		default:
			if err := skipLegacyJSONValue(ctx, r, 0); err != nil {
				return probe, err
			}
		}
		if err := skipLegacyJSONSpace(r); err != nil {
			return probe, err
		}
		sep, err := r.ReadByte()
		if err != nil {
			return probe, err
		}
		if sep == '}' {
			return probe, expectLegacyJSONEOF(r)
		}
		if sep != ',' {
			return probe, errors.New("expected ',' or '}' in JSON object")
		}
		if err := skipLegacyJSONSpace(r); err != nil {
			return probe, err
		}
	}
}

func expectLegacyJSONEOF(r *bufio.Reader) error {
	if err := skipLegacyJSONSpace(r); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	return errors.New("unexpected trailing JSON content")
}

func skipLegacyJSONSpace(r *bufio.Reader) error {
	for {
		b, err := r.ReadByte()
		if err != nil {
			return err
		}
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			return r.UnreadByte()
		}
	}
}

func readLegacyJSONString(r *bufio.Reader, limit int) (string, error) {
	b, err := r.ReadByte()
	if err != nil {
		return "", err
	}
	if b != '"' {
		return "", errors.New("expected JSON string")
	}
	var buf bytes.Buffer
	buf.WriteByte('"')
	for {
		c, err := r.ReadByte()
		if err != nil {
			return "", err
		}
		if buf.Len()+1 > limit {
			return "", errLegacyFieldTooLarge
		}
		buf.WriteByte(c)
		switch {
		case c == '"':
			var s string
			if err := json.Unmarshal(buf.Bytes(), &s); err != nil {
				return "", err
			}
			return s, nil
		case c == '\\':
			esc, err := r.ReadByte()
			if err != nil {
				return "", err
			}
			if buf.Len()+1 > limit {
				return "", errLegacyFieldTooLarge
			}
			buf.WriteByte(esc)
		case c < 0x20:
			return "", errItemContentJSON
		}
	}
}

// scanLegacyContentValue streams a JSON string or null for the "content" field without retaining it.
func scanLegacyContentValue(ctx context.Context, r *bufio.Reader) (bool, error) {
	b, err := r.ReadByte()
	if err != nil {
		return false, err
	}
	if b == 'n' {
		return false, expectLegacyLiteral(r, "ull")
	}
	if b != '"' {
		return false, errItemContentJSON
	}
	nonBlank := false
	steps := 0
	for {
		steps++
		if steps&0xFFFF == 0 {
			if err := ctx.Err(); err != nil {
				return false, err
			}
		}
		c, err := r.ReadByte()
		if err != nil {
			return false, err
		}
		switch {
		case c == '"':
			return nonBlank, nil
		case c == '\\':
			rn, err := readLegacyJSONEscape(r)
			if err != nil {
				return false, err
			}
			if !unicode.IsSpace(rn) {
				nonBlank = true
			}
		case c < 0x20:
			return false, errItemContentJSON
		case c < utf8.RuneSelf:
			if !asciiJSONSpace(c) {
				nonBlank = true
			}
		default:
			if err := r.UnreadByte(); err != nil {
				return false, err
			}
			rn, _, err := r.ReadRune()
			if err != nil {
				return false, err
			}
			if !unicode.IsSpace(rn) {
				nonBlank = true
			}
		}
	}
}

func readLegacyJSONEscape(r *bufio.Reader) (rune, error) {
	c, err := r.ReadByte()
	if err != nil {
		return 0, err
	}
	switch c {
	case '"', '\\', '/':
		return rune(c), nil
	case 'b':
		return '\b', nil
	case 'f':
		return '\f', nil
	case 'n':
		return '\n', nil
	case 'r':
		return '\r', nil
	case 't':
		return '\t', nil
	case 'u':
		r1, err := readLegacyHex4(r)
		if err != nil {
			return 0, err
		}
		if utf16.IsSurrogate(r1) {
			if r1 >= 0xD800 && r1 <= 0xDBFF {
				peek, err := r.Peek(2)
				if err == nil && peek[0] == '\\' && peek[1] == 'u' {
					_, _ = r.Discard(2)
					r2, err := readLegacyHex4(r)
					if err != nil {
						return 0, err
					}
					if r2 >= 0xDC00 && r2 <= 0xDFFF {
						return utf16.DecodeRune(r1, r2), nil
					}
					return utf8.RuneError, nil
				}
			}
			return utf8.RuneError, nil
		}
		return r1, nil
	default:
		return 0, errItemContentJSON
	}
}

func readLegacyHex4(r *bufio.Reader) (rune, error) {
	var raw [4]byte
	if _, err := io.ReadFull(r, raw[:]); err != nil {
		return 0, errItemContentJSON
	}
	v, ok := hex4(raw[:])
	if !ok {
		return 0, errItemContentJSON
	}
	return v, nil
}

func expectLegacyLiteral(r *bufio.Reader, tail string) error {
	for i := 0; i < len(tail); i++ {
		b, err := r.ReadByte()
		if err != nil || b != tail[i] {
			if err != nil {
				return err
			}
			return errors.New("invalid JSON literal")
		}
	}
	return nil
}

// readLegacyJSONValue reads one complete JSON value into a bounded buffer for typed unmarshaling.
func readLegacyJSONValue(ctx context.Context, r *bufio.Reader, limit int) ([]byte, error) {
	var buf bytes.Buffer
	err := copyLegacyJSONValue(ctx, r, &buf, limit, 0)
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func copyLegacyJSONValue(ctx context.Context, r *bufio.Reader, dst *bytes.Buffer, limit, depth int) error {
	if depth > legacyItemMaxJSONDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	writeByte := func(b byte) error {
		if dst == nil {
			return nil
		}
		if dst.Len()+1 > limit {
			return errLegacyFieldTooLarge
		}
		return dst.WriteByte(b)
	}
	b, err := r.ReadByte()
	if err != nil {
		return err
	}
	switch b {
	case '"':
		if err := writeByte(b); err != nil {
			return err
		}
		steps := 0
		for {
			steps++
			if steps&0xFFFF == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			c, err := r.ReadByte()
			if err != nil {
				return err
			}
			if err := writeByte(c); err != nil {
				return err
			}
			switch {
			case c == '"':
				return nil
			case c == '\\':
				esc, err := r.ReadByte()
				if err != nil {
					return err
				}
				if err := writeByte(esc); err != nil {
					return err
				}
				switch esc {
				case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				case 'u':
					var hexBuf [4]byte
					if _, err := io.ReadFull(r, hexBuf[:]); err != nil {
						return errItemContentJSON
					}
					if _, ok := hex4(hexBuf[:]); !ok {
						return errItemContentJSON
					}
					for _, hb := range hexBuf {
						if err := writeByte(hb); err != nil {
							return err
						}
					}
				default:
					return errItemContentJSON
				}
			case c < 0x20:
				return errItemContentJSON
			}
		}
	case '{':
		if err := writeByte(b); err != nil {
			return err
		}
		if err := skipLegacyJSONSpace(r); err != nil {
			return err
		}
		next, err := r.Peek(1)
		if err != nil {
			return err
		}
		if next[0] == '}' {
			_, _ = r.ReadByte()
			return writeByte('}')
		}
		if next[0] != '"' {
			return errors.New("expected JSON object key")
		}
		for {
			if err := copyLegacyJSONValue(ctx, r, dst, limit, depth+1); err != nil {
				return err
			}
			if err := skipLegacyJSONSpace(r); err != nil {
				return err
			}
			colon, err := r.ReadByte()
			if err != nil {
				return err
			}
			if colon != ':' {
				return errors.New("expected ':' in JSON object")
			}
			if err := writeByte(':'); err != nil {
				return err
			}
			if err := skipLegacyJSONSpace(r); err != nil {
				return err
			}
			if err := copyLegacyJSONValue(ctx, r, dst, limit, depth+1); err != nil {
				return err
			}
			if err := skipLegacyJSONSpace(r); err != nil {
				return err
			}
			sep, err := r.ReadByte()
			if err != nil {
				return err
			}
			if err := writeByte(sep); err != nil {
				return err
			}
			if sep == '}' {
				return nil
			}
			if sep != ',' {
				return errors.New("expected ',' or '}' in JSON object")
			}
			if err := skipLegacyJSONSpace(r); err != nil {
				return err
			}
			peek, err := r.Peek(1)
			if err != nil {
				return err
			}
			if peek[0] != '"' {
				return errors.New("expected JSON object key")
			}
		}
	case '[':
		if err := writeByte(b); err != nil {
			return err
		}
		if err := skipLegacyJSONSpace(r); err != nil {
			return err
		}
		next, err := r.Peek(1)
		if err != nil {
			return err
		}
		if next[0] == ']' {
			_, _ = r.ReadByte()
			return writeByte(']')
		}
		for {
			if err := copyLegacyJSONValue(ctx, r, dst, limit, depth+1); err != nil {
				return err
			}
			if err := skipLegacyJSONSpace(r); err != nil {
				return err
			}
			sep, err := r.ReadByte()
			if err != nil {
				return err
			}
			if err := writeByte(sep); err != nil {
				return err
			}
			if sep == ']' {
				return nil
			}
			if sep != ',' {
				return errors.New("expected ',' or ']' in JSON array")
			}
			if err := skipLegacyJSONSpace(r); err != nil {
				return err
			}
		}
	case 't':
		if err := writeByte(b); err != nil {
			return err
		}
		if err := expectLegacyLiteral(r, "rue"); err != nil {
			return err
		}
		for _, c := range []byte("rue") {
			if err := writeByte(c); err != nil {
				return err
			}
		}
		return nil
	case 'f':
		if err := writeByte(b); err != nil {
			return err
		}
		if err := expectLegacyLiteral(r, "alse"); err != nil {
			return err
		}
		for _, c := range []byte("alse") {
			if err := writeByte(c); err != nil {
				return err
			}
		}
		return nil
	case 'n':
		if err := writeByte(b); err != nil {
			return err
		}
		if err := expectLegacyLiteral(r, "ull"); err != nil {
			return err
		}
		for _, c := range []byte("ull") {
			if err := writeByte(c); err != nil {
				return err
			}
		}
		return nil
	default:
		if b != '-' && (b < '0' || b > '9') {
			return fmt.Errorf("unexpected JSON token %q", b)
		}
		return copyLegacyJSONNumber(r, b, writeByte)
	}
}

func skipLegacyJSONValue(ctx context.Context, r *bufio.Reader, depth int) error {
	return copyLegacyJSONValue(ctx, r, nil, 0, depth)
}

func copyLegacyJSONNumber(r *bufio.Reader, first byte, writeByte func(byte) error) error {
	if err := writeByte(first); err != nil {
		return err
	}
	b := first
	if b == '-' {
		var err error
		b, err = r.ReadByte()
		if err != nil || b < '0' || b > '9' {
			return errors.New("invalid JSON number")
		}
		if err := writeByte(b); err != nil {
			return err
		}
	}
	if b != '0' {
		for {
			c, err := r.ReadByte()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if c >= '0' && c <= '9' {
				if err := writeByte(c); err != nil {
					return err
				}
				continue
			}
			if err := r.UnreadByte(); err != nil {
				return err
			}
			break
		}
	}
	c, err := r.ReadByte()
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	if c == '.' {
		if err := writeByte(c); err != nil {
			return err
		}
		digits := 0
		for {
			d, err := r.ReadByte()
			if errors.Is(err, io.EOF) {
				if digits == 0 {
					return errors.New("invalid JSON number fraction")
				}
				return nil
			}
			if err != nil {
				return err
			}
			if d >= '0' && d <= '9' {
				digits++
				if err := writeByte(d); err != nil {
					return err
				}
				continue
			}
			if digits == 0 {
				return errors.New("invalid JSON number fraction")
			}
			c = d
			break
		}
	}
	if c == 'e' || c == 'E' {
		if err := writeByte(c); err != nil {
			return err
		}
		next, err := r.ReadByte()
		if err != nil {
			return errors.New("invalid JSON number exponent")
		}
		if next == '+' || next == '-' {
			if err := writeByte(next); err != nil {
				return err
			}
			next, err = r.ReadByte()
			if err != nil {
				return errors.New("invalid JSON number exponent")
			}
		}
		if next < '0' || next > '9' {
			return errors.New("invalid JSON number exponent")
		}
		if err := writeByte(next); err != nil {
			return err
		}
		for {
			d, err := r.ReadByte()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if d >= '0' && d <= '9' {
				if err := writeByte(d); err != nil {
					return err
				}
				continue
			}
			return r.UnreadByte()
		}
	}
	return r.UnreadByte()
}
