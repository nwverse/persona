package kb

// Every transfer between two topics, stopped at every write, with an ordinary day going on before the next organizing
// call. It goes through the engine's own entries only (confirm, undo, move, the daily merge, forgetting), so it holds
// whatever the implementation: a design that settles a stopped write before the daily merge, or keeps the daily merge
// off such topics, passes as well as one that tolerates the edits.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// transferMatrixModel answers the daily merge: every candidate becomes a point, and the point tagged reword gets a new wording.
type transferMatrixModel struct{ reword string }

var transferMatrixLine = regexp.MustCompile(`(?m)^- ([pc]\d+) \[[^\]]*\] ?\S* · (\S+) `)

func (m *transferMatrixModel) JSONMax(_ context.Context, _, user string, _ int, out any) error {
	ops := []map[string]any{}
	for _, l := range transferMatrixLine.FindAllStringSubmatch(user, -1) {
		switch {
		case l[1][0] == 'c':
			ops = append(ops, map[string]any{"op": "add", "from": []string{l[1]}, "kind": "fact"})
		case m.reword != "" && l[2] == m.reword:
			ops = append(ops, map[string]any{"op": "update", "id": l[1], "text": m.reword + " reworded by the daily merge"})
		}
	}
	raw, _ := json.Marshal(map[string]any{"note": "", "ops": ops})
	return json.Unmarshal(raw, out)
}

func transferMatrixPoint(id, tag string) TopicPoint {
	return TopicPoint{ID: id, Kind: "fact", Text: tag + " is a fact", When: "2026-02-01",
		Sources: []TopicSource{{Kind: KindChat, ID: "chat-" + tag, Day: "2026-02-01"}}}
}

var transferMatrixTags = []string{"beds#1", "beds#2", "beds#3", "beds#4", "beds#5", "beds#6", "beds#c", "compost#1", "compost#2", "compost#3", "mulch#1", "garden#1"}

func transferMatrixEngine(t *testing.T, dir string, m Model) *Engine {
	t.Helper()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &Engine{Store: st, Model: m, Owner: "me", Logf: func(string, ...any) {}}
}

func transferMatrixSetup(t *testing.T, m Model) *Engine {
	t.Helper()
	e := transferMatrixEngine(t, t.TempDir(), m)
	var beds, compost topicFile
	for i := 1; i <= 6; i++ {
		beds.Points = append(beds.Points, transferMatrixPoint(fmt.Sprintf("p%d", i), fmt.Sprintf("beds#%d", i)))
	}
	beds.Next, beds.Pending = 7, []TopicPoint{transferMatrixPoint("", "beds#c")}
	for i := 1; i <= 3; i++ {
		compost.Points = append(compost.Points, transferMatrixPoint(fmt.Sprintf("p%d", i), fmt.Sprintf("compost#%d", i)))
	}
	compost.Next = 4
	putTopic(t, e, &Topic{Slug: "garden", Name: "Garden"}, topicFile{Next: 2, Points: []TopicPoint{transferMatrixPoint("p1", "garden#1")}})
	putTopic(t, e, &Topic{Slug: "beds", Name: "Beds"}, beds)
	putTopic(t, e, &Topic{Slug: "compost", Name: "Compost"}, compost)
	putTopic(t, e, &Topic{Slug: "mulch", Name: "Mulch", Parent: "beds"}, topicFile{Next: 2, Points: []TopicPoint{transferMatrixPoint("p1", "mulch#1")}})
	return e
}

// transferMatrixStop runs f and stops it, as a killed process would, right after the k-th topic it changed.
func transferMatrixStop(e *Engine, k int, f func()) (stopped bool) {
	n := 0
	e.Changed = func(c Change) {
		if c.Kind == KindTopic {
			if n++; n == k {
				panic("stopped")
			}
		}
	}
	e.ObserveChanges()
	defer func() { stopped = recover() != nil }()
	f()
	return false
}

func transferMatrixWhere(t *testing.T, e *Engine, tag string) (where []string) {
	t.Helper()
	for _, tp := range e.Store.Topics() {
		f := topicFileOf(t, e, tp.Slug)
		for _, p := range slices.Concat(f.Points, f.Pending) {
			if strings.HasPrefix(p.Text, tag+" ") {
				where = append(where, tp.Slug)
			}
		}
	}
	return where
}

func TestTransferInterruptedByOrdinaryDay(t *testing.T) {
	for _, op := range []string{"merge", "undo merge", "move", "confirm move", "undo move"} {
		for _, stop := range []string{"compost unwritable", "beds unwritable", "after 1", "after 2", "after 3", "after 4", "after 5"} {
			for _, day := range []string{"quiet", "daily merge adds", "daily merge rewords", "forgets a chat"} {
				t.Run(op+"/"+stop+"/"+day, func(t *testing.T) { transferMatrixCase(t, op, stop, day) })
			}
		}
	}
}

