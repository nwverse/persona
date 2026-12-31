package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestRunHistoryExecuteReusesDailyPipelineAndPreservesInvariants verifies end-to-end
// in package main that RunHistoryExecute wires Curator's daily pipeline port
// (dailyParts chunking, speaker attribution, verify.Window multi-day day/origN
// mapping, and Curator.Observe ingestion) while enforcing all history invariants:
//   - Candidate status, Era=history, Count=0;
//   - preserving newer Last dates when merging into an existing live entry;
//   - never resurrecting deleted, rejected, tombstoned, or user-edited entries;
//   - rejecting fabricated quotes via verify.Window.
func TestRunHistoryExecuteReusesDailyPipelineAndPreservesInvariants(t *testing.T) {
	root := t.TempDir()
	writeFile := func(rel, body string) {
		t.Helper()
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("owner.json", `{"name":"Orion","aliases":["Ori"]}`)
	writeFile("projects/proj-cedar/meta.json", `{"id":"proj-cedar","name":"Project Cedar"}`)
	writeFile("chats/pipe-dm/meta.json", `{
		"id":"pipe-dm",
		"source":"synth-im",
		"kind":"dm",
		"name":"Synthetic Pipe DM",
		"projects":["proj-cedar"],
		"messages":4,
		"last_at":"2025-02-05T10:00:00Z"
	}`)
	writeFile("chats/pipe-dm/messages/2025-01-10.md",
		"- 09:00 我: Project Cedar uses Postgres for state.\n"+
			"- 09:05 我: Deleted legacy claim text.\n"+
			"- 09:06 我: Rejected legacy claim text.\n"+
			"- 09:07 我: User edited legacy claim text.\n",
	)
	writeFile("chats/pipe-dm/messages/2025-02-05.md",
		"- 10:00 我: Project Cedar runs in harbor-west.\n",
	)

	fx, err := kbsrc.LoadFixture(root)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pinned := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)

	// Seed pre-existing live, deleted, rejected, and user-edited entries keyed by curate.EntryID.
	liveID := curate.EntryID(entry.World, entry.Action, "Project Cedar uses Postgres for state.", "")
	delID := curate.EntryID(entry.World, entry.Action, "Deleted legacy claim text.", "")
	rejID := curate.EntryID(entry.World, entry.Action, "Rejected legacy claim text.", "")
	editID := curate.EntryID(entry.World, entry.Action, "User edited legacy claim text.", "")

	st.Lock()
	st.S.Entries[liveID] = &entry.Entry{
		ID: liveID, Facet: entry.World, Grain: entry.Action, Type: "decision",
		Text: "Project Cedar uses Postgres for state.", Subject: "project:proj-cedar",
		First: "2026-05-01", Last: "2026-08-15", Count: 2, Status: entry.Stable, Origin: entry.Behavior,
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live-dm", Day: "2026-08-15", N: 1, Who: entry.WhoSelf, Quote: "Project Cedar uses Postgres for state."}},
	}
	st.S.Entries[delID] = &entry.Entry{
		ID: delID, Facet: entry.World, Grain: entry.Action, Text: "Deleted legacy claim text.",
		First: "2025-01-10", Last: "2025-01-10", Status: entry.Candidate, Deleted: true,
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/pipe-dm", Day: "2025-01-10", N: 2, Era: entry.EraHistory}},
	}
	st.S.Entries[rejID] = &entry.Entry{
		ID: rejID, Facet: entry.World, Grain: entry.Action, Text: "Rejected legacy claim text.",
		First: "2025-01-10", Last: "2025-01-10", Status: entry.Candidate,
		Verdicts: []entry.Verdict{{Mark: "wrong", At: "2026-01-01T00:00:00Z", By: "user"}},
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/pipe-dm", Day: "2025-01-10", N: 3, Era: entry.EraHistory}},
	}
	st.S.Entries[editID] = &entry.Entry{
		ID: editID, Facet: entry.World, Grain: entry.Action, Text: "User edited legacy claim text.",
		User:  &entry.UserEdit{Text: "User customized wording.", At: "2026-02-01T00:00:00Z"},
		First: "2025-01-10", Last: "2025-01-10", Status: entry.Candidate,
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/pipe-dm", Day: "2025-01-10", N: 4, Era: entry.EraHistory}},
	}
	st.Unlock()

	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.HistoryLane.Enabled = true
	cfg.HistoryLane.Mode = curate.HistoryModePilot
	cfg.HistoryLane.PilotMonths = []string{"2025-01", "2025-02"}
	cfg.HistoryLane.HistoryHorizon = "2026-03-01"
	cfg.HistoryLane.MaxBytesPerNight = 0
	cfg.HistoryLane.MaxDaysPerNight = 0

	a := newApp()
	a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned }}
	a.openLedger(st.Dir)
	t.Cleanup(a.Close)

	hs, err := history.Open(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range []history.QueueItem{
		{Chat: "pipe-dm", Day: "2025-01-10", Fingerprint: "fp-pipe-jan", Era: history.EraHistory, Source: "synth-im", Batch: "pipe-test", EnqueuedAt: "2026-12-01T00:00:00Z", Kind: history.QueueKindEnqueued},
		{Chat: "pipe-dm", Day: "2025-02-05", Fingerprint: "fp-pipe-feb", Era: history.EraHistory, Source: "synth-im", Batch: "pipe-test", EnqueuedAt: "2026-12-01T00:01:00Z", Kind: history.QueueKindEnqueued},
	} {
		if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	var calls atomic.Int32
	caller := &pipelineTestCaller{fn: func(_ context.Context, req history.ContractRequest) (string, error) {
		calls.Add(1)
		// Composite lines: 1..4 from 2025-01-10, line 5 from 2025-02-05 (origN=1).
		// Include one fabricated quote to prove verify.Window rejects it.
		return `{
		  "summary": [],
		  "facts": [
		    {
		      "claim": "Project Cedar uses Postgres for state.",
		      "about": "projects/proj-cedar",
		      "when": "2025-01-10",
		      "kind": "decision",
		      "moment": "kb_lookup",
		      "impact": "report Project Cedar database choice",
		      "impact_object": "Project Cedar",
		      "domain": "work",
		      "confidence": "high",
		      "evidence": [{"n": 1, "quote": "Project Cedar uses Postgres for state.", "speaker": "我"}]
		    },
		    {
		      "claim": "Deleted legacy claim text.",
		      "about": "projects/proj-cedar",
		      "when": "2025-01-10",
		      "kind": "status",
		      "moment": "kb_lookup",
		      "impact": "report legacy status",
		      "impact_object": "Project Cedar",
		      "domain": "work",
		      "confidence": "high",
		      "evidence": [{"n": 2, "quote": "Deleted legacy claim text.", "speaker": "我"}]
		    },
		    {
		      "claim": "Rejected legacy claim text.",
		      "about": "projects/proj-cedar",
		      "when": "2025-01-10",
		      "kind": "status",
		      "moment": "kb_lookup",
		      "impact": "report rejected legacy status",
		      "impact_object": "Project Cedar",
		      "domain": "work",
		      "confidence": "high",
		      "evidence": [{"n": 3, "quote": "Rejected legacy claim text.", "speaker": "我"}]
		    },
		    {
		      "claim": "User edited legacy claim text.",
		      "about": "projects/proj-cedar",
		      "when": "2025-01-10",
		      "kind": "status",
		      "moment": "kb_lookup",
		      "impact": "report edited legacy status",
		      "impact_object": "Project Cedar",
		      "domain": "work",
		      "confidence": "high",
		      "evidence": [{"n": 4, "quote": "User edited legacy claim text.", "speaker": "我"}]
		    },
		    {
		      "claim": "Project Cedar runs in harbor-west.",
		      "about": "projects/proj-cedar",
		      "when": "2025-02-05",
		      "kind": "status",
		      "moment": "kb_lookup",
		      "impact": "report Project Cedar deployment region",
		      "impact_object": "Project Cedar",
		      "domain": "work",
		      "confidence": "high",
		      "evidence": [{"n": 5, "quote": "Project Cedar runs in harbor-west.", "speaker": "我"}]
		    },
		    {
		      "claim": "Hallucinated region harbor-moon.",
		      "about": "projects/proj-cedar",
		      "when": "2025-02-05",
		      "kind": "status",
		      "moment": "kb_lookup",
		      "impact": "report hallucinated region",
		      "impact_object": "Project Cedar",
		      "domain": "work",
		      "confidence": "high",
		      "evidence": [{"n": 5, "quote": "never existed in transcript", "speaker": "我"}]
		    }
		  ],
		  "mentions": [],
		  "assertions": [],
		  "observations": []
		}`, nil
	}}
	a.histSeams = &historyRunSeams{
		Caller:       caller,
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 12 },
	}

	rep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("RunHistoryExecute: %v", err)
	}
	// Both days packed into 1 composite call.
	if calls.Load() != 1 || rep.ModelCalls != 1 {
		t.Fatalf("model calls = %d/%d, want 1", calls.Load(), rep.ModelCalls)
	}
	if rep.Processed != 2 || rep.Acked != 2 {
		t.Fatalf("processed/acked = %d/%d, want 2/2 (report=%+v)", rep.Processed, rep.Acked, rep)
	}

	st.Lock()
	defer st.Unlock()
	// 1. Fresh day-2 entry ingested via Curator.Observe with Candidate, Count=0, Era=history, Day=2025-02-05, OrigN=1.
	febID := curate.EntryID(entry.World, entry.Action, "Project Cedar runs in harbor-west.", "")
	febEnt := st.S.Entries[febID]
	if febEnt == nil {
		t.Fatalf("fresh day-2 entry %s missing from state", febID)
	}
	if febEnt.Status != entry.Candidate || febEnt.Count != 0 || febEnt.First != "2025-02-05" || febEnt.Last != "2025-02-05" {
		t.Errorf("fresh history entry invariants violated: status=%q count=%d first=%q last=%q",
			febEnt.Status, febEnt.Count, febEnt.First, febEnt.Last)
	}
	febEv := st.S.EntryEvidence(febEnt)
	if len(febEv) != 1 || febEv[0].Era != entry.EraHistory || febEv[0].Day != "2025-02-05" || febEv[0].N != 1 {
		t.Errorf("fresh history evidence not mapped cleanly: %+v", febEv)
	}

	// 2. Existing live entry merged history evidence without bumping Count or clobbering newer Last!
	liveEnt := st.S.Entries[liveID]
	if liveEnt == nil || liveEnt.Count != 2 || liveEnt.Status != entry.Stable || liveEnt.Last != "2026-08-15" || liveEnt.First != "2025-01-10" {
		t.Errorf("live entry invariants damaged: count=%d status=%q first=%q last=%q",
			liveEnt.Count, liveEnt.Status, liveEnt.First, liveEnt.Last)
	}

	// 3. Deleted, rejected, user-edited entries NEVER resurrected or overwritten.
	if e := st.S.Entries[delID]; e == nil || !e.Deleted {
		t.Errorf("deleted entry resurrected: %+v", e)
	}
	if e := st.S.Entries[rejID]; e == nil || e.Live() {
		t.Errorf("rejected entry resurrected: %+v", e)
	}
	if e := st.S.Entries[editID]; e == nil || e.User == nil || e.User.Text != "User customized wording." {
		t.Errorf("user-edited entry overwritten: %+v", e)
	}

	// 4. Fabricated quote was rejected by verify.Window (never reached state).
	hallucID := curate.EntryID(entry.World, entry.Action, "Hallucinated region harbor-moon.", "")
	if st.S.Entries[hallucID] != nil {
		t.Errorf("fabricated quote was not rejected by verify.Window")
	}
}

