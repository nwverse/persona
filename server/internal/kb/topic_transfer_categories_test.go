package kb

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// A cross-topic move carries the source's sensitive categories to the destination, as a merge does, and an undo
// does not take them back.

func moveCategorySetup(t *testing.T) *Engine {
	t.Helper()
	e := organizeFixture(t)
	beds, _ := e.Store.Topic("beds")
	beds.SensitiveCategories = []string{"finance"}
	putTopic(t, e, beds, topicFileOf(t, e, "beds"))
	return e
}

func moveHasCategory(t *testing.T, e *Engine, slug, cat string) bool {
	t.Helper()
	tp, ok := e.Store.Topic(slug)
	if !ok {
		t.Fatalf("no topic %s", slug)
	}
	return slices.Contains(tp.SensitiveCategories, cat)
}

func TestMoveAcrossCarriesSensitiveCategories(t *testing.T) {
	for _, pending := range []bool{false, true} {
		name := map[bool]string{false: "direct", true: "confirmed"}[pending]
		t.Run(name, func(t *testing.T) {
			e := moveCategorySetup(t)
			if !moveHasCategory(t, e, "beds", "finance") || moveHasCategory(t, e, "compost", "finance") {
				t.Fatal("control failed: only beds should carry finance before the move")
			}
			r, err := e.OrganizeTopic("beds", TopicOrganize{ExpectedFingerprint: fingerprintNow(t, e, "beds"), Pending: pending,
				MoveAcross: &kbwire.TopicMoveAcross{Target: "compost", ExpectedTargetFingerprint: fingerprintNow(t, e, "compost"),
					IDs: []TopicPointID{"p1", "p2"}, To: []string{"New"}}}, PipelineWriter, false, organizeNow)
			if err != nil || r.Batch == "" {
				t.Fatal("setting up: ", r, err)
			}
			if pending {
				if _, err := e.ConfirmTopicBatch("beds", r.Batch, organizeNow); err != nil {
					t.Fatal(err)
				}
			}
			if !moveHasCategory(t, e, "compost", "finance") {
				t.Error("the destination holds the moved points and nothing marks it finance")
			}
			// A moved point the daily merge reworded stays in the destination when the user undoes the move.
			d, _ := e.Store.Topic("compost")
			f := topicFileOf(t, e, "compost")
			for i := range f.Points {
				if f.Points[i].Text == "Raised beds drain well" {
					f.Points[i].Text = "reworded after the move"
				}
			}
			putTopic(t, e, d, f)
			if _, err := e.UndoTopicBatch("beds", r.Batch, UserWriter, organizeNow); err != nil {
				t.Fatal(err)
			}
			if !moveHasCategory(t, e, "compost", "finance") {
				t.Error("the undo took the category back while a moved point stayed in the destination")
			}
			if !moveHasCategory(t, e, "beds", "finance") {
				t.Error("the source lost its own category")
			}
		})
	}
}

func TestMoveAcrossStopsBetweenFilesWritesCategoryFirst(t *testing.T) {
	e := moveCategorySetup(t)
	summary := e.Store.path(KindTopic, "compost", "summary.md")
	if err := os.RemoveAll(summary); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(summary, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := e.OrganizeTopic("beds", TopicOrganize{ExpectedFingerprint: fingerprintNow(t, e, "beds"),
		MoveAcross: &kbwire.TopicMoveAcross{Target: "compost", ExpectedTargetFingerprint: fingerprintNow(t, e, "compost"),
			IDs: []TopicPointID{"p1", "p2"}, To: []string{"New"}}}, PipelineWriter, false, organizeNow); err == nil {
		t.Fatal("control failed: the move should have stopped before the metadata")
	}
	st, err := NewStore(e.Store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	e2 := &Engine{Store: st, Owner: e.Owner, Logf: func(string, ...any) {}}
	if !moveHasCategory(t, e2, "compost", "finance") {
		t.Error("after a stop between the files the destination holds the moved points but not their category")
	}
}