func transferMatrixCase(t *testing.T, op, stop, day string) {
	m := &transferMatrixModel{}
	e := transferMatrixSetup(t, m)
	var id TopicBatchID
	move := func(pending bool) (TopicOrganizeResult, error) {
		return e.OrganizeTopic("beds", TopicOrganize{Pending: pending, ExpectedFingerprint: fingerprintNow(t, e, "beds"), MoveAcross: &kbwire.TopicMoveAcross{
			Target: "compost", ExpectedTargetFingerprint: fingerprintNow(t, e, "compost"), IDs: []TopicPointID{"p2", "p5"}, To: []string{"New"}}}, PipelineWriter, false, organizeNow)
	}
	must := func(r TopicOrganizeResult, err error) TopicBatchID {
		t.Helper()
		if err != nil || r.Batch == "" || r.Stale {
			t.Fatal("setting up: ", r, err)
		}
		return r.Batch
	}
	var act func() error
	undo := strings.HasPrefix(op, "undo")
	switch op {
	case "merge", "undo merge":
		id = propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
		act = func() error { _, err := e.ConfirmTopicBatch("beds", id, organizeNow); return err }
	case "move", "undo move":
		act = func() error { r, err := move(false); id = r.Batch; return err }
	case "confirm move":
		id = must(move(true))
		act = func() error { _, err := e.ConfirmTopicBatch("beds", id, organizeNow); return err }
	}
	if undo {
		if err := act(); err != nil {
			t.Fatal("setting up: ", err)
		}
		act = func() error { _, err := e.UndoTopicBatch("compost", id, UserWriter, organizeNow); return err }
	}

	// The stop.
	stopped := false
	if slug, ok := strings.CutSuffix(stop, " unwritable"); ok {
		dir := e.Store.path(KindTopic, slug)
		if !pathExists(dir) {
			t.Skip("no such topic at this point")
		}
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		if f, err := os.CreateTemp(dir, "control"); err == nil {
			f.Close()
			t.Fatal("control failed: run it without dac_override")
		}
		stopped = act() != nil
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	} else {
		k := 0
		fmt.Sscanf(stop, "after %d", &k)
		stopped = transferMatrixStop(e, k, func() { act() })
	}
	if !stopped {
		t.Skip("it was finished before that stop")
	}
	e = transferMatrixEngine(t, e.Store.Dir, m) // the process starts again

	// The day goes on.
	tags, forgotten := slices.Clone(transferMatrixTags), ""
	file := func(slug, tag string) { // a candidate the distill step files
		if tp, ok := e.Store.Topic(slug); ok {
			f := topicFileOf(t, e, slug)
			f.Pending = append(f.Pending, transferMatrixPoint("", tag))
			putTopic(t, e, tp, f)
			tags = append(tags, tag)
		}
	}
	switch day {
	case "daily merge adds":
		for i := 1; i <= 3; i++ {
			file("compost", fmt.Sprintf("new#c%d", i))
			file("beds", fmt.Sprintf("new#b%d", i))
		}
		e.RefreshTopics(context.Background(), 10)
	case "daily merge rewords":
		file("compost", "new#c1")
		file("beds", "new#b1")
		m.reword = "beds#5"
		e.RefreshTopics(context.Background(), 10)
		m.reword = ""
	case "forgets a chat":
		forgotten = "beds#2"
		if _, err := e.forgetTopicSources([]string{"chat-beds#2"}, nil, func(string, []string) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}

	// The next organizing call, about another topic, settles what the stop left; the daily merge goes on.
	organize(t, e, "garden", TopicOrganize{DryRun: true, TopicEdits: TopicEdits{Parent: strPtr("")}}, PipelineWriter, false)
	e.RefreshTopics(context.Background(), 10)

	// Every point is there, once.
	for _, tag := range tags {
		want := 1
		if tag == forgotten {
			want = 0
		}
		if w := transferMatrixWhere(t, e, tag); len(w) != want && !(tag == "beds#c" && len(w) > 1) { // a candidate filed again is folded by the daily merge (fileCandidates)
			t.Errorf("%s is there %d times %v, want %d", tag, len(w), w, want)
		}
	}
	for _, tp := range e.Store.Topics() {
		seen := map[string]bool{}
		for _, p := range e.Store.TopicPoints(tp.Slug) {
			if seen[p.ID] {
				t.Errorf("%s holds point id %s twice", tp.Slug, p.ID)
			}
			seen[p.ID] = true
		}
	}
	if forgotten != "" {
		filepath.Walk(filepath.Join(e.Store.Dir, KindTopic), func(p string, i os.FileInfo, err error) error {
			if err == nil && !i.IsDir() {
				if raw, _ := os.ReadFile(p); strings.Contains(string(raw), forgotten+" ") {
					t.Errorf("the forgotten words are still in %s", filepath.Base(p))
				}
			}
			return nil
		})
	}

	// The batch stands where the user (or the pass) put it, and so do the topics.
	all, err := e.AllTopicBatches()
	if err != nil || len(all) != 1 {
		if op == "move" && err == nil && len(all) == 0 { // a pass's own write may be put back whole
			if w := transferMatrixWhere(t, e, "beds#5"); !slices.Equal(w, []string{"beds"}) {
				t.Errorf("the move is gone but its point is in %v", w)
			}
			return
		}
		t.Fatal("batches: ", all, err)
	}
	want, home := kbwire.TopicBatchApplied, "compost"
	if undo {
		want, home = kbwire.TopicBatchUndone, "beds"
	}
	if all[0].State != want {
		t.Errorf("the batch is %s, want %s", all[0].State, want)
	}
	probe := "beds#5"
	if day == "daily merge rewords" { // the reworded one may stay where it was reworded
		probe = "beds#1"
	}
	if strings.HasSuffix(op, "merge") || probe == "beds#5" {
		if w := transferMatrixWhere(t, e, probe); !slices.Equal(w, []string{home}) {
			t.Errorf("%s is in %v, want %s", probe, w, home)
		}
	}
	if strings.HasSuffix(op, "merge") {
		if _, ok := e.Store.Topic("beds"); ok != undo {
			t.Errorf("the merged topic is there: %v, want %v", ok, undo)
		}
		if tp, ok := e.Store.Topic("mulch"); !ok || tp.Parent != home {
			t.Errorf("its subtopic sits under %q, want %q", tp.Parent, home)
		}
	}
}
