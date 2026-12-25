//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
	"github.com/nwverse/persona/server/extensions/recording/summarywriter"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// countingModel answers every minutes call with the same made-up minutes and counts the calls; during runs within one.
type countingModel struct {
	calls  int
	during func()
}

func (m *countingModel) CompleteJSON(context.Context, string, string, string, int) ([]byte, error) {
	m.calls++
	if during := m.during; during != nil {
		m.during = nil
		during()
	}
	return []byte(`{"title":"Sample planning","where":"","attendees":["Ada"],"headline":"Keep the cap","conclusions":[{"text":"Keep the cap","line":2}],"topics":[{"title":"Cap","group":"Plan","icon":"release","points":[{"text":"The cap stays","line":1}],"decisions":[{"text":"Keep it","line":2}]}],"actions":[],"open":[],"debates":[]}`), nil
}

// recordingWriters are the recording extension's writers over e's real store, reached the way the extension reaches it.
func recordingWriters(tb testing.TB, e *kb.Engine, model summarywriter.ModelCompleter, clock func() time.Time) (*docwriter.Service, func(...summarywriter.Option) *summarywriter.Service) {
	tb.Helper()
	adapter := kbdocadapt.New(e)
	ln, err := net.Listen("unix", filepath.Join(tb.TempDir(), "kb.sock"))
	if err != nil {
		tb.Fatal(err)
	}
	srv := &http.Server{Handler: meetingbook.NewSessionHandler(
		func(context.Context) (recordingwire.KBDocStore, error) { return adapter, nil },
		func(context.Context) (any, error) { return e.RecordingCore(), nil })}
	go func() { _ = srv.Serve(ln) }()
	client, err := kbport.NewClient(ln.Addr().String(), "grant")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = client.Close(); _ = srv.Close() })
	return docwriter.New(client, docwriter.WithClock(clock)), func(opts ...summarywriter.Option) *summarywriter.Service {
		return summarywriter.New(client, model, append(opts, summarywriter.WithClock(clock))...)
	}
}

func phoneSends(tb testing.TB, d *docwriter.Service, revision int64, at time.Time, complete bool, lines ...string) docwriter.RecordingStatus {
	tb.Helper()
	u := cutoverUpload(revision, at, lines...)
	u.Title = ""
	out, err := d.PutRecording(context.Background(), docwriter.PutRecordingRequest{
		ID: cutoverReplayID, Upload: candidateUpload(u), Duration: u.Duration, Complete: complete, Attendance: u.Attendance,
	})
	if err != nil {
		tb.Fatalf("upload %d: %v", revision, err)
	}
	return out.Status
}

// upload numbers a phone's uploads as the apps do, by the clock in milliseconds.
func upload(n int64) int64 { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).UnixMilli() + n }

// A meeting that has its minutes keeps them: the rounds after it call no model, and saves of the server's own (the
// minutes, a name) neither make them again nor change the number by which a phone sees that its upload is there.
func TestRecordingContentRevisionThroughTheRealStore(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	e := openCutoverEngine(t, t.TempDir())
	model := &countingModel{}
	docs, newSummaries := recordingWriters(t, e, model, clock)
	summaries := newSummaries()
	rounds := func(n int) {
		t.Helper()
		for range n {
			now = now.Add(2 * time.Minute)
			if _, err := summaries.WriteMinutes(t.Context(), 2); err != nil {
				t.Fatalf("minutes round: %v", err)
			}
		}
	}
	stored := func() *recordingwire.Recording {
		r, ok := e.Store.Recording(cutoverReplayID)
		if !ok {
			t.Fatal("no recording")
		}
		return r
	}

	phoneSends(t, docs, upload(1), now, false, "one", "two")
	phoneSends(t, docs, upload(2), now, true, "one", "two", "three")
	rounds(5)
	if r := stored(); model.calls != 1 || r.Revision != upload(2) || r.MinutesRev != upload(2) || r.MinutesState != recordingwire.MinutesReady {
		t.Fatalf("after five rounds: %d calls, revision %d, minutes of %d, %q", model.calls, r.Revision, r.MinutesRev, r.MinutesState)
	}
	for _, name := range []string{"First name", "Second name", "Third name"} {
		if _, err := docs.Rename(t.Context(), docwriter.RenameRequest{ID: cutoverReplayID, Title: name}); err != nil {
			t.Fatal(err)
		}
	}
	rounds(2)
	if model.calls != 1 {
		t.Fatalf("three names made the minutes again: %d calls", model.calls)
	}
	if got := phoneSends(t, docs, upload(3), now, true, "one corrected", "two corrected", "three", "four, from the last pass"); got != docwriter.StatusStored {
		t.Fatalf("the phone's corrected transcript: %q, want stored", got)
	}
	if r := stored(); r.Segments != 4 || r.Revision != upload(3) {
		t.Fatalf("stored %d lines, revision %d", r.Segments, r.Revision)
	}
	rounds(3)
	if model.calls != 2 {
		t.Fatalf("new text: %d calls, want one more", model.calls)
	}
	model.during = func() { phoneSends(t, docs, upload(5), now, true, "one", "two", "three", "four", "five") }
	phoneSends(t, docs, upload(4), now, true, "one", "two", "three", "four")
	rounds(4)
	if r := stored(); model.calls != 4 || r.Revision != upload(5) || r.MinutesRev != upload(5) {
		t.Fatalf("an upload while the model wrote: %d calls, revision %d, minutes of %d", model.calls, r.Revision, r.MinutesRev)
	}
	if got := phoneSends(t, docs, upload(1), now, false, "one"); got != docwriter.StatusStale {
		t.Fatalf("an upload that really is older: %q, want stale", got)
	}
}

// A recording whose saves had raised its revision, minutes included, needs no conversion: its minutes are made once more.
func TestRecordingLeftBehindGetsItsMinutesOnce(t *testing.T) {
	now, dir, model := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), t.TempDir(), &countingModel{}
	clock := func() time.Time { return now }
	open := func() (*kb.Engine, *docwriter.Service, func()) {
		e := openCutoverEngine(t, dir)
		docs, newSummaries := recordingWriters(t, e, model, clock)
		summaries := newSummaries()
		return e, docs, func() {
			now = now.Add(2 * time.Minute)
			if _, err := summaries.WriteMinutes(t.Context(), 2); err != nil {
				t.Fatal(err)
			}
		}
	}
	e, docs, round := open()
	phoneSends(t, docs, upload(1), now, true, "one", "two")
	round()
	path, meta := e.Store.Path(kb.KindRecording, cutoverReplayID, "meta.json"), map[string]any{}
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &meta) != nil {
		t.Fatal(err)
	}
	delete(meta, "doc_commits")
	meta["revision"], meta["minutes_rev"] = upload(1)+208, upload(1)+207
	raw, _ = json.Marshal(meta)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	e, _, round = open()
	for range 4 {
		round()
	}
	if r, ok := e.Store.Recording(cutoverReplayID); !ok || model.calls != 2 || r.Revision != upload(1)+208 || r.MinutesRev != r.Revision {
		t.Fatalf("%d calls, want one more; revision %d, minutes of %d", model.calls, r.Revision, r.MinutesRev)
	}
}
