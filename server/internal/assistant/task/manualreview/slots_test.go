package manualreview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReviewSlotRoundTrip(t *testing.T) {
	v := book.Supervision{Supervisor: "lead"}
	if len(v.Row("parent").AutoReview) != 0 {
		t.Fatal("empty slots changed stored state")
	}
	if raw, _ := json.Marshal(v); strings.Contains(string(raw), "review_slots") {
		t.Fatal("empty slots on wire")
	}
	v.ReviewSlots = []book.ManualReviewSlot{{ID: "first", State: "running"}}
	for _, a := range []*book.AutoReview{nil, {ID: "auto", WorkerSessionID: "author", State: "running"}} {
		v.AutoReview = a
		row := v.Row("parent")
		decoded := book.SupervisionFromRow(row)
		if !slices.Equal(v.ReviewSlots, decoded.ReviewSlots) || (decoded.AutoReview == nil) != (a == nil) || a != nil && decoded.AutoReview.WorkerSessionID != "author" {
			t.Fatalf("round trip: %s", row.AutoReview)
		}
		decoded.Clone().ReviewSlots[0].State = "completed"
		if decoded.ReviewSlots[0].State != "running" {
			t.Fatal("shared snapshot")
		}
	}
}

func TestReviewSlotConcurrencyAndDelivery(t *testing.T) {
	ctx := t.Context()
	parent := book.Todo{ID: "parent", Agents: []book.TodoAgent{{MachineID: "box", SessionID: "author"}}, Supervision: &book.Supervision{Supervisor: "lead", State: book.ReviewParked}}
	var mu sync.Mutex
	var signals []supervisequeue.Signal
	h := Host{
		update: func(_ context.Context, id string, guard func(book.Todo) bool, edit func(*book.Supervision) bool, _ ...db.TodoSupervisionGuard) (book.Supervision, bool, error) {
			mu.Lock()
			defer mu.Unlock()
			changed := id == parent.ID && guard(parent) && edit(parent.Supervision)
			return *parent.Supervision.Clone(), changed, nil
		},
		link: func(_ context.Context, id, mid, sid, cwd, agent, via string) error {
			now := time.Now()
			parent.Agents = append(parent.Agents, book.TodoAgent{MachineID: mid, SessionID: sid, Source: book.SourceReview, Via: via, ReleasedAt: &now})
			return nil
		},
		signal: func(g supervisequeue.Signal) { mu.Lock(); defer mu.Unlock(); signals = append(signals, g) },
	}
	now := time.Now().UTC()
	var wg sync.WaitGroup
	wins := make(chan Ref, 16)
	for i := range 16 {
		wg.Go(func() {
			ref := Ref{parent: parent.ID, id: fmt.Sprint(i)}
			if err := h.Reserve(ctx, ref, now); err == nil {
				wins <- ref
			} else if !strings.Contains(err.Error(), "REVIEW_SLOT_BUSY") {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(wins) != 1 {
		t.Fatalf("reserved %d slots", len(wins))
	}
	ref := <-wins
	ref.machine, ref.session = "box", "author"
	if h.Bind(ctx, ref, "/work", "runtime") == nil {
		t.Fatal("author reused")
	}
	ref.session = "reviewer"
	if err := h.Bind(ctx, ref, "/work", "runtime"); err != nil {
		t.Fatal(err)
	}
	found, ok := Find(map[string]book.Todo{parent.ID: parent}, "box", "reviewer")
	if !ok || found != ref {
		t.Fatal("missing manual link")
	}
	if _, ok = Find(map[string]book.Todo{parent.ID: parent}, "box", "author"); ok {
		t.Fatal("author counted as reviewer")
	}
	if err := h.Record(ctx, ref, "progress", "Checking", nil, now, false); err != nil {
		t.Fatal(err)
	}
	if parent.Supervision.RunningReview(ref.id) == nil {
		t.Fatal("progress ended review")
	}
	for range 8 {
		wg.Go(func() {
			if err := h.Record(ctx, ref, "done", "REWORK", nil, now, false); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(signals) != 2 || signals[1].Todo != "parent" || signals[1].Report != "done" || parent.Supervision.State != book.ReviewParked || book.LastAgent(parent).SessionID != "author" {
		t.Fatalf("delivery: %+v", signals)
	}
	v := parent.Supervision
	v.DecideReview("rework", now)
	v.Reviews = []book.TaskReview{{At: now, Verdict: "rework"}}
	if !v.ManualRework() {
		t.Fatal("not routed to author")
	}
	second := Ref{parent: parent.ID, id: "second", machine: "box", session: "another"}
	if err := h.Reserve(ctx, second, now); err != nil {
		t.Fatal(err)
	}
	if err := h.Bind(ctx, second, "/work", "runtime"); err != nil {
		t.Fatal(err)
	}
	if err := h.Record(ctx, ref, "done", "APPROVE", nil, now, false); err != nil {
		t.Fatal(err)
	}
	if v.RunningReview(second.id) == nil {
		t.Fatal("late report completed the new round")
	}
	if err := h.Record(ctx, second, "done", "Found a defect", nil, now, false); err != nil {
		t.Fatal(err)
	}
	v.DecideReview("rework", now)
	if err := h.Reserve(ctx, Ref{parent: parent.ID, id: "third"}, now); err == nil || !strings.Contains(err.Error(), "REVIEW_ROUND_CAP_REACHED") {
		t.Fatalf("cap: %v", err)
	}
	v.ReviewSlots[1].Verdict = "accepted"
	failure := errors.New("launch refused")
	err := h.Start(ctx, Ref{parent: parent.ID, id: "retry"}, time.Minute, time.Second, func(context.Context, string) error { return failure })
	if !errors.Is(err, failure) || v.CanReview() != nil {
		t.Fatal("failed reservation blocked retry")
	}
}

func TestReviewLaunchParams(t *testing.T) {
	r := assistantwire.ResolvedLaunchWire{Runtime: "codex", Capability: "readonly"}
	params := map[string]any{"model": "requested", "channel": "gateway"}
	prepare := func() error {
		return LaunchParams(params, r, prompts.TaskHandoff{}, "English", "Review", "Inspect change", "", "/work", "input", []string{"Verify checklist"}, nil)
	}
	if err := prepare(); err != nil {
		t.Fatal(err)
	}
	if params["model"] != "requested" || params["channel"] != "gateway" || params["enforce_readonly"] != nil || !strings.Contains(params["prompt"].(string), "Verify checklist") {
		t.Fatal(params)
	}
	r.Capability = "workspace"
	if prepare() == nil {
		t.Fatal("accepted non-readonly capability")
	}
}

func TestReviewReconcilesMissedTurn(t *testing.T) {
	now := time.Now().UTC()
	row := book.Todo{ID: "parent", Supervision: &book.Supervision{ReviewSlots: []book.ManualReviewSlot{{ID: "slot", State: "running", StartedAt: now.Add(-time.Minute), MachineID: "box", SessionID: "reviewer"}}}, Agents: []book.TodoAgent{{Source: book.SourceReview, Via: book.ManualVia + "slot", MachineID: "box", SessionID: "reviewer", ReleasedAt: &now}}}
	called := 0
	sess := proto.Session{Status: proto.StatusWorking}
	for _, status := range []string{"working", "done"} {
		if status == "done" {
			sess.Status = proto.StatusDone
		}
		err := (Host{}).Reconcile(t.Context(), row, now, time.Hour, time.Hour, func(context.Context, string, string) (proto.Session, bool) { return sess, true }, func(_ context.Context, mid, sid string) {
			if mid != "box" || sid != "reviewer" {
				t.Fatal("wrong session")
			}
			called++
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if called != 1 {
		t.Fatalf("ended %d times", called)
	}
}

func TestRunningReviewStaysExclusiveUntilReviewerEnds(t *testing.T) {
	now := time.Now().UTC()
	v := book.Supervision{Supervisor: "lead", ReviewSlots: []book.ManualReviewSlot{{ID: "slot", State: "running", StartedAt: now}}}
	v.DecideReview("rework", now)
	if v.CanReview() == nil {
		t.Fatal("supervisor released a running reviewer")
	}
	v.ReviewSlots[0].Finish("REWORK: fix cancellation", now)
	if v.ReviewSlots[0].Verdict != "rework" {
		t.Fatal("explicit verdict missing")
	}
	v.DecideReview("accepted", now)
	if v.ReviewSlots[0].Verdict != "rework" || v.CanReview() != nil {
		t.Fatal("early supervisor decision was overwritten")
	}
}

// Exercise the pre-slot row codec, including its loss of unknown JSON fields.
// It must neither allocate a synthetic AutoReview nor erase a manual round.
func TestReviewSlotLegacyRewrite(t *testing.T) {
	type legacyAuto struct {
		book.AutoReview
		WorkerSessionID string `json:"worker_session_id,omitempty"`
	}
	for _, automatic := range []bool{false, true} {
		v := book.Supervision{Supervisor: "lead", ReviewSlots: []book.ManualReviewSlot{{ID: "first", State: "running", Report: "Inspect shutdown"}}, OwnerWork: []book.OwnerSessionWork{{MachineID: "box", SessionID: "author"}}}
		if automatic {
			v.AutoReview = &book.AutoReview{ID: "auto", WorkerSessionID: "author", State: "running"}
		}
		row := v.Row("parent")
		var legacy []book.OwnerSessionWork
		if err := json.Unmarshal(row.OwnerWork, &legacy); err != nil {
			t.Fatal(err)
		}
		older := book.Supervision{OwnerWork: legacy}
		if len(row.AutoReview) > 0 {
			var a legacyAuto
			if err := json.Unmarshal(row.AutoReview, &a); err != nil {
				t.Fatal(err)
			}
			a.AutoReview.WorkerSessionID = a.WorkerSessionID
			older.AutoReview = &a.AutoReview
			row.AutoReview, _ = json.Marshal(a)
		}
		if (older.AutoReview != nil) != automatic {
			t.Fatalf("old tick would see a phantom review: %s", row.AutoReview)
		}
		if older.OwnerSessionWork("box", "author") == nil || older.UnconfirmedOwnerInstructions([]book.TodoAgent{{MachineID: "box", SessionID: "author"}}) != 0 {
			t.Fatal("owner history changed")
		}
		older.RecordAssignment("box", "other", time.Now())
		row.OwnerWork, _ = json.Marshal(older.OwnerWork)
		restored := book.SupervisionFromRow(row)
		if !slices.Equal(v.ReviewSlots, restored.ReviewSlots) || len(restored.OwnerWork) != 2 || restored.OwnerSessionWork("box", "other") == nil {
			t.Fatalf("lost state after legacy rewrite: %+v", restored)
		}
		if automatic && (restored.AutoReview == nil || restored.AutoReview.WorkerSessionID != "author") {
			t.Fatal("lost real review")
		}
	}
	old := book.SupervisionFromRow(db.TodoSupervisionRow{AutoReview: json.RawMessage(`{"review_slots":[{"id":"old","state":"running"}]}`)})
	if old.AutoReview != nil || old.RunningReview("old") == nil || len(old.Row("parent").AutoReview) != 0 {
		t.Fatal("earlier slot format not recovered")
	}
}

func TestReviewVerdictFormattingAndEarlyRework(t *testing.T) {
	now := time.Now()
	for text, want := range map[string]string{"Verdict: REWORK": "rework", "## **Verdict:** **REWORK**": "rework", "**PASS**": "accepted", "### Verdict: PASS_WITH_MINOR": "accepted", "* CHANGES_REQUESTED *": "rework", "Previously REWORK, now clean": ""} {
		var slot book.ManualReviewSlot
		slot.Finish(text, now)
		if slot.Verdict != want {
			t.Errorf("%q got %q, want %q", text, slot.Verdict, want)
		}
	}
	v := book.Supervision{Supervisor: "lead"}
	for range 2 {
		v.ReviewSlots = append(v.ReviewSlots, book.ManualReviewSlot{State: "running", StartedAt: now})
		v.DecideReview("rework", now)
		if err := v.CanReview(); err == nil || !strings.Contains(err.Error(), "REVIEW_SLOT_BUSY") {
			t.Fatalf("early verdict released reviewer: %v", err)
		}
		v.ReviewSlots[len(v.ReviewSlots)-1].Finish("PASS", now)
	}
	if err := v.CanReview(); err == nil || !strings.Contains(err.Error(), "REVIEW_ROUND_CAP_REACHED") {
		t.Fatalf("early decisions bypassed cap: %v", err)
	}
}

func TestReviewIsNeverLastAgent(t *testing.T) {
	at := time.Now()
	review := book.TodoAgent{Source: book.SourceReview, SessionID: "reviewer", ReleasedAt: &at}
	if got := book.LastAgent(book.Todo{Agents: []book.TodoAgent{review}}); got.SessionID != "" {
		t.Fatal(got)
	}
	for _, source := range []string{"worker", "spawned"} {
		author := book.TodoAgent{Source: source, SessionID: "author", ReleasedAt: &at}
		if got := book.LastAgent(book.Todo{Agents: []book.TodoAgent{author, review}}); got.SessionID != "author" {
			t.Fatal(got)
		}
	}
}
