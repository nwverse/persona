package summarywriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
	matwire "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo/wire"
	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// seedDayParts starts from the shared day fixture and replaces its metadata
// and segments with typed values, so coverage cases do not add untyped JSON.
func seedDayParts(t *testing.T, st *fakeStore, id string, coverage *matwire.RecordingCoverage, segs []matwire.RecordingSegment) {
	t.Helper()
	ctx := context.Background()
	seedDay(t, st, id, nil, false)
	var m sw.Meta
	if err := json.Unmarshal(st.partBytes(kbdoc.DomainID(id), kbdoc.DocMeta), &m); err != nil {
		t.Fatalf("decode seeded meta: %v", err)
	}
	m.Coverage = coverage
	m.Segments = len(segs)
	m.Chars = 200
	metaRaw, err := json.MarshalIndent(&m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	segRaw, err := json.MarshalIndent(segs, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	rev := st.revision(kbdoc.DomainID(id))
	m.Revision = rev + 1
	metaRaw, _ = json.MarshalIndent(&m, "", "  ")
	if _, err := st.Commit(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(id),
		BaseRevision: rev,
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocMeta, Content: append(metaRaw, '\n')},
			{Kind: kbdoc.DocSegments, Content: append(segRaw, '\n')},
		},
	}); err != nil {
		t.Fatalf("seed day parts: %v", err)
	}
}

func storedDayMeta(t *testing.T, st *fakeStore, id string) sw.Meta {
	t.Helper()
	var m sw.Meta
	if err := json.Unmarshal(st.partBytes(kbdoc.DomainID(id), kbdoc.DocMeta), &m); err != nil {
		t.Fatalf("decode stored meta: %v", err)
	}
	return m
}

func TestAskDayRecapPersistsCoverageTargetTo(t *testing.T) {
	seg := matwire.RecordingSegment{N: 1, Start: 0, End: 60, Text: "covered text"}
	cases := []struct {
		name     string
		coverage *matwire.RecordingCoverage
		wantTo   float64
	}{
		{name: "stored coverage", coverage: &matwire.RecordingCoverage{To: 125.5}, wantTo: 125.5},
		{name: "duration fallback", wantTo: 3600},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st := newFakeStore()
			model := newFakeModel()
			model.setError(sw.PurposeCompress, errors.New("inject model failure"))
			svc := newTestService(t, st, model, nil)
			seedDayParts(t, st, dayRecID, tc.coverage, []matwire.RecordingSegment{seg})

			if _, err := svc.AskDayRecap(ctx, dayRecID, false); err == nil {
				t.Fatal("AskDayRecap succeeded with an injected model failure")
			}
			m := storedDayMeta(t, st, dayRecID)
			if m.RecapDue == nil {
				t.Fatal("recap_due was cleared after a failed run")
			}
			if m.RecapDue.To != tc.wantTo {
				t.Fatalf("recap_due.to = %v, want %v", m.RecapDue.To, tc.wantTo)
			}
		})
	}
}

const coveredDayNote = `{
  "summary": "covered beta",
  "entries": [{"from_line":1,"to_line":3,"kind":"meeting","title":"covered",
    "points":[{"text":"covered beta","line":2}]}],
  "actions": []
}`

const coveredDayMerge = `{
  "summary": "covered beta",
  "timeline": [{"from_line":1,"to_line":3,"kind":"meeting","title":"covered","meeting":0,
    "points":[{"text":"covered beta","line":2}]}],
  "actions": []
}`

func TestDayRecapReadsOnlyThroughCoverageTo(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	model.setResponse(sw.PurposeCompress, coveredDayNote)
	model.setResponse(sw.PurposeCompress, coveredDayMerge)
	svc := newTestService(t, st, model, nil)
	segs := []matwire.RecordingSegment{
		{N: 1, Start: 0, End: 60, Text: "covered alpha"},
		{N: 2, Start: 60, End: 120, Text: "covered beta"},
		{N: 3, Start: 120, End: 180, Text: "boundary gamma"},
		{N: 4, Start: 180, End: 240, Text: "UNCOVERED delta"},
		{N: 5, Start: 300, End: 360, Text: "UNCOVERED epsilon"},
	}
	seedDayParts(t, st, dayRecID, &matwire.RecordingCoverage{To: 125}, segs)

	if _, err := svc.AskDayRecap(ctx, dayRecID, false); err != nil {
		t.Fatalf("AskDayRecap: %v", err)
	}
	calls := model.Calls()
	if len(calls) == 0 || !strings.Contains(calls[0].User, "covered beta") {
		t.Fatalf("first model call did not read covered text: %+v", calls)
	}
	if strings.Contains(calls[0].User, "UNCOVERED") {
		t.Fatalf("model read transcript past coverage.to:\n%s", calls[0].User)
	}

	var doc struct {
		Covers struct {
			To float64 `json:"to"`
		} `json:"covers"`
	}
	if err := json.Unmarshal(st.partBytes(kbdoc.DomainID(dayRecID), kbdoc.DocRecap), &doc); err != nil {
		t.Fatalf("decode recap: %v", err)
	}
	if doc.Covers.To != 125 {
		t.Fatalf("covers.to = %v, want 125", doc.Covers.To)
	}
}

