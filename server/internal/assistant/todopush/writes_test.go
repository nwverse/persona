package todopush_test

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todopush"
)

// changed and changedAll are what every write of the test goes by, changedAll also by a function of its own.
func changed(w *todopush.Writes) { w.Up("changed", "changedAll") }
func changedAll(w *todopush.Writes) {
	func() { changed(w) }()
}

func closeTask(w *todopush.Writes)  { changedAll(w) }
func renameTask(w *todopush.Writes) { changed(w) }

// Every ten minutes one line says how often each place in the code wrote: the one before the functions every write goes
// by, and its caller.
func TestWritersAreCountedByPlace(t *testing.T) {
	var w todopush.Writes
	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	if w.Load() != 0 {
		t.Fatalf("a number before the first write: %d", w.Load())
	}
	w.LogWriters(at, logf)
	before := uint64(0)
	for i := range 3 {
		closeTask(&w)
		if now := w.Load(); now <= before || i > 0 && now != before+1 {
			t.Fatalf("write %d has the number %d after %d", i, now, before)
		}
		before = w.Load()
		if i == 0 {
			renameTask(&w)
			before++
		}
	}
	w.LogWriters(at.Add(10*time.Minute-time.Second), logf)
	if len(lines) != 0 {
		t.Fatalf("a line before its time: %q", lines)
	}
	w.LogWriters(at.Add(10*time.Minute), logf)
	w.LogWriters(at.Add(time.Hour), logf) // nothing was written since
	want := regexp.MustCompile(`^to-do list writes: 4 in 10m0s writes_test\.go:\d+<writes_test\.go:\d+=3 writes_test\.go:\d+<writes_test\.go:\d+=1$`)
	if len(lines) != 1 || !want.MatchString(lines[0]) {
		t.Errorf("lines %q, want one like %s", lines, want)
	}
}

// A line names the twenty places that wrote most, and says how many it leaves out.
func TestWritersLineIsBounded(t *testing.T) {
	var w todopush.Writes
	at := time.Now()
	w.LogWriters(at, t.Logf)
	for _, fromALineOfItsOwn := range []func(){
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
	} {
		fromALineOfItsOwn()
	}
	renameTask(&w)
	renameTask(&w)
	var line string
	w.LogWriters(at.Add(time.Hour), func(format string, args ...any) { line = fmt.Sprintf(format, args...) })
	if strings.Count(line, "<") != 20 || !strings.HasSuffix(line, " and 4 other places") || !strings.HasPrefix(line, "to-do list writes: 24 in 1h0m0s ") {
		t.Errorf("line %q", line)
	}
}

// Writes may come from many goroutines at once; none is lost.
func TestWritesAtOnce(t *testing.T) {
	var w todopush.Writes
	at := time.Now()
	w.LogWriters(at, t.Logf)
	changed(&w)
	first := w.Load()
	var all sync.WaitGroup
	for range 50 {
		all.Go(func() {
			closeTask(&w)
			w.LogWriters(at, t.Logf)
		})
	}
	all.Wait()
	if n := w.Load() - first; n != 50 {
		t.Errorf("%d writes were counted, want 50", n)
	}
}
