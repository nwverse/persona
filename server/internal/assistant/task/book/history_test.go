package book

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/db"
)

type historyWindowStore struct {
	records.WindowStore
	groupIDs []string
	visit    func(context.Context, time.Time, []string, func(string, int64, time.Time, time.Time, bool)) error
}

func (s *historyWindowStore) TodoGroup(context.Context, string) ([]string, error) {
	return s.groupIDs, nil
}

func (s *historyWindowStore) VisitColdTodos(ctx context.Context, cutoff time.Time, ids []string, emit func(string, int64, time.Time, time.Time, bool)) error {
	if s.visit != nil {
		return s.visit(ctx, cutoff, ids, emit)
	}
	return nil
}

type historyStageStore struct {
	mu     sync.Mutex
	values map[string]any
}

func (s *historyStageStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.values[key]
	if !ok {
		return false, nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, out)
}

func (s *historyStageStore) PutSetting(_ context.Context, key string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values == nil {
		s.values = map[string]any{}
	}
	s.values[key] = value
	return nil
}

type historyStageHost struct{ store stages.Store }

func (h *historyStageHost) StageStore() stages.Store { return h.store }
func (h *historyStageHost) Logf(string, ...any)      {}
func (h *historyStageHost) Write(ctx context.Context, write func(context.Context) error) error {
	return write(ctx)
}

func historyColdRow(id string, at time.Time) *Todo {
	return &Todo{
		ID:            id,
		Title:         id,
		PartOf:        "parent",
		DoneAt:        &at,
		CreatedAt:     at,
		UpdatedAt:     at,
		StateRevision: 1,
		DoneBy:        db.DoneByReview,
		Supervision: &Supervision{
			Supervisor: "lead",
			State:      ReviewAccepted,
			UpdatedAt:  at,
		},
	}
}

func bindHistoryBook(b *Book, st records.WindowStore, rows map[string]*Todo) {
	b.rows = rows
	b.childrenByTodo = todoMembership{}
	b.closedByRelation = todoMembership{}
	b.byWorkIdentity = todoMembership{}
	b.history = records.NewTodoHistory(st, DecodeSupervision)
	b.mu.Lock()
	for _, row := range rows {
		b.indexTodoLocked(row, true)
	}
	b.mu.Unlock()
	b.window.Bind(st, &b.mu, &b.gen, rows, nil, nil)
}

func historyBrief(id, goal string) *briefs.Entry {
	return briefs.DecodeRow(db.TaskBriefRow{
		ID:    id,
		Brief: []byte(`{"id":"` + id + `","goal":"` + goal + `"}`),
	})
}

func installHistoryBriefs(t *testing.T, book *briefs.Book, todoIDs []string, briefID string) {
	t.Helper()
	entry := historyBrief(briefID, "shared goal")
	promotions := make([]briefs.ColdPromotion, 0, len(todoIDs))
	for _, id := range todoIDs {
		promotions = append(promotions, briefs.NewColdPromotion(id, entry, briefs.TaskBriefLink{Brief: briefID}))
	}
	if !book.InstallHistory(promotions, historyNoopPublisher{}) {
		t.Fatal("install shared brief failed")
	}
}

type historyNoopPublisher struct{}

func (historyNoopPublisher) PublishPromoted(string) {}

type historyBlockPublisher struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *historyBlockPublisher) PublishPromoted(string) {
	close(p.entered)
	<-p.release
}

func (p *historyBlockPublisher) unblock() { p.once.Do(func() { close(p.release) }) }

