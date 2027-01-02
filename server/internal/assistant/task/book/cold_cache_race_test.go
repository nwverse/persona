package book

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/db"
)

type coldCacheBookStore struct {
	headerStore
	seq     string
	coldVer string
}

func (s *coldCacheBookStore) TodoListSourceVersion(context.Context) (string, error) {
	return s.seq, nil
}

func (s *coldCacheBookStore) ColdHeaderVersion(context.Context, []string) (string, error) {
	return s.coldVer, nil
}

func TestProjectBookRowsHeaderOnlyConcurrentColdCacheNoRaceOrPollution(t *testing.T) {
	ctx := records.WithHeaderOnly(t.Context())
	at := time.Now().UTC().Add(-2 * records.ResidentAge)

	hotRow := &Todo{
		ID:        "hot_1",
		Title:     "Hot task 1",
		CreatedAt: at,
		UpdatedAt: at,
		After:     []string{"dep_hot"},
	}
	hotRow2 := &Todo{
		ID:        "hot_2",
		Title:     "Hot task 2",
		CreatedAt: at,
		UpdatedAt: at,
	}
	rows := map[string]*Todo{
		hotRow.ID:  hotRow,
		hotRow2.ID: hotRow2,
	}

	store := &coldCacheBookStore{
		headerStore: headerStore{archived: []string{"cold_1", "cold_2"}},
		seq:         "seq-1",
		coldVer:     "cold-v1",
	}

	var loadCalls atomic.Int32
	b := New(NewConfig())
	bindHistoryBook(b, store, rows)
	b.window.Bind(store, &b.mu, &b.gen, rows, func(_ context.Context, ids []string, _ bool) (map[string]*Todo, error) {
		loadCalls.Add(1)
		out := make(map[string]*Todo, len(ids))
		for _, id := range ids {
			row := historyColdRow(id, at)
			row.Historical = &HistoricalTodo{}
			row.After = []string{"dep_" + id}
			row.Supervision.Criteria = []db.TodoCriterion{
				{Criterion: "check", State: "met", Evidence: "ok"},
			}
			out[id] = row
		}
		return out, nil
	}, nil)

	// Warm coldCache so concurrent readers all hit the shared immutable snap.rows map.
	warmExtra, err := b.window.Missing(ctx, nil)
	if err != nil {
		t.Fatalf("warm window.Missing: %v", err)
	}
	if len(warmExtra) != 2 || warmExtra["cold_1"] == nil || warmExtra["cold_2"] == nil {
		t.Fatalf("warm coldCache rows = %v, want cold_1 and cold_2", warmExtra)
	}

	const workers = 16
	const iters = 30
	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, workers*iters*2)
	for w := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for i := range iters {
				if (worker+i)%2 == 0 {
					listed, readErr := b.ListedRows(ctx, nil, nil)
					if readErr != nil {
						errCh <- readErr
						return
					}
					if len(listed) != 4 {
						t.Errorf("ListedRows count = %d, want 4", len(listed))
						return
					}
					for _, item := range listed {
						todo := item.Todo()
						if todo.ID == "cold_1" && todo.Supervision != nil && len(todo.Supervision.Criteria) > 0 {
							todo.Supervision.Criteria[0].Evidence = "mutated"
						}
					}
				} else {
					selected, readErr := b.ReadSelected(ctx, nil, nil)
					if readErr != nil {
						errCh <- readErr
						return
					}
					if len(selected) != 4 {
						t.Errorf("ReadSelected count = %d, want 4", len(selected))
						return
					}
				}
			}
		}(w)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent read failed: %v", err)
	}

	if got := loadCalls.Load(); got != 1 {
		t.Fatalf("cold history loadCalls = %d, want 1 (all concurrent reads should hit coldCache)", got)
	}

	// Verify the cached coldCache snapshot map was NOT polluted with hot rows.
	afterExtra, err := b.window.Missing(ctx, nil)
	if err != nil {
		t.Fatalf("post-read window.Missing: %v", err)
	}
	if len(afterExtra) != 2 {
		t.Fatalf("coldCache snapshot polluted: len=%d, want 2", len(afterExtra))
	}
	for _, hotID := range []string{"hot_1", "hot_2"} {
		if _, polluted := afterExtra[hotID]; polluted {
			t.Fatalf("coldCache snapshot polluted with hot row %q", hotID)
		}
	}
	if got := afterExtra["cold_1"].Supervision.Criteria[0].Evidence; got != "ok" {
		t.Fatalf("coldCache Criteria mutated through returned copy: got %q, want %q", got, "ok")
	}

	// Verify CopyHeader clones slices and supervision criteria for cold and historical rows.
	hist := historyColdRow("hist_1", at)
	hist.Historical = &HistoricalTodo{}
	hist.After = []string{"a"}
	hist.Spaces = []TodoSpace{{Space: "s1"}}
	hist.Agents = []TodoAgent{{MachineID: "m1", SessionID: "s1"}}
	hist.Supervision.Criteria = []db.TodoCriterion{{Criterion: "c1", State: "met", Evidence: "orig"}}
	cp := CopyHeader(hist, false)
	if cp.HistoryHeader {
		t.Fatalf("CopyHeader(cold=false) set HistoryHeader=true")
	}
	cp.After[0] = "changed"
	cp.Spaces[0].Space = "changed"
	cp.Agents[0].SessionID = "changed"
	cp.Supervision.Criteria[0].Evidence = "changed"
	if !slices.Equal(hist.After, []string{"a"}) || hist.Spaces[0].Space != "s1" || hist.Agents[0].SessionID != "s1" || hist.Supervision.Criteria[0].Evidence != "orig" {
		t.Fatalf("CopyHeader shared mutable slice/supervision state with source: %+v", hist)
	}
	coldCp := CopyHeader(hist, true)
	if !coldCp.HistoryHeader {
		t.Fatalf("CopyHeader(cold=true) did not set HistoryHeader=true")
	}
}
