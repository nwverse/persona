package kb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// writeLegacyItemJSON writes an item record the way older versions stored it:
// the caller supplies only the fields that existed before the current metadata.
func writeLegacyItemJSON(t *testing.T, st *Store, kind, id string, record map[string]any) {
	t.Helper()
	dir := filepath.Join(st.Dir, kind)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readLegacyItemRaw(t *testing.T, st *Store, kind, id string) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(st.Dir, kind, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("item %s/%s must stay valid JSON: %v", kind, id, err)
	}
	return out
}

func legacyItemBase(id, title, content string) map[string]any {
	return map[string]any{
		"kind":    KindDoc,
		"id":      id,
		"title":   title,
		"at":      "2026-11-02T08:00:00Z",
		"seen":    "2026-11-02T08:00:00Z",
		"content": content,
	}
}

// A legacy record with a stored body but no body_state gets "complete", and an
// owner-controlled document gets the authored signal the newer sources report.
func TestReconcileLegacyItemMetadataRepairsBodyAndAuthored(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	body := "Synthetic owner-written body with enough words to prove it is stored."

	owned := legacyItemBase("owned-doc", "Owned Note", body)
	owned["source"] = UserWriter
	owned["writer"] = map[string]any{"by": UserWriter, "sum": "sum-1", "at": "2026-11-02T08:00:00Z"}
	owned["locked"] = true
	owned["locked_fields"] = []string{"tags"}
	owned["provenance"] = map[string]any{"tags": map[string]any{"by": UserWriter, "at": "2026-11-02T08:00:00Z"}}
	writeLegacyItemJSON(t, st, KindDoc, "owned-doc", owned)

	writerOwned := legacyItemBase("writer-doc", "Writer Owned", body)
	writerOwned["source"] = "lark"
	writerOwned["writer"] = map[string]any{"by": UserWriter, "sum": "sum-2"}
	writeLegacyItemJSON(t, st, KindDoc, "writer-doc", writerOwned)

	other := legacyItemBase("other-doc", "Other Doc", body)
	other["source"] = "lark"
	writeLegacyItemJSON(t, st, KindDoc, "other-doc", other)

	meeting := map[string]any{
		"kind":    KindMeeting,
		"id":      "legacy-meeting",
		"title":   "Legacy Meeting",
		"content": "Synthetic meeting transcript body.",
	}
	writeLegacyItemJSON(t, st, KindMeeting, "legacy-meeting", meeting)

	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatalf("first pass: %v", err)
	}
	if rep.BodyStatesSet != 4 || rep.AuthoredAdded != 2 || rep.Writes != 4 {
		t.Fatalf("report = %+v, want 4 body states and 2 authored writes", rep)
	}

	for _, id := range []string{"owned-doc", "writer-doc", "other-doc"} {
		it, ok, strictErr := st.ItemStrict(KindDoc, id)
		if strictErr != nil {
			t.Fatalf("read docs/%s: %v", id, strictErr)
		}
		if !ok {
			t.Fatalf("missing docs/%s", id)
		}
		if it.BodyState != kbwire.BodyComplete {
			t.Fatalf("%s body_state = %q, want complete", id, it.BodyState)
		}
		if it.BodyBytes != len(body) {
			t.Fatalf("%s body_bytes = %d, want %d", id, it.BodyBytes, len(body))
		}
		if it.Content != body {
			t.Fatalf("%s content was changed", id)
		}
	}
	ownedIt, _, _ := st.ItemStrict(KindDoc, "owned-doc")
	if !slices.Contains(ownedIt.Signals, kbwire.SignalAuthored) {
		t.Fatalf("owned-doc signals = %v, want authored", ownedIt.Signals)
	}
	if !ownedIt.Locked || !slices.Equal(ownedIt.LockedFields, []string{"tags"}) {
		t.Fatalf("locked fields changed: locked=%v fields=%v", ownedIt.Locked, ownedIt.LockedFields)
	}
	if _, ok := ownedIt.Provenance["tags"]; !ok {
		t.Fatalf("provenance lost: %+v", ownedIt.Provenance)
	}
	if ownedIt.Writer == nil || ownedIt.Writer.By != UserWriter {
		t.Fatalf("writer lost: %+v", ownedIt.Writer)
	}
	otherIt, _, _ := st.ItemStrict(KindDoc, "other-doc")
	if len(otherIt.Signals) != 0 {
		t.Fatalf("unowned doc signals = %v, want none", otherIt.Signals)
	}
	meetingIt, ok, _ := st.ItemStrict(KindMeeting, "legacy-meeting")
	if !ok || meetingIt.BodyState != kbwire.BodyComplete {
		t.Fatalf("meeting body_state = %+v", meetingIt)
	}
}

