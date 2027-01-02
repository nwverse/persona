package sessionreview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// fakeHost is the component's Host in its tests: the platform's fake, whether the assistant has a store accessor at
// all, and the cards the card queue lists. The rest answers as an assistant with nothing to say would.
type fakeHost struct {
	*platformtest.FakeBase
	noStore    bool
	convSource modelhttp.Source
	sessions   map[[2]string]proto.Session
	onCall     func(ctx context.Context, machine, method string, params any) (any, error)
	pending    map[string]proto.Interaction
}

var _ Host = (*fakeHost)(nil)

func newFake(t *testing.T) (*Component, *fakeHost) {
	h := &fakeHost{
		FakeBase: platformtest.NewBase(t),
		sessions: map[[2]string]proto.Session{},
		pending:  map[string]proto.Interaction{},
	}
	return New(h), h
}

func (h *fakeHost) Store() platform.Store {
	if h.noStore {
		return nil
	}
	return h.FakeBase.Store()
}

func (h *fakeHost) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	if s, ok := h.sessions[[2]string{machine, id}]; ok {
		return s, true
	}
	return h.FakeBase.Session(ctx, machine, id)
}

func (h *fakeHost) AwaitListed(context.Context, string) error { return nil }
func (h *fakeHost) ConversationModelSource(context.Context, string, string) modelhttp.Source {
	return h.convSource
}
func (h *fakeHost) Call(ctx context.Context, machine, method string, params, out any) error {
	if h.onCall != nil {
		res, err := h.onCall(ctx, machine, method, params)
		if err != nil {
			return err
		}
		if out != nil && res != nil {
			raw, _ := json.Marshal(res)
			_ = json.Unmarshal(raw, out)
		}
		return nil
	}
	return h.FakeBase.Call(ctx, machine, method, params, out)
}
func (h *fakeHost) FleetMachine(id string) (string, bool)            { return id, true }
func (h *fakeHost) HasPendingSessionInteraction(string, string) bool { return false }

func (h *fakeHost) PendingIx(id string) (proto.Interaction, bool) {
	ix, ok := h.pending[id]
	return ix, ok
}

func (h *fakeHost) ResolveAnswer(context.Context, string, proto.Resolution, *assistantwire.HandoffApprover) error {
	return nil
}

func (h *fakeHost) StartResolved(context.Context, assistantwire.ResolvedLaunchWire, map[string]any, string,
	string) (proto.Session, error) {
	return proto.Session{}, errors.New("no reviewer starts here")
}