func TestCurateHistoryDailyPipelineReusesDailyParts(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &curate.Curator{St: st, Cfg: curate.Defaults()}
	pipe := c.HistoryDailyPipeline()
	if pipe == nil {
		t.Fatal("HistoryDailyPipeline returned nil")
	}
	// Construct an oversized single day (~16K tokens > dailyBatchTokens=12000) to verify dailyParts chunking.
	lines := make([]history.KBMessage, 0, 40)
	longBody := strings.Repeat("detailed technical review notes for chunking ", 40)
	for i := 1; i <= 40; i++ {
		lines = append(lines, history.KBMessage{N: i, Text: "09:00 我: " + longBody})
	}
	parsed := history.ParseKBMessages(lines)
	chunks := pipe.ChunkLines(parsed)
	if len(chunks) < 2 {
		t.Fatalf("expected dailyParts to split >12K-token day into >=2 chunks, got %d", len(chunks))
	}
	// Verify every line is covered by at least one chunk and adjacent chunks overlap.
	seen := map[int]bool{}
	for _, ch := range chunks {
		for n := range ch.Shown {
			seen[n] = true
		}
	}
	if len(seen) != len(lines) {
		t.Fatalf("chunks covered %d/%d lines", len(seen), len(lines))
	}
	overlap := 0
	for n := range chunks[0].Shown {
		if chunks[1].Shown[n] {
			overlap++
		}
	}
	if overlap == 0 {
		t.Errorf("expected dailyParts overlap between adjacent chunks, got 0")
	}
	_ = json.Marshal
}

