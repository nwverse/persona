package knowledge

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestOwnerAnswerProjection(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	var got []kbwire.RetainMaterial
	p := sharedSummaryWriter{&retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error { got = append(got, m); return nil }}}
	c.BindExtensions(p)
	ctx := t.Context()
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	if _, err := e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Log: "Start"}}); err != nil {
		t.Fatal(err)
	}
	task := db.TodoRow{ID: "todo_farm", Title: "Water the orchard", Project: "orchard", CreatedAt: at, UpdatedAt: at}
	if err := store.CreateTodo(ctx, task); err != nil {
		t.Fatal(err)
	}
	review := func(id, choice string, when time.Time) {
		t.Helper()
		key := "todo:decision@" + when.Format(time.RFC3339Nano)
		ok, err := store.InsertTodoDecision(ctx, db.TodoDecisionRow{ID: id, TodoID: task.ID, Source: db.DecisionCard, SourceMessage: key, AskID: key, Question: "Which pump?", Choice: choice, CreatedAt: when})
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	review("history", "Old", at.Add(-time.Second))
	review("first", "Blue", at)
	ix := proto.Interaction{ID: "ask", Kind: proto.IxQuestion, ToolName: "ask_user", CreatedAt: at, Questions: []proto.Question{{Question: "When to water?"}}}
	if err := store.InsertResolvedInteraction(db.WithEndedBy(ctx, db.EndedByDevice), ix, &proto.Resolution{Answers: map[string]string{"When to water?": "Noon"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordInteractionAnswerer(ctx, ix.ID, &at, db.CardAnswerer{Owner: true, Kind: db.AnsweredOnDevice}); err != nil {
		t.Fatal(err)
	}
	run := func(start time.Time) {
		t.Helper()
		if err := syncCardAnswers(ctx, store, e, start); err != nil {
			t.Fatal(err)
		}
		if _, err := consumeRetainTest(t, c, e, store, p.consumer, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	run(at)
	// Lose the final checkpoint after both events reached the writer.
	// A fresh process must repair the checkpoint without new receipts.
	var cp cardCheckpoint
	if ok, err := store.Setting(ctx, cardCheckpointKey, &cp); err != nil || !ok || len(cp.Published) != 1 {
		t.Fatal(ok, err, cp)
	}
	clear(cp.Published)
	if err := store.PutSetting(ctx, cardCheckpointKey, cp); err != nil {
		t.Fatal(err)
	}
	reopened, err := kb.NewStoreWithEvents(e.Store.Dir, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	e = &kb.Engine{Store: reopened}
	run(time.Now())
	sourceEventHead(t, e, 2)
	if len(got) != 2 || !got[0].SharedWithWorkers || got[0].Project != "orchard" || got[1].Project != "" || got[1].SharedWithWorkers || !strings.Contains(got[1].Content, "Noon") {
		t.Fatalf("material: %+v", got)
	}
	for _, want := range []string{"User decision", at.Format(time.RFC3339Nano), task.ID, task.Title, "Which pump?", "Blue", "never standing permission"} {
		if !strings.Contains(got[0].Content, want) {
			t.Fatalf("missing %s in %s", want, got[0].Content)
		}
	}
	review("second", "Green", at.Add(time.Second))
	run(time.Now())
	mem, _ := e.ProjectMemoryForDispatch("orchard", 0, 10, 0)
	if len(mem.Decisions) != 1 || mem.Decisions[0].Decision != "Green" || mem.Decisions[0].SupersedesID == "" || mem.Decisions[0].Origin != kb.OriginHuman {
		t.Fatalf("current: %+v", mem)
	}
	if _, ok := e.Store.ProjectFactCheck("orchard")("Blue"); ok {
		t.Fatal("obsolete answer recalled")
	}
	if _, _, err := e.RetireProjectMemoryDetailed("orchard", mem.Decisions[0].ID, "withdrawn", kb.ProjectMemoryOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	run(time.Now())
	if _, ok := e.Store.ProjectFactCheck("orchard")("Green"); ok {
		t.Fatal("withdrawal undone by replay")
	}
	if _, status, err := e.Store.ReadSummaryRef(got[0].Ref); err != nil || status == kbwire.SourceAvailable {
		t.Fatal(status, err)
	}
	if err := e.Store.RefreshPrivateAnswers(nil); err != nil {
		t.Fatal(err)
	}
	if _, status, err := e.Store.ReadSummaryRef(got[1].Ref); err != nil || status == kbwire.SourceAvailable {
		t.Fatal(status, err)
	}
}

func TestOwnerAnswerSafety(t *testing.T) {
	at := time.Now()
	for _, bad := range []string{"agent", "default", "expired", "withdrawn", "scoped", "secret", "password", "otp", "credential", "late", "cancel", "missing-task", "sibling"} {
		ix := proto.Interaction{ID: "question", Kind: proto.IxQuestion, ToolName: "ask_user", CreatedAt: at, Questions: []proto.Question{{Question: "Pick one"}}}
		r := proto.Resolution{Answers: map[string]string{"Pick one": "Green"}}
		rec := db.InteractionRecord{Status: "resolved", Resolution: &r, ResolvedAt: &at, AnsweredVia: &db.CardAnswerer{Owner: true}}
		switch bad {
		case "agent":
			r.AnsweredBy = proto.AnsweredByAssistant
		case "default":
			r.AnsweredBy = proto.AnsweredByDefault
		case "expired", "withdrawn":
			rec.Status = bad
		case "scoped":
			rec.AnsweredVia.Owner = false
		case "secret":
			ix.Secret = true
		case "password":
			ix.Questions[0].Header = "Password"
		case "otp":
			ix.Questions[0].Body = "Enter OTP"
		case "credential":
			r.Answers["Pick one"] = "Bearer secret"
		case "late":
			r.Late = true
		case "cancel":
			r.Cancel = true
		case "missing-task":
			ix.TodoID = "gone"
		case "sibling":
			ix.Questions = append(ix.Questions, proto.Question{Question: "验证码"}) // i18n-ignore: credential safety fixture
		}
		rec.Interaction = ix
		s := cardSnapshot{projects: map[string]string{}}
		s.add(db.TodoRow{}, db.TodoDecisionRow{}, rec, nil)
		if len(s.rows) != 0 {
			t.Errorf("%s escaped", bad)
		}
	}
}

func TestOwnerAnswerJournalRetry(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	offline := errors.New("writer offline")
	var got []string
	p := &retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		got = append(got, m.Content)
		return offline
	}}
	c.BindExtensions(p)
	for _, slug := range []string{"garden", "sensitive", "local"} {
		var cats []string
		if slug == "sensitive" {
			cats = []string{"health"}
		}
		if _, err := e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Log: "Start"}, SensitiveCategories: cats, LocalOnly: slug == "local"}); err != nil {
			t.Fatal(err)
		}
		r := kb.ProjectMemoryRecord{ID: "choice", TodoID: "todo_tree", Type: kb.ProjectMemoryDecision, Question: "Tree?", Decision: "Pear", Origin: kb.OriginHuman, Verification: kb.ProjectMemoryAccepted, RecordedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		for range 2 {
			if err := e.PublishCardDecision(slug, r); err != nil {
				t.Fatal(err)
			}
		}
	}
	sourceEventHead(t, e, 1)
	now := time.Now()
	if _, err := consumeRetainTest(t, c, e, store, p.consumer, now); err == nil {
		t.Fatal("expected retry")
	}
	offline = nil
	if _, err := consumeRetainTest(t, c, e, store, p.consumer, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != got[1] {
		t.Fatal(got)
	}
}
