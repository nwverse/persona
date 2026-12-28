package memoryapp

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type capturedLogRecord struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

type captureSlogHandler struct {
	mu      sync.Mutex
	records []capturedLogRecord
}

func (h *captureSlogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *captureSlogHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]any, r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, capturedLogRecord{
		level: r.Level,
		msg:   r.Message,
		attrs: attrs,
	})
	h.mu.Unlock()
	return nil
}

func (h *captureSlogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureSlogHandler) WithGroup(string) slog.Handler      { return h }

func (h *captureSlogHandler) snapshot() []capturedLogRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]capturedLogRecord, len(h.records))
	copy(out, h.records)
	return out
}

func installCaptureLogger(t *testing.T) *captureSlogHandler {
	t.Helper()
	h := &captureSlogHandler{}
	prev := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return h
}

func TestParseUpdatedAtContractFormats(t *testing.T) {
	valid := []struct {
		name string
		raw  string
		want time.Time
	}{
		{
			name: "rfc3339_utc",
			raw:  "2026-12-10T08:30:45Z",
			want: time.Date(2026, 12, 10, 8, 30, 45, 0, time.UTC),
		},
		{
			name: "rfc3339_offset",
			raw:  "2026-12-10T16:30:45+08:00",
			want: time.Date(2026, 12, 10, 8, 30, 45, 0, time.UTC),
		},
		{
			name: "rfc3339_nano",
			raw:  "2026-12-10T08:30:45.123456789Z",
			want: time.Date(2026, 12, 10, 8, 30, 45, 123456789, time.UTC),
		},
		{
			name: "date_only",
			raw:  "2026-12-10",
			want: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
		},
		{
			name: "date_only_trimmed",
			raw:  "  2026-12-10  ",
			want: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
		},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseUpdatedAt(tc.raw)
			if !ok {
				t.Fatalf("ParseUpdatedAt(%q) = false, want true", tc.raw)
			}
			if !got.Equal(tc.want) {
				t.Fatalf("ParseUpdatedAt(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}

	invalid := []string{
		"",
		"   ",
		"bad",
		"2026-02-30",
		"2026-13-01",
		"2026/12/10",
		"2026-12-10 08:30:00",
		"2026-12",
		"2026",
	}
	for _, raw := range invalid {
		if got, ok := ParseUpdatedAt(raw); ok || !got.IsZero() {
			t.Errorf("ParseUpdatedAt(%q) = (%v, %v), want (zero, false)", raw, got, ok)
		}
	}
}

func TestFromWireUpdatedAtAcceptsValidAndDegradesInvalidWithoutDroppingEntry(t *testing.T) {
	logs := installCaptureLogger(t)
	beforeDegraded := UpdatedAtDegradedCount()
	beforeDropped := EntryDroppedCount()

	validCases := []struct {
		name string
		in   string
		want string
	}{
		{"rfc3339", "2026-12-10T08:30:45Z", "2026-12-10T08:30:45Z"},
		{"rfc3339_offset", "2026-12-10T16:30:45+08:00", "2026-12-10T16:30:45+08:00"},
		{"rfc3339_nano", "2026-12-10T08:30:45.123456789Z", "2026-12-10T08:30:45.123456789Z"},
		{"date_only", "2026-12-10", "2026-12-10"},
		{"trimmed_date_only", " 2026-12-10 ", "2026-12-10"},
		{"empty", "", ""},
		{"whitespace_only", "   ", ""},
	}
	for _, tc := range validCases {
		w := wire.MemoryEntry{
			ID:        "qa-" + tc.name,
			Text:      "Keep orchard checklist aligned with seasonal schedule.",
			Status:    "active",
			Domain:    "work",
			Layer:     "fact",
			Subjects:  []string{"orchard"},
			UpdatedAt: tc.in,
		}
		e, ok, drops := FromWire(w)
		if !ok {
			t.Fatalf("%s: FromWire rejected valid entry", tc.name)
		}
		if e.UpdatedAt() != tc.want {
			t.Fatalf("%s: UpdatedAt = %q, want %q", tc.name, e.UpdatedAt(), tc.want)
		}
		if len(drops) != 0 {
			t.Fatalf("%s: unexpected drops = %v", tc.name, drops)
		}
	}
	if got := UpdatedAtDegradedCount() - beforeDegraded; got != 0 {
		t.Fatalf("valid timestamps incremented degraded counter by %d", got)
	}
	if got := EntryDroppedCount() - beforeDropped; got != 0 {
		t.Fatalf("valid timestamps incremented dropped counter by %d", got)
	}
	if recs := logs.snapshot(); len(recs) != 0 {
		t.Fatalf("valid timestamps emitted unexpected warnings: %+v", recs)
	}

	invalidInputs := []string{
		"not-a-date",
		"2026-02-30",
		"2026-13-01",
		"2026/12/10",
		"2026-12-10 08:30:00",
		"2026-12",
	}
	for i, badDate := range invalidInputs {
		const secretMarker = "synthetic-entry-body-must-not-log"
		entryID := "qa-bad-date-" + string(rune('a'+i))
		w := wire.MemoryEntry{
			ID:        entryID,
			Text:      secretMarker,
			Status:    "active",
			Domain:    "work",
			Layer:     "fact",
			Subjects:  []string{"orchard"},
			UpdatedAt: badDate,
		}
		e, ok, drops := FromWire(w)
		if !ok {
			t.Fatalf("invalid updated_at %q dropped entire entry; want entry kept with cleared timestamp", badDate)
		}
		if e.ID() != entryID || e.UpdatedAt() != "" || e.Assistant("en").Text != secretMarker {
			t.Fatalf("invalid updated_at %q altered entry fields unexpectedly: id=%q updatedAt=%q text=%q", badDate, e.ID(), e.UpdatedAt(), e.Assistant("en").Text)
		}
		if drops[DropDimUpdatedAt+"/"+DropReasonInvalidTime] != 1 {
			t.Fatalf("invalid updated_at %q drops = %v, want %s/%s=1", badDate, drops, DropDimUpdatedAt, DropReasonInvalidTime)
		}
	}
	if got := UpdatedAtDegradedCount() - beforeDegraded; got != int64(len(invalidInputs)) {
		t.Fatalf("UpdatedAtDegradedCount delta = %d, want %d", got, len(invalidInputs))
	}
	if got := EntryDroppedCount() - beforeDropped; got != 0 {
		t.Fatalf("invalid updated_at must not increment EntryDroppedCount, got delta %d", got)
	}
	recs := logs.snapshot()
	if len(recs) != len(invalidInputs) {
		t.Fatalf("warning log count = %d, want %d", len(recs), len(invalidInputs))
	}
	for _, r := range recs {
		if r.level != slog.LevelWarn {
			t.Fatalf("log level = %v, want WARN", r.level)
		}
		if r.attrs["reason"] != DropReasonInvalidTime {
			t.Fatalf("log reason = %v, want %q", r.attrs["reason"], DropReasonInvalidTime)
		}
		for k, v := range r.attrs {
			if s, ok := v.(string); ok && (strings.Contains(s, "synthetic-entry-body") || strings.Contains(s, "qa-bad-date")) {
				t.Fatalf("warning log attr %s leaked entry content: %q", k, s)
			}
		}
	}
}

func TestFromWireEntryDropObservability(t *testing.T) {
	logs := installCaptureLogger(t)
	beforeDropped := EntryDroppedCount()

	// Expected non-active statuses per memory.schema.json are skipped quietly.
	for _, status := range []string{"candidate", "dormant", "retired"} {
		_, ok, drops := FromWire(wire.MemoryEntry{
			ID:     "qa-" + status,
			Text:   "non-active entry",
			Status: status,
		})
		if ok || len(drops) != 0 {
			t.Fatalf("status %q: ok=%v drops=%v, want false and nil drops", status, ok, drops)
		}
	}
	if got := EntryDroppedCount() - beforeDropped; got != 0 {
		t.Fatalf("expected non-active statuses incremented dropped counter by %d", got)
	}
	if len(logs.snapshot()) != 0 {
		t.Fatalf("expected non-active statuses emitted warning logs: %+v", logs.snapshot())
	}

	// Malformed active entries are rejected with observable reason counters and warning logs.
	malformed := []struct {
		name       string
		entry      wire.MemoryEntry
		wantReason string
	}{
		{"unknown_status", wire.MemoryEntry{ID: "qa-1", Text: "x", Status: "stable"}, "status"},
		{"bad_id", wire.MemoryEntry{ID: "qa bad id", Text: "x", Status: "active"}, "id"},
		{"empty_text", wire.MemoryEntry{ID: "qa-2", Text: "   ", Status: "active"}, "text_empty"},
		{"bad_domain", wire.MemoryEntry{ID: "qa-3", Text: "x", Status: "active", Domain: "unknown"}, "domain"},
		{"bad_layer", wire.MemoryEntry{ID: "qa-4", Text: "x", Status: "active", Layer: "unknown"}, "layer"},
	}
	for _, tc := range malformed {
		_, ok, drops := FromWire(tc.entry)
		if ok {
			t.Fatalf("%s: expected rejection", tc.name)
		}
		key := DropDimEntry + "/" + tc.wantReason
		if drops[key] != 1 {
			t.Fatalf("%s: drops = %v, want %s=1", tc.name, drops, key)
		}
	}
	if got := EntryDroppedCount() - beforeDropped; got != int64(len(malformed)) {
		t.Fatalf("EntryDroppedCount delta = %d, want %d", got, len(malformed))
	}
	if got := len(logs.snapshot()); got != len(malformed) {
		t.Fatalf("warning log count = %d, want %d", got, len(malformed))
	}
}

func TestBatchOfAndMergeSourcesAggregateDegradedUpdatedAtAndDrops(t *testing.T) {
	logs := installCaptureLogger(t)
	beforeDegraded := UpdatedAtDegradedCount()
	beforeDropped := EntryDroppedCount()

	pages := []wire.MemoryEntriesResult{{
		Tagged: true,
		Entries: []wire.MemoryEntry{
			{ID: "qa-rfc3339", Text: "RFC3339 entry", Status: "active", Domain: "work", UpdatedAt: "2026-12-10T09:00:00Z"},
			{ID: "qa-dateonly", Text: "Date-only entry", Status: "active", Domain: "work", UpdatedAt: "2026-12-10"},
			{ID: "qa-bad-1", Text: "Bad timestamp one", Status: "active", Domain: "work", UpdatedAt: "not-valid-1"},
			{ID: "qa-bad-2", Text: "Bad timestamp two", Status: "active", Domain: "work", UpdatedAt: "2026-02-30"},
			{ID: "qa-retired", Text: "Retired entry", Status: "retired", Domain: "work", UpdatedAt: "2026-12-01"},
			{ID: "qa-bad-domain", Text: "Invalid domain entry", Status: "active", Domain: "invalid-domain", UpdatedAt: "2026-12-10"},
		},
	}}

	entries, tagged, _, drops := BatchOf(pages)
	if !tagged {
		t.Fatal("expected tagged batch")
	}
	if len(entries) != 4 {
		t.Fatalf("BatchOf kept %d entries (%v), want 4 (valid + degraded timestamps kept)", len(entries), memoryWireIDs(entries))
	}
	byID := make(map[string]Entry, len(entries))
	for _, e := range entries {
		byID[e.ID()] = e
	}
	if byID["qa-rfc3339"].UpdatedAt() != "2026-12-10T09:00:00Z" ||
		byID["qa-dateonly"].UpdatedAt() != "2026-12-10" ||
		byID["qa-bad-1"].UpdatedAt() != "" ||
		byID["qa-bad-2"].UpdatedAt() != "" {
		t.Fatalf("unexpected UpdatedAt values after batch validation: %+v", byID)
	}
	if drops[DropDimUpdatedAt+"/"+DropReasonInvalidTime] != 2 || drops[DropDimEntry+"/domain"] != 1 {
		t.Fatalf("BatchOf drops = %v, want updated_at/invalid_format=2 and entry/domain=1", drops)
	}
	if got := UpdatedAtDegradedCount() - beforeDegraded; got != 2 {
		t.Fatalf("UpdatedAtDegradedCount delta = %d, want 2", got)
	}
	if got := EntryDroppedCount() - beforeDropped; got != 1 {
		t.Fatalf("EntryDroppedCount delta = %d, want 1", got)
	}
	recs := logs.snapshot()
	if len(recs) != 1 {
		t.Fatalf("BatchOf should emit exactly one summary warning log per batch, got %d: %+v", len(recs), recs)
	}
	if recs[0].attrs["updated_at_degraded"] != int64(2) || recs[0].attrs["entries_dropped"] != int64(1) {
		t.Fatalf("unexpected batch warning attrs: %+v", recs[0].attrs)
	}

	merged := MergeSources([]SourceRead{
		ReadSource("qa-provider", "", "", "QA Provider", pages, nil, true, false),
	})
	if len(merged.Entries()) != 4 {
		t.Fatalf("MergeSources kept %d entries, want 4", len(merged.Entries()))
	}
	if merged.SemanticDrops()["qa-provider/"+DropDimUpdatedAt+"/"+DropReasonInvalidTime] != 2 {
		t.Fatalf("MergeSources SemanticDrops = %v, want qa-provider/updated_at/invalid_format=2", merged.SemanticDrops())
	}
	if merged.Drops()["qa-provider/"+DropDimEntry+"/domain"] != 1 {
		t.Fatalf("MergeSources Drops = %v, want qa-provider/entry/domain=1", merged.Drops())
	}
}

func TestFactFreshnessRanksDateOnlyAndRFC3339Together(t *testing.T) {
	raw := []wire.MemoryEntry{
		{ID: "undated", Text: "orchard irrigation schedule note 01", Status: "active", Layer: "fact", SourceRef: "projects/field/memory.jsonl", UpdatedAt: "bad-date"},
		{ID: "day-old", Text: "orchard irrigation schedule note 02", Status: "active", Layer: "fact", SourceRef: "projects/field/memory.jsonl", UpdatedAt: "2026-12-09"},
		{ID: "day-new", Text: "orchard irrigation schedule note 03", Status: "active", Layer: "fact", SourceRef: "projects/field/memory.jsonl", UpdatedAt: "2026-12-10"},
		{ID: "ts-same-day-later", Text: "orchard irrigation schedule note 04", Status: "active", Layer: "fact", SourceRef: "projects/field/memory.jsonl", UpdatedAt: "2026-12-10T09:15:30.5Z"},
	}
	rows := make([]Entry, 0, len(raw))
	for _, w := range raw {
		e, ok, _ := FromWire(w)
		if !ok {
			t.Fatalf("FromWire(%s) failed", w.ID)
		}
		rows = append(rows, e)
	}
	const q = "orchard irrigation schedule"
	for _, got := range [][]Entry{RankedWorkerFacts(q, rows), FuseMainFacts(q, rows, nil)} {
		if len(got) != 4 {
			t.Fatalf("got %d ranked rows, want 4", len(got))
		}
		wantOrder := []string{"ts-same-day-later", "day-new", "day-old", "undated"}
		for i, wantID := range wantOrder {
			if got[i].ID() != wantID {
				t.Fatalf("order mismatch at %d: got %v, want %v", i, memoryWireIDs(got), wantOrder)
			}
		}
	}
}

// TestUpdatedAtSharedContractWithEnkeepMemory guards against future timestamp
// format drift between Persona Hub (memoryapp) and extensions/enkeep-memory.
func TestUpdatedAtSharedContractWithEnkeepMemory(t *testing.T) {
	extRoot := filepath.Join("..", "..", "..", "..", "extensions", "enkeep-memory")
	if _, err := os.Stat(extRoot); os.IsNotExist(err) {
		t.Skip("extensions/enkeep-memory not present in this checkout")
	}

	contract2Path := filepath.Join(extRoot, "internal", "memsrc", "wire_contract2.go")
	contract2Src, err := os.ReadFile(contract2Path)
	if err != nil {
		t.Fatalf("read %s: %v", contract2Path, err)
	}
	if !strings.Contains(string(contract2Src), "RFC3339 or YYYY-MM-DD") {
		t.Fatalf("%s no longer documents the shared RFC3339 or YYYY-MM-DD wire timestamp contract", contract2Path)
	}

	v05TypesPath := filepath.Join(extRoot, "internal", "entry", "v05_types.go")
	v05TypesSrc, err := os.ReadFile(v05TypesPath)
	if err != nil {
		t.Fatalf("read %s: %v", v05TypesPath, err)
	}
	if !strings.Contains(string(v05TypesSrc), "YYYY-MM-DD or RFC 3339") {
		t.Fatalf("%s no longer documents the shared YYYY-MM-DD or RFC 3339 updated_at contract", v05TypesPath)
	}

	// Verify every format declared by the shared contract round-trips through
	// FromWire cleanly with zero degradation drops.
	contractSamples := []string{
		"2026-12-10",
		"2026-12-10T00:00:00Z",
		"2026-12-10T12:34:56+08:00",
		"2026-12-10T12:34:56.789123Z",
		"",
	}
	for _, sample := range contractSamples {
		e, ok, drops := FromWire(wire.MemoryEntry{
			ID:        "contract-sample",
			Text:      "Shared timestamp contract verification entry.",
			Status:    "active",
			Domain:    "work",
			Layer:     "fact",
			UpdatedAt: sample,
		})
		if !ok || e.UpdatedAt() != sample || len(drops) != 0 {
			t.Fatalf("shared contract sample %q failed: ok=%v got=%q drops=%v", sample, ok, e.UpdatedAt(), drops)
		}
	}
}
