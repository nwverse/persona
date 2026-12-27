package kb

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A topic's sensitive categories decide who may read it. A transfer adds the source's categories to the
// destination, and an undo does not take them back: points left in the destination and categories found there
// since still need them (dedupe.go: add-only across merges and not rolled back on unmerge).

func categorySetup(t *testing.T) *Engine {
	t.Helper()
	e := organizeFixture(t)
	beds, _ := e.Store.Topic("beds")
	beds.SensitiveCategories = []string{"finance"}
	putTopic(t, e, beds, topicFileOf(t, e, "beds"))
	return e
}

func hasCategory(t *testing.T, e *Engine, slug, cat string) bool {
	t.Helper()
	tp, ok := e.Store.Topic(slug)
	if !ok {
		t.Fatalf("no topic %s", slug)
	}
	return slices.Contains(tp.SensitiveCategories, cat)
}

func TestMergeCarriesSensitiveCategoriesAndUndoLeavesThem(t *testing.T) {
	e := categorySetup(t)
	if !hasCategory(t, e, "beds", "finance") || hasCategory(t, e, "compost", "finance") {
		t.Fatal("control failed: only beds should carry finance before the merge")
	}
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	if _, err := e.ConfirmTopicBatch("beds", id, organizeNow); err != nil {
		t.Fatal(err)
	}
	if !hasCategory(t, e, "compost", "finance") {
		t.Fatal("the merged topic does not carry the source's category")
	}
	// A point the daily merge reworded stays in the destination when the user undoes the merge.
	d, _ := e.Store.Topic("compost")
	f := topicFileOf(t, e, "compost")
	for i := range f.Points {
		if f.Points[i].Text == "Raised beds drain well" {
			f.Points[i].Text = "reworded after the merge"
		}
	}
	putTopic(t, e, d, f)
	if _, err := e.UndoTopicBatch("compost", id, UserWriter, organizeNow); err != nil {
		t.Fatal(err)
	}
	if !hasCategory(t, e, "compost", "finance") {
		t.Error("the undo took the category back while a moved point stayed in the destination")
	}
	if !hasCategory(t, e, "beds", "finance") {
		t.Error("the restored source lost its own category")
	}
}

func TestMergeUndoKeepsCategoryFoundMeanwhile(t *testing.T) {
	e := categorySetup(t)
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	if _, err := e.ConfirmTopicBatch("beds", id, organizeNow); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ApplyUser(KindTopic, "compost", UserUpdate{Note: "the loan is due in May", SensitiveCategories: []string{"finance"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.UndoTopicBatch("compost", id, UserWriter, organizeNow); err != nil {
		t.Fatal(err)
	}
	if tp, _ := e.Store.Topic("compost"); tp == nil || tp.Note != "the loan is due in May" || !hasCategory(t, e, "compost", "finance") {
		t.Fatalf("compost after the undo: %+v", tp)
	}
}

func TestMergeStoppedBetweenFilesWritesCategoryFirst(t *testing.T) {
	e := categorySetup(t)
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	summary := e.Store.path(KindTopic, "compost", "summary.md")
	if err := os.RemoveAll(summary); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(summary, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ConfirmTopicBatch("beds", id, organizeNow); err == nil {
		t.Fatal("control failed: the merge should have stopped before the metadata")
	}
	st, err := NewStore(e.Store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	e2 := &Engine{Store: st, Owner: e.Owner, Logf: func(string, ...any) {}}
	if !hasCategory(t, e2, "compost", "finance") {
		t.Error("after a stop between the files the destination holds the moved points but not their category")
	}
}
