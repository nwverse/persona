package integration

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// GET /api/v1/tasks at production scale (2,567 finished, reviewed rows): a conditional read when nothing changed, when
// a commit moved the source sequence without changing the list (every cache misses and the list is built again:
// the list.build cost), and when eight apps revalidate the same rebuilt list at once.
func BenchmarkTaskListScale(b *testing.B) {
	w := newListWorld(b, 2567)
	tag := w.get(b, tasksPath, "").Header().Get("ETag")
	if tag == "" {
		b.Fatal("no ETag")
	}
	want304 := func(b *testing.B, rec *httptest.ResponseRecorder) {
		if rec.Code != http.StatusNotModified {
			b.Errorf("status %d, want 304 (ETag %q, had %q)", rec.Code, rec.Header().Get("ETag"), tag)
		}
	}
	b.Run("unchanged-304", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			want304(b, w.get(b, tasksPath, tag))
		}
	})
	b.Run("seq-bump-304", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			w.bumpSeq(b)
			want304(b, w.get(b, tasksPath, tag))
		}
	})
	b.Run("seq-bump-herd8-304", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			w.bumpSeq(b)
			var wg sync.WaitGroup
			for range 8 {
				wg.Go(func() { want304(b, w.get(b, tasksPath, tag)) })
			}
			wg.Wait()
		}
	})
	b.Run("unchanged-200", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			w.get(b, tasksPath, "")
		}
	})
}
