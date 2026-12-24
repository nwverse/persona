package kb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// propose runs one merge proposal against the topic, with the fingerprint read from the store.
func propose(t *testing.T, e *Engine, slug, into string, o TopicOrganize, writer string) TopicOrganizeResult {
	t.Helper()
	if o.ExpectedFingerprint == "" {
		o.ExpectedFingerprint = fingerprintNow(t, e, slug)
	}
	res, err := e.ProposeTopicMerge(slug, into, o, writer, organizeNow)
	if err != nil {
		t.Fatalf("propose %s into %s: %v", slug, into, err)
	}
	return res
}

// A whole-topic merge is proposed, never applied, and waits as a pending batch; the same merge again is told it
// waits; a merge past a topic's 300 points is refused with the way to do it instead; a rejected proposal is not
// proposed again upon retry.
func TestTopicOrganizeMergeIsOnlyProposed(t *testing.T) {
	e := organizeFixture(t)
	res := propose(t, e, "compost", "beds", TopicOrganize{Why: "the same area"}, ExtensionWriter("curator"))
	if r := outcomeOf(t, res, TopicOpMergeInto, 0); r.Outcome != TopicOpProposed || !strings.HasPrefix(r.Detail, string(res.Batch)) {
		t.Fatalf("merge: %s %q %q", r.Outcome, r.Reason, r.Detail)
	}
	if got := len(e.Store.TopicPoints("beds")); got != 6 {
		t.Fatalf("a proposal changed the kept topic: %d points", got)
	}
	if b := e.TopicBatches("beds"); len(b) != 1 || b[0].State != "pending" || b[0].Edits[0].MergeInto != "beds" {
		t.Fatalf("beds's pending batches: %+v", b)
	}
	// A dry run answers without keeping anything.
	dry := propose(t, e, "compost", "garden", TopicOrganize{DryRun: true}, ExtensionWriter("curator"))
	if r := outcomeOf(t, dry, TopicOpMergeInto, 0); r.Outcome != TopicOpProposed || dry.Batch != "" {
		t.Errorf("a dry-run merge: %+v", dry)
	}
	// The same merge again waits already; a different pass is told the same.
	for _, w := range []string{ExtensionWriter("curator"), ExtensionWriter("other")} {
		r := outcomeOf(t, propose(t, e, "compost", "beds", TopicOrganize{}, w), TopicOpMergeInto, 0)
		if r.Reason != TopicOpNoChange || !strings.Contains(r.Detail, "already proposed") {
			t.Errorf("%s's repeated merge: %s %q %q", w, r.Outcome, r.Reason, r.Detail)
		}
	}
	// The user rejects it: the next pass is told, so it does not propose it again.
	if _, err := e.RejectTopicBatch("beds", res.Batch, organizeNow); err != nil {
		t.Fatal(err)
	}
	again := propose(t, e, "compost", "beds", TopicOrganize{}, ExtensionWriter("curator"))
	if r := outcomeOf(t, again, TopicOpMergeInto, 0); r.Reason != TopicOpRejected || again.Batch != "" {
		t.Errorf("a rejected merge proposed again: %s %q", r.Outcome, r.Reason)
	}
	// A merge that would pass 300 points is refused, with what to do instead.
	big := topicFile{Next: maxTopicPoints + 1}
	for i := 1; i <= maxTopicPoints-2; i++ {
		big.Points = append(big.Points, TopicPoint{ID: fmt.Sprintf("p%03d", i), Kind: "fact", Text: fmt.Sprintf("Point %d", i)})
	}
	putTopic(t, e, &Topic{Slug: "orchard", Name: "Orchard"}, big)
	r := outcomeOf(t, propose(t, e, "orchard", "beds", TopicOrganize{}, ExtensionWriter("curator")), TopicOpMergeInto, 0)
	if r.Reason != TopicOpTooManyPoints || !strings.Contains(r.Detail, "parent instead") {
		t.Errorf("a merge past 300 points: %s %q %q", r.Outcome, r.Reason, r.Detail)
	}
}

