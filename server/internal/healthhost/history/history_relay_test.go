package history

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestRelayedOversizedSamplesExportRecoversThroughPages(t *testing.T) {
	const path = "/api/v1/assistant/health/history/samples"
	const marker = "synthetic-history-sample-"
	const count = 2049
	store := &fakeHistoryStore{samples: make([]assistantwire.HealthArchiveSample, count)}
	metadata := assistantwire.HealthArchiveMetadata(`{"note":"` + strings.Repeat("x", 256<<10) + `"}`)
	for index := range store.samples {
		store.samples[index] = assistantwire.HealthArchiveSample{
			Seq: assistantwire.HealthArchiveSeq(index + 1), UUID: assistantwire.HealthArchiveSampleUUID(fmt.Sprintf("sample-%d", index+1)),
			Of: "heart_rate", SourceName: marker,
		}
		if index < 264 {
			store.samples[index].Metadata = metadata
		}
	}
	mux := historyMux(store)
	get := func(route, query string) assistantwire.HTTPResponse {
		t.Helper()
		response, err := managerhost.ServeRelayedHTTP(t.Context(), mux, assistantwire.HTTPRequest{
			Method: http.MethodGet, Path: route, Query: query,
			Header: http.Header{assistantwire.RoleHeader: {"full"}, "Accept-Language": {"en"}},
		}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	export := get(path+"/export", "limit=64")
	if export.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("export status = %d with %d bytes, want 413", export.Status, len(export.Body))
	}
	headers := export.CanonicalHeader()
	if !strings.HasPrefix(headers.Get("Content-Type"), "application/json") || headers.Get("Content-Disposition") != "" || headers.Get("Content-Encoding") != "" {
		t.Fatalf("unexpected error response headers: %v", headers)
	}
	type sizeError struct {
		Code    string          `json:"code"`
		Error   string          `json:"error"`
		Next    json.RawMessage `json:"next"`
		Changes json.RawMessage `json:"changes"`
	}
	var failure sizeError
	if err := json.Unmarshal(export.Body, &failure); err != nil || failure.Code != "health_samples_export_too_large" || bytes.Contains(export.Body, []byte(marker)) {
		t.Fatalf("expected a single error without sample data, got code %q, err %v", failure.Code, err)
	}
	for _, hint := range []string{path, "after", "limit", "next"} {
		if !strings.Contains(failure.Error, hint) {
			t.Fatalf("missing %q in paging guidance: %q", hint, failure.Error)
		}
	}
	if store.opens != 1 || store.closes != 1 {
		t.Fatalf("export opened %d snapshots and closed %d", store.opens, store.closes)
	}
	seen := 0
	for cursor := "0"; seen < count; {
		query := "after=" + cursor + "&types=heart_rate"
		if seen == 64 {
			oversized := get(path, query+"&limit=200")
			if oversized.Status != http.StatusRequestEntityTooLarge || bytes.Contains(oversized.Body, []byte(marker)) {
				t.Fatalf("large page after %s: got %d and %d bytes, want 413 without samples", cursor, oversized.Status, len(oversized.Body))
			}
			var pageFailure sizeError
			if err := json.Unmarshal(oversized.Body, &pageFailure); err != nil || pageFailure.Code != "health_samples_page_too_large" {
				t.Fatalf("large page: got code %q, err %v", pageFailure.Code, err)
			}
			if pageFailure.Next != nil || pageFailure.Changes != nil {
				t.Fatal("oversized page returned a cursor or partial changes")
			}
			for _, hint := range []string{"limit", "after", "types"} {
				if !strings.Contains(pageFailure.Error, hint) {
					t.Fatalf("missing %q in retry guidance: %q", hint, pageFailure.Error)
				}
			}
		}
		response := get(path, query+"&limit=64")
		var page pageBody[struct {
			Seq int `json:"seq"`
		}]
		if err := json.Unmarshal(response.Body, &page); err != nil || response.Status != http.StatusOK || len(page.Changes) != min(64, count-seen) {
			t.Fatalf("page after %s: status %d, rows %d, err %v", cursor, response.Status, len(page.Changes), err)
		}
		for _, sample := range page.Changes {
			seen++
			if sample.Seq != seen {
				t.Fatalf("got sequence %d, want %d", sample.Seq, seen)
			}
		}
		if seen > count || page.Next != strconv.Itoa(seen) || page.HasMore != (seen < count) {
			t.Fatalf("after %d samples: next=%s, has_more=%t", seen, page.Next, page.HasMore)
		}
		cursor = page.Next
	}
}