// Rows that are already correct are not rewritten, and explicit newer metadata
// (body state, source signals, timestamps and ownership) is preserved.
func TestReconcileLegacyItemMetadataPreservesCorrectAndNewerRows(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}

	// Already correct: no write at all.
	correct := legacyItemBase("correct-doc", "Correct", "Complete stored body.")
	correct["body_state"] = kbwire.BodyComplete
	correct["body_bytes"] = len("Complete stored body.")
	correct["signals"] = []string{kbwire.SignalAuthored}
	correct["writer"] = map[string]any{"by": UserWriter}
	writeLegacyItemJSON(t, st, KindDoc, "correct-doc", correct)

	// Newer explicit body state and signals: neither is overwritten; the missing
	// authored signal is appended without removing the source's viewed signal.
	newer := legacyItemBase("newer-doc", "Newer", "Stored body.")
	newer["body_state"] = kbwire.BodyTruncated
	newer["signals"] = []string{kbwire.SignalViewed}
	newer["writer"] = map[string]any{"by": UserWriter}
	newer["modified_at"] = "2026-11-03T09:00:00Z"
	newer["body_source_updated_at"] = "2026-11-03T09:00:00Z"
	writeLegacyItemJSON(t, st, KindDoc, "newer-doc", newer)

	// An extension writer does not establish owner authorship.
	ext := legacyItemBase("ext-doc", "Extension", "Body.")
	ext["source"] = "synthetic-extension"
	ext["writer"] = map[string]any{"by": "ext:synthetic-extension"}
	writeLegacyItemJSON(t, st, KindDoc, "ext-doc", ext)

	// A record without a body cannot prove completeness, so its body_state stays
	// absent even though ownership evidence lets authored be derived.
	empty := map[string]any{
		"kind": KindDoc, "id": "empty-doc", "title": "Empty",
		"writer": map[string]any{"by": UserWriter},
	}
	writeLegacyItemJSON(t, st, KindDoc, "empty-doc", empty)

	var attempts []string
	st.legacyItemWriteFault = func(kind, id string) error {
		attempts = append(attempts, kind+"/"+id)
		return nil
	}
	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.BodyStatesSet != 1 {
		t.Fatalf("body states set = %d, want 1 (the extension-owned doc still has a stored body)", rep.BodyStatesSet)
	}
	if rep.AuthoredAdded != 2 || rep.Writes != 3 {
		t.Fatalf("report = %+v, want authored for newer and empty owner docs and one body repair", rep)
	}
	if slices.Contains(attempts, KindDoc+"/correct-doc") {
		t.Fatalf("already-correct row was rewritten: %v", attempts)
	}

	newerRaw := readLegacyItemRaw(t, st, KindDoc, "newer-doc")
	var state string
	if err := json.Unmarshal(newerRaw["body_state"], &state); err != nil || state != kbwire.BodyTruncated {
		t.Fatalf("explicit body_state overwritten: %q (%v)", state, err)
	}
	var signals []string
	if err := json.Unmarshal(newerRaw["signals"], &signals); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(signals, []string{kbwire.SignalAuthored, kbwire.SignalViewed}) {
		t.Fatalf("signals = %v, want canonical order [authored viewed]", signals)
	}
	if !strings.Contains(string(newerRaw["modified_at"]), "2026-11-03T09:00:00Z") {
		t.Fatalf("modified_at changed: %s", newerRaw["modified_at"])
	}
	if !strings.Contains(string(newerRaw["body_source_updated_at"]), "2026-11-03T09:00:00Z") {
		t.Fatalf("body_source_updated_at changed: %s", newerRaw["body_source_updated_at"])
	}
	if _, ok := newerRaw["content"]; !ok {
		t.Fatal("current content was dropped")
	}

	extIt, _, _ := st.ItemStrict(KindDoc, "ext-doc")
	if slices.Contains(extIt.Signals, kbwire.SignalAuthored) {
		t.Fatalf("extension-owned doc got authored: %v", extIt.Signals)
	}
	emptyIt, _, _ := st.ItemStrict(KindDoc, "empty-doc")
	if emptyIt.BodyState != "" {
		t.Fatalf("empty body got state %q, want none", emptyIt.BodyState)
	}
	if !slices.Contains(emptyIt.Signals, kbwire.SignalAuthored) {
		t.Fatalf("owner doc without body should still derive authored: %v", emptyIt.Signals)
	}
}