func TestSweepRejectsAReopenedBatch(t *testing.T) {
	at := time.Now().UTC().Add(-2 * records.ResidentAge)
	rows := map[string]*Todo{"a": historyColdRow("a", at), "b": historyColdRow("b", at)}
	store := &historyWindowStore{}
	b := New(Config{})
	bindHistoryBook(b, store, rows)

	briefsBook := briefs.New()
	installHistoryBriefs(t, briefsBook, []string{"a", "b"}, "shared")
	stageStore := &historyStageStore{}
	stageBook := stages.New(&historyStageHost{store: stageStore})
	for _, id := range []string{"a", "b"} {
		if !stageBook.Advance(context.Background(), id, stages.NewStep("develop", "", ""), func() bool { return true }, func(stages.TodoStage) {}) {
			t.Fatalf("seed stage %s failed", id)
		}
	}

	firstScanned := make(chan struct{})
	allowReopen := make(chan struct{})
	store.visit = func(_ context.Context, _ time.Time, ids []string, emit func(string, int64, time.Time, time.Time, bool)) error {
		for _, id := range ids {
			if id == "a" {
				emit(id, 1, at, at, true)
				close(firstScanned)
				<-allowReopen
				continue
			}
			emit(id, 1, at, at, false)
		}
		return nil
	}

	genBefore := b.Generation()
	sweepDone := make(chan error, 1)
	go func() {
		_, err := b.SweepHistory(context.Background(), at.Add(2*records.ResidentAge), HistorySweepDeps{
			briefs: briefsBook,
			stages: stageBook,
		})
		sweepDone <- err
	}()
	<-firstScanned

	reopenedAt := at.Add(time.Hour)
	b.mu.Lock()
	rows["b"].DoneAt = nil
	rows["b"].ReopenedAt = &reopenedAt
	rows["b"].UpdatedAt = reopenedAt
	rows["b"].StateRevision = 2
	rows["b"].Supervision.UpdatedAt = reopenedAt
	b.mu.Unlock()
	close(allowReopen)

	if err := <-sweepDone; err != nil {
		t.Fatal(err)
	}
	if got := b.Generation(); got != genBefore {
		t.Fatalf("generation changed after rejected batch: %d -> %d", genBefore, got)
	}
	if _, ok := b.rows["a"]; !ok {
		t.Fatal("first row was removed despite reopened second item")
	}
	if _, ok := b.rows["b"]; !ok || rows["b"].DoneAt != nil {
		t.Fatal("reopened row was mutated by sweep")
	}
	for _, id := range []string{"a", "b"} {
		if !briefsBook.IsLinked(id) {
			t.Fatalf("brief link for %s was pruned before the whole batch matched", id)
		}
		stage, read := stageBook.Of(context.Background(), id)
		if !read || stage.Stage != "develop" {
			t.Fatalf("stage for %s changed: %+v read=%v", id, stage, read)
		}
		if _, indexed := b.childrenByTodo["parent"][id]; !indexed {
			t.Fatalf("index for %s was removed", id)
		}
	}

	// Without contention the same whole batch is swept, while a shared brief remains for the open row outside it.
	open := historyColdRow("c", at)
	open.DoneAt = nil
	sameRows := map[string]*Todo{"a": historyColdRow("a", at), "b": historyColdRow("b", at), "c": open}
	sameStore := &historyWindowStore{}
	sameBook := New(Config{})
	bindHistoryBook(sameBook, sameStore, sameRows)
	sameBriefs := briefs.New()
	installHistoryBriefs(t, sameBriefs, []string{"a", "b", "c"}, "shared")
	sameStages := stages.New(&historyStageHost{store: &historyStageStore{}})
	for _, id := range []string{"a", "b"} {
		if !sameStages.Advance(context.Background(), id, stages.NewStep("develop", "", ""), func() bool { return true }, func(stages.TodoStage) {}) {
			t.Fatalf("seed stage %s failed", id)
		}
	}
	sameStore.visit = func(_ context.Context, _ time.Time, ids []string, emit func(string, int64, time.Time, time.Time, bool)) error {
		for _, id := range ids {
			if id == "c" {
				continue
			}
			emit(id, 1, at, at, id == "a")
		}
		return nil
	}
	archived, err := sameBook.SweepHistory(context.Background(), at.Add(2*records.ResidentAge), HistorySweepDeps{
		briefs: sameBriefs,
		stages: sameStages,
	})
	if err != nil {
		t.Fatal(err)
	}
	if archived != 1 {
		t.Fatalf("archived leader count = %d, want 1", archived)
	}
	for _, id := range []string{"a", "b"} {
		if _, ok := sameBook.rows[id]; ok {
			t.Fatalf("row %s remained after matching batch", id)
		}
		if sameBriefs.IsLinked(id) {
			t.Fatalf("brief link for %s remained", id)
		}
		if stage, _ := sameStages.Of(context.Background(), id); stage.Stage != "" {
			t.Fatalf("stage for %s remained: %+v", id, stage)
		}
		if _, indexed := sameBook.childrenByTodo["parent"][id]; indexed {
			t.Fatalf("index for %s remained", id)
		}
	}
	if _, ok := sameBook.rows["c"]; !ok {
		t.Fatal("open row c was removed")
	}
	if !sameBriefs.IsLinked("c") {
		t.Fatal("shared brief link for c was removed")
	}
	if _, _, ok := sameBriefs.Snapshot(nil, "shared"); !ok {
		t.Fatal("shared brief was deleted while c still references it")
	}
}