// TestRunHistoryExecuteBisectsOnVerifyWindowFailureAndReplaysArchive exercises
// bounded date-bisect retry triggered by a real verify.Window citation failure
// (NeedsBisect) on a multi-day pack, then verifies zero-model history-replay
// compatibility against the resulting per-day monthly archives.
func TestRunHistoryExecuteBisectsOnVerifyWindowFailureAndReplaysArchive(t *testing.T) {
	root := t.TempDir()
	writeFile := func(rel, body string) {
		t.Helper()
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("owner.json", `{"name":"Orion"}`)
	writeFile("projects/proj-oak/meta.json", `{"id":"proj-oak","name":"Project Oak"}`)
	writeFile("chats/bisect-dm/meta.json", `{
		"id":"bisect-dm",
		"source":"synth-im",
		"kind":"dm",
		"name":"Synthetic Bisect DM",
		"projects":["proj-oak"],
		"messages":2,
		"last_at":"2025-03-12T10:00:00Z"
	}`)
	writeFile("chats/bisect-dm/messages/2025-03-10.md", "- 09:00 我: Project Oak uses SQLite.\n")
	writeFile("chats/bisect-dm/messages/2025-03-12.md", "- 10:00 我: Project Oak deploys to harbor-north.\n")

	fx, err := kbsrc.LoadFixture(root)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pinned := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)

	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.HistoryLane.Enabled = true
	cfg.HistoryLane.Mode = curate.HistoryModePilot
	cfg.HistoryLane.PilotMonths = []string{"2025-03"}
	cfg.HistoryLane.HistoryHorizon = "2026-03-01"
	cfg.HistoryLane.MaxBytesPerNight = 0
	cfg.HistoryLane.MaxDaysPerNight = 0

	a := newApp()
	a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned }}
	a.openLedger(st.Dir)
	t.Cleanup(a.Close)

	hs, err := history.Open(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range []history.QueueItem{
		{Chat: "bisect-dm", Day: "2025-03-10", Fingerprint: "fp-bd-1", Era: history.EraHistory, Source: "synth-im", Batch: "bd", EnqueuedAt: "2026-12-01T00:00:00Z", Kind: history.QueueKindEnqueued},
		{Chat: "bisect-dm", Day: "2025-03-12", Fingerprint: "fp-bd-2", Era: history.EraHistory, Source: "synth-im", Batch: "bd", EnqueuedAt: "2026-12-01T00:01:00Z", Kind: history.QueueKindEnqueued},
	} {
		if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	var calls atomic.Int32
	caller := &pipelineTestCaller{fn: func(_ context.Context, req history.ContractRequest) (string, error) {
		calls.Add(1)
		// Composite 2-day request: return a bogus out-of-range anchor n=99 so verify.Window
		// rejects with ANCHOR_NOT_FOUND and triggers NeedsBisect -> splits into 2 single-day calls.
		if strings.Contains(req.UserJSON, "2025-03-10..2025-03-12") {
			return `{
			  "summary": [],
			  "facts": [{
			    "claim": "Project Oak uses SQLite.",
			    "about": "projects/proj-oak",
			    "when": "2025-03-10",
			    "kind": "decision",
			    "moment": "kb_lookup",
			    "impact": "report Project Oak storage engine",
			    "impact_object": "Project Oak",
			    "domain": "work",
			    "confidence": "high",
			    "evidence": [{"n": 99, "quote": "Project Oak uses SQLite.", "speaker": "我"}]
			  }],
			  "mentions": [],
			  "assertions": [],
			  "observations": []
			}`, nil
		}
		if strings.Contains(req.UserJSON, "2025-03-10") {
			return `{
			  "summary": [],
			  "facts": [{
			    "claim": "Project Oak uses SQLite.",
			    "about": "projects/proj-oak",
			    "when": "2025-03-10",
			    "kind": "decision",
			    "moment": "kb_lookup",
			    "impact": "report Project Oak storage engine",
			    "impact_object": "Project Oak",
			    "domain": "work",
			    "confidence": "high",
			    "evidence": [{"n": 1, "quote": "Project Oak uses SQLite.", "speaker": "我"}]
			  }],
			  "mentions": [],
			  "assertions": [],
			  "observations": []
			}`, nil
		}
		return `{
		  "summary": [],
		  "facts": [{
		    "claim": "Project Oak deploys to harbor-north.",
		    "about": "projects/proj-oak",
		    "when": "2025-03-12",
		    "kind": "status",
		    "moment": "kb_lookup",
		    "impact": "report Project Oak deployment region",
		    "impact_object": "Project Oak",
		    "domain": "work",
		    "confidence": "high",
		    "evidence": [{"n": 1, "quote": "Project Oak deploys to harbor-north.", "speaker": "我"}]
		  }],
		  "mentions": [],
		  "assertions": [],
		  "observations": []
		}`, nil
	}}
	a.histSeams = &historyRunSeams{
		Caller:       caller,
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 12 },
	}

	rep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("RunHistoryExecute bisect verify: %v", err)
	}
	// 1 composite call (NeedsBisect) + 2 single-day retries = 3 calls, 2 processed, 2 entries!
	if calls.Load() != 3 || rep.ModelCalls != 3 {
		t.Fatalf("model calls = %d/%d, want 3 (1 composite + 2 bisected single days)", calls.Load(), rep.ModelCalls)
	}
	if rep.Processed != 2 || rep.Acked != 2 || rep.EntriesProduced != 2 {
		t.Fatalf("report wrong: %+v", rep)
	}

	// Verify zero-model history-replay still reads the archived 2025-03 month cleanly.
	rr, err := runHistoryReplay(st.Dir, "2025-03", "2026-12-05", true)
	if err != nil {
		t.Fatalf("runHistoryReplay: %v", err)
	}
	if rr.Report == nil || rr.Report.ModelCalls != 0 || rr.Report.Projections != 2 || rr.Report.Entries != 2 {
		t.Fatalf("history-replay report = %+v, want 0 model calls / 2 projections / 2 entries", rr.Report)
	}
}

type pipelineTestCaller struct {
	fn func(ctx context.Context, req history.ContractRequest) (string, error)
}

func (p *pipelineTestCaller) CallContract(ctx context.Context, req history.ContractRequest) (string, error) {
	return p.fn(ctx, req)
}