// stored is the book as the store keeps it now.
func stored(t *testing.T, h *fakeHost) sessionReviewDocument {
	t.Helper()
	raw, ok := h.MemStore().Raw(sessionReviewSetting)
	if !ok {
		t.Fatal("the book was never written")
	}
	var doc sessionReviewDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// seed writes doc as the book's setting, as another manager would.
func seed(t *testing.T, h *fakeHost, doc sessionReviewDocument) {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	h.MemStore().SetRaw(sessionReviewSetting, raw)
}

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package").
func TestNewTakesNoService(t *testing.T) {
	c, _ := newFake(t)
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	reviews, err := c.Records(t.Context())
	if err != nil || len(reviews) != 0 {
		t.Fatalf("a new book = %v, %v; want empty", reviews, err)
	}
}

// Without a store accessor the book is unavailable, both to read and to write, rather than empty.
func TestTheBookNeedsAStore(t *testing.T) {
	c, h := newFake(t)
	h.noStore = true
	if _, err := c.Records(t.Context()); !errors.Is(err, ErrStore) {
		t.Fatalf("Records without a store = %v; want ErrStore", err)
	}
	if err := c.AddForTest(t.Context(), Review{ID: "review_a", State: Running}); !errors.Is(err, ErrStore) {
		t.Fatalf("a write without a store = %v; want ErrStore", err)
	}
}

// A failed read is never taken for an empty book: the next write fails too and the stored reviews survive.
func TestAFailedReadErasesNothing(t *testing.T) {
	c, h := newFake(t)
	seed(t, h, sessionReviewDocument{Revision: 3, Reviews: []Review{{ID: "review_kept", State: Pending}}})
	readFailed := errors.New("the database is away")
	h.MemStore().FailSettings(readFailed)
	if _, err := c.Records(t.Context()); !errors.Is(err, readFailed) {
		t.Fatalf("Records while reads fail = %v; want the read's error", err)
	}
	if err := c.AddForTest(t.Context(), Review{ID: "review_new", State: Running}); !errors.Is(err, readFailed) {
		t.Fatalf("a write while reads fail = %v; want the read's error", err)
	}
	h.MemStore().FailSettings(nil)
	reviews, err := c.Records(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(reviews) != 1 || reviews[0].ID != "review_kept" {
		t.Fatalf("the book after reads came back = %+v; want only review_kept", reviews)
	}
}

// A write that lost to another manager's fails with ErrBookConflict and leaves the store as the other wrote it; the book
// reads it again, so the next write builds on it.
func TestALostWriteConflictsAndReloads(t *testing.T) {
	c, h := newFake(t)
	ctx := t.Context()
	if err := c.AddForTest(ctx, Review{ID: "review_a", State: Running}); err != nil {
		t.Fatal(err)
	}
	if doc := stored(t, h); doc.Revision != 1 {
		t.Fatalf("revision after the first write = %d; want 1", doc.Revision)
	}
	seed(t, h, sessionReviewDocument{Revision: 5, Reviews: []Review{{ID: "review_theirs", State: Pending}}})

	if err := c.AddForTest(ctx, Review{ID: "review_b", State: Running}); !errors.Is(err, ErrBookConflict) {
		t.Fatalf("a write over another manager's = %v; want ErrBookConflict", err)
	}
	if doc := stored(t, h); doc.Revision != 5 || len(doc.Reviews) != 1 || doc.Reviews[0].ID != "review_theirs" {
		t.Fatalf("the store after the lost write = %+v; want the other manager's book", doc)
	}
	if err := c.AddForTest(ctx, Review{ID: "review_b", State: Running}); err != nil {
		t.Fatalf("the write after reloading = %v", err)
	}
	doc := stored(t, h)
	if doc.Revision != 6 || len(doc.Reviews) != 2 || doc.Reviews[0].ID != "review_theirs" || doc.Reviews[1].ID != "review_b" {
		t.Fatalf("the store after the retry = %+v; want review_theirs then review_b at revision 6", doc)
	}
}

// Once the book holds more than twice its bound, a write keeps only the newest finished reviews, and every running or
// pending one however old, in the order they were written.
func TestTrimmingKeepsLiveReviews(t *testing.T) {
	c, h := newFake(t)
	doc := sessionReviewDocument{Revision: 1, Reviews: []Review{
		{ID: "review_old_running", State: Running},
		{ID: "review_old_pending", State: Pending},
	}}
	for i := range sessionReviewKeepDone * 2 {
		doc.Reviews = append(doc.Reviews, Review{ID: fmt.Sprintf("review_done_%03d", i), State: sessionReviewSent})
	}
	seed(t, h, doc)
	if err := c.AddForTest(t.Context(), Review{ID: "review_new_running", State: Running}); err != nil {
		t.Fatal(err)
	}
	var want []string
	want = append(want, "review_old_running", "review_old_pending")
	for i := sessionReviewKeepDone; i < sessionReviewKeepDone*2; i++ {
		want = append(want, fmt.Sprintf("review_done_%03d", i))
	}
	want = append(want, "review_new_running")
	var got []string
	for _, e := range stored(t, h).Reviews {
		got = append(got, e.ID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the trimmed book = %v; want %v", got, want)
	}
}

// A card may be a review's when the card queue lists it under the review's tool, or, when the queue does not know it,
// when its id has the reviews' prefix.
func TestPossible(t *testing.T) {
	c, h := newFake(t)
	h.pending["review_listed"] = proto.Interaction{ID: "review_listed", ToolName: Tool}
	h.pending["review_other_tool"] = proto.Interaction{ID: "review_other_tool", ToolName: "ask_user"}
	for id, want := range map[string]bool{
		"review_listed":     true,
		"review_other_tool": false,
		"review_unlisted":   true,
		"ix_unlisted":       false,
	} {
		if got := c.Possible(id); got != want {
			t.Errorf("Possible(%q) = %v; want %v", id, got, want)
		}
	}
}

// An answer to a review the book does not have is gone, final for the hub; one it has comes with the review's card.
func TestForAnswer(t *testing.T) {
	c, _ := newFake(t)
	ctx := t.Context()
	_, _, err := c.ForAnswer(ctx, "review_missing")
	var rerr *rpc.Error
	if !errors.As(err, &rerr) || rerr.Code != assistantwire.CodeGone {
		t.Fatalf("ForAnswer of a missing review = %v; want a gone error", err)
	}
	ended := time.Now()
	e := Review{ID: "review_here", MachineID: "m1", SessionID: "s1", State: Pending, Findings: "one finding",
		StartedAt: ended.Add(-time.Minute), EndedAt: &ended}
	if err := c.AddForTest(ctx, e); err != nil {
		t.Fatal(err)
	}
	got, ix, err := c.ForAnswer(ctx, e.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != e.ID || string(ix.ID) != e.ID || ix.ToolName != Tool {
		t.Fatalf("ForAnswer = %+v, card %s %s; want review_here and its card", got, ix.ID, ix.ToolName)
	}
}

// A turn end that holds a run keeps a second one off it until it lets go.
func TestTakeHoldsARunForOneTurnEnd(t *testing.T) {
	c, _ := newFake(t)
	b := &c.sessionReviews
	if !b.take("review_a") {
		t.Fatal("the first turn end could not take the run")
	}
	if b.take("review_a") {
		t.Fatal("a second turn end took a run already held")
	}
	if c.TakingCountForTest() != 1 {
		t.Fatalf("runs held = %d; want 1", c.TakingCountForTest())
	}
	b.release("review_a")
	if !b.take("review_a") {
		t.Fatal("the run could not be taken again after it was let go")
	}
}

func TestResumeDeliveryPassesConversationModelSource(t *testing.T) {
	c, h := newFake(t)
	h.convSource = modelhttp.Source{Role: "task_agent", Todo: "todo_review_9", Session: "s1"}
	ctx := t.Context()
	ended := time.Now()
	e := Review{
		ID: "review_resume_src", MachineID: "m1", SessionID: "s1", State: Pending,
		AnswerMode: sessionReviewAnswerResume, Findings: "fix defect",
		StartedAt: ended.Add(-time.Minute), EndedAt: &ended,
	}
	if err := c.AddForTest(ctx, e); err != nil {
		t.Fatal(err)
	}
	var calls []string
	var startBody json.RawMessage
	h.onCall = func(_ context.Context, _ string, method string, params any) (any, error) {
		calls = append(calls, method)
		if method == assistantwire.DeviceSessionStart {
			raw, _ := json.Marshal(params)
			startBody = raw
		}
		return map[string]any{}, nil
	}
	if err := c.deliverSessionReview(ctx, &e); err != nil {
		t.Fatalf("deliverSessionReview: %v", err)
	}
	if !slices.Equal(calls, []string{assistantwire.DeviceSessionStart, assistantwire.DeviceSessionSendOnce}) {
		t.Fatalf("calls = %v, want [session.start session.send_once]", calls)
	}
	var got struct {
		ResumeSessionID string           `json:"resume_session_id"`
		ModelSource     modelhttp.Source `json:"model_source"`
	}
	if err := json.Unmarshal(startBody, &got); err != nil {
		t.Fatalf("unmarshal session.start params: %v", err)
	}
	if got.ResumeSessionID != "s1" || got.ModelSource != h.convSource {
		t.Fatalf("resume start params = %+v, want resume=s1 source=%+v", got, h.convSource)
	}
}

func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()

	t.Run("omitted and nil-returning collaborators reject start and state without panicking", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			opt  Option
		}{
			{name: "no options"},
			{
				name: "nil getters",
				opt:  WithCollaborators(nil, nil, nil, nil, nil),
			},
			{
				name: "nil-returning getters",
				opt: WithCollaborators(
					func() *models.Component { return nil },
					func() *codereview.Coordinator { return nil },
					func() codereview.RunnerHost { return nil },
					nil,
					nil,
				),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := &fakeHost{
					FakeBase: platformtest.NewBase(t),
					sessions: map[[2]string]proto.Session{
						{"m1", "s1"}: {SessionID: "s1", MachineID: "m1", Cwd: "/repo", Status: proto.StatusIdle},
					},
					pending: map[string]proto.Interaction{},
				}
				c := New(h, tc.opt)

				startReq := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/s1/review", nil)
				startReq.SetPathValue("mid", "m1")
				startReq.SetPathValue("sid", "s1")
				startW := httptest.NewRecorder()
				c.startSessionReview(startW, startReq)
				if startW.Code != http.StatusServiceUnavailable {
					t.Fatalf("startSessionReview status = %d (%s); want 503", startW.Code, startW.Body.String())
				}
				if reviews, err := c.Records(ctx); err != nil || len(reviews) != 0 {
					t.Fatalf("failed start wrote reviews = %+v, err = %v; want empty book", reviews, err)
				}

				stateReq := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/s1/review", nil)
				stateReq.SetPathValue("mid", "m1")
				stateReq.SetPathValue("sid", "s1")
				stateW := httptest.NewRecorder()
				c.sessionReviewState(stateW, stateReq)
				if stateW.Code != http.StatusServiceUnavailable {
					t.Fatalf("sessionReviewState status = %d (%s); want 503", stateW.Code, stateW.Body.String())
				}

				if opts := c.sessionReviewOptions(ctx, "m1"); opts != nil {
					t.Fatalf("sessionReviewOptions = %+v; want nil", opts)
				}
				if _, _, err := c.reviewChange(ctx, "m1", "/repo"); !errors.Is(err, errCodeReviewUnavailable) {
					t.Fatalf("reviewChange err = %v; want errCodeReviewUnavailable", err)
				}
			})
		}
	})

	t.Run("turn ended, tick, finish, fail and clean tolerate nil collaborators without panicking", func(t *testing.T) {
		c, h := newFake(t)
		started := time.Now().UTC().Add(-time.Minute)
		run := Review{
			ID: "review_nil_collab", MachineID: "m1", SessionID: "s1", ReviewerID: "rev1",
			State: Running, StartedAt: started,
		}
		if err := c.AddForTest(ctx, run); err != nil {
			t.Fatal(err)
		}
		h.sessions[[2]string{"m1", "rev1"}] = proto.Session{SessionID: "rev1", MachineID: "m1", Status: proto.StatusIdle}

		// TurnEnded and Tick with missing coordinator/runner host must not panic or falsely complete the run.
		c.TurnEnded(ctx, "m1", "rev1")
		c.Tick(ctx, started.Add(2*time.Minute))
		reviews, err := c.Records(ctx)
		if err != nil || len(reviews) != 1 || reviews[0].State != Running {
			t.Fatalf("review after TurnEnded/Tick with nil collaborators = %+v, err = %v; want still Running", reviews, err)
		}

		// Timeout fails the review cleanly and skips cleanup without panicking.
		c.Tick(ctx, started.Add(24*time.Hour))
		reviews, err = c.Records(ctx)
		if err != nil || len(reviews) != 1 || reviews[0].State != sessionReviewFailed || reviews[0].CleanedAt != nil {
			t.Fatalf("review after timeout with nil collaborators = %+v, err = %v; want failed and uncleaned", reviews, err)
		}

		// FinishForTest on a fresh running review transitions cleanly even when coordinator is nil.
		run2 := Review{
			ID: "review_nil_finish", MachineID: "m1", SessionID: "s2", ReviewerID: "rev2",
			State: Running, StartedAt: started,
		}
		if err := c.AddForTest(ctx, run2); err != nil {
			t.Fatal(err)
		}
		c.FinishForTest(ctx, run2, "1. Finding\n<review-findings count=\"1\" blocking=\"0\"/>")
		reviews, err = c.Records(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := sessionReviewByID(reviews, run2.ID)
		if !ok || got.State != Pending {
			t.Fatalf("FinishForTest with nil coordinator = %+v (ok=%v); want Pending", got, ok)
		}
	})

	t.Run("uninstalled atomic storeFn fails closed", func(t *testing.T) {
		var emptyStoreFn atomic.Pointer[func() platform.Store]
		h := &fakeHost{FakeBase: platformtest.NewBase(t), pending: map[string]proto.Interaction{}}
		c := New(h, WithCollaborators(nil, nil, nil, &emptyStoreFn, nil))
		if _, err := c.Records(ctx); !errors.Is(err, ErrStore) {
			t.Fatalf("Records with empty storeFn = %v; want ErrStore", err)
		}
		if rev, keys := c.ReviewerKeys(ctx); rev != 1 || len(keys) != 0 {
			t.Fatalf("ReviewerKeys with empty storeFn = (%d, %v); want (1, empty)", rev, keys)
		}
		if err := c.AddForTest(ctx, Review{ID: "review_no_store", State: Running}); !errors.Is(err, ErrStore) {
			t.Fatalf("AddForTest with empty storeFn = %v; want ErrStore", err)
		}
	})

	t.Run("local answerRefusal rejects edited text and sender selection", func(t *testing.T) {
		c, _ := newFake(t)
		ended := time.Now().UTC()
		e := Review{
			ID: "review_refuse", MachineID: "m1", SessionID: "s1", State: Pending,
			Findings: "one finding", StartedAt: ended.Add(-time.Minute), EndedAt: &ended,
		}
		if err := c.AddForTest(ctx, e); err != nil {
			t.Fatal(err)
		}
		if handled, err := c.Action(ctx, e.ID, proto.Resolution{EditedText: "edited"}); !handled || !errors.Is(err, cardanswer.ErrInvalidEditedAnswer) {
			t.Fatalf("Action(EditedText) = (%v, %v); want (true, ErrInvalidEditedAnswer)", handled, err)
		}
		if handled, err := c.Action(ctx, e.ID, proto.Resolution{SelectedSender: "plug:user"}); !handled || !errors.Is(err, cardanswer.ErrInvalidSenderSelection) {
			t.Fatalf("Action(SelectedSender) = (%v, %v); want (true, ErrInvalidSenderSelection)", handled, err)
		}
	})
}
