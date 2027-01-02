package kb

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func projectMemoryEngine(t *testing.T, dir string) *Engine {
	t.Helper()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &Engine{Store: st}
}

func putMemoryProject(t *testing.T, e *Engine, slug string) {
	t.Helper()
	if err := e.Store.PutProject(&Project{Slug: slug, Name: slug, Status: "active"}); err != nil {
		t.Fatal(err)
	}
}

// readProjectMemoryFile reads the durable JSONL itself, so the assertions do not rely on a read API hiding duplicate
// lines or not writing a field through.
func readProjectMemoryFile(t *testing.T, e *Engine, slug string) []ProjectMemoryRecord {
	t.Helper()
	raw, err := os.ReadFile(e.Store.Path(KindProject, slug, "memory.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 || !strings.HasSuffix(string(raw), "\n") {
		t.Fatalf("memory.jsonl is not newline-terminated JSONL: %q", raw)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	out := make([]ProjectMemoryRecord, len(lines))
	for i, line := range lines {
		if err := json.Unmarshal([]byte(line), &out[i]); err != nil {
			t.Fatalf("memory.jsonl line %d is not a record: %v; %q", i+1, err, line)
		}
	}
	return out
}

// A worker outcome is appended whole to its owning project's JSONL file, including the original conclusion and links;
// another project's outcome neither changes that file nor appears in its reads.
func TestProjectMemoryAppend(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	putMemoryProject(t, e, "other")
	record := ProjectMemoryRecord{
		ID:         "todo-7/worker-2/turn-3/item-1",
		TodoID:     "todo-7",
		Agent:      "worker-2",
		Turn:       3,
		ItemIndex:  1,
		Conclusion: "Fixed the retry loop.",
		Links:      []string{"https://github.com/o/r/pull/42", "https://github.com/o/r/issues/10219"},
		Decision:   "keep",
		Reason:     "The original conclusion still describes the result.",
	}
	if err := e.AppendProjectMemory("persona", record); err != nil {
		t.Fatal(err)
	}
	if got := e.ProjectMemory("persona", 10); !reflect.DeepEqual(got, []ProjectMemoryRecord{record}) {
		t.Fatalf("ProjectMemory = %+v, want %+v", got, record)
	}
	if got := readProjectMemoryFile(t, e, "persona"); !reflect.DeepEqual(got, []ProjectMemoryRecord{record}) {
		t.Fatalf("memory.jsonl = %+v, want one complete record %+v", got, record)
	}

	other := ProjectMemoryRecord{ID: "todo-8/worker-1/turn-1/item-0", TodoID: "todo-8", Agent: "worker-1", Turn: 1, Conclusion: "Updated docs."}
	if err := e.AppendProjectMemory("other", other); err != nil {
		t.Fatal(err)
	}
	if got := e.ProjectMemory("other", 10); !reflect.DeepEqual(got, []ProjectMemoryRecord{other}) {
		t.Fatalf("other ProjectMemory = %+v, want %+v", got, other)
	}
	if got := readProjectMemoryFile(t, e, "persona"); !reflect.DeepEqual(got, []ProjectMemoryRecord{record}) {
		t.Fatalf("owning project's memory changed: %+v", got)
	}
}

// Repeating an outcome is a no-op both in one Engine and after a new Store and Engine have only the existing disk file
// to dedupe against. The file, not just the bounded view, retains one physical record.
func TestProjectMemoryDeduplicatesAcrossReopenedEngine(t *testing.T) {
	dir := t.TempDir()
	e := projectMemoryEngine(t, dir)
	putMemoryProject(t, e, "persona")
	record := ProjectMemoryRecord{
		ID: "todo-7/worker-2/turn-3/item-1", TodoID: "todo-7", Agent: "worker-2", Turn: 3, ItemIndex: 1,
		Conclusion: "Fixed the retry loop.", Links: []string{"https://github.com/o/r/pull/42"},
	}
	for range 2 {
		if err := e.AppendProjectMemory("persona", record); err != nil {
			t.Fatal(err)
		}
	}

	reopened := projectMemoryEngine(t, dir)
	replayed := record
	replayed.Conclusion = "A replay must not replace or duplicate the recorded ID."
	if err := reopened.AppendProjectMemory("persona", replayed); err != nil {
		t.Fatal(err)
	}
	if got := readProjectMemoryFile(t, reopened, "persona"); !reflect.DeepEqual(got, []ProjectMemoryRecord{record}) {
		t.Fatalf("memory.jsonl after replay and reopen = %+v, want one record", got)
	}
	if got := reopened.ProjectMemory("persona", 10); !reflect.DeepEqual(got, []ProjectMemoryRecord{record}) {
		t.Fatalf("ProjectMemory after replay and reopen = %+v, want one record", got)
	}
}

// Reads return the latest outcomes newest first, never more than the requested bound; a non-positive bound is empty and
// a bound beyond the file's length returns every record.
func TestProjectMemoryBoundedRead(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	for i, id := range []string{"outcome-0", "outcome-1", "outcome-2", "outcome-3"} {
		record := ProjectMemoryRecord{ID: id, TodoID: "todo-7", Agent: "worker-2", Turn: 3, ItemIndex: i, Conclusion: id}
		if err := e.AppendProjectMemory("persona", record); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		limit int
		want  []string
	}{
		{limit: -1},
		{limit: 0},
		{limit: 1, want: []string{"outcome-3"}},
		{limit: 2, want: []string{"outcome-3", "outcome-2"}},
		{limit: 4, want: []string{"outcome-3", "outcome-2", "outcome-1", "outcome-0"}},
		{limit: 10, want: []string{"outcome-3", "outcome-2", "outcome-1", "outcome-0"}},
	} {
		got := e.ProjectMemory("persona", tc.limit)
		ids := make([]string, len(got))
		for i, record := range got {
			ids[i] = record.ID
		}
		if !slices.Equal(ids, tc.want) {
			t.Errorf("ProjectMemory(limit=%d) ids = %v, want %v", tc.limit, ids, tc.want)
		}
		if tc.limit >= 0 && len(got) > tc.limit {
			t.Errorf("ProjectMemory(limit=%d) returned %d records", tc.limit, len(got))
		}
	}
}

func TestProjectMemoryForDispatchSelectsEachKindAndKeepsConflicts(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	append := func(record ProjectMemoryRecord) {
		t.Helper()
		if err := e.AppendProjectMemory("persona", record); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 6; i++ {
		append(ProjectMemoryRecord{ID: fmt.Sprintf("outcome-%d", i), Type: ProjectMemoryOutcome, Conclusion: fmt.Sprintf("result-%d", i)})
	}
	for i := 0; i < 7; i++ {
		record := ProjectMemoryRecord{ID: fmt.Sprintf("decision-%d", i), Type: ProjectMemoryDecision,
			Question: "shared question", Decision: fmt.Sprintf("choice-%d", i), Reason: fmt.Sprintf("reason-%d", i),
			RecordedAt: fmt.Sprintf("2026-11-20T04:0%d:00Z", i)}
		if i == 6 {
			record.SupersedesID = "decision-0"
		}
		append(record)
	}
	for i := 0; i < 4; i++ {
		append(ProjectMemoryRecord{ID: fmt.Sprintf("pitfall-%d", i), Type: ProjectMemoryPitfall, Conclusion: fmt.Sprintf("pit-%d", i)})
	}
	got, ok := e.ProjectMemoryForDispatch("persona", 5, 5, 3)
	if !ok {
		t.Fatal("usable memory was not recognized")
	}
	ids := func(records []ProjectMemoryRecord) []string {
		out := make([]string, len(records))
		for i, record := range records {
			out[i] = record.ID
		}
		return out
	}
	if !slices.Equal(ids(got.Outcomes), []string{"outcome-5", "outcome-4", "outcome-3", "outcome-2", "outcome-1"}) {
		t.Fatalf("outcomes = %v", ids(got.Outcomes))
	}
	if !slices.Equal(ids(got.Decisions), []string{"decision-6", "decision-5", "decision-4", "decision-3", "decision-2"}) {
		t.Fatalf("effective decisions = %v", ids(got.Decisions))
	}
	if got.Decisions[0].Question != got.Decisions[1].Question || got.Decisions[0].Decision == got.Decisions[1].Decision ||
		got.Decisions[0].RecordedAt == "" || got.Decisions[1].RecordedAt == "" {
		t.Fatalf("conflicting distinct IDs or their timestamps were merged: %+v", got.Decisions[:2])
	}
	if !slices.Equal(ids(got.Pitfalls), []string{"pitfall-3", "pitfall-2", "pitfall-1"}) {
		t.Fatalf("pitfalls = %v", ids(got.Pitfalls))
	}
}

func TestProjectMemoryForDispatchReadsLegacyDecision(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	legacy := ProjectMemoryRecord{ID: "m1", Conclusion: "finished", Decision: "keep the cap", Reason: "bounded input"}
	if err := e.AppendProjectMemory("persona", legacy); err != nil {
		t.Fatal(err)
	}
	got, ok := e.ProjectMemoryForDispatch("persona", 5, 5, 3)
	if !ok || len(got.Outcomes) != 1 || len(got.Decisions) != 1 || got.Decisions[0].ID != "m1:legacy-decision" ||
		got.Decisions[0].Decision != "keep the cap" || got.Decisions[0].RecordedAt != "" {
		t.Fatalf("legacy projection = %+v, %v", got, ok)
	}
	if _, ok := e.ProjectMemoryForDispatch("missing", 5, 5, 3); ok {
		t.Fatal("a project without memory.jsonl must use the legacy prompt")
	}
}

func TestProjectSummaryIsRuneBounded(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	path := e.Store.Path(KindProject, "persona", "summary.md")
	if err := os.WriteFile(path, []byte(strings.Repeat("界", 8)), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := e.Store.ProjectSummary("persona", 5); got != "界界界界…" || len([]rune(got)) != 5 {
		t.Fatalf("bounded summary = %q (%d runes)", got, len([]rune(got)))
	}
	if err := os.WriteFile(path, []byte("  short summary\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := e.Store.ProjectSummary("persona", 100); got != "short summary" {
		t.Fatalf("short summary = %q", got)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat(" ", 20)+"meaningful"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := e.Store.ProjectSummary("persona", 5); got != "mean…" {
		t.Fatalf("leading whitespace hid or shortened the summary: %q", got)
	}
	if got := e.Store.ProjectSummary("missing", 100); got != "" {
		t.Fatalf("missing summary = %q", got)
	}
}

func TestProjectMemoryBatchDoesNotSpliceConcurrentExtractions(t *testing.T) {
	for i := 0; i < 20; i++ {
		e := projectMemoryEngine(t, t.TempDir())
		putMemoryProject(t, e, "persona")
		base := "todo/worker/turn/item"
		a := []ProjectMemoryRecord{
			{ID: base + "/decision/1", Type: ProjectMemoryDecision, Decision: "A1"},
			{ID: base + "/decision/2", Type: ProjectMemoryDecision, Decision: "A2"},
			{ID: base, Type: ProjectMemoryOutcome, Conclusion: "outcome A"},
		}
		b := []ProjectMemoryRecord{
			{ID: base + "/decision/1", Type: ProjectMemoryDecision, Decision: "B1"},
			{ID: base + "/pitfall/1", Type: ProjectMemoryPitfall, Conclusion: "pitfall B"},
			{ID: base, Type: ProjectMemoryOutcome, Conclusion: "outcome B"},
		}
		start := make(chan struct{})
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		for _, batch := range [][]ProjectMemoryRecord{a, b} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs <- e.AppendProjectMemoryBatch("persona", batch)
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		records := e.ProjectMemory("persona", 10)
		if len(records) != 3 {
			t.Fatalf("iteration %d spliced concurrent batches: %+v", i, records)
		}
		switch records[0].Conclusion {
		case "outcome A":
			if records[1].Decision != "A2" || records[2].Decision != "A1" {
				t.Fatalf("iteration %d mixed A with another extraction: %+v", i, records)
			}
		case "outcome B":
			if records[1].Conclusion != "pitfall B" || records[2].Decision != "B1" {
				t.Fatalf("iteration %d mixed B with another extraction: %+v", i, records)
			}
		default:
			t.Fatalf("iteration %d has no complete outcome: %+v", i, records)
		}
	}
}

func TestProjectMemoryBatchRepairsTornTailBeforeRetry(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	base := "todo/worker/turn/item"
	first := ProjectMemoryRecord{ID: base + "/decision/1", Type: ProjectMemoryDecision, Decision: "first"}
	raw, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	path := e.Store.Path(KindProject, "persona", "memory.jsonl")
	torn := append(append(raw, '\n'), []byte(`{"id":"`+base+`/decision/2"`)...)
	if err := os.WriteFile(path, torn, 0o600); err != nil {
		t.Fatal(err)
	}
	batch := []ProjectMemoryRecord{
		first,
		{ID: base + "/decision/2", Type: ProjectMemoryDecision, Decision: "second"},
		{ID: base, Type: ProjectMemoryOutcome, Conclusion: "complete"},
	}
	if err := e.AppendProjectMemoryBatch("persona", batch); err != nil {
		t.Fatal(err)
	}
	records := e.ProjectMemory("persona", 10)
	if len(records) != 3 || records[0].ID != base || records[1].ID != base+"/decision/2" || records[2].ID != base+"/decision/1" {
		t.Fatalf("torn retry lost a record: %+v", records)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.AppendProjectMemoryBatch("persona", batch); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("completed retry appended another batch:\nbefore %q\nafter %q", before, after)
	}
}

func TestProjectMemoryForDispatchHonorsSupersedesOnOutcomeAndPitfall(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	records := []ProjectMemoryRecord{
		{ID: "t1/a1/1/0/pitfall/1", TodoID: "t1", Type: ProjectMemoryPitfall, Conclusion: "Watch lock ordering", Verification: ProjectMemoryAgentReported, RecordedAt: "2026-12-08T01:00:00Z"},
		{ID: "t1/a1/1/0", TodoID: "t1", Type: ProjectMemoryOutcome, Conclusion: "Fixed deadlock", Verification: ProjectMemoryAgentReported, RecordedAt: "2026-12-08T01:00:00Z"},
		{ID: "accepted:t1:2026-12-08T02:00:00Z/promote/pitfall/1", TodoID: "t1", Type: ProjectMemoryPitfall, Conclusion: "Watch lock ordering", Verification: ProjectMemoryAccepted, SupersedesID: "t1/a1/1/0/pitfall/1", RecordedAt: "2026-12-08T02:00:00Z"},
		{ID: "accepted:t1:2026-12-08T02:00:00Z", TodoID: "t1", Type: ProjectMemoryOutcome, Conclusion: "Fixed deadlock", Verification: ProjectMemoryAccepted, SupersedesID: "t1/a1/1/0", RecordedAt: "2026-12-08T02:00:00Z"},
	}
	if err := e.AppendProjectMemoryBatch("persona", records); err != nil {
		t.Fatal(err)
	}
	got, ok := e.ProjectMemoryForDispatch("persona", 5, 5, 3)
	if !ok {
		t.Fatal("ProjectMemoryForDispatch returned ok=false")
	}
	if len(got.Outcomes) != 1 || got.Outcomes[0].Verification != ProjectMemoryAccepted {
		t.Fatalf("Outcomes = %+v, want 1 accepted outcome (superseded agent_reported omitted)", got.Outcomes)
	}
	if len(got.Pitfalls) != 1 || got.Pitfalls[0].Verification != ProjectMemoryAccepted {
		t.Fatalf("Pitfalls = %+v, want 1 accepted pitfall (superseded agent_reported omitted)", got.Pitfalls)
	}
}

func TestSettleAcceptedProjectMemoryPromotesIdempotentlyAndPreservesConflicts(t *testing.T) {
	dir := t.TempDir()
	e := projectMemoryEngine(t, dir)
	putMemoryProject(t, e, "persona")
	path := e.Store.Path(KindProject, "persona", "memory.jsonl")

	// Seed agent_reported worker records for todo-1 plus an unrelated conflicting decision for todo-2.
	seed := []ProjectMemoryRecord{
		{ID: "todo-2/a2/1/0/decision/1", TodoID: "todo-2", Agent: "a2", Type: ProjectMemoryDecision, Question: "Cache store", Decision: "Redis", Reason: "Shared", Verification: ProjectMemoryAgentReported, RecordedAt: "2026-12-08T00:30:00Z"},
		{ID: "todo-1/a1/1/0/decision/1", TodoID: "todo-1", Agent: "a1", Turn: 1, ItemIndex: 0, Type: ProjectMemoryDecision, Question: "Cache store", Decision: "In-memory", Reason: "Zero latency", Verification: ProjectMemoryAgentReported, RecordedAt: "2026-12-08T01:00:00Z"},
		{ID: "todo-1/a1/1/0/pitfall/1", TodoID: "todo-1", Agent: "a1", Turn: 1, ItemIndex: 0, Type: ProjectMemoryPitfall, Conclusion: "Avoid holding mu across RPC", Verification: ProjectMemoryAgentReported, RecordedAt: "2026-12-08T01:00:00Z"},
		{ID: "todo-1/a1/1/0", TodoID: "todo-1", Agent: "a1", Turn: 1, ItemIndex: 0, Type: ProjectMemoryOutcome, Conclusion: "Implemented in-memory cache", Links: []string{"https://example.com/pr/1"}, Verification: ProjectMemoryAgentReported, RecordedAt: "2026-12-08T01:00:00Z"},
	}
	if err := e.AppendProjectMemoryBatch("persona", seed); err != nil {
		t.Fatal(err)
	}
	beforeRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	doneAt := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
	in := NewAcceptedProjectMemoryInput("todo-1", "a1", doneAt, "Verified in-memory cache with race tests",
		[]string{"https://example.com/pr/2", "https://example.com/pr/1"}, nil)
	in.recordedAt = doneAt
	if err := e.SettleAcceptedProjectMemory("persona", in); err != nil {
		t.Fatal(err)
	}
	afterRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Append-only: original bytes must remain an exact prefix.
	if !strings.HasPrefix(string(afterRaw), string(beforeRaw)) {
		t.Fatalf("SettleAcceptedProjectMemory rewrote existing JSONL prefix")
	}

	// Replaying after reopening Engine must be a byte-identical no-op.
	e2 := projectMemoryEngine(t, dir)
	if err := e2.SettleAcceptedProjectMemory("persona", in); err != nil {
		t.Fatal(err)
	}
	replayRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(replayRaw) != string(afterRaw) {
		t.Fatalf("replay appended duplicate settlement lines")
	}

	disp, ok := e2.ProjectMemoryForDispatch("persona", 5, 5, 3)
	if !ok {
		t.Fatal("ProjectMemoryForDispatch returned ok=false")
	}
	if len(disp.Outcomes) != 1 || disp.Outcomes[0].Verification != ProjectMemoryAccepted || disp.Outcomes[0].Agent != "a1" ||
		disp.Outcomes[0].Conclusion != "Verified in-memory cache with race tests" ||
		!slices.Equal(disp.Outcomes[0].Links, []string{"https://example.com/pr/2", "https://example.com/pr/1"}) {
		t.Fatalf("Outcomes = %+v", disp.Outcomes)
	}
	// todo-1's decision is promoted to accepted; todo-2's conflicting decision stays distinct & intact.
	if len(disp.Decisions) != 2 || disp.Decisions[0].TodoID != "todo-1" || disp.Decisions[0].Verification != ProjectMemoryAccepted ||
		disp.Decisions[1].TodoID != "todo-2" || disp.Decisions[1].Verification != ProjectMemoryAgentReported {
		t.Fatalf("Decisions = %+v", disp.Decisions)
	}
	if len(disp.Pitfalls) != 1 || disp.Pitfalls[0].Verification != ProjectMemoryAccepted || disp.Pitfalls[0].Conclusion != "Avoid holding mu across RPC" {
		t.Fatalf("Pitfalls = %+v", disp.Pitfalls)
	}

	// Direct accepted settlement when no worker records existed for todo-3.
	done3 := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	in3 := NewAcceptedProjectMemoryInput("todo-3", "a3", done3, "Shipped retry guard", nil, []string{"Reset backoff after success"})
	in3.AddDecision("Backoff", "Exponential", "Avoid storms")
	in3.recordedAt = done3
	if err := e2.SettleAcceptedProjectMemory("persona", in3); err != nil {
		t.Fatal(err)
	}
	disp3, _ := e2.ProjectMemoryForDispatch("persona", 5, 5, 3)
	if len(disp3.Outcomes) != 2 || disp3.Outcomes[0].TodoID != "todo-3" || disp3.Outcomes[0].Verification != ProjectMemoryAccepted {
		t.Fatalf("todo-3 outcome = %+v", disp3.Outcomes)
	}
	if len(disp3.Decisions) != 3 || disp3.Decisions[0].TodoID != "todo-3" || disp3.Decisions[0].Verification != ProjectMemoryAccepted || disp3.Decisions[0].Decision != "Exponential" ||
		disp3.Decisions[0].Question != "Backoff" || disp3.Decisions[0].Reason != "Avoid storms" || disp3.Decisions[0].Agent != "a3" {
		t.Fatalf("todo-3 decisions = %+v", disp3.Decisions)
	}
	if len(disp3.Pitfalls) != 2 || disp3.Pitfalls[0].TodoID != "todo-3" || disp3.Pitfalls[0].Verification != ProjectMemoryAccepted {
		t.Fatalf("todo-3 pitfalls = %+v", disp3.Pitfalls)
	}
}

func TestFormatLeaderKBMemoryDeterministicAndBounded(t *testing.T) {
	mem := ProjectMemoryDispatch{
		Decisions: []ProjectMemoryRecord{
			{ID: "d1", Question: "Auth mode", Decision: "Strict", Reason: "Fail closed", Verification: ProjectMemoryAccepted},
			{ID: "d2", Question: "Auth mode", Decision: "Strict", Reason: "Fail closed", Verification: ProjectMemoryAccepted}, // duplicate line deduped
		},
		Pitfalls: []ProjectMemoryRecord{
			{ID: "p1", Conclusion: "Check empty cwd before resolving", Verification: ProjectMemoryAgentReported},
		},
	}
	lessons := []ProjectMemoryRecord{
		{ID: "l1", Kind: LessonRepeatedMistake, Conclusion: "Run -race on all store tests", Seen: 3},
	}
	a := FormatLeaderKBMemory("persona", mem, lessons, 1536)
	b := FormatLeaderKBMemory("persona", mem, lessons, 1536)
	if !reflect.DeepEqual(a, b) || len(a) != 3 {
		t.Fatalf("FormatLeaderKBMemory non-deterministic or wrong count: a=%+v b=%+v", a, b)
	}
	if !strings.Contains(a[0].Text(), "[decision|accepted] Auth mode -> Strict (reason: Fail closed)") ||
		!strings.Contains(a[1].Text(), "[pitfall|agent_reported] Check empty cwd") ||
		!strings.Contains(a[2].Text(), "[lesson:repeated_mistake] Run -race on all store tests (seen 3x)") ||
		a[0].Source() != "project/persona/memory.jsonl#d1" || a[2].Source() != "project/persona/memory.jsonl#l1" {
		t.Fatalf("unexpected formatted entries: %+v", a)
	}
	// Strict byte bound check.
	capped := FormatLeaderKBMemory("persona", mem, lessons, 90)
	total := 0
	for _, e := range capped {
		total += len(e.Text())
	}
	if total == 0 || total > 90 {
		t.Fatalf("byte budget violated: total=%d capped=%+v", total, capped)
	}
}

func TestProjectMemoryForDispatchBoundedCapsTotalRecords(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")

	// Seed an older pitfall and decision at the head of memory.jsonl, followed by 120 outcomes.
	if err := e.AppendProjectMemory("persona", ProjectMemoryRecord{
		ID: "pit-old", Type: ProjectMemoryPitfall, Conclusion: "Old pitfall beyond tail", Verification: ProjectMemoryAccepted,
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.AppendProjectMemory("persona", ProjectMemoryRecord{
		ID: "dec-old", Type: ProjectMemoryDecision, Question: "Old Q", Decision: "Old A", Verification: ProjectMemoryAccepted,
	}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 120; i++ {
		if err := e.AppendProjectMemory("persona", ProjectMemoryRecord{
			ID: fmt.Sprintf("out-%03d", i), Type: ProjectMemoryOutcome, Conclusion: fmt.Sprintf("Outcome %d", i), Verification: ProjectMemoryAccepted,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Bounded scan with maxScanRecords=50 stops at the newest 50 records even though decisions and pitfalls quotas are unfilled.
	bounded, ok := e.ProjectMemoryForDispatchBounded("persona", 50, 50, 50, 50)
	if !ok {
		t.Fatal("ProjectMemoryForDispatchBounded returned ok=false")
	}
	if len(bounded.Outcomes) != 50 || bounded.Outcomes[0].ID != "out-120" || bounded.Outcomes[49].ID != "out-071" {
		t.Fatalf("bounded outcomes unexpected: len=%d first=%v last=%v", len(bounded.Outcomes), bounded.Outcomes[0].ID, bounded.Outcomes[len(bounded.Outcomes)-1].ID)
	}
	if len(bounded.Pitfalls) != 0 || len(bounded.Decisions) != 0 {
		t.Fatalf("bounded scan read past maxScanRecords=50 to EOF: pitfalls=%+v decisions=%+v", bounded.Pitfalls, bounded.Decisions)
	}

	// Unbounded ProjectMemoryForDispatch preserves legacy behavior and finds the older records.
	unbounded, ok := e.ProjectMemoryForDispatch("persona", 50, 50, 50)
	if !ok || len(unbounded.Pitfalls) != 1 || len(unbounded.Decisions) != 1 {
		t.Fatalf("unbounded dispatch lost older records: ok=%v pitfalls=%d decisions=%d", ok, len(unbounded.Pitfalls), len(unbounded.Decisions))
	}

	// Non-dispatch lines (lessons, tombstones, malformed JSON) also count toward the scan cap.
	putMemoryProject(t, e, "tombstones")
	if err := e.AppendProjectMemory("tombstones", ProjectMemoryRecord{
		ID: "out-ancient", Type: ProjectMemoryOutcome, Conclusion: "Ancient outcome", Verification: ProjectMemoryAccepted,
	}); err != nil {
		t.Fatal(err)
	}
	path := e.Store.Path(KindProject, "tombstones", "memory.jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 60 {
		if i%2 == 0 {
			_, _ = fmt.Fprintf(f, `{"id":"lesson-%d","type":"lesson","conclusion":"L"}`+"\n", i)
		} else {
			_, _ = fmt.Fprintln(f, "{malformed json line")
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got, ok := e.ProjectMemoryForDispatchBounded("tombstones", 50, 50, 50, 50); ok || len(got.Outcomes) != 0 {
		t.Fatalf("bounded scan must stop after 50 non-dispatch/malformed lines: ok=%v got=%+v", ok, got)
	}
}

func TestCompactProjectMemoryDeduplicatesIdenticalEntriesAndKeepsDistinctDecisions(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	seed := []ProjectMemoryRecord{
		{ID: "pit-acc-1", TodoID: "t1", Type: ProjectMemoryPitfall, Conclusion: "Avoid holding mu across RPC", Verification: ProjectMemoryAccepted, RecordedAt: "2027-01-01T01:00:00Z"},
		{ID: "pit-acc-2", TodoID: "t2", Type: ProjectMemoryPitfall, Conclusion: "  avoid holding   mu across rpc ", Verification: ProjectMemoryAccepted, RecordedAt: "2027-01-01T05:00:00Z"},
		{ID: "pit-agent-newer", TodoID: "t3", Type: ProjectMemoryPitfall, Conclusion: "Avoid holding mu across RPC", Verification: ProjectMemoryAgentReported, RecordedAt: "2027-01-02T01:00:00Z"},
		{ID: "dec-dup-1", TodoID: "t1", Type: ProjectMemoryDecision, Question: "Store", Decision: "Postgres", Reason: "ACID", Verification: ProjectMemoryAccepted, RecordedAt: "2027-01-01T01:00:00Z"},
		{ID: "dec-dup-2", TodoID: "t1", Type: ProjectMemoryDecision, Question: "store", Decision: "postgres", Reason: "acid", Verification: ProjectMemoryAccepted, RecordedAt: "2027-01-01T06:00:00Z"},
		{ID: "dec-other-todo", TodoID: "t2", Type: ProjectMemoryDecision, Question: "Store", Decision: "Postgres", Reason: "ACID", Verification: ProjectMemoryAccepted, RecordedAt: "2027-01-01T06:30:00Z"},
		{ID: "dec-conflict", TodoID: "t3", Type: ProjectMemoryDecision, Question: "Store", Decision: "SQLite", Reason: "Local", Verification: ProjectMemoryAccepted, RecordedAt: "2027-01-01T07:00:00Z"},
		{ID: "dec-diff-reason", TodoID: "t4", Type: ProjectMemoryDecision, Question: "Store", Decision: "Postgres", Reason: "Multi-writer", Verification: ProjectMemoryAccepted, RecordedAt: "2027-01-01T08:00:00Z"},
		{ID: "t1/w/1/0", TodoID: "t1", Type: ProjectMemoryOutcome, Conclusion: "Shipped fix", Verification: ProjectMemoryAgentReported, RecordedAt: "2027-01-02T02:00:00Z"},
		{ID: "t2/w/1/0", TodoID: "t2", Type: ProjectMemoryOutcome, Conclusion: "Shipped fix", Verification: ProjectMemoryAgentReported, RecordedAt: "2027-01-02T02:05:00Z"},
		{ID: "accepted:t1:2027-01-01T01:00:00Z", TodoID: "t1", Type: ProjectMemoryOutcome, Conclusion: "Shipped fix", Verification: ProjectMemoryAccepted, RecordedAt: "2027-01-01T01:00:00Z"},
		{ID: "accepted:t2:2027-01-01T06:00:00Z", TodoID: "t2", Type: ProjectMemoryOutcome, Conclusion: "Shipped fix", Verification: ProjectMemoryAccepted, RecordedAt: "2027-01-01T06:00:00Z"},
		{ID: "lesson-1", TodoID: "t1", Type: ProjectMemoryLesson, Kind: LessonImprovement, Conclusion: "Run -race on store tests", Verification: ProjectMemoryAccepted, RecordedAt: "2027-01-01T02:00:00Z"},
	}
	if err := e.AppendProjectMemoryBatch("persona", seed); err != nil {
		t.Fatal(err)
	}

	removed, err := e.CompactProjectMemory("persona", now)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 3 {
		t.Fatalf("CompactProjectMemory removed = %d, want 3 (2 duplicate pitfalls + 1 same-todo duplicate decision)", removed)
	}

	got := readProjectMemoryFile(t, e, "persona")
	gotIDs := make([]string, len(got))
	for i, r := range got {
		gotIDs[i] = r.ID
	}
	wantIDs := []string{
		"pit-acc-2",
		"dec-dup-2",
		"dec-other-todo",
		"dec-conflict",
		"dec-diff-reason",
		"t1/w/1/0",
		"t2/w/1/0",
		"accepted:t1:2027-01-01T01:00:00Z",
		"accepted:t2:2027-01-01T06:00:00Z",
		"lesson-1",
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("compacted IDs = %v, want %v", gotIDs, wantIDs)
	}
	// Live agent_reported base outcome IDs across distinct todos remain intact for replay suppression.
	if !e.ProjectMemoryHas("persona", "t1/w/1/0") || !e.ProjectMemoryHas("persona", "t2/w/1/0") {
		t.Fatal("compaction dropped live agent_reported base outcome IDs")
	}

	// Second compaction is an idempotent no-op.
	if second, err := e.CompactProjectMemory("persona", now); err != nil || second != 0 {
		t.Fatalf("second CompactProjectMemory = (%d, %v), want (0, nil)", second, err)
	}

	// Auto-compaction triggers on append once a project's memory.jsonl crosses the byte threshold.
	oldBytes, oldGrowth := projectMemoryAutoCompactBytes, projectMemoryAutoCompactGrowth
	t.Cleanup(func() {
		projectMemoryAutoCompactBytes = oldBytes
		projectMemoryAutoCompactGrowth = oldGrowth
	})
	projectMemoryAutoCompactBytes = 1024
	projectMemoryAutoCompactGrowth = 512
	putMemoryProject(t, e, "auto-compact")
	for i := 0; i < 8; i++ {
		if err := e.AppendProjectMemory("auto-compact", ProjectMemoryRecord{
			ID:           fmt.Sprintf("pit-auto-%d", i),
			TodoID:       fmt.Sprintf("ta-%d", i),
			Type:         ProjectMemoryPitfall,
			Conclusion:   "Avoid holding mu across RPC",
			Verification: ProjectMemoryAccepted,
			RecordedAt:   fmt.Sprintf("2027-01-02T0%d:00:00Z", i+1),
		}); err != nil {
			t.Fatal(err)
		}
	}
	afterAuto := readProjectMemoryFile(t, e, "auto-compact")
	if len(afterAuto) >= 8 || len(afterAuto) == 0 || afterAuto[len(afterAuto)-1].ID != "pit-auto-7" {
		t.Fatalf("auto-compaction did not bound repeated appends: len=%d records=%+v", len(afterAuto), afterAuto)
	}
	for _, r := range afterAuto {
		if r.ID == "pit-auto-0" || r.ID == "pit-auto-1" || r.ID == "pit-auto-2" || r.ID == "pit-auto-3" {
			t.Fatalf("auto-compaction failed to drop older duplicate %s: %+v", r.ID, afterAuto)
		}
	}
}

func TestCompactProjectMemoryPrunesSupersededAndExpiredAgentReported(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	now := time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC)

	// Seed:
	// 1. Old accepted decision (45d old): must survive TTL.
	// 2. Expired unaccepted agent_reported records (20d old): must be pruned.
	// 3. Worker agent_reported batch for todo-settled, then promoted via SettleAcceptedProjectMemory: worker rows pruned.
	// 4. Recent active unaccepted agent_reported pitfall (1d old): must survive.
	// 5. Recent retired worker pitfall for todo-unsettled + tombstone: must survive until settled so S1 veto holds.
	seed := []ProjectMemoryRecord{
		{ID: "dec-old-accepted", TodoID: "t0", Type: ProjectMemoryDecision, Question: "Codec", Decision: "JSONL", Reason: "Append-friendly", Verification: ProjectMemoryAccepted, RecordedAt: now.Add(-45 * 24 * time.Hour).Format(time.RFC3339Nano)},
		{ID: "expired-agent-pit", TodoID: "t-exp", Type: ProjectMemoryPitfall, Conclusion: "Stale transient note", Verification: ProjectMemoryAgentReported, RecordedAt: now.Add(-20 * 24 * time.Hour).Format(time.RFC3339Nano)},
		{ID: "expired-agent-out", TodoID: "t-exp", Type: ProjectMemoryOutcome, Conclusion: "Abandoned draft", Verification: ProjectMemoryAgentReported, RecordedAt: now.Add(-20 * 24 * time.Hour).Format(time.RFC3339Nano)},
		{ID: "t-settled/w1/1/0/decision/1", TodoID: "t-settled", Agent: "w1", Type: ProjectMemoryDecision, Question: "Lock", Decision: "metaMu before mu", Reason: "Prevent deadlock", Verification: ProjectMemoryAgentReported, RecordedAt: now.Add(-2 * time.Hour).Format(time.RFC3339Nano)},
		{ID: "t-settled/w1/1/0/pitfall/1", TodoID: "t-settled", Agent: "w1", Type: ProjectMemoryPitfall, Conclusion: "Check symlink before rewrite", Verification: ProjectMemoryAgentReported, RecordedAt: now.Add(-2 * time.Hour).Format(time.RFC3339Nano)},
		{ID: "t-settled/w1/1/0", TodoID: "t-settled", Agent: "w1", Type: ProjectMemoryOutcome, Conclusion: "Implemented compaction", Verification: ProjectMemoryAgentReported, RecordedAt: now.Add(-2 * time.Hour).Format(time.RFC3339Nano)},
		{ID: "active-agent-pit", TodoID: "t-active", Type: ProjectMemoryPitfall, Conclusion: "Active in-flight caveat", Verification: ProjectMemoryAgentReported, RecordedAt: now.Add(-24 * time.Hour).Format(time.RFC3339Nano)},
		{ID: "t-unsettled/w2/1/0/pitfall/1", TodoID: "t-unsettled", Agent: "w2", Type: ProjectMemoryPitfall, Conclusion: "DO-NOT-RESURRECT", Verification: ProjectMemoryAgentReported, RecordedAt: now.Add(-3 * time.Hour).Format(time.RFC3339Nano)},
		{ID: "t-unsettled/w2/1/0", TodoID: "t-unsettled", Agent: "w2", Type: ProjectMemoryOutcome, Conclusion: "Drafting", Verification: ProjectMemoryAgentReported, RecordedAt: now.Add(-3 * time.Hour).Format(time.RFC3339Nano)},
	}
	if err := e.AppendProjectMemoryBatch("persona", seed); err != nil {
		t.Fatal(err)
	}
	if _, err := e.RetireProjectMemory("persona", "t-unsettled/w2/1/0/pitfall/1", "wrong", ProjectMemoryOwner, now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	settleIn := NewAcceptedProjectMemoryInput("t-settled", "w1", now.Add(-time.Hour), "Implemented compaction", nil, nil)
	settleIn.recordedAt = now.Add(-time.Hour)
	if err := e.SettleAcceptedProjectMemory("persona", settleIn); err != nil {
		t.Fatal(err)
	}

	// Periodic Prune compacts project memory automatically.
	if pruned := e.Prune(now); pruned < 5 {
		t.Fatalf("Prune removed = %d, want at least 5 (3 superseded + 2 expired agent_reported)", pruned)
	}

	after := readProjectMemoryFile(t, e, "persona")
	present := map[string]bool{}
	for _, r := range after {
		present[r.ID] = true
	}
	for _, gone := range []string{
		"expired-agent-pit",
		"expired-agent-out",
		"t-settled/w1/1/0/decision/1",
		"t-settled/w1/1/0/pitfall/1",
		"t-settled/w1/1/0",
	} {
		if present[gone] {
			t.Fatalf("expected %s to be pruned from memory.jsonl, still present in %+v", gone, after)
		}
	}
	for _, kept := range []string{
		"dec-old-accepted",
		"active-agent-pit",
		"t-unsettled/w2/1/0/pitfall/1",
		settleIn.settlementID(),
	} {
		if !present[kept] {
			t.Fatalf("expected %s to survive compaction, missing from %+v", kept, after)
		}
	}

	// Replay idempotency: compacted-away superseded worker ID is still recognized via its accepted successor's SupersedesID.
	if !e.ProjectMemoryHas("persona", "t-settled/w1/1/0") {
		t.Fatal("ProjectMemoryHas lost compacted superseded worker ID")
	}
	beforeReplay, err := os.ReadFile(e.Store.Path(KindProject, "persona", "memory.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.AppendProjectMemory("persona", ProjectMemoryRecord{
		ID: "t-settled/w1/1/0", TodoID: "t-settled", Type: ProjectMemoryOutcome, Conclusion: "Replayed", Verification: ProjectMemoryAgentReported,
	}); err != nil {
		t.Fatal(err)
	}
	afterReplay, err := os.ReadFile(e.Store.Path(KindProject, "persona", "memory.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if string(afterReplay) != string(beforeReplay) {
		t.Fatal("replaying compacted superseded worker ID appended duplicate record")
	}

	// S1 veto on reopened todo: round 1 already settled t-unsettled earlier, then round 2 retired a new worker
	// pitfall before round 2 settles. Compaction must NOT treat round 1's older acceptance as settling round 2.
	round1 := NewAcceptedProjectMemoryInput("t-reopen", "w2", now.Add(-5*time.Hour), "Round 1 done", nil, nil)
	round1.recordedAt = now.Add(-5 * time.Hour)
	if err := e.SettleAcceptedProjectMemory("persona", round1); err != nil {
		t.Fatal(err)
	}
	if err := e.AppendProjectMemoryBatch("persona", []ProjectMemoryRecord{
		{ID: "t-reopen/w2/2/0/pitfall/1", TodoID: "t-reopen", Agent: "w2", Type: ProjectMemoryPitfall, Conclusion: "REOPEN-DO-NOT-RESURRECT", Verification: ProjectMemoryAgentReported, RecordedAt: now.Add(-2 * time.Hour).Format(time.RFC3339Nano)},
		{ID: "t-reopen/w2/2/0", TodoID: "t-reopen", Agent: "w2", Type: ProjectMemoryOutcome, Conclusion: "Round 2 draft", Verification: ProjectMemoryAgentReported, RecordedAt: now.Add(-2 * time.Hour).Format(time.RFC3339Nano)},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.RetireProjectMemory("persona", "t-reopen/w2/2/0/pitfall/1", "wrong in round 2", ProjectMemoryOwner, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.CompactProjectMemory("persona", now); err != nil {
		t.Fatal(err)
	}
	round2 := NewAcceptedProjectMemoryInput("t-reopen", "w2", now, "Round 2 finished", nil, []string{"REOPEN-DO-NOT-RESURRECT"})
	round2.recordedAt = now
	if err := e.SettleAcceptedProjectMemory("persona", round2); err != nil {
		t.Fatal(err)
	}

	// S1 veto for retired legacy inline decision (:legacy-decision): even when the legacy outcome row is past
	// the agent_reported TTL, compaction must retain it until its settlement round closes so acceptance does not
	// resurrect the retired inline decision.
	if err := e.AppendProjectMemory("persona", ProjectMemoryRecord{
		ID: "t-legacy/w3/1/0", TodoID: "t-legacy", Agent: "w3",
		Conclusion: "Legacy outcome", Decision: "LEGACY-DO-NOT-RESURRECT", Reason: "old",
		Verification: ProjectMemoryAgentReported, RecordedAt: now.Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.RetireProjectMemory("persona", "t-legacy/w3/1/0"+legacyDecisionIDSuffix, "retired legacy choice", ProjectMemoryOwner, now.Add(-20*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.CompactProjectMemory("persona", now); err != nil {
		t.Fatal(err)
	}
	legacyIn := NewAcceptedProjectMemoryInput("t-legacy", "w3", now, "Legacy settled", nil, nil)
	legacyIn.AddDecision("", "LEGACY-DO-NOT-RESURRECT", "old")
	legacyIn.recordedAt = now
	if err := e.SettleAcceptedProjectMemory("persona", legacyIn); err != nil {
		t.Fatal(err)
	}

	// S1 veto: settling t-unsettled after compaction still does not resurrect the retired pitfall.
	unsettledIn := NewAcceptedProjectMemoryInput("t-unsettled", "w2", now, "Finished", nil, []string{"DO-NOT-RESURRECT"})
	unsettledIn.recordedAt = now
	if err := e.SettleAcceptedProjectMemory("persona", unsettledIn); err != nil {
		t.Fatal(err)
	}
	disp, ok := e.ProjectMemoryForDispatch("persona", 10, 10, 10)
	if !ok {
		t.Fatal("ProjectMemoryForDispatch returned ok=false")
	}
	for _, p := range disp.Pitfalls {
		if p.Conclusion == "DO-NOT-RESURRECT" || p.Conclusion == "REOPEN-DO-NOT-RESURRECT" {
			t.Fatalf("retired pitfall resurrected after compaction: %+v", p)
		}
	}
	for _, d := range disp.Decisions {
		if d.Decision == "LEGACY-DO-NOT-RESURRECT" {
			t.Fatalf("retired legacy inline decision resurrected after compaction: %+v", d)
		}
	}

	// Unparseable non-blank lines (e.g. future schema shapes after a rollback) survive compaction byte-for-byte
	// next to superseded records, while only the superseded record and blank lines are removed.
	putMemoryProject(t, e, "future-schema")
	futureLine := `{"id":"future-1","type":"decision","links":[{"url":"https://example.com"}],"turn":"3"}`
	if err := e.AppendProjectMemoryBatch("future-schema", []ProjectMemoryRecord{
		{ID: "fs/w1/1/0", TodoID: "t-fs", Type: ProjectMemoryOutcome, Conclusion: "draft", Verification: ProjectMemoryAgentReported, RecordedAt: now.Add(-time.Hour).Format(time.RFC3339Nano)},
		{ID: "accepted:t-fs:" + now.Format(time.RFC3339Nano), TodoID: "t-fs", Type: ProjectMemoryOutcome, Conclusion: "accepted", Verification: ProjectMemoryAccepted, SupersedesID: "fs/w1/1/0", RecordedAt: now.Format(time.RFC3339Nano)},
	}); err != nil {
		t.Fatal(err)
	}
	fsPath := e.Store.Path(KindProject, "future-schema", "memory.jsonl")
	existingFS, err := os.ReadFile(fsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fsPath, append(existingFS, []byte("\n"+futureLine+"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	removedFS, err := e.CompactProjectMemory("future-schema", now)
	if err != nil {
		t.Fatal(err)
	}
	if removedFS != 2 {
		t.Fatalf("future-schema CompactProjectMemory removed = %d, want 2 (1 superseded + 1 blank line)", removedFS)
	}
	afterFS, err := os.ReadFile(fsPath)
	if err != nil {
		t.Fatal(err)
	}
	fsLines := strings.Split(strings.TrimSuffix(string(afterFS), "\n"), "\n")
	if len(fsLines) != 2 || fsLines[1] != futureLine {
		t.Fatalf("unparseable line not preserved byte-for-byte: got lines %q", fsLines)
	}
}

func TestCompactProjectMemoryConcurrentAtomicRace(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	now := time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC)

	const distinctDecisions = 8
	for i := 0; i < distinctDecisions; i++ {
		if err := e.AppendProjectMemory("persona", ProjectMemoryRecord{
			ID:           fmt.Sprintf("live-dec-%d", i),
			TodoID:       fmt.Sprintf("todo-live-%d", i),
			Type:         ProjectMemoryDecision,
			Question:     fmt.Sprintf("Q-%d", i),
			Decision:     fmt.Sprintf("Choice-%d", i),
			Reason:       "Invariant",
			Verification: ProjectMemoryAccepted,
			RecordedAt:   now.Add(-time.Duration(distinctDecisions-i) * time.Minute).Format(time.RFC3339Nano),
		}); err != nil {
			t.Fatal(err)
		}
	}

	start := make(chan struct{})
	errs := make(chan error, 64)
	var wg sync.WaitGroup

	// Concurrent writers appending duplicate pitfalls and accepted settlements.
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for i := 0; i < 15; i++ {
				todoID := fmt.Sprintf("w%d-t%d", worker, i)
				base := fmt.Sprintf("%s/a/1/0", todoID)
				ts := now.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano)
				batch := []ProjectMemoryRecord{
					{ID: base + "/pitfall/1", TodoID: todoID, Type: ProjectMemoryPitfall, Conclusion: "Repeated shared pitfall", Verification: ProjectMemoryAgentReported, RecordedAt: ts},
					{ID: base, TodoID: todoID, Type: ProjectMemoryOutcome, Conclusion: fmt.Sprintf("Done %s", todoID), Verification: ProjectMemoryAgentReported, RecordedAt: ts},
				}
				if err := e.AppendProjectMemoryBatch("persona", batch); err != nil {
					errs <- err
					return
				}
				if i%3 == 0 {
					in := NewAcceptedProjectMemoryInput(todoID, "a", now.Add(time.Duration(i)*time.Second), fmt.Sprintf("Accepted %s", todoID), nil, nil)
					in.recordedAt = now.Add(time.Duration(i) * time.Second)
					if err := e.SettleAcceptedProjectMemory("persona", in); err != nil {
						errs <- err
						return
					}
				}
			}
		}(g)
	}

	// Concurrent compactors.
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 12; i++ {
				if _, err := e.CompactProjectMemory("persona", now.Add(time.Minute)); err != nil {
					errs <- err
					return
				}
			}
		}()
	}

	// Concurrent readers.
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 15; i++ {
				_, _ = e.ProjectMemoryForDispatch("persona", 10, 10, 5)
				_ = e.ProjectMemoryEffective("persona")
			}
		}()
	}

	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent compaction error: %v", err)
	}

	if _, err := e.CompactProjectMemory("persona", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	// Every line in memory.jsonl must be valid JSONL and all distinct accepted decisions must survive.
	records := readProjectMemoryFile(t, e, "persona")
	foundDecisions := map[string]bool{}
	pitfalls := 0
	for _, r := range records {
		if r.Type == ProjectMemoryDecision && strings.HasPrefix(r.ID, "live-dec-") {
			foundDecisions[r.ID] = true
		}
		if r.Type == ProjectMemoryPitfall && r.Conclusion == "Repeated shared pitfall" {
			pitfalls++
		}
	}
	if len(foundDecisions) != distinctDecisions {
		t.Fatalf("survived distinct decisions = %d, want %d", len(foundDecisions), distinctDecisions)
	}
	if pitfalls != 1 {
		t.Fatalf("repeated shared pitfalls after final compaction = %d, want 1", pitfalls)
	}

	// No stray temp files left behind in the project directory.
	entries, err := os.ReadDir(e.Store.Path(KindProject, "persona"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".tmp") {
			t.Fatalf("leftover temp file after atomic compaction: %s", entry.Name())
		}
	}
}
