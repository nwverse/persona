package kb

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestMoveAcross(t *testing.T) {
	e := organizeFixture(t)
	s := e.Store
	fp := func(id string) string { return fingerprintNow(t, e, id) }
	f := topicFileOf(t, e, "beds")
	f.Points[0].When = "2026-01-03"
	f.Points[0].Sources = []TopicSource{{Kind: KindChat, ID: "sample", Day: f.Points[0].When}}
	beds, _ := s.Topic("beds")
	putTopic(t, e, beds, f)
	putTopic(t, e, &Topic{Slug: "compost", Name: "Compost"}, topicFile{Points: []TopicPoint{{ID: "p1", Text: "existing"}}})
	before, target := fp("beds"), fp("compost")
	m := &kbwire.TopicMoveAcross{Target: "compost", ExpectedTargetFingerprint: target, IDs: []kbwire.TopicPointID{"p1"}, To: []string{"New"}}
	run := func(m *kbwire.TopicMoveAcross, dry, pending bool) TopicOrganizeResult {
		return organize(t, e, "beds", TopicOrganize{MoveAcross: m, DryRun: dry, Pending: pending}, PipelineWriter, false)
	}
	if r := run(m, true, false); r.Batch != "" || r.Ops[0].Outcome != TopicOpApplied || fp("beds") != before {
		t.Fatal(r)
	}
	r := run(m, false, true)
	if r.Batch == "" || r.Ops[0].Op != kbwire.TopicOpMoveAcross {
		t.Fatal(r)
	}
	if _, err := e.ConfirmTopicBatch("compost", r.Batch, organizeNow); err != nil {
		t.Fatal(err)
	}
	got := s.TopicPoints("compost")
	if len(got) != 2 || got[1].ID == "p1" || got[1].Text != f.Points[0].Text || got[1].When != "2026-01-03" || got[1].Sources[0].ID != "sample" || len(s.TopicPoints("beds")) != 5 {
		t.Fatal(got)
	}
	if _, err := e.UndoTopicBatch("beds", r.Batch, UserWriter, organizeNow); err != nil || fp("beds") != before || fp("compost") != target {
		t.Fatal(err)
	}
	r = run(m, false, false)
	got = s.TopicPoints("compost")
	if len(got) != 2 || len(s.TopicPoints("beds")) != 5 {
		t.Fatal(got)
	}
	if _, err := e.UndoTopicBatch("beds", r.Batch, UserWriter, organizeNow); err != nil || fp("beds") != before || fp("compost") != target {
		t.Fatal(err)
	}
	bad := *m
	bad.Target = "missing"
	if r := run(&bad, false, false); r.Ops[0].Reason != TopicOpMergeMissing {
		t.Fatal(r)
	}
	bad = *m
	bad.IDs = []kbwire.TopicPointID{"p1", "missing"}
	if r := run(&bad, false, false); r.Ops[0].Reason != kbwire.TopicOpPointNotFound {
		t.Fatal(r)
	}
	bad = *m
	bad.ExpectedTargetFingerprint = "old"
	if !run(&bad, false, false).Stale {
		t.Fatal("stale target")
	}
	id := run(m, false, true).Batch
	putTopic(t, e, &Topic{Slug: "compost", Name: "Full"}, topicFile{Points: make([]TopicPoint, maxTopicPoints)})
	if r, err := e.ConfirmTopicBatch("beds", id, organizeNow); err != nil || !r.Stale {
		t.Fatal(r, err)
	}
	l, _ := e.readOrganizeLog()
	if l.find(id).State != kbwire.TopicBatchStale {
		t.Fatal(l.find(id).State)
	}
	m.ExpectedTargetFingerprint = fp("compost")
	if r := run(m, false, false); r.Ops[0].Reason != TopicOpTooManyPoints || fp("beds") != before {
		t.Fatal(r)
	}
}

// New points or candidates arriving in either topic do not stop a pending move's confirmation, and a candidate added
// to the destination afterwards does not stop its undo; the moved point comes back and the new candidate stays.
func TestMoveAcrossWaitsForArrivals(t *testing.T) {
	e := organizeFixture(t)
	fp := func(id string) string { return fingerprintNow(t, e, id) }
	m := &kbwire.TopicMoveAcross{Target: "compost", ExpectedTargetFingerprint: fp("compost"), IDs: []kbwire.TopicPointID{"p1"}}
	r := organize(t, e, "beds", TopicOrganize{MoveAcross: m, Pending: true}, PipelineWriter, false)
	for _, slug := range []string{"beds", "compost"} {
		tp, _ := e.Store.Topic(slug)
		f := topicFileOf(t, e, slug)
		f.Points = append(f.Points, TopicPoint{ID: "p90", Kind: "fact", Text: "later point"})
		f.Pending = append(f.Pending, TopicPoint{Text: "later candidate"})
		tp.Points = len(f.Points)
		putTopic(t, e, tp, f)
	}
	if c, err := e.ConfirmTopicBatch("compost", r.Batch, organizeNow); err != nil || c.Stale {
		t.Fatal(c, err)
	}
	d, _ := e.Store.Topic("compost")
	f := topicFileOf(t, e, "compost")
	f.Pending = append(f.Pending, TopicPoint{Text: "another candidate"})
	d.Points = len(f.Points)
	putTopic(t, e, d, f)
	u, err := e.UndoTopicBatch("beds", r.Batch, UserWriter, organizeNow)
	if err != nil || u.Ops[len(u.Ops)-1].Outcome != TopicOpUndone {
		t.Fatal(u, err)
	}
	back := topicFileOf(t, e, "beds")
	if len(back.Points) != 7 || back.Points[0].ID != "p1" {
		t.Fatal(back.Points)
	}
	dst := topicFileOf(t, e, "compost")
	if len(dst.Points) != 1 || dst.Points[0].ID != "p90" {
		t.Fatal(dst.Points)
	}
}

