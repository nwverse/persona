package knowledge

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const windowTestRecordingID = "22222222-2222-4222-8222-222222222222"

func newWindowTestEngine(t *testing.T) *kb.Engine {
	t.Helper()
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Rezone(time.UTC); err != nil {
		t.Fatal(err)
	}
	return &kb.Engine{Store: st}
}

func putWindowTestRecording(t *testing.T, e *kb.Engine, start time.Time, segments []kb.RecordingSegment) {
	t.Helper()
	_, err := e.PutExtensionRecording(kb.RecordingWrite{
		ID:         recordingwire.ID(windowTestRecordingID),
		Title:      "Synthetic window test",
		StartedAt:  start,
		Transcript: segments,
	}, "window-test", start.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
}

func renderWindowTestTool(e *kb.Engine, section, from, to string, recent *int, limit, maxBytes, offset int) (string, error) {
	return RenderKBGetTool(
		e, kb.KindRecording, windowTestRecordingID, section, from, to, recent,
		limit, maxBytes, offset, false, time.UTC, i18n.En, nil, nil, nil,
	)
}

func TestKBGetRecordingWindowFiltersAndPaginates(t *testing.T) {
	e := newWindowTestEngine(t)
	start := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	segments := []kb.RecordingSegment{
		{Start: 3600, End: 3601, Text: "ALPHA_ELEVEN"},
		{Start: 14400, End: 14401, Text: "OUTSIDE_LATE"},
		{Start: 10800, End: 10801, Text: "GAMMA_THIRTEEN"},
	}
	for i := 0; i < 5; i++ {
		segments = append(segments, kb.RecordingSegment{Start: float64(7200 + i*10), End: float64(7201 + i*10), Text: fmt.Sprintf("WINDOW_LINE_%02d", i)})
	}
	putWindowTestRecording(t, e, start, segments)

	out, err := renderWindowTestTool(e, "", "12:00", "13:00", nil, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "WINDOW_LINE_00") || !strings.Contains(out, "WINDOW_LINE_04") {
		t.Fatalf("window did not include the noon lines:\n%s", out)
	}
	for _, excluded := range []string{"ALPHA_ELEVEN", "GAMMA_THIRTEEN", "OUTSIDE_LATE"} {
		if strings.Contains(out, excluded) {
			t.Fatalf("window leaked %s:\n%s", excluded, out)
		}
	}
	if strings.Contains(out, "[transcript hour index]") {
		t.Fatalf("windowed read got an hour index:\n%s", out)
	}

	page, err := renderWindowTestTool(e, "messages", "12:00:00", "13:00:00", nil, 2, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page, "WINDOW_LINE_01") || !strings.Contains(page, "WINDOW_LINE_02") ||
		strings.Contains(page, "WINDOW_LINE_00") || strings.Contains(page, "WINDOW_LINE_03") {
		t.Fatalf("window line page mismatch:\n%s", page)
	}
	if !strings.Contains(page, "[showing lines 2-3 of 5; pass offset=3, limit=2 for more]") {
		t.Fatalf("window pagination notice mismatch:\n%s", page)
	}

	const tinyBudget = 1024
	bounded, err := renderWindowTestTool(e, "", "12:00", "13:00", nil, 0, tinyBudget, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(bounded) > tinyBudget {
		t.Fatalf("window output is %d bytes, over %d", len(bounded), tinyBudget)
	}
	if EstTokens(bounded) > GetMaxTokens {
		t.Fatalf("window output is over the token ceiling")
	}

	if _, err := renderWindowTestTool(e, "", "13:00", "12:00", nil, 0, 0, 0); err == nil || !strings.Contains(err.Error(), "from must not be later than to") {
		t.Fatalf("reversed window error = %v", err)
	}
	if _, err := renderWindowTestTool(e, "", "noon", "", nil, 0, 0, 0); err == nil || !strings.Contains(err.Error(), "from: invalid clock time") {
		t.Fatalf("invalid from error = %v", err)
	}
	if _, err := RenderKBGetTool(e, kb.KindChat, "any-chat", "", "11:00", "", nil, 0, 0, 0, false, time.UTC, i18n.En, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "supported only for") {
		t.Fatalf("non-recording window error = %v", err)
	}
}

func TestKBGetRecordingHourIndexOnlyWhenTranscriptTruncated(t *testing.T) {
	e := newWindowTestEngine(t)
	start := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	var segments []kb.RecordingSegment
	for hour := 0; hour < 3; hour++ {
		for i := 0; i < 20; i++ {
			segments = append(segments, kb.RecordingSegment{
				Start: float64(3600*(hour+1) + i*60),
				End:   float64(3600*(hour+1) + i*60 + 5),
				Text:  fmt.Sprintf("HOUR_%d_LINE_%02d %s", hour+11, i, strings.Repeat("synthetic transcript text ", 8)),
			})
		}
	}
	putWindowTestRecording(t, e, start, segments)

	out, err := renderWindowTestTool(e, "", "", "", nil, 0, 4096, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[transcript hour index; local recording time]", "11:00-11:59", "12:00-12:59", "13:00-13:59", `from="HH:MM"`, "offset=<line>"} {
		if !strings.Contains(out, want) {
			t.Fatalf("truncated output missing %q:\n%s", want, out)
		}
	}
	if len(out) > 4096 {
		t.Fatalf("index pushed output to %d bytes over 4096", len(out))
	}

	paged, err := renderWindowTestTool(e, "messages", "", "", nil, 2, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(paged, "[transcript hour index]") {
		t.Fatalf("explicit line pagination got an index:\n%s", paged)
	}

	// A large explicit recent_chars leaves the complete transcript for max_bytes to cut; the index must then be
	// triggered by the fit itself rather than by the recent_chars prefix.
	recent := 24000
	small, err := renderWindowTestTool(e, "", "", "", &recent, 0, 2048, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(small, "[transcript hour index") {
		t.Fatalf("max_bytes-truncated transcript missing index:\n%s", small)
	}
	if len(small) > 2048 {
		t.Fatalf("index pushed max_bytes output to %d bytes", len(small))
	}
}

func TestKBGetRecordingShortOutputIsUnchangedAndNoIndex(t *testing.T) {
	e := newWindowTestEngine(t)
	start := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	segments := []kb.RecordingSegment{
		{Start: 3600, End: 3601, Text: "First synthetic line"},
		{Start: 3660, End: 3661, Text: "Second synthetic line"},
	}
	putWindowTestRecording(t, e, start, segments)

	out, err := renderWindowTestTool(e, "", "", "", nil, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "[transcript hour index]") {
		t.Fatalf("short recording got an index:\n%s", out)
	}
	d, err := e.Get(kb.KindRecording, windowTestRecordingID, kbGetDefaultRecentChars)
	if err != nil {
		t.Fatal(err)
	}
	want := RenderKBGetBounded(e, kb.KindRecording, d, "", 0, 0, 0, time.UTC, i18n.En, "", nil, nil, nil)
	if out != want {
		t.Fatalf("short kb_get changed bytes:\n--- got ---\n%s\n--- want ---\n%s", out, want)
	}
}

func TestRecordingFitDoesNotCallATranscriptCutWhenOnlyMetaIsOmitted(t *testing.T) {
	e := newWindowTestEngine(t)
	start := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	d := &kb.Detail{
		Kind:     kb.KindRecording,
		ID:       windowTestRecordingID,
		Path:     t.TempDir(),
		Meta:     json.RawMessage(`{"synthetic":"` + strings.Repeat("m", 6000) + `"}`),
		Recent:   "- 11:00:00 short transcript\n",
		Segments: []kb.RecordingSegment{{Start: 3600, Text: "short transcript"}},
	}
	rec := kb.Recording{StartedAt: start}
	render := kbGetRender{
		e: e, kind: kb.KindRecording, detail: d, section: "",
		loc: time.UTC, lang: i18n.En,
	}
	_, info := render.run(1024)
	if info.transcriptCut() {
		t.Fatalf("a short transcript was classified as cut while only metadata was omitted: %+v", info.fit)
	}
	plan := &recordingPlan{rec: rec, zone: time.UTC, section: ""}
	if !plan.indexAllowed() {
		t.Fatal("default view should allow an index")
	}
}
