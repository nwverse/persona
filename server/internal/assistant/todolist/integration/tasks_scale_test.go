package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const tasksPath = "/api/v1/tasks"

// Conditional reads of a large task list while a row is written and the source sequence moves: every 200 carries the
// ETag of its own bytes, a read right after a write never answers 304 with the old list, a read of the list just
// written answers 304, a commit that changes nothing the list shows still answers 304, and when the writes stop the
// list settles on one ETag the early validator answers. Readers, writers and the caches run concurrently (go test -race).
func TestTaskListConditionalReadsUnderConcurrentWrites(t *testing.T) {
	w := newListWorld(t, 400)
	var created struct {
		Todo struct {
			ID string `json:"id"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(w.do(t, http.MethodPost, "/api/v1/todos", `{"title":"Ship the release"}`).Body.Bytes(), &created); err != nil || created.Todo.ID == "" {
		t.Fatalf("created %+v (%v)", created, err)
	}
	checkTag := func(rec *httptest.ResponseRecorder) string {
		tag := rec.Header().Get("ETag")
		if rec.Code == http.StatusOK && tag != assistantwire.TaskListETag(rec.Body.Bytes()) {
			t.Errorf("200 ETag %q is not the ETag of its body", tag)
		}
		return tag
	}
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for range 6 {
		readers.Go(func() {
			tag := ""
			for {
				select {
				case <-stop:
					return
				default:
				}
				if rec := w.get(t, tasksPath, tag); rec.Code == http.StatusOK {
					tag = checkTag(rec)
				}
			}
		})
	}

	tag := checkTag(w.get(t, tasksPath, ""))
	for i := range 25 {
		title := "Ship the release " + strconv.Itoa(i)
		w.do(t, http.MethodPatch, "/api/v1/todos/"+created.Todo.ID, `{"title":"`+title+`"}`)
		fresh := w.get(t, tasksPath, tag)
		if fresh.Code != http.StatusOK || !strings.Contains(fresh.Body.String(), title) {
			t.Fatalf("write %d: conditional read = %d, want 200 with %q", i, fresh.Code, title)
		}
		tag = checkTag(fresh)
		if again := w.get(t, tasksPath, tag); again.Code != http.StatusNotModified || again.Header().Get("ETag") != tag {
			t.Fatalf("write %d: read of the list just served = %d %q, want 304 %q", i, again.Code, again.Header().Get("ETag"), tag)
		}
		w.bumpSeq(t)
		if same := w.get(t, tasksPath, tag); same.Code != http.StatusNotModified || same.Header().Get("ETag") != tag {
			t.Fatalf("write %d: read after a neutral commit = %d %q, want 304 %q", i, same.Code, same.Header().Get("ETag"), tag)
		}
	}
	close(stop)
	readers.Wait()

	final := checkTag(w.get(t, tasksPath, ""))
	if final != tag {
		t.Fatalf("settled ETag %q, want %q", final, tag)
	}
	for range 3 {
		if rec := w.get(t, tasksPath, final); rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Fatalf("settled conditional read = %d with %d bytes", rec.Code, rec.Body.Len())
		}
	}
}