// An older server decoding kb.update with move_across refuses the call rather than reading it as a same-topic move:
// the decoder rejects fields it does not know. A pending move shows its target as a move_across edit, never as
// move_points, so an older server confirming it applies no path move.
func TestMoveAcrossUnknownToOlderServer(t *testing.T) {
	raw, err := json.Marshal(TopicOrganize{MoveAcross: &kbwire.TopicMoveAcross{Target: "compost", ExpectedTargetFingerprint: "x", IDs: []kbwire.TopicPointID{"p1"}},
		ExpectedFingerprint: "y"})
	if err != nil {
		t.Fatal(err)
	}
	type legacy struct {
		ExpectedFingerprint string `json:"expected_fingerprint,omitempty"`
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	var out legacy
	if err := d.Decode(&out); err == nil {
		t.Fatal("an older server accepted move_across")
	}
	e := organizeFixture(t)
	organize(t, e, "beds", TopicOrganize{Pending: true, MoveAcross: &kbwire.TopicMoveAcross{Target: "compost",
		ExpectedTargetFingerprint: fingerprintNow(t, e, "compost"), IDs: []kbwire.TopicPointID{"p1"}}}, PipelineWriter, false)
	all, _ := e.AllTopicBatches()
	bs, _ := json.Marshal(all)
	if !strings.Contains(string(bs), `"move_across"`) || strings.Contains(string(bs), `"move_points"`) {
		t.Fatalf("pending move as stored: %s", bs)
	}
	var leg struct {
		Edits []struct {
			Topic string          `json:"topic"`
			Move  []TopicMove     `json:"move_points"`
			Extra json.RawMessage `json:"move_across"`
		} `json:"edits"`
	}
	_ = json.Unmarshal(bs[1:len(bs)-1], &leg)
	for _, ed := range leg.Edits {
		if len(ed.Move) > 0 || len(ed.Extra) == 0 {
			t.Fatalf("an older server would see a path move here: %s", bs)
		}
	}
}

// Forgetting a chat takes its words out of a move's journal and the undo does not bring them back.
func TestMoveAcrossJournalScrubbedOnForget(t *testing.T) {
	e := organizeFixture(t)
	b, _ := e.Store.Topic("beds")
	f := topicFileOf(t, e, "beds")
	f.Points[0].Text = "SECRET-WORDS"
	f.Points[0].Sources = []TopicSource{{Kind: KindChat, ID: "chat-x", Day: "2026-01-02"}}
	putTopic(t, e, b, f)
	id := organize(t, e, "beds", TopicOrganize{MoveAcross: &kbwire.TopicMoveAcross{Target: "compost", ExpectedTargetFingerprint: fingerprintNow(t, e, "compost"),
		IDs: []kbwire.TopicPointID{"p1"}}}, PipelineWriter, false).Batch
	if _, err := e.forgetTopicSources([]string{"chat-x"}, nil, func(string, []string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(e.Store.organizePath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SECRET-WORDS") {
		t.Fatal("forgotten words left in journal")
	}
	if _, err := e.UndoTopicBatch("beds", id, UserWriter, organizeNow); err != nil {
		t.Fatal(err)
	}
	for _, p := range e.Store.TopicPoints("beds") {
		if strings.Contains(p.Text, "SECRET-WORDS") {
			t.Fatal("undo brought forgotten words back")
		}
	}
}

// A dry run with pending writes nothing, and a pending move's confirmation answers a real source fingerprint and
// names its own edit kind; confirming again answers the same kind.
func TestMoveAcrossDryRunAndAnswer(t *testing.T) {
	e := organizeFixture(t)
	batches := func() int { all, _ := e.AllTopicBatches(); return len(all) }
	m := &kbwire.TopicMoveAcross{Target: "compost", ExpectedTargetFingerprint: fingerprintNow(t, e, "compost"), IDs: []kbwire.TopicPointID{"p1"}}
	r := organize(t, e, "beds", TopicOrganize{DryRun: true, Pending: true, MoveAcross: m}, PipelineWriter, false)
	if batches() != 0 || r.Batch != "" || r.Ops[0].Outcome != TopicOpApplied {
		t.Fatalf("dry run with pending: %+v batches %d", r.Ops, batches())
	}
	r = organize(t, e, "beds", TopicOrganize{Pending: true, MoveAcross: m}, PipelineWriter, false)
	all, _ := e.AllTopicBatches()
	if len(all) != 1 || all[0].Edits[0].MoveAcross == nil || all[0].Edits[0].MoveAcross.Target != "compost" || len(all[0].Edits[0].MovePoints) != 0 {
		t.Fatalf("pending move: %+v", all)
	}
	c, err := e.ConfirmTopicBatch("compost", r.Batch, organizeNow)
	if err != nil || c.Stale {
		t.Fatal(c, err)
	}
	if c.Fingerprint == "" || c.Fingerprint != fingerprintNow(t, e, "beds") {
		t.Fatalf("confirm fingerprint %q, want the source's", c.Fingerprint)
	}
	if len(c.Ops) != 1 || c.Ops[0].Op != kbwire.TopicOpMoveAcross || c.Ops[0].Outcome != TopicOpApplied {
		t.Fatalf("confirm ops: %+v", c.Ops)
	}
	again, err := e.ConfirmTopicBatch("compost", r.Batch, organizeNow)
	if err != nil || len(again.Ops) != 1 || again.Ops[0].Op != kbwire.TopicOpMoveAcross || again.Ops[0].Detail != "confirmed already" {
		t.Fatalf("confirm again: %+v %v", again.Ops, err)
	}
}

// A move undo whose source cannot be read fails before any write: the point stays in the destination, and a later
// undo returns it to the source.
func TestMoveAcrossUndoSourceUnreadable(t *testing.T) {
	e := organizeFixture(t)
	r := organize(t, e, "beds", TopicOrganize{MoveAcross: &kbwire.TopicMoveAcross{Target: "compost",
		ExpectedTargetFingerprint: fingerprintNow(t, e, "compost"), IDs: []kbwire.TopicPointID{"p1"}}}, PipelineWriter, false)
	path := e.Store.path(KindTopic, "beds", topicPointsFile)
	good, _ := os.ReadFile(path)
	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.UndoTopicBatch("beds", r.Batch, UserWriter, organizeNow); err == nil {
		t.Fatal("undo with unreadable source should fail")
	}
	if n := len(e.Store.TopicPoints("compost")); n != 1 {
		t.Fatalf("a failed undo took the point out of the destination: %d left", n)
	}
	if err := os.WriteFile(path, good, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.UndoTopicBatch("beds", r.Batch, UserWriter, organizeNow); err != nil {
		t.Fatal(err)
	}
	if len(e.Store.TopicPoints("beds")) != 6 || len(e.Store.TopicPoints("compost")) != 0 {
		t.Fatalf("after undo: beds %d, compost %d", len(e.Store.TopicPoints("beds")), len(e.Store.TopicPoints("compost")))
	}
}

// Undoing a cross-topic move twice answers "undone already" under its own operation kind, whether the first undo
// finished or was stopped halfway and this call settled it.
func TestMoveAcrossUndoAgain(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		name := map[bool]string{false: "after a finished undo", true: "after a stopped undo"}[stopped]
		t.Run(name, func(t *testing.T) {
			e := organizeFixture(t)
			r, err := e.OrganizeTopic("beds", TopicOrganize{ExpectedFingerprint: fingerprintNow(t, e, "beds"), MoveAcross: &kbwire.TopicMoveAcross{
				Target: "compost", ExpectedTargetFingerprint: fingerprintNow(t, e, "compost"), IDs: []TopicPointID{"p2", "p5"}, To: []string{"New"}}}, PipelineWriter, false, organizeNow)
			if err != nil || r.Batch == "" {
				t.Fatal("setting up: ", r, err)
			}
			if stopped {
				dir := e.Store.path(KindTopic, "compost")
				if err := os.Chmod(dir, 0o500); err != nil {
					t.Fatal(err)
				}
				if _, err := e.UndoTopicBatch("beds", r.Batch, UserWriter, organizeNow); err == nil {
					t.Fatal("control failed: the undo should have failed")
				}
				if err := os.Chmod(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if _, err := e.UndoTopicBatch("beds", r.Batch, UserWriter, organizeNow); err != nil {
				t.Fatal(err)
			}
			res, err := e.UndoTopicBatch("beds", r.Batch, UserWriter, organizeNow)
			if err != nil {
				t.Fatalf("undoing again: %v", err)
			}
			if len(res.Ops) != 1 || res.Ops[0].Outcome != kbwire.TopicOpUndone || res.Ops[0].Op != kbwire.TopicOpMoveAcross {
				t.Fatalf("undoing again answers %+v, want one undone move_across", res.Ops)
			}
		})
	}
}