// A write failure leaves the completion marker absent; a later start retries,
// and records already repaired are not written again.
func TestReconcileLegacyItemMetadataWriteFailureRetriesWithoutDuplicateWrites(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	writeLegacyItemJSON(t, st, KindDoc, "first", legacyItemBase("first", "First", "First body."))
	writeLegacyItemJSON(t, st, KindDoc, "second", legacyItemBase("second", "Second", "Second body."))

	failFor := "docs/first"
	var calls []string
	st.legacyItemWriteFault = func(kind, id string) error {
		calls = append(calls, kind+"/"+id)
		if kind+"/"+id == failFor {
			return errors.New("synthetic write failure")
		}
		return nil
	}
	if _, err := e.ReconcileLegacyItemMetadata(context.Background()); err == nil {
		t.Fatal("expected the failed write to fail the pass")
	}
	if _, err := os.Stat(filepath.Join(st.Dir, legacyItemReconcileMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker must not be written after a failed pass, stat err=%v", err)
	}
	if it, ok, _ := st.ItemStrict(KindDoc, "second"); !ok || it.BodyState != kbwire.BodyComplete {
		t.Fatalf("second record should still be repaired after a sibling failure: %+v", it)
	}

	// Clear only the failure; keep the counting seam installed for the retry.
	failFor = ""
	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if rep.BodyStatesSet != 1 || rep.Writes != 1 {
		t.Fatalf("retry report = %+v, want only the failed record written", rep)
	}
	if it, ok, _ := st.ItemStrict(KindDoc, "first"); !ok || it.BodyState != kbwire.BodyComplete {
		t.Fatalf("first record not repaired on retry: %+v", it)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, legacyItemReconcileMarker)); err != nil {
		t.Fatalf("marker should exist after a clean retry: %v", err)
	}
	// The failed record was attempted twice; the successful sibling exactly once.
	if countCalls(calls, "docs/first") != 2 || countCalls(calls, "docs/second") != 1 {
		t.Fatalf("write attempts = %v", calls)
	}
}

func countCalls(calls []string, want string) int {
	n := 0
	for _, c := range calls {
		if c == want {
			n++
		}
	}
	return n
}

// A malformed or unreadable record is an explicit error, never a completed
// reconciliation; other records still converge.
func TestReconcileLegacyItemMetadataMalformedRecordIsExplicitError(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	writeLegacyItemJSON(t, st, KindDoc, "good", legacyItemBase("good", "Good", "Good body."))
	if err := os.WriteFile(filepath.Join(st.Dir, KindDoc, "broken.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err = e.ReconcileLegacyItemMetadata(context.Background())
	if err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("want an explicit error naming broken, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, legacyItemReconcileMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker must not be written with a malformed record: %v", err)
	}
	if it, _, _ := st.ItemStrict(KindDoc, "good"); it == nil || it.BodyState != kbwire.BodyComplete {
		t.Fatalf("good record should still be repaired: %+v", it)
	}

	// Repairing the corrupt file lets the next pass complete and mark success.
	writeLegacyItemJSON(t, st, KindDoc, "broken", legacyItemBase("broken", "Broken", "Fixed body."))
	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatalf("retry after repair: %v", err)
	}
	if rep.Writes != 1 {
		t.Fatalf("retry writes = %d, want 1 (the repaired file)", rep.Writes)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, legacyItemReconcileMarker)); err != nil {
		t.Fatalf("marker missing after clean pass: %v", err)
	}
}