// A merge with confirmed facts on either side is still only proposed, flagged for the user, and the facts stay as they
// are; a merge into nothing, into itself, or with other edits, is refused; a stale fingerprint is stale.
func TestTopicOrganizeMergeFlagsAndRefusals(t *testing.T) {
	e := organizeFixture(t)
	if _, err := e.ApplyUser(KindTopic, "beds", UserUpdate{Update: Update{Pinned: strPtr("Two raised beds by the fence")}}); err != nil {
		t.Fatal(err)
	}
	res := propose(t, e, "compost", "Beds", TopicOrganize{Why: "perhaps the same"}, ExtensionWriter("curator")) // by name
	r := outcomeOf(t, res, TopicOpMergeInto, 0)
	if r.Outcome != TopicOpProposed || !strings.Contains(r.Detail, "confirmed facts") || !strings.Contains(r.Detail, "doubtful reason") {
		t.Fatalf("a merge into a topic with confirmed facts: %s %q", r.Outcome, r.Detail)
	}
	if tp, _ := e.Store.Topic("beds"); tp.Pinned != "Two raised beds by the fence" {
		t.Errorf("the confirmed facts changed: %q", tp.Pinned)
	}
	if r := outcomeOf(t, propose(t, e, "compost", "nowhere", TopicOrganize{}, ExtensionWriter("curator")), TopicOpMergeInto, 0); r.Reason != TopicOpMergeMissing {
		t.Errorf("a merge into nothing: %q", r.Reason)
	}
	if r := outcomeOf(t, propose(t, e, "compost", "compost", TopicOrganize{}, ExtensionWriter("curator")), TopicOpMergeInto, 0); r.Reason != TopicOpMergeSelf {
		t.Errorf("a merge into itself: %q", r.Reason)
	}
	if _, err := e.ProposeTopicMerge("compost", "garden", TopicOrganize{TopicEdits: TopicEdits{Parent: strPtr("")},
		ExpectedFingerprint: fingerprintNow(t, e, "compost")}, ExtensionWriter("curator"), organizeNow); err == nil {
		t.Error("a merge with other edits was taken")
	}
	if _, err := e.ProposeTopicMerge("compost", "garden", TopicOrganize{}, ExtensionWriter("curator"), organizeNow); err == nil {
		t.Error("a merge without expected_fingerprint was taken")
	}
	stale, err := e.ProposeTopicMerge("compost", "garden", TopicOrganize{ExpectedFingerprint: "not-it"}, ExtensionWriter("curator"), organizeNow)
	if err != nil || !stale.Stale || stale.Fingerprint != "" || stale.Ops[0].Reason != TopicOpStale {
		t.Errorf("a stale merge: %+v %v", stale, err)
	}
}

