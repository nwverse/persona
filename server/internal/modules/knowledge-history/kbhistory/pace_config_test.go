package kbhistory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The paces kb.history's profiles and overrides in manager.json give (the assistant's TestHistoryConfigFromManagerJSON
// reads the file): a profile's defaults with the overrides over them, and slow_factor stretching every interval and
// rest. Moved here with the import (#14407).
func TestPaceFromManagerJSON(t *testing.T) {
	var h assistantwire.KBHistory
	raw := `{"enabled":true,"sources":{"zeta":{"profile":"standard","needs_search_index":false,"interval_seconds":[4,9]},"alpha":{"page_limit":5,"quiet_hours":2}}}`
	if err := json.Unmarshal([]byte(raw), &h); err != nil {
		t.Fatal(err)
	}
	z, a := PaceFor(h.Sources[0]), PaceFor(h.Sources[1])
	if z.Profile != "standard" || z.Interval != (assistantwire.KBRange{4, 9}) || h.Sources[0].SearchIndexNeeded() {
		t.Fatalf("zeta %+v", z)
	}
	if a.Profile != "careful" || a.PageLimit != 5 || a.QuietHours != (assistantwire.KBRange{2, 2}) || !h.Sources[1].SearchIndexNeeded() {
		t.Fatalf("alpha %+v", a)
	}
	// slow_factor stretches every interval and rest.
	var two assistantwire.KBHistory
	if err := json.Unmarshal([]byte(`{"sources":{"x":{"profile":"standard","slow_factor":2}}}`), &two); err != nil {
		t.Fatal(err)
	}
	if p := PaceFor(two.Sources[0]); p.Interval != (assistantwire.KBRange{6, 16}) || p.Rest != (assistantwire.KBRange{4, 20}) {
		t.Fatalf("slow factor %+v", p)
	}
	if Indexed(nil) { // not open: nothing says it has one (was in the assistant's TestHistoryWaitsForTheSearchIndexTheLaneBuilds)
		t.Fatal("no knowledge base, yet indexed")
	}
}

func TestNullStatusJSONAndReasonTextPreservation(t *testing.T) {
	data := t.TempDir()
	statusPath := historyStatusPath(data)
	if err := os.MkdirAll(filepath.Dir(statusPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statusPath, []byte("null\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadStatus(data); got == nil {
		t.Fatal("ReadStatus returned nil map for null status.json")
	}
	UpdateStatus(data, "lark", func(st *SourceStatus) {
		st.State = "running"
	})
	if got := ReadStatus(data)["lark"].State; got != "running" {
		t.Fatalf("UpdateStatus after null status.json: got %q, want running", got)
	}

	r := historyReason{
		Code: "source_stop",
		Args: map[string]string{"text": "clobbered"},
		Text: "rate limited",
	}
	if got := historyReasonText(i18n.En, r); got != "the source asked to stop: rate limited" {
		t.Fatalf("historyReasonText = %q, want %q", got, "the source asked to stop: rate limited")
	}
}
