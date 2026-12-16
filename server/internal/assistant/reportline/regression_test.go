package reportline

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/callwindow/callwindowtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The report lines on the manager's own store (Postgres): the setting as the owner saves it, and the lines it paces.

// openStore is an own migrated manager database for one test; the test is skipped without the test database.
func openStore(t *testing.T) *db.DB {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("set " + dbtest.Env + " to run the report lines on Postgres")
	}
	own, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatalf("own database: %v", err)
	}
	t.Cleanup(drop)
	pg, err := db.Open(t.Context(), own, db.ManagerSet)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(pg.Close)
	return pg
}

// pacedOn is Lines on a fake clock writing lines with m's model.
func pacedOn(t *testing.T, srv *httptest.Server) (*Lines, *callwindowtest.Clock, *ai.Client) {
	t.Cleanup(srv.Close)
	clk := callwindowtest.New(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))
	l := &Lines{}
	l.SetClock(clk)
	t.Cleanup(l.Stop)
	return l, clk, ai.New(ai.Config{BaseURL: srv.URL, APIKey: "fixture-key", Model: "qa-triage"})
}

// Numbers whose duration would overflow are refused, not wrapped into range.
func TestSetRejectsOverflowingNumbers(t *testing.T) {
	pg := openStore(t)
	for _, raw := range []string{`{"debounce_seconds":36028797018963968}`, `{"debounce_seconds":36028797018963969}`,
		`{"debounce_seconds":-36028797018963968}`} {
		if _, _, _, err := Set(t.Context(), pg, json.RawMessage(raw)); err == nil {
			t.Errorf("%s was accepted", raw)
		}
	}
}

// Report lines turned off while a line waits for its window: the line is not written when the window ends.
func TestTurningLinesOffDropsTheWaitingLine(t *testing.T) {
	pg := openStore(t)
	model := &countingModel{}
	lines, clk, m := pacedOn(t, httptest.NewServer(model))
	report := func(text string) {
		lines.Report(t.Context(), pg, "todo-1", func() { _ = Paraphrase(t.Context(), m, "en", "Migrate DB", "progress", text, t.Logf) })
	}
	report("step 1 done")
	clk.Advance(10 * time.Second)
	report("step 2 done")
	if model.calls() != 1 {
		t.Fatalf("before the window's end: %d calls, want 1", model.calls())
	}
	clk.Advance(10 * time.Second)
	_, _, apply, err := Set(t.Context(), pg, json.RawMessage(`{"enabled":false}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	clk.Advance(40 * time.Second)
	if model.calls() != 1 {
		t.Fatalf("a line waiting when report lines were turned off was written: %d calls", model.calls())
	}
}

// Reports inside one window come down to one line, the newest report's; a change of the window applies from the next
// report; and the change's card reads well in every language.
func TestLinesCoalesceToTheNewestReport(t *testing.T) {
	pg := openStore(t)
	var mu sync.Mutex
	var asked []string
	lines, clk, m := pacedOn(t, httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		if len(in.Messages) > 0 {
			asked = append(asked, in.Messages[0].Content)
		}
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": "Summary ok."}}})
	})))
	count := func() (int, []string) {
		mu.Lock()
		defer mu.Unlock()
		return len(asked), append([]string(nil), asked...)
	}
	report := func(text string) {
		lines.Report(t.Context(), pg, "task-1", func() { _ = Paraphrase(t.Context(), m, "en", "Release", "progress", text, t.Logf) })
	}
	report("report-1")
	for _, text := range []string{"report-2", "report-3", "report-4", "report-5", "report-6-newest"} {
		clk.Advance(5 * time.Second)
		report(text)
	}
	if n, _ := count(); n != 1 {
		t.Fatalf("inside the window: %d calls, want 1", n)
	}
	clk.Advance(35 * time.Second)
	if n, got := count(); n != 2 || !strings.Contains(got[1], "report-6-newest") {
		t.Fatalf("the window's end: %d calls, asked %q; want the newest report", n, got)
	}

	_, card, apply, err := Set(t.Context(), pg, json.RawMessage(`{"debounce_seconds":0}`))
	if err != nil || card == nil || apply == nil {
		t.Fatalf("a change: %v", err)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		if text := card(lang); text == "" || strings.Contains(text, "change_report_lines") || strings.Contains(text, "{before}") || strings.Contains(text, "{after}") {
			t.Errorf("the %s card: %q", lang, text)
		}
	}
	if _, err := apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	report("report-7")
	report("report-8")
	if n, _ := count(); n != 4 {
		t.Fatalf("with no window: %d calls, want every report's", n)
	}
}