// A current marker makes later starts skip the full scan entirely; records
// added or corrupted afterwards are not touched by the one-time pass.
func TestReconcileLegacyItemMetadataMarkerSkipsRescan(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	writeLegacyItemJSON(t, st, KindDoc, "legacy", legacyItemBase("legacy", "Legacy", "Body."))
	if _, err := e.ReconcileLegacyItemMetadata(context.Background()); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(st.Dir, legacyItemReconcileMarker)
	raw, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	var marker legacyItemReconcileMarkerFile
	if err := json.Unmarshal(raw, &marker); err != nil {
		t.Fatalf("marker is not versioned JSON: %v", err)
	}
	if marker.Version != legacyItemReconcileVersion {
		t.Fatalf("marker version = %d, want %d", marker.Version, legacyItemReconcileVersion)
	}
	if marker.CompletedAt.IsZero() {
		t.Fatal("marker lacks completion time")
	}

	// Simulate a restart with a fresh engine over the same directory.
	e2 := &Engine{Store: st}
	writeLegacyItemJSON(t, st, KindDoc, "late", legacyItemBase("late", "Late", "Late body."))
	if err := os.WriteFile(filepath.Join(st.Dir, KindDoc, "corrupt.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := e2.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatalf("marker must skip the scan even with a corrupt file: %v", err)
	}
	if !rep.Skipped || rep.Scanned != 0 || rep.Writes != 0 {
		t.Fatalf("report = %+v, want a zero-scan skip", rep)
	}
	// The marker file must not be rewritten (the pass did nothing).
	raw2, _ := os.ReadFile(markerPath)
	if string(raw2) != string(raw) {
		t.Fatalf("marker changed on a skipped run:\n%s\nvs\n%s", raw2, raw)
	}
}

// Once the marker is gone (or a fresh version asks for another pass), a repeat
// run finds nothing to write and never duplicates a signal or field.
func TestReconcileLegacyItemMetadataRepeatPassIsIdempotent(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	owned := legacyItemBase("doc", "Doc", "Body.")
	owned["source"] = UserWriter
	writeLegacyItemJSON(t, st, KindDoc, "doc", owned)
	if _, err := e.ReconcileLegacyItemMetadata(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(st.Dir, legacyItemReconcileMarker)); err != nil {
		t.Fatal(err)
	}
	var calls int
	st.legacyItemWriteFault = func(kind, id string) error {
		calls++
		return nil
	}
	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 || rep.Writes != 0 {
		t.Fatalf("repeat pass wrote %d times (report %+v)", calls, rep)
	}
	it, _, _ := st.ItemStrict(KindDoc, "doc")
	authored := 0
	for _, s := range it.Signals {
		if s == kbwire.SignalAuthored {
			authored++
		}
	}
	if authored != 1 {
		t.Fatalf("authored duplicated: %v", it.Signals)
	}
}

func TestLegacyItemReconcileMarkerVersion(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	markerPath := filepath.Join(st.Dir, legacyItemReconcileMarker)
	// An older version marker means the pass is due again.
	old := legacyItemReconcileMarkerFile{Version: legacyItemReconcileVersion - 1, CompletedAt: time.Now()}
	raw, _ := json.Marshal(old)
	if err := os.WriteFile(markerPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	writeLegacyItemJSON(t, st, KindDoc, "doc", legacyItemBase("doc", "Doc", "Body."))
	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Skipped || rep.Writes != 1 {
		t.Fatalf("older marker should rerun the pass, report=%+v", rep)
	}
	// A future version marker is treated as already done by newer code.
	future := legacyItemReconcileMarkerFile{Version: legacyItemReconcileVersion + 1, CompletedAt: time.Now()}
	raw, _ = json.Marshal(future)
	if err := os.WriteFile(markerPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err = e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil || !rep.Skipped {
		t.Fatalf("future marker should skip: rep=%+v err=%v", rep, err)
	}
}

// Ensure the error message names every failing record (explicit, not silent).
func TestReconcileLegacyItemMetadataErrorJoinsIDs(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	for _, id := range []string{"bad-one", "bad-two"} {
		if err := os.WriteFile(filepath.Join(st.Dir, KindDoc, id+".json"), []byte("nope"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err = e.ReconcileLegacyItemMetadata(context.Background())
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, id := range []string{"bad-one", "bad-two"} {
		if !strings.Contains(err.Error(), id) {
			t.Fatalf("error %q missing %q", err.Error(), id)
		}
	}
	if !errors.Is(err, ErrLegacyItemReconcile) && !strings.Contains(fmt.Sprint(err), "legacy item metadata") {
		t.Fatalf("error should carry the pass context: %v", err)
	}
}

// A store carrying a v1 marker from an earlier release reruns once for v2 so
// connector-owned drive/wiki documents gain authored in canonical order,
// unlocked records clear stale tagged_at while locked records stay untouched,
// and non-ownership entries never receive authored.
func TestReconcileLegacyItemMetadataV1ToV2ConnectorOwnershipAndTaggedAt(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}

	markerPath := filepath.Join(st.Dir, legacyItemReconcileMarker)
	v1Raw, err := json.Marshal(legacyItemReconcileMarkerFile{
		Version:     1,
		CompletedAt: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(markerPath, v1Raw, 0o600); err != nil {
		t.Fatal(err)
	}

	// Unlocked connector drive doc with already-complete body, non-canonical
	// signals including an unknown future signal, and stale tagged_at.
	driveDoc := legacyItemBase("drive-doc", "Drive Note", "Stored drive body.")
	driveDoc["body_state"] = kbwire.BodyComplete
	driveDoc["body_bytes"] = len("Stored drive body.")
	driveDoc["source"] = larksyncwire.ConnectorID
	driveDoc["sources"] = []map[string]any{
		{"channel": larksyncwire.ConnectorID, "entry": larksyncwire.EntryDrive},
	}
	driveDoc["signals"] = []string{kbwire.SignalViewed, "future_custom"}
	driveDoc["tagged_at"] = "2026-11-10T08:00:00Z"
	driveDoc["importance"] = "P3"
	writeLegacyItemJSON(t, st, KindDoc, "drive-doc", driveDoc)

	// Locked connector wiki doc inheriting channel from item source: gains
	// authored, but keeps tagged_at and lock metadata intact.
	wikiLocked := legacyItemBase("wiki-locked", "Wiki Note", "Stored wiki body.")
	wikiLocked["body_state"] = kbwire.BodyComplete
	wikiLocked["body_bytes"] = len("Stored wiki body.")
	wikiLocked["source"] = larksyncwire.ConnectorID
	wikiLocked["sources"] = []map[string]any{
		{"entry": larksyncwire.EntryWiki},
	}
	wikiLocked["locked"] = true
	wikiLocked["locked_fields"] = []string{"tags", "importance"}
	wikiLocked["tagged_at"] = "2026-11-11T09:00:00Z"
	writeLegacyItemJSON(t, st, KindDoc, "wiki-locked", wikiLocked)

	// Non-ownership connector entries and non-doc kinds must not gain authored.
	docSearch := legacyItemBase("doc-search", "Search Hit", "Search body.")
	docSearch["body_state"] = kbwire.BodyComplete
	docSearch["source"] = larksyncwire.ConnectorID
	docSearch["sources"] = []map[string]any{
		{"channel": larksyncwire.ConnectorID, "entry": larksyncwire.EntryDocSearch},
	}
	docSearch["tagged_at"] = "2026-11-12T09:00:00Z"
	writeLegacyItemJSON(t, st, KindDoc, "doc-search", docSearch)

	msgMention := legacyItemBase("msg-mention", "Mentioned Doc", "Mention body.")
	msgMention["body_state"] = kbwire.BodyComplete
	msgMention["source"] = larksyncwire.ConnectorID
	msgMention["sources"] = []map[string]any{
		{"channel": larksyncwire.ConnectorID, "entry": larksyncwire.EntryMessage},
	}
	writeLegacyItemJSON(t, st, KindDoc, "msg-mention", msgMention)

	otherConn := legacyItemBase("other-conn", "Other Connector", "Other body.")
	otherConn["body_state"] = kbwire.BodyComplete
	otherConn["source"] = "other-connector"
	otherConn["sources"] = []map[string]any{
		{"channel": "other-connector", "entry": larksyncwire.EntryDrive},
	}
	writeLegacyItemJSON(t, st, KindDoc, "other-conn", otherConn)

	wikiMeeting := map[string]any{
		"kind":       KindMeeting,
		"id":         "wiki-meeting",
		"title":      "Wiki Meeting",
		"content":    "Meeting transcript.",
		"body_state": kbwire.BodyComplete,
		"source":     larksyncwire.ConnectorID,
		"sources": []map[string]any{
			{"channel": larksyncwire.ConnectorID, "entry": larksyncwire.EntryWiki},
		},
	}
	writeLegacyItemJSON(t, st, KindMeeting, "wiki-meeting", wikiMeeting)

	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatalf("v2 rescan: %v", err)
	}
	if rep.Skipped || rep.Scanned != 6 || rep.BodyStatesSet != 0 || rep.AuthoredAdded != 2 || rep.Writes != 2 {
		t.Fatalf("v2 report = %+v, want scanned=6 body=0 authored=2 writes=2", rep)
	}

	gotDrive, ok, err := st.ItemStrict(KindDoc, "drive-doc")
	if err != nil || !ok {
		t.Fatalf("read drive-doc: ok=%v err=%v", ok, err)
	}
	if !slices.Equal(gotDrive.Signals, []string{kbwire.SignalAuthored, kbwire.SignalViewed, "future_custom"}) {
		t.Fatalf("drive-doc signals = %v, want [authored viewed future_custom]", gotDrive.Signals)
	}
	if !gotDrive.TaggedAt.IsZero() {
		t.Fatalf("unlocked drive-doc tagged_at must be cleared, got %v", gotDrive.TaggedAt)
	}

	gotWiki, ok, err := st.ItemStrict(KindDoc, "wiki-locked")
	if err != nil || !ok {
		t.Fatalf("read wiki-locked: ok=%v err=%v", ok, err)
	}
	if !slices.Equal(gotWiki.Signals, []string{kbwire.SignalAuthored}) {
		t.Fatalf("wiki-locked signals = %v, want [authored]", gotWiki.Signals)
	}
	if gotWiki.TaggedAt.IsZero() || !gotWiki.Locked || !slices.Equal(gotWiki.LockedFields, []string{"tags", "importance"}) {
		t.Fatalf("locked wiki doc tagging fields altered: locked=%v fields=%v tagged=%v",
			gotWiki.Locked, gotWiki.LockedFields, gotWiki.TaggedAt)
	}

	for _, id := range []string{"doc-search", "msg-mention", "other-conn"} {
		it, ok, err := st.ItemStrict(KindDoc, id)
		if err != nil || !ok {
			t.Fatalf("read %s: ok=%v err=%v", id, ok, err)
		}
		if slices.Contains(it.Signals, kbwire.SignalAuthored) {
			t.Fatalf("non-ownership doc %s unexpectedly got authored: %v", id, it.Signals)
		}
	}
	gotSearch, _, _ := st.ItemStrict(KindDoc, "doc-search")
	if gotSearch.TaggedAt.IsZero() {
		t.Fatal("unmodified doc-search tagged_at must stay intact")
	}
	gotMeeting, _, _ := st.ItemStrict(KindMeeting, "wiki-meeting")
	if slices.Contains(gotMeeting.Signals, kbwire.SignalAuthored) {
		t.Fatalf("meeting with wiki source must not get doc authored signal: %v", gotMeeting.Signals)
	}

	// Marker must now be v2 and a second run must skip scanning.
	rawMarker, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	var marker legacyItemReconcileMarkerFile
	if err := json.Unmarshal(rawMarker, &marker); err != nil {
		t.Fatal(err)
	}
	if marker.Version != 2 {
		t.Fatalf("marker version = %d, want 2", marker.Version)
	}
	rep2, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil || !rep2.Skipped || rep2.Scanned != 0 {
		t.Fatalf("post-v2 run = %+v err=%v, want skipped", rep2, err)
	}
}

// Whitespace-only content must not be marked body_state="complete", while a
// whitespace-only body_state with non-blank content is treated as missing.
func TestReconcileLegacyItemMetadataBlankBodyAndWhitespaceState(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}

	blankBody := legacyItemBase("blank-body", "Blank Body", "   \t\r\n  ")
	writeLegacyItemJSON(t, st, KindDoc, "blank-body", blankBody)

	blankState := legacyItemBase("blank-state", "Blank State", "Non-blank synthetic body.")
	blankState["body_state"] = "   "
	writeLegacyItemJSON(t, st, KindDoc, "blank-state", blankState)

	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Scanned != 2 || rep.BodyStatesSet != 1 || rep.Writes != 1 {
		t.Fatalf("report = %+v, want scanned=2 body=1 writes=1", rep)
	}
	blankRaw := readLegacyItemRaw(t, st, KindDoc, "blank-body")
	if _, hasState := blankRaw["body_state"]; hasState {
		t.Fatalf("whitespace-only content must not write body_state on disk: %s", blankRaw["body_state"])
	}
	if _, hasBytes := blankRaw["body_bytes"]; hasBytes {
		t.Fatalf("whitespace-only content must not write body_bytes on disk: %s", blankRaw["body_bytes"])
	}
	stateRaw := readLegacyItemRaw(t, st, KindDoc, "blank-state")
	var gotState string
	if err := json.Unmarshal(stateRaw["body_state"], &gotState); err != nil || gotState != kbwire.BodyComplete {
		t.Fatalf("whitespace body_state not repaired on disk: %s (%v)", stateRaw["body_state"], err)
	}
	var gotBytes int
	if err := json.Unmarshal(stateRaw["body_bytes"], &gotBytes); err != nil || gotBytes != len("Non-blank synthetic body.") {
		t.Fatalf("whitespace body_state body_bytes = %d (%v), want %d", gotBytes, err, len("Non-blank synthetic body."))
	}
}

// Reconciling a record already warm in Store.itemMeta invalidates the cached
// metadata entry and bumps MutationVersion so in-process readers immediately
// observe body_state, signals, and cleared tagged_at.
func TestReconcileLegacyItemMetadataInvalidatesItemMetaCache(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}

	doc := legacyItemBase("cached-doc", "Cached Drive Doc", "Cached synthetic body.")
	doc["source"] = larksyncwire.ConnectorID
	doc["sources"] = []map[string]any{
		{"channel": larksyncwire.ConnectorID, "entry": larksyncwire.EntryDrive},
	}
	doc["tagged_at"] = "2026-11-15T00:00:00Z"
	writeLegacyItemJSON(t, st, KindDoc, "cached-doc", doc)

	path := filepath.Join(st.Dir, KindDoc, "cached-doc.json")
	infoBefore, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stampBefore := stampOf(infoBefore)

	// Warm the in-process itemMeta cache before reconciliation runs.
	before, ok, err := st.itemMetadata(context.Background(), KindDoc, "cached-doc")
	if err != nil || !ok {
		t.Fatalf("warm itemMetadata: ok=%v err=%v", ok, err)
	}
	if slices.Contains(before.Signals, kbwire.SignalAuthored) || before.TaggedAt.IsZero() {
		t.Fatalf("unexpected pre-reconcile cached metadata: %+v", before)
	}
	if _, cached := st.itemMeta.get(path, stampBefore); !cached {
		t.Fatal("expected pre-reconcile entry to be warm in itemMeta cache")
	}
	verBefore := st.MutationVersion()
	readsBefore := st.itemMeta.reads.Load()

	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Writes != 1 || rep.BodyStatesSet != 1 || rep.AuthoredAdded != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if st.MutationVersion() <= verBefore {
		t.Fatalf("mutation version did not advance: before=%d after=%d", verBefore, st.MutationVersion())
	}
	if _, stillCached := st.itemMeta.get(path, stampBefore); stillCached {
		t.Fatal("reconcile must drop the stale itemMeta cache entry")
	}

	after, ok, err := st.itemMetadata(context.Background(), KindDoc, "cached-doc")
	if err != nil || !ok {
		t.Fatalf("post-reconcile itemMetadata: ok=%v err=%v", ok, err)
	}
	if st.itemMeta.reads.Load() <= readsBefore {
		t.Fatalf("expected itemMeta cache miss after drop: reads before=%d after=%d", readsBefore, st.itemMeta.reads.Load())
	}
	if after.BodyState != kbwire.BodyComplete || !slices.Contains(after.Signals, kbwire.SignalAuthored) || !after.TaggedAt.IsZero() {
		t.Fatalf("stale itemMeta cache returned after reconcile: %+v", after)
	}
}

// The streaming probe skips full-file reads on already-reconciled large items,
// ignores hidden dotfiles, and rejects trailing JSON, non-objects, symlinks,
// and context cancellation without writing the marker.
func TestReconcileLegacyItemMetadataStreamingScanAndBoundaries(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}

	largeBody := strings.Repeat("synthetic body line for streaming scan\n", 16000)
	alreadyOK := legacyItemBase("large-ok", "Large Reconciled Doc", largeBody)
	alreadyOK["body_state"] = kbwire.BodyComplete
	alreadyOK["body_bytes"] = len(largeBody)
	alreadyOK["source"] = larksyncwire.ConnectorID
	alreadyOK["sources"] = []map[string]any{
		{"channel": larksyncwire.ConnectorID, "entry": larksyncwire.EntryDrive},
	}
	alreadyOK["signals"] = []string{kbwire.SignalAuthored}
	writeLegacyItemJSON(t, st, KindDoc, "large-ok", alreadyOK)

	// Hidden dotfile with invalid JSON must be ignored by the archive scan.
	if err := os.WriteFile(filepath.Join(st.Dir, KindDoc, ".hidden.json"), []byte("{not valid"), 0o600); err != nil {
		t.Fatal(err)
	}

	rep, err := e.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatalf("streaming clean pass: %v", err)
	}
	if rep.Scanned != 1 || rep.Writes != 0 {
		t.Fatalf("report = %+v, want scanned=1 writes=0", rep)
	}
	if got := st.legacyItemFullReads.Load(); got != 0 {
		t.Fatalf("already-reconciled large item triggered %d full reads, want 0", got)
	}

	// Trailing garbage, non-object JSON, and symlinks must surface as errors.
	if err := os.Remove(filepath.Join(st.Dir, legacyItemReconcileMarker)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(st.Dir, KindDoc, "trailing.json"), []byte(`{"id":"trailing"} {"extra":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(st.Dir, KindDoc, "array.json"), []byte(`["not","an","object"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkTarget := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(symlinkTarget, []byte(`{"id":"sym"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(symlinkTarget, filepath.Join(st.Dir, KindDoc, "symlinked.json")); err != nil {
		t.Fatal(err)
	}

	_, err = e.ReconcileLegacyItemMetadata(context.Background())
	if err == nil {
		t.Fatal("expected errors for trailing/array/symlink files")
	}
	for _, id := range []string{"trailing", "array", "symlinked"} {
		if !strings.Contains(err.Error(), id) {
			t.Fatalf("error %q missing %q", err.Error(), id)
		}
	}
	if _, statErr := os.Stat(filepath.Join(st.Dir, legacyItemReconcileMarker)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("marker must stay absent on streaming probe errors: %v", statErr)
	}

	// Pre-canceled context returns context.Canceled immediately without scanning.
	for _, name := range []string{"trailing.json", "array.json", "symlinked.json"} {
		if err := os.Remove(filepath.Join(st.Dir, KindDoc, name)); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.ReconcileLegacyItemMetadata(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled pass err = %v, want context.Canceled", err)
	}
	if _, statErr := os.Stat(filepath.Join(st.Dir, legacyItemReconcileMarker)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("marker must stay absent on canceled pass: %v", statErr)
	}
}

// ObservedRecentEntriesInZone and EntryInObservedRange preserve the civil-date
// RecordingDate fallback when Seen is zero, and use EntryObservedAt once Seen
// is present.
func TestObservedRecentEntriesCivilDateRecordingFallback(t *testing.T) {
	zone := time.FixedZone("UTC+8", 8*3600)
	dayEntry := Entry{
		Kind:          KindRecording,
		ID:            "rec-date-only",
		RecordingDate: "2026-12-20",
	}
	seenEntry := Entry{
		Kind:          KindRecording,
		ID:            "rec-with-seen",
		RecordingDate: "2026-12-20",
		Seen:          time.Date(2026, 12, 20, 11, 0, 0, 0, zone),
	}

	dayStart := time.Date(2026, 12, 20, 0, 0, 0, 0, zone)
	dayEnd := time.Date(2026, 12, 21, 0, 0, 0, 0, zone)

	// Full local day window includes the date-only recording without Seen.
	gotFull := ObservedRecentEntriesInZone([]Entry{dayEntry}, zone, dayStart, dayEnd)
	if len(gotFull) != 1 || gotFull[0].ID != "rec-date-only" {
		t.Fatalf("full local day should include date-only recording, got %+v", gotFull)
	}

	// Partial day windows exclude the date-only recording (matching EntryInRange).
	gotLateStart := ObservedRecentEntriesInZone([]Entry{dayEntry}, zone, dayStart.Add(6*time.Hour), dayEnd)
	if len(gotLateStart) != 0 {
		t.Fatalf("partial day (late since) must exclude date-only recording, got %+v", gotLateStart)
	}
	gotEarlyUntil := ObservedRecentEntriesInZone([]Entry{dayEntry}, zone, dayStart, dayEnd.Add(-time.Hour))
	if len(gotEarlyUntil) != 0 {
		t.Fatalf("partial day (early until) must exclude date-only recording, got %+v", gotEarlyUntil)
	}

	// Once Seen is recorded, observed-time windowing uses EntryObservedAt even
	// inside a sub-day window.
	gotSeen := ObservedRecentEntriesInZone([]Entry{dayEntry, seenEntry}, zone,
		time.Date(2026, 12, 20, 10, 0, 0, 0, zone),
		time.Date(2026, 12, 20, 12, 0, 0, 0, zone))
	if len(gotSeen) != 1 || gotSeen[0].ID != "rec-with-seen" {
		t.Fatalf("sub-day window should include only recording with Seen in range, got %+v", gotSeen)
	}

	// Engine.EntryInObservedRange uses Store.Zone().
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Rezone(zone); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	if !e.EntryInObservedRange(dayEntry, dayStart, dayEnd) {
		t.Fatal("EntryInObservedRange should include full local civil day")
	}
	if e.EntryInObservedRange(dayEntry, dayStart.Add(time.Hour), dayEnd) {
		t.Fatal("EntryInObservedRange should exclude partial civil day")
	}
}