func TestPromotionBusyLeavesAllCold(t *testing.T) {
	at := time.Now().UTC()
	cold := &Todo{
		ID:        "cold",
		Title:     "Cold task",
		CreatedAt: at,
		UpdatedAt: at,
		Historical: &HistoricalTodo{
			Brief: historyBrief("brief-existing", "new goal"),
			Link:  db.TaskBriefTodoRow{BriefID: "brief-existing", LinkedAt: at},
		},
	}
	rows := map[string]*Todo{"cold": cold}
	store := &historyWindowStore{groupIDs: []string{"cold"}}
	b := New(Config{})
	bindHistoryBook(b, store, map[string]*Todo{})

	briefsBook := briefs.New()
	existing := historyBrief("brief-existing", "original goal")
	if !briefsBook.InstallHistory([]briefs.ColdPromotion{
		briefs.NewColdPromotion("cold", existing, briefs.TaskBriefLink{Brief: "brief-existing", At: at}),
	}, historyNoopPublisher{}) {
		t.Fatal("seed existing brief failed")
	}
	stageBook := stages.New(&historyStageHost{store: &historyStageStore{}})
	if !stageBook.Advance(context.Background(), "cold", stages.NewStep("develop", "", ""), func() bool { return true }, func(stages.TodoStage) {}) {
		t.Fatal("seed stage failed")
	}

	blocker := &historyBlockPublisher{entered: make(chan struct{}), release: make(chan struct{})}
	blockerDone := make(chan struct{})
	go func() {
		entry := historyBrief("brief-blocker", "blocker")
		briefsBook.InstallHistory([]briefs.ColdPromotion{
			briefs.NewColdPromotion("blocker", entry, briefs.TaskBriefLink{Brief: "brief-blocker"}),
		}, blocker)
		close(blockerDone)
	}()
	<-blocker.entered
	t.Cleanup(func() {
		blocker.unblock()
		<-blockerDone
	})

	var attempts atomic.Int32
	deps := historyPromoteDeps{
		ReturnStages: func(stages map[string]stages.TodoStage, publish func() bool) bool {
			attempts.Add(1)
			return stageBook.Return(stages, publish)
		},
		Briefs: briefsBook,
	}
	b.window.Bind(store, &b.mu, &b.gen, map[string]*Todo{}, func(context.Context, []string, bool) (map[string]*Todo, error) {
		return rows, nil
	}, func(published map[string]*Todo) bool {
		return b.promoteHistory(published, deps)
	})

	genBefore := b.Generation()
	err := b.Ensure(context.Background(), "cold")
	if err == nil || err.Error() != "task inventory changed during history read" {
		t.Fatalf("Ensure error = %v, want records.errInventoryChanged", err)
	}
	if got := attempts.Load(); got != 4 {
		t.Fatalf("promotion attempts = %d, want 4", got)
	}
	if _, ok := b.rows["cold"]; ok {
		t.Fatal("busy promotion published a row")
	}
	if got := b.Generation(); got != genBefore {
		t.Fatalf("generation changed after failed promotion: %d -> %d", genBefore, got)
	}
	if stage, _ := stageBook.Of(context.Background(), "cold"); stage.Stage != "develop" {
		t.Fatalf("stage changed during busy promotion: %+v", stage)
	}
	blocker.unblock()
	<-blockerDone
	blockedBrief, _, ok := briefsBook.Snapshot(nil, "brief-existing")
	if !ok || blockedBrief.Goal != "original goal" {
		t.Fatalf("existing brief overwritten or missing: %+v ok=%v", blockedBrief, ok)
	}

	if err := b.Ensure(context.Background(), "cold"); err != nil {
		t.Fatal(err)
	}
	if got := attempts.Load(); got != 5 {
		t.Fatalf("promotion attempts after release = %d, want 5", got)
	}
	got, ok, detailErr := b.Detail(context.Background(), "cold")
	if detailErr != nil || !ok || got.Title != "Cold task" || got.Historical != nil {
		t.Fatalf("promoted row readback = %+v ok=%v err=%v", got, ok, detailErr)
	}
	afterBrief, _, ok := briefsBook.Snapshot(nil, "brief-existing")
	if !ok || afterBrief.Goal != "original goal" {
		t.Fatalf("brief changed after successful promotion: %+v ok=%v", afterBrief, ok)
	}
}