func TestMinutesArtifactTotalBudgetBlanksLaterContent(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
	svc := newTestService(t, st, model, nil)
	seedMeeting(t, st, testRecID, nil)

	const marker = "ჟ"
	arts := make([]matwire.StoredArtifact, 3)
	for i := range arts {
		arts[i] = matwire.StoredArtifact{
			N: i + 1, Kind: matwire.ArtifactDoc, At: float64(5 + i*10),
			Title:   "material-" + string(rune('1'+i)),
			Content: strings.Repeat(marker, 3000),
		}
	}
	raw, err := json.Marshal(matwire.ArtifactBook{Next: 4, Artifacts: arts})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateBook(ctx, kbdoc.DomainID(testRecID), kbdoc.BookPatch{Book: kbdoc.BookArtifacts, Data: raw}); err != nil {
		t.Fatalf("seed artifacts: %v", err)
	}

	if _, err := svc.WriteMinutes(ctx, 5); err != nil {
		t.Fatalf("WriteMinutes: %v", err)
	}
	var prompt strings.Builder
	for _, call := range model.Calls() {
		if call.Purpose == sw.PurposeMeetingMinutes {
			prompt.WriteString(call.User)
		}
	}
	if got := strings.Count(prompt.String(), marker); got != 6000 {
		t.Fatalf("artifact content runes in prompt = %d, want 6000", got)
	}
	if !strings.Contains(prompt.String(), "material-3") {
		t.Fatal("budget-exhausted artifact lost its citable metadata line")
	}

	var doc struct {
		MaterialsTruncated bool `json:"materials_truncated"`
	}
	if err := json.Unmarshal(st.partBytes(kbdoc.DomainID(testRecID), kbdoc.DocMinutes), &doc); err != nil {
		t.Fatalf("decode minutes: %v", err)
	}
	if !doc.MaterialsTruncated {
		t.Fatal("materials_truncated = false, want true")
	}
}

func toRecordingCoverage(c *materialalgo.Coverage) *matwire.RecordingCoverage {
	if c == nil {
		return nil
	}
	out := &matwire.RecordingCoverage{To: c.To, Watch: c.Watch}
	for _, g := range c.Gaps {
		out.Gaps = append(out.Gaps, matwire.RecordingGap{From: g.From, To: g.To, Reason: g.Reason})
	}
	return out
}