// The user's no outlives the batches (issue 6 of the review): however many batches come and go after it, the same
// merge is not proposed again; merge proposals take their writer's pending room; a proposal one side of which is
// removed turns stale.
func TestTopicOrganizeRejectedMergesAreRemembered(t *testing.T) {
	e := organizeFixture(t)
	m := propose(t, e, "compost", "garden", TopicOrganize{Why: "same"}, PipelineWriter)
	if _, err := e.RejectTopicBatch("compost", m.Batch, organizeNow); err != nil {
		t.Fatal(err)
	}
	// The rejected batch itself goes with time; the no stays.
	late := organizeNow.Add(organizeKeepFor + time.Hour)
	if _, err := e.OrganizeTopic("beds", TopicOrganize{TopicEdits: TopicEdits{FoldPath: []TopicFold{{Path: []string{"Watering"}}}},
		ExpectedFingerprint: fingerprintNow(t, e, "beds")}, PipelineWriter, false, late); err != nil {
		t.Fatal(err)
	}
	all, _ := e.AllTopicBatches()
	if slices.ContainsFunc(all, func(b TopicBatch) bool { return b.ID == m.Batch }) {
		t.Fatalf("the rejected batch is still kept past %v", organizeKeepFor)
	}
	if r := outcomeOf(t, propose(t, e, "compost", "garden", TopicOrganize{}, PipelineWriter), TopicOpMergeInto, 0); r.Reason != TopicOpRejected {
		t.Fatalf("a rejected merge after its batch went: %s %q", r.Outcome, r.Reason)
	}
	// Merge proposals count against their writer's pending room.
	for i := range maxPendingPerWriter {
		slug := fmt.Sprintf("bin-%02d", i)
		putTopic(t, e, &Topic{Slug: slug, Name: "Bin " + slug}, topicFile{})
		propose(t, e, slug, "beds", TopicOrganize{}, ExtensionWriter("curator"))
	}
	if _, err := e.ProposeTopicMerge("compost", "beds", TopicOrganize{ExpectedFingerprint: fingerprintNow(t, e, "compost")},
		ExtensionWriter("curator"), organizeNow); err == nil {
		t.Error("a merge proposal past the writer's pending room was kept")
	}
	// A proposal whose kept topic is removed turns stale.
	putTopic(t, e, &Topic{Slug: "heap", Name: "Heap"}, topicFile{Next: 2, Points: []TopicPoint{{ID: "p1", Kind: "fact", Text: "Turn it",
		Sources: []TopicSource{{Kind: KindChat, ID: "c-heap", Day: "2026-02-01"}}}}})
	p := propose(t, e, "compost", "heap", TopicOrganize{}, PipelineWriter)
	if _, err := e.forgetTopicSources([]string{"c-heap"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	all, _ = e.AllTopicBatches()
	if i := slices.IndexFunc(all, func(b TopicBatch) bool { return b.ID == p.Batch }); i < 0 || all[i].State != "stale" {
		t.Fatalf("a merge into a removed topic: %+v", all)
	}
}

// A merge proposal on a topic that waits for a stopped write to be settled is a conflict, as every call on it is.
func TestTopicOrganizeMergeWaitsForAStoppedWrite(t *testing.T) {
	e := organizeFixture(t)
	r := organize(t, e, "beds", TopicOrganize{TopicEdits: TopicEdits{FoldPath: []TopicFold{{Path: []string{"Watering"}}}}}, ExtensionWriter("curator"), true)
	e.Store.topicMu.Lock()
	l, _, err := e.Store.readOrganize()
	if err == nil {
		b := l.find(r.Batch)
		b.State, b.Inflight = kbwire.TopicBatchApplying, &organizeInflight{}
		err = e.Store.writeOrganize(l, organizeNow)
	}
	e.Store.topicMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.Store.path(KindTopic, "beds", topicPointsFile), []byte("{ trunc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ProposeTopicMerge("beds", "garden", TopicOrganize{ExpectedFingerprint: "any"}, ExtensionWriter("curator"), organizeNow); !errors.Is(err, ErrConflict) {
		t.Errorf("a merge of a topic that waits: %v", err)
	}
	if res := propose(t, e, "compost", "garden", TopicOrganize{DryRun: true}, ExtensionWriter("curator")); res.Ops[0].Outcome != TopicOpProposed {
		t.Errorf("a merge of another topic: %+v", res)
	}
}

func TestConfirmAndUndoMerge(t *testing.T) {
	e := organizeFixture(t)
	s := e.Store
	putTopic(t, e, &Topic{Slug: "pot", Name: "Pot", Parent: "beds"}, topicFile{})
	putTopic(t, e, &Topic{Slug: "compost", Name: "Compost"}, topicFile{Points: []TopicPoint{{ID: "p1", Text: "existing"}}})
	beds, _ := s.Topic("beds")
	beds.Aliases = []string{"Plots"}
	f := topicFileOf(t, e, "beds")
	f.Pending = []TopicPoint{{Text: "waiting"}}
	f.Points[0].Sources = []TopicSource{{Kind: KindChat, ID: "chat"}, {Kind: KindProject, ID: "project"}}
	putTopic(t, e, beds, f)
	for slug, fact := range map[string]string{"beds": "fact", "compost": "original"} {
		if _, err := e.ApplyUser(KindTopic, slug, UserUpdate{Pinned: &fact}); err != nil {
			t.Fatal(err)
		}
	}
	before := fingerprintNow(t, e, "beds")
	dst := fingerprintNow(t, e, "compost")
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	if _, ok := s.Topic("beds"); !ok {
		t.Fatal("applied before confirmation")
	}
	if r, err := e.ConfirmTopicBatch("beds", id, organizeNow); err != nil || r.Stale {
		t.Fatal(r, err)
	}
	d, _ := s.Topic("compost")
	c, _ := s.Topic("pot")
	_, exists := s.Topic("beds")
	if exists || d.Points != 7 || d.Waiting != 1 || len(d.Chats) != 1 || len(d.Projects) != 1 || d.Pinned != "original\nfact" || c.Parent != "compost" || !slices.Contains(d.Aliases, "Plots") || s.findTopic("Beds", s.Topics()) == nil || s.findTopic("Beds", s.Topics()).Slug != "compost" {
		t.Fatal(d, c)
	}
	if _, err := e.UndoTopicBatch("compost", id, PipelineWriter, organizeNow); err == nil {
		t.Fatal("pipeline undid user merge")
	}
	if _, err := e.UndoTopicBatch("compost", id, UserWriter, organizeNow.Add(organizeKeepFor)); err != nil {
		t.Fatal(err)
	}
	c, _ = s.Topic("pot")
	if c.Parent != "beds" || before != fingerprintNow(t, e, "beds") || dst != fingerprintNow(t, e, "compost") {
		t.Fatal("not restored")
	}
}
func TestChangedMergeTarget(t *testing.T) {
	e := organizeFixture(t)
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	putTopic(t, e, &Topic{Slug: "compost", Name: "Different"}, topicFile{})
	if r, err := e.ConfirmTopicBatch("beds", id, organizeNow); err != nil || !r.Stale {
		t.Fatal(r, err)
	}
}

func TestMergeReplayAndSelectiveUndo(t *testing.T) {
	e := organizeFixture(t)
	s := e.Store
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	src, err := s.transferImage("beds")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.ConfirmTopicBatch("beds", id, organizeNow); err != nil {
		t.Fatal(err)
	}
	l, err := e.readOrganizeLog()
	if err != nil {
		t.Fatal(err)
	}
	b := l.find(id)
	// Simulate stopping after writing the destination but before removing the source.
	b.State = kbwire.TopicBatchApplying
	b.Inflight = &organizeInflight{Resume: kbwire.TopicBatchPending}
	if err := s.writeOrganize(l, organizeNow); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(s.entityPath(KindTopic, "beds"), src.Meta); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(s.path(KindTopic, "beds", topicPointsFile), src.File); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ConfirmTopicBatch("compost", id, organizeNow); err != nil {
		t.Fatal(err)
	}
	d, _ := s.Topic("compost")
	f := topicFileOf(t, e, "compost")
	if d.Points != 6 {
		t.Fatal(d.Points)
	}
	f.Points[0].Text = "Changed"
	putTopic(t, e, d, f)
	r, err := e.UndoTopicBatch("compost", id, UserWriter, organizeNow)
	if err != nil || len(r.Ops) != 2 || r.Ops[0].Outcome != kbwire.TopicOpSkipped || len(s.TopicPoints("beds")) != 5 || s.TopicPoints("compost")[0].Text != "Changed" {
		t.Fatal(r, err)
	}
}

// A candidate or point arriving at the destination after a merge does not stop its undo: unchanged moved items go
// back to the recreated source, the new ones stay at the destination and are named.
func TestMergeUndoAfterNewItems(t *testing.T) {
	e := organizeFixture(t)
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	if _, err := e.ConfirmTopicBatch("beds", id, organizeNow); err != nil {
		t.Fatal(err)
	}
	d, _ := e.Store.Topic("compost")
	f := topicFileOf(t, e, "compost")
	f.Pending = append(f.Pending, TopicPoint{Text: "new candidate"})
	f.Points = append(f.Points, TopicPoint{ID: "p77", Kind: "fact", Text: "new point"})
	d.Points = len(f.Points)
	putTopic(t, e, d, f)
	r, err := e.UndoTopicBatch("compost", id, UserWriter, organizeNow)
	if err != nil || r.Ops[len(r.Ops)-1].Outcome != TopicOpUndone {
		t.Fatal(r, err)
	}
	_, back := e.Store.Topic("beds")
	if !back || len(e.Store.TopicPoints("beds")) != 6 {
		t.Fatal("source not restored", back)
	}
	dst := topicFileOf(t, e, "compost")
	if len(dst.Points) != 1 || dst.Points[0].ID != "p77" || len(dst.Pending) != 1 || dst.Pending[0].Text != "new candidate" {
		t.Fatal(dst)
	}
}

// A merge proposal waits while points arrive on either side: confirming moves the new points along. A changed parent
// or holder on either side, or a total past 300 points, turns it stale.
func TestConfirmMergeAfterNewPoints(t *testing.T) {
	e := organizeFixture(t)
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	for _, tc := range []struct{ slug, id string }{{"compost", "p90"}, {"beds", "p91"}} {
		tp, _ := e.Store.Topic(tc.slug)
		f := topicFileOf(t, e, tc.slug)
		f.Points = append(f.Points, TopicPoint{ID: tc.id, Kind: "fact", Text: "arrived while waiting"})
		tp.Points = len(f.Points)
		putTopic(t, e, tp, f)
	}
	r, err := e.ConfirmTopicBatch("beds", id, organizeNow)
	if err != nil || r.Stale {
		t.Fatal(r, err)
	}
	got := e.Store.TopicPoints("compost")
	if len(got) != 8 || e.Store.topicExists("beds") {
		t.Fatal(len(got), e.Store.topicExists("beds"))
	}
	// A parent change while waiting turns a proposal stale.
	id = propose(t, e, "garden", "compost", TopicOrganize{}, PipelineWriter).Batch
	if _, err := e.ApplyUser(KindTopic, "garden", UserUpdate{Parent: strPtr("compost")}); err != nil {
		t.Fatal(err)
	}
	if r, err := e.ConfirmTopicBatch("garden", id, organizeNow); err != nil || !r.Stale {
		t.Fatal(r, err)
	}
}

// Forgetting a chat or a project takes its words out of the merge journal too, and an undo afterwards does not bring
// them back.
func TestMergeJournalScrubbedOnForget(t *testing.T) {
	for _, kind := range []string{KindChat, KindProject} {
		e := organizeFixture(t)
		b, _ := e.Store.Topic("beds")
		f := topicFileOf(t, e, "beds")
		f.Points[0].Text = "SECRET-WORDS"
		f.Points[0].Sources = []TopicSource{{Kind: kind, ID: "source-x", Day: "2026-01-02"}}
		f.Pending = []TopicPoint{{Text: "SECRET-CANDIDATE", Sources: []TopicSource{{Kind: kind, ID: "source-x"}}}}
		putTopic(t, e, b, f)
		id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
		if _, err := e.ConfirmTopicBatch("beds", id, organizeNow); err != nil {
			t.Fatal(err)
		}
		chats, projects := []string{"source-x"}, []string(nil)
		if kind == KindProject {
			chats, projects = nil, []string{"source-x"}
		}
		if _, err := e.forgetTopicSources(chats, projects, func(string, []string) error { return nil }); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(e.Store.path(KindTopic, ".organize.json"))
		if strings.Contains(string(raw), "SECRET-") {
			t.Fatalf("%s: forgotten words left in journal", kind)
		}
		if _, err := e.UndoTopicBatch("compost", id, UserWriter, organizeNow); err != nil {
			t.Fatal(err)
		}
		for _, p := range e.Store.TopicPoints("beds") {
			if strings.Contains(p.Text, "SECRET-") {
				t.Fatal("undo brought forgotten words back")
			}
		}
	}
}

// A stopped merge whose destination was changed by the pipeline while it waited finishes without blocking either
// topic: what is missing is written, and the new content stays.
func TestMergeApplyingSurvivesTargetEdit(t *testing.T) {
	e := organizeFixture(t)
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	src, err := e.Store.transferImage("beds")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.ConfirmTopicBatch("beds", id, organizeNow); err != nil {
		t.Fatal(err)
	}
	// Simulate a stop: back to applying with the source still present and a new point added to the destination.
	l, err := e.readOrganizeLog()
	if err != nil {
		t.Fatal(err)
	}
	b := l.find(id)
	b.State, b.Inflight = kbwire.TopicBatchApplying, &organizeInflight{Resume: kbwire.TopicBatchPending}
	if err := e.Store.writeOrganize(l, organizeNow); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(e.Store.entityPath(KindTopic, "beds"), src.Meta); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(e.Store.path(KindTopic, "beds", topicPointsFile), src.File); err != nil {
		t.Fatal(err)
	}
	d, _ := e.Store.Topic("compost")
	f := topicFileOf(t, e, "compost")
	f.Points = append(f.Points, TopicPoint{ID: "p88", Kind: "fact", Text: "pipeline point"})
	d.Points = len(f.Points)
	putTopic(t, e, d, f)
	if _, err := e.ConfirmTopicBatch("compost", id, organizeNow); err != nil {
		t.Fatal(err)
	}
	if len(e.Store.TopicPoints("compost")) != 7 || e.Store.topicExists("beds") {
		t.Fatal(len(e.Store.TopicPoints("compost")), e.Store.topicExists("beds"))
	}
	// Neither topic waits any more: organizing works on both.
	if _, err := e.OrganizeTopic("compost", TopicOrganize{TopicEdits: TopicEdits{FoldPath: []TopicFold{{Path: []string{"Old"}}}},
		ExpectedFingerprint: fingerprintNow(t, e, "compost")}, PipelineWriter, false, organizeNow); err != nil && errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}

// When every moved point was changed since, an undo puts nothing back and leaves the batch applied so the user can
// try again later.
func TestMergeUndoNothingRestorableStaysApplied(t *testing.T) {
	e := organizeFixture(t)
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	if _, err := e.ConfirmTopicBatch("beds", id, organizeNow); err != nil {
		t.Fatal(err)
	}
	d, _ := e.Store.Topic("compost")
	f := topicFileOf(t, e, "compost")
	for i := range f.Points {
		f.Points[i].Text = "changed"
	}
	putTopic(t, e, d, f)
	r, err := e.UndoTopicBatch("compost", id, UserWriter, organizeNow)
	if err != nil {
		t.Fatal(err)
	}
	l, _ := e.readOrganizeLog()
	if l.find(id).State != kbwire.TopicBatchApplied {
		t.Fatalf("undo with nothing restorable changed state: %+v", r.Ops)
	}
	if _, err := e.UndoTopicBatch("compost", id, UserWriter, organizeNow); err != nil {
		t.Fatal(err)
	}
}

// stopAfter runs f and stops it, as a killed process would, right after topic slug was written: the change hook is
// called there.
func stopTransferAfter(t *testing.T, e *Engine, slug string, f func()) {
	t.Helper()
	e.Changed = func(c Change) {
		if c.Kind == KindTopic && c.ID == slug {
			panic("stopped")
		}
	}
	e.ObserveChanges()
	stopped := false
	func() {
		defer func() { stopped = recover() != nil }()
		f()
	}()
	e.Changed = func(Change) {}
	e.ObserveChanges()
	if !stopped {
		t.Fatal("control failed: it did not stop there")
	}
}

func topicPointCount(e *Engine, slugs ...string) int {
	n := 0
	for _, slug := range slugs {
		n += len(e.Store.TopicPoints(slug))
	}
	return n
}

// An undo of a merge stopped between its two writes leaves no point in neither topic: the recorded undo plan is
// settled by the next call on another topic, which writes the source first and takes the points out of the
// destination after.
func TestMergeUndoStoppedHalfway(t *testing.T) {
	e := organizeFixture(t)
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	if _, err := e.ConfirmTopicBatch("beds", id, organizeNow); err != nil {
		t.Fatal(err)
	}
	n0 := topicPointCount(e, "beds", "compost")
	stopTransferAfter(t, e, "compost", func() { e.UndoTopicBatch("compost", id, UserWriter, organizeNow) })
	organize(t, e, "garden", TopicOrganize{DryRun: true, TopicEdits: TopicEdits{Parent: strPtr("")}}, PipelineWriter, false)
	if n := topicPointCount(e, "beds", "compost"); n != n0 || len(e.Store.TopicPoints("beds")) != 6 {
		t.Fatalf("points after undo: %d (want %d)", n, n0)
	}
	l, _ := e.readOrganizeLog()
	if l.find(id).State != kbwire.TopicBatchUndone {
		t.Fatalf("state %s", l.find(id).State)
	}
}

// A merge stopped after writing the destination, then a moved point reworded before it is finished: finishing does
// not add the old text again. The reworded point keeps its id, kind, date and sources, which is what tells it from
// another point that took the id.
func TestStoppedMergeThenPointReworded(t *testing.T) {
	e := organizeFixture(t)
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	n0 := topicPointCount(e, "beds", "compost")
	stopTransferAfter(t, e, "compost", func() { e.ConfirmTopicBatch("beds", id, organizeNow) })
	d, _ := e.Store.Topic("compost")
	f := topicFileOf(t, e, "compost")
	f.Points[len(f.Points)-1].Text += " (confirmed again)"
	putTopic(t, e, d, f)
	if _, err := e.ConfirmTopicBatch("compost", id, organizeNow); err != nil {
		t.Fatal(err)
	}
	if n := topicPointCount(e, "beds", "compost"); n != n0 {
		t.Errorf("%d points became %d: the reworded point is there twice", n0, n)
	}
}

// An undo stopped halfway is settled by the next organizing call on another topic, not only by undoing again: the
// recorded undo plan is run first, the batch is undone and the content is back where it was.
func TestMergeUndoStoppedSettledByOtherCall(t *testing.T) {
	e := organizeFixture(t)
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	if _, err := e.ConfirmTopicBatch("beds", id, organizeNow); err != nil {
		t.Fatal(err)
	}
	n0 := topicPointCount(e, "beds", "compost")
	stopTransferAfter(t, e, "beds", func() { e.UndoTopicBatch("compost", id, UserWriter, organizeNow) })
	// Another topic's organizing call settles it.
	organize(t, e, "garden", TopicOrganize{DryRun: true, TopicEdits: TopicEdits{Parent: strPtr("")}}, PipelineWriter, false)
	l, _ := e.readOrganizeLog()
	if l.find(id).State != kbwire.TopicBatchUndone {
		t.Fatalf("state %s, want undone", l.find(id).State)
	}
	if n := topicPointCount(e, "beds", "compost"); len(e.Store.TopicPoints("beds")) != 6 || n != n0 {
		t.Fatalf("content not back: beds %d, total %d (want 6, %d)", len(e.Store.TopicPoints("beds")), n, n0)
	}
	if _, ok := e.Store.Topic("beds"); !ok {
		t.Fatal("the source topic is not back")
	}
}

// Forgetting a chat while an undo is stopped halfway takes its words out of the recorded undo plan too, and the
// plan then settles without bringing them back.
func TestMergeUndoPlanScrubbedOnForget(t *testing.T) {
	e := organizeFixture(t)
	b, _ := e.Store.Topic("beds")
	f := topicFileOf(t, e, "beds")
	f.Points[0].Text = "SECRET-WORDS"
	f.Points[0].Sources = []TopicSource{{Kind: KindChat, ID: "source-x", Day: "2026-01-02"}}
	putTopic(t, e, b, f)
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	if _, err := e.ConfirmTopicBatch("beds", id, organizeNow); err != nil {
		t.Fatal(err)
	}
	stopTransferAfter(t, e, "beds", func() { e.UndoTopicBatch("compost", id, UserWriter, organizeNow) })
	if _, err := e.forgetTopicSources([]string{"source-x"}, nil, func(string, []string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(e.Store.path(KindTopic, ".organize.json"))
	if strings.Contains(string(raw), "SECRET-") {
		t.Fatal("forgotten words left in the undo plan")
	}
	organize(t, e, "garden", TopicOrganize{DryRun: true, TopicEdits: TopicEdits{Parent: strPtr("")}}, PipelineWriter, false)
	for _, p := range e.Store.TopicPoints("beds") {
		if strings.Contains(p.Text, "SECRET-") {
			t.Fatal("settling the undo brought forgotten words back")
		}
	}
}

// The daily merge settles a stopped merge before it changes a topic: the source is gone, every point is there once,
// and the moved points take ids in order from the destination's Next (no wide reserved gap).
func TestDailyMergeSettlesStoppedMergeFirst(t *testing.T) {
	m := &scriptModel{replies: []string{`{"note":"","ops":[]}`}}
	e := organizeFixture(t)
	e.Model = m
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	stopTransferAfter(t, e, "compost", func() { e.ConfirmTopicBatch("beds", id, organizeNow) })
	// The daily merge runs on both topics while the merge is still applying.
	e.RefreshTopics(context.Background(), 10)
	l, _ := e.readOrganizeLog()
	if l.find(id).State != kbwire.TopicBatchApplied {
		t.Fatalf("state %s, want applied", l.find(id).State)
	}
	if _, ok := e.Store.Topic("beds"); ok {
		t.Fatal("the source is still there")
	}
	seen := map[string]bool{}
	for _, p := range e.Store.TopicPoints("compost") {
		if seen[p.ID] {
			t.Fatalf("point id %s twice", p.ID)
		}
		seen[p.ID] = true
		var n int
		if _, err := fmt.Sscanf(p.ID, "p%d", &n); err == nil && n > 100 {
			t.Fatalf("point id %s past the reserved gap", p.ID)
		}
	}
	if n := len(e.Store.TopicPoints("compost")); n != 6 {
		t.Fatalf("compost holds %d points, want 6", n)
	}
}

// A point that takes a moved id in the destination before the moved point is written is not mistaken for it: no
// moved point is there unchanged, so the destination was not written yet, and the moved point is added under a free
// id. Nothing is lost.
func TestStoppedMergeIdTakenByAnotherPoint(t *testing.T) {
	e := organizeFixture(t)
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	// The destination cannot be written while the user confirms: the merge stays applying, nothing written.
	dir := e.Store.path(KindTopic, "compost")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ConfirmTopicBatch("beds", id, organizeNow); err == nil {
		t.Fatal("control failed: the confirmation should have failed")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Another point took the moved point's id in the destination.
	d, _ := e.Store.Topic("compost")
	f := topicFileOf(t, e, "compost")
	f.Points = append(f.Points, TopicPoint{ID: "p1", Kind: "fact", Text: "another point took p1", When: "2026-02-09",
		Sources: []TopicSource{{Kind: KindChat, ID: "chat-other", Day: "2026-02-09"}}})
	f.Next = 2
	putTopic(t, e, d, f)
	organize(t, e, "garden", TopicOrganize{DryRun: true, TopicEdits: TopicEdits{Parent: strPtr("")}}, PipelineWriter, false)
	texts := map[string]bool{}
	for _, p := range e.Store.TopicPoints("compost") {
		texts[p.Text] = true
	}
	for _, want := range []string{"Raised beds drain well", "another point took p1"} {
		if !texts[want] {
			t.Errorf("missing %q after settling", want)
		}
	}
}

// dailyMergeModel answers the daily merge with no edits; during runs once inside the call.
type dailyMergeModel struct {
	during func()
	done   bool
}

func (m *dailyMergeModel) JSONMax(_ context.Context, _, _ string, _ int, out any) error {
	if !m.done {
		m.done = true
		if f := m.during; f != nil {
			f()
		}
	}
	return json.Unmarshal([]byte(`{"note":"","ops":[]}`), out)
}

// A daily merge waiting for the model when the user confirms a merge into its topic: the confirmation is stopped
// before writing the destination. When the model answers, the daily merge settles the stopped transfer first and
// does not write the topic this round, so no new point takes a moved id and the merged topic is not left behind.
func TestDailyMergeWaitingDoesNotWriteStoppedTransfer(t *testing.T) {
	e := organizeFixture(t)
	m := &dailyMergeModel{}
	e.Model = m
	d, _ := e.Store.Topic("compost")
	f := topicFileOf(t, e, "compost")
	f.Pending = []TopicPoint{{Kind: "fact", Text: "a new fact", When: "2026-02-01",
		Sources: []TopicSource{{Kind: KindChat, ID: "chat-1", Day: "2026-02-01"}}}}
	putTopic(t, e, d, f)
	id := propose(t, e, "beds", "compost", TopicOrganize{}, PipelineWriter).Batch
	dir := e.Store.path(KindTopic, "compost")
	m.during = func() {
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		if _, err := e.ConfirmTopicBatch("beds", id, organizeNow); err == nil {
			t.Fatal("control failed: the confirmation should have failed")
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	e.RefreshTopics(context.Background(), 10) // the merge answers: it settles first and does not write the topic
	if n := len(topicFileOf(t, e, "compost").Pending); n != 1 {
		t.Fatalf("the daily merge wrote the topic while a transfer was stopped: %d candidates left, want 1", n)
	}
	e.RefreshTopics(context.Background(), 10)
	l, _ := e.readOrganizeLog()
	if l.find(id).State != kbwire.TopicBatchApplied {
		t.Fatalf("state %s, want applied", l.find(id).State)
	}
	if _, ok := e.Store.Topic("beds"); ok {
		t.Fatal("the merged topic is still there")
	}
	if n := len(e.Store.TopicPoints("compost")); n != 6 {
		t.Fatalf("compost holds %d points, want the 6 moved", n)
	}
}