// headerStore lists the archived rows outside the memory under a version that stays the same when one leaves it.
type headerStore struct {
	historyWindowStore
	archived []string
}

func (*headerStore) ColdHeaderVersion(context.Context, []string) (string, error) { return "v1", nil }
func (s *headerStore) TodoHistoryPage(_ context.Context, after string, resident []string, _ int) ([]string, error) {
	return slices.DeleteFunc(slices.Clone(s.archived), func(id string) bool { return id <= after || slices.Contains(resident, id) }), nil
}

// A batch may hold old rows the store keeps resident: a blocker, a wait, a live Agent. They keep their stage and brief,
// and the rows that left are in the next list although the headers were read before.
func TestSweepForgetsOnlyTheRowsItDrops(t *testing.T) {
	ctx, at := context.Background(), time.Now().UTC().Add(-2*records.ResidentAge)
	rows := map[string]*Todo{"drop": historyColdRow("drop", at), "keep": historyColdRow("keep", at)}
	store := &headerStore{archived: []string{"before", "drop", "keep"}}
	store.visit = func(_ context.Context, _ time.Time, ids []string, emit func(string, int64, time.Time, time.Time, bool)) error {
		if !slices.Equal(ids, []string{"drop", "keep"}) {
			t.Errorf("scanned %v", ids)
		}
		emit("drop", 1, at, at, false)
		return nil
	}
	b := New(NewConfig())
	bindHistoryBook(b, store, rows)
	b.window.Bind(store, &b.mu, &b.gen, rows, func(_ context.Context, ids []string, _ bool) (map[string]*Todo, error) {
		out := map[string]*Todo{}
		for _, id := range ids {
			out[id] = historyColdRow(id, at)
		}
		return out, nil
	}, nil)
	briefsBook, stageBook := briefs.New(), stages.New(&historyStageHost{store: &historyStageStore{}})
	installHistoryBriefs(t, briefsBook, []string{"drop"}, "dropped")
	installHistoryBriefs(t, briefsBook, []string{"keep"}, "kept")
	for _, id := range []string{"drop", "keep"} {
		if !stageBook.Advance(ctx, id, stages.NewStep("develop", "", ""), func() bool { return true }, func(stages.TodoStage) {}) {
			t.Fatalf("seed stage %s failed", id)
		}
	}
	listed := func() []string {
		t.Helper()
		found, err := b.window.Missing(records.WithHeaderOnly(ctx), nil)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Sorted(maps.Keys(found))
	}
	if got := listed(); !slices.Equal(got, []string{"before"}) {
		t.Fatalf("archived rows before the sweep: %v", got)
	}

	if _, err := b.SweepHistory(ctx, at.Add(2*records.ResidentAge), NewHistorySweepDeps(WithHistorySweepDepsBriefs(briefsBook), WithHistorySweepDepsStages(stageBook))); err != nil {
		t.Fatal(err)
	}
	if b.rows["drop"] != nil || b.rows["keep"] == nil {
		t.Fatalf("resident rows after the sweep: %v", slices.Sorted(maps.Keys(b.rows)))
	}
	stage := func(id string) string { st, _ := stageBook.Of(ctx, id); return st.Stage }
	if !briefsBook.IsLinked("keep") || stage("keep") != "develop" {
		t.Errorf("a row that stayed lost its brief (linked=%v) or its stage (%q)", briefsBook.IsLinked("keep"), stage("keep"))
	}
	if briefsBook.IsLinked("drop") || stage("drop") != "" {
		t.Errorf("a row that left kept its brief (linked=%v) or its stage (%q)", briefsBook.IsLinked("drop"), stage("drop"))
	}
	if got := listed(); !slices.Equal(got, []string{"before", "drop"}) {
		t.Errorf("archived rows after the sweep: %v", got)
	}
}