func TestDayRecapMendedCoveragePrecedenceAndWithdrawal(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	// First call: WriteDayRecaps notes the finished second hour (not held by paused).
	// Next calls: AskDayRecap notes the held first hour and merges both into the recap.
	const hourTwoNote = `{
  "summary": "second hour note",
  "entries": [{"from_line":2,"to_line":2,"kind":"outside","title":"Second hour",
    "points":[{"text":"hour two spoken line","line":2}]}],
  "actions": [{"who":"","what":"follow up hour two","by":"","due_date":"","line":2}]
}`
	const hourOneNote = `{
  "summary": "first hour note",
  "entries": [{"from_line":1,"to_line":1,"kind":"outside","title":"First hour",
    "points":[{"text":"hour one spoken line","line":1}]}],
  "actions": []
}`
	const mergedRecap = `{
  "summary": "day summary",
  "timeline": [
    {"from_line":1,"to_line":1,"kind":"outside","title":"First hour","meeting":0,
      "points":[{"text":"hour one spoken line","line":1}]},
    {"from_line":2,"to_line":2,"kind":"outside","title":"Second hour","meeting":0,
      "points":[{"text":"hour two spoken line","line":2}]}
  ],
  "actions": [{"who":"","what":"follow up hour two","by":"","due_date":"","line":2}]
}`
	model.setResponse(sw.PurposeCompress, hourTwoNote)
	model.setResponse(sw.PurposeCompress, hourOneNote)
	model.setResponse(sw.PurposeCompress, mergedRecap)

	// Same-day clock (18:30 Asia/Shanghai): active pending gaps still hold unfinished hours.
	dayClock := time.Date(2026, 11, 11, 10, 30, 0, 0, time.UTC)
	svc := newTestService(t, st, model, nil, sw.WithClock(func() time.Time { return dayClock }))

	// A speculative pending span (08:50..10:00 relative -> [3000, 7200]) extends across
	// a confirmed paused span covering the entire second hour ([3600, 7200]).
	mended, err := materialalgo.MendCoverage(&materialalgo.Coverage{
		To: 7200,
		Gaps: []materialalgo.Gap{
			{From: 3000, To: 7200, Reason: materialalgo.GapPending},
			{From: 3600, To: 7200, Reason: materialalgo.GapPaused},
		},
	})
	if err != nil {
		t.Fatalf("MendCoverage: %v", err)
	}
	segs := []matwire.RecordingSegment{
		{N: 1, Start: 100, End: 110, Text: "hour one spoken line"},
		{N: 2, Start: 3610, End: 3620, Text: "hour two spoken line"},
	}
	seedDayParts(t, st, dayRecID, toRecordingCoverage(mended), segs)

	// Background reconciliation notes finished hours only: hour 1 has a real pending tail
	// [3000, 3600] so it stays held; hour 2's confirmed paused span must NOT be treated
	// as pending upload backlog, so hour 2 finishes and is noted immediately.
	if _, err := svc.WriteDayRecaps(ctx, 1); err != nil {
		t.Fatalf("WriteDayRecaps: %v", err)
	}
	calls := model.Calls()
	if len(calls) != 1 {
		t.Fatalf("WriteDayRecaps made %d model calls, want 1 (only finished hour 2)", len(calls))
	}
	if !strings.Contains(calls[0].User, "hour two spoken line") || strings.Contains(calls[0].User, "hour one spoken line") {
		t.Fatalf("WriteDayRecaps noted wrong hour:\n%s", calls[0].User)
	}

	// Asking for a recap emits the preserved paused interval instead of reporting it as pending.
	if _, err := svc.AskDayRecap(ctx, dayRecID, false); err != nil {
		t.Fatalf("AskDayRecap: %v", err)
	}
	var doc struct {
		Gaps     []matwire.RecordingGap `json:"gaps"`
		Timeline []struct {
			Title string `json:"title"`
		} `json:"timeline"`
		Actions []struct {
			What string `json:"what"`
		} `json:"actions"`
	}
	if err := json.Unmarshal(st.partBytes(kbdoc.DomainID(dayRecID), kbdoc.DocRecap), &doc); err != nil {
		t.Fatalf("decode recap: %v", err)
	}
	wantGaps := []matwire.RecordingGap{
		{From: 3000, To: 3600, Reason: materialalgo.GapPending},
		{From: 3600, To: 7200, Reason: materialalgo.GapPaused},
	}
	if !slices.Equal(doc.Gaps, wantGaps) {
		t.Fatalf("recap gaps = %+v, want %+v", doc.Gaps, wantGaps)
	}

	// Repair with an erased span inside a broader speculative pending span must keep
	// the erased span exact so RepairDay withdraws the erased timeline entry and action.
	repairCov, err := materialalgo.MendCoverage(&materialalgo.Coverage{
		To: 7200,
		Gaps: []materialalgo.Gap{
			{From: 3000, To: 4000, Reason: materialalgo.GapPending},
			{From: 3600, To: 3650, Reason: materialalgo.GapErased},
		},
	})
	if err != nil {
		t.Fatalf("MendCoverage repair: %v", err)
	}
	m := storedDayMeta(t, st, dayRecID)
	m.Base++
	m.Revision++
	m.Coverage = toRecordingCoverage(repairCov)
	docs, _, err := svc.RepairDay(ctx, kbdoc.DomainID(dayRecID), &m, segs)
	if err != nil {
		t.Fatalf("RepairDay: %v", err)
	}
	var repairedRaw []byte
	for _, p := range docs {
		if p.Kind == kbdoc.DocRecap {
			repairedRaw = p.Content
		}
	}
	if len(repairedRaw) == 0 {
		t.Fatal("RepairDay did not produce a withdrawn recap")
	}
	doc.Timeline, doc.Actions, doc.Gaps = nil, nil, nil
	if err := json.Unmarshal(repairedRaw, &doc); err != nil {
		t.Fatalf("decode repaired recap: %v", err)
	}
	if len(doc.Timeline) != 1 || doc.Timeline[0].Title != "First hour" {
		t.Fatalf("repaired timeline = %+v, want only First hour after erasing 3600..3650", doc.Timeline)
	}
	if len(doc.Actions) != 0 {
		t.Fatalf("repaired actions = %+v, want empty after erasing 3600..3650", doc.Actions)
	}
}
