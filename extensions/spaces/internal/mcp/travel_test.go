package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func travelSession(t *testing.T, dir string) (*session, string) {
	t.Helper()
	s := start(t, store.Open(dir))
	t.Cleanup(s.finish)
	s.done("space_write", `{"template":"travel","name":"Weekend"}`)
	result := s.done("entity_write", `{"type":"trip","title":"Two cities","values":{"start":"2026-04-01","end":"2026-04-03","budget":400}}`)
	id := asStr(t, get(t, result, "id"))
	report := s.done("trip_report", fmt.Sprintf(`{"trip_id":%q}`, id))
	rev := asStr(t, get(t, report, "revision"))
	s.failed("trip_setup", fmt.Sprintf(`{"trip_id":%q,"enabled":true}`, id))
	s.failed("trip_setup", fmt.Sprintf(`{"trip_id":%q,"revision":%q,"enabled":true,"trip_zone":"Local"}`, id, rev))
	s.done("trip_setup", fmt.Sprintf(`{"trip_id":%q,"revision":%q,"enabled":true,"trip_zone":"Europe/London","connection_min":35}`, id, rev))
	return s, id
}

func TestTripToolsAcrossSeparateHandles(t *testing.T) {
	dir := t.TempDir()
	s, id := travelSession(t, dir)
	s.done("entity_write", `{"entities":[{"type":"plan","title":"Train","values":{"trip":"Two cities","date":"2026-04-01","start_time":"08:30","end_time":"12:00","end_zone":"Europe/Paris","cost":130}},{"type":"plan","title":"Lunch","values":{"trip":"Two cities","date":"2026-04-01","start_time":"12:10","end_time":"13:00","start_zone":"Europe/Paris"}},{"type":"pack","title":"Guide","values":{"trip":"Two cities"}}]}`)
	readFile := func() string {
		b, err := os.ReadFile(filepath.Join(dir, "spaces.json"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	before := readFile()
	args := fmt.Sprintf(`{"trip_id":%q}`, id)
	read := s.done("trip_report", args)
	if get(t, read, "totals", "short_connections") != 1.0 || get(t, read, "spending", "remaining") != "270" || get(t, read, "totals", "unpacked") != 1.0 {
		t.Fatal(read)
	}
	issues := s.done("trip_report", fmt.Sprintf(`{"trip_id":%q,"section":"review"}`, id))
	if get(t, issues, "matches") != 1.0 || get(t, issues, "plans", 0, "title") != "Lunch" {
		t.Fatal(issues)
	}
	packing := s.done("trip_report", fmt.Sprintf(`{"trip_id":%q,"section":"unpacked"}`, id))
	if get(t, packing, "packing", 0, "title") != "Guide" {
		t.Fatal(packing)
	}
	cal := s.done("trip_calendar", args)
	if get(t, cal, "events") != 2.0 || !strings.Contains(asStr(t, get(t, cal, "icalendar")), "DTSTART:20260401T073000Z") {
		t.Fatal(cal)
	}
	previewArgs := fmt.Sprintf(`{"trip_id":%q,"new_start":"2026-04-05"}`, id)
	preview := s.done("trip_preview", previewArgs)
	if before != readFile() {
		t.Fatal("a read-only tool wrote to disk")
	}
	apply := func(p any) string {
		return fmt.Sprintf(`{"trip_id":%q,"new_start":"2026-04-05","preview":%q}`, id, get(t, p, "preview"))
	}
	second := start(t, store.Open(dir))
	defer second.finish()
	second.done("entity_write", `{"type":"plan","title":"Walk","values":{"trip":"Two cities","date":"2026-04-02"}}`)
	edited := readFile()
	s.failed("trip_shift", apply(preview))
	if edited != readFile() {
		t.Fatal("stale preview overwrote new data")
	}
	saved := s.done("trip_shift", apply(s.done("trip_preview", previewArgs)))
	if get(t, saved, "dated_plans") != 3.0 || get(t, second.done("trip_report", args), "end") != "2026-04-07" {
		t.Fatal(saved)
	}
	second.done("trip_shift", fmt.Sprintf(`{"trip_id":%q,"new_start":%q,"preview":%q}`, id, get(t, saved, "undo_start"), get(t, saved, "undo_preview")))
	if get(t, s.done("trip_report", args), "start") != "2026-04-01" {
		t.Fatal("undo missing after reload")
	}
}

func TestTripReportPagingAndArgumentValidation(t *testing.T) {
	s, id := travelSession(t, "")
	for i := range pageSize + 1 {
		s.done("entity_write", fmt.Sprintf(`{"type":"plan","title":"Stop %02d","values":{"trip":%q}}`, i, id))
	}
	first := s.done("trip_report", fmt.Sprintf(`{"trip_id":%q}`, id))
	if get(t, first, "next_offset") != float64(pageSize) || get(t, first, "totals", "undated") != float64(pageSize+1) {
		t.Fatal("incorrect coverage")
	}
	continuation := fmt.Sprintf(`{"trip_id":%q,"offset":%d,"revision":%q}`, id, pageSize, get(t, first, "revision"))
	last := s.done("trip_report", continuation)
	if len(asList(t, get(t, last, "plans"))) != 1 || get(t, last, "plans", 0, "title") != "Stop 20" {
		t.Fatal(last)
	}
	for _, extra := range []string{`"offset":-1`, `"offset":10`, `"section":"secret"`, `"date":"2026-01-01"`} {
		s.failed("trip_report", fmt.Sprintf(`{"trip_id":%q,%s}`, id, extra))
	}
	s.failed("trip_report", `{}`)
	s.failed("trip_report", `{"trip_id":"unknown"}`)
	s.failed("trip_shift", fmt.Sprintf(`{"trip_id":%q,"new_start":"2026-05-01"}`, id))
	s.done("entity_write", fmt.Sprintf(`{"type":"pack","title":"Item","values":{"trip":%q}}`, id))
	s.failed("trip_report", continuation)
}

// Two writers can legitimately preview the same day from different
// processes. Only one can commit that snapshot, even across different stores.
func TestConcurrentTripChangesHaveOneWinner(t *testing.T) {
	dir := t.TempDir()
	s, id := travelSession(t, dir)
	result := make(chan error, 2)
	var startLine sync.WaitGroup
	startLine.Add(1)
	tool, ok := find("trip_shift")
	if !ok || tool.Read {
		t.Fatal("missing write tool")
	}
	for _, day := range []string{"2026-06-11", "2026-07-11"} {
		preview := s.done("trip_preview", fmt.Sprintf(`{"trip_id":%q,"new_start":%q}`, id, day))
		raw, _ := json.Marshal(map[string]any{"trip_id": id, "new_start": day, "preview": get(t, preview, "preview")})
		go func() {
			writer := server{st: store.Open(dir), now: clock()}
			startLine.Wait()
			_, err := writer.run(tool, raw)
			result <- err
		}()
	}
	startLine.Done()
	a, b := <-result, <-result
	if (a == nil) == (b == nil) {
		t.Fatalf("expected one winner, got %v and %v", a, b)
	}
}
