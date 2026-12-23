package rolepipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type roundHost struct {
	*deliveryFixture
	start    func() (proto.Session, error)
	next     int
	failLoad bool
}

func (h *roundHost) Load(context.Context) (*assistantwire.RolePipeline, error) {
	if h.failLoad {
		h.failLoad = false
		return nil, errors.New("temporary read failure")
	}
	return h.load()
}

func TestRoundTimeoutAfterTemporaryFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := parallelPipeline(t, 2, "@qa", "@sec")
		h := &roundHost{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(p)}, failLoad: true}
		ScheduleSeatTimeout(t.Context(), h, 1, p)
		<-time.After(SeatTimeout + time.Minute)
		synctest.Wait()
		got, _ := h.load()
		if got.State != assistantwire.RolePipelineNeedsUser {
			t.Fatalf("lost timeout after failed read: %s", got.State)
		}
	})
}

func TestRoundBlockedReceiptCannotReplaceLockedHead(t *testing.T) {
	p := parallelPipeline(t, 2, "@qa", "@sec")
	receipt := assistantwire.RolePipelineReceipt{StageIndex: 1, SeatRole: "@qa", Kind: assistantwire.RoleReceiptBlocked, Head: strings.Repeat("b", 40)}
	if _, err := Decide(p, receipt, time.Now()); !errors.Is(err, ErrInvalid) || p.Stages[1].VerifySeats[0].Head != LastProducedHead(p) {
		t.Fatalf("blocked receipt changed the locked commit: %+v, %v", p.Stages[1].VerifySeats[0], err)
	}
}

func TestRoundReceiptDoesNotRetryAcrossRework(t *testing.T) {
	p := parallelPipeline(t, 2, "@qa", "@sec")
	store := newTestCASStore(p)
	save := func(next *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
		if expected == 0 {
			p.ReworkRounds++
			EnterParallelStage(p, p.Current)
			if _, err := store.save(p, 0, now); err != nil {
				t.Fatal(err)
			}
		}
		return store.save(next, expected, now)
	}
	_, _, err := ApplyReceipt(store.load, save, seatReceipt(1, "@qa", LastProducedHead(p), "pass"), 0, time.Now())
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("old receipt accepted after rework: %v", err)
	}
}

func (h *roundHost) Producer(context.Context, *assistantwire.RolePipeline) (assistantwire.RolePipelineStageSession, bool) {
	return assistantwire.RolePipelineStageSession{MachineID: "box", Cwd: "/work"}, true
}
func (h *roundHost) StartSeat(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineStage, assistantwire.RolePipelineStageSession, string) (proto.Session, error) {
	return h.start()
}
func (h *roundHost) LinkSeat(context.Context, assistantwire.RolePipelineStageSession) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.links++
	return h.linkErr
}
func (h *roundHost) ReleaseProducers(context.Context) error { return nil }
func (h *roundHost) NextStage(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineDecision, time.Time) {
	h.mu.Lock()
	h.next++
	h.mu.Unlock()
}

func TestRoundStaggeredTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := parallelPipeline(t, 2, "@qa", "@sec")
		now := time.Now()
		SeatStarted(p, 1, "@qa", "box", "early", now)
		SeatStarted(p, 1, "@sec", "box", "late", now.Add(10*time.Second))
		h := &roundHost{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(p)}}
		ScheduleSeatTimeout(t.Context(), h, 1, p)
		<-time.After(time.Minute)
		if _, _, err := ApplyReceipt(h.load, h.save, seatReceipt(1, "@qa", LastProducedHead(p), "pass"), 0, time.Now()); err != nil {
			t.Fatal(err)
		}
		<-time.After(SeatTimeout - time.Minute)
		synctest.Wait()
		h.mu.Lock()
		next, releases := h.next, h.releases
		h.mu.Unlock()
		if next != 0 || releases != 0 {
			t.Errorf("advanced on an empty timeout: next=%d releases=%d", next, releases)
		}
		<-time.After(10 * time.Second)
		synctest.Wait()
		latest, _ := h.load()
		h.mu.Lock()
		next = h.next
		h.mu.Unlock()
		if latest.State != assistantwire.RolePipelineNeedsUser || next != 1 {
			t.Fatalf("last seat did not expire: %s, transitions=%d", latest.State, next)
		}
	})
}

func TestRoundReworkResetsParallelSeats(t *testing.T) {
	p := parallelPipeline(t, 2, "@qa", "@sec")
	p.Stages = append(p.Stages, testPipeline(t, 2).Stages[2])
	head := LastProducedHead(p)
	for _, role := range []string{"@qa", "@sec"} {
		if _, err := Decide(p, seatReceipt(1, role, head, "pass"), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	target := 1
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: "changes", ReworkToStage: &target}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, seat := range p.Stages[target].VerifySeats {
		if seat.State != assistantwire.RolePipelineSeatStatePending || seat.Head != head || seat.SessionID != "" {
			t.Fatalf("stale seat after rework: %+v", seat)
		}
	}
}

type reportRoundHost struct {
	PersonalHost
	*testCASStore
	onLoad func()
}

func (h *reportRoundHost) On(context.Context) bool { return true }
func (h *reportRoundHost) Load(context.Context) (*assistantwire.RolePipeline, error) {
	p, err := h.load()
	if h.onLoad != nil {
		h.onLoad()
		h.onLoad = nil
	}
	return p, err
}
func (h *reportRoundHost) Save(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.save(p, expected, now)
}
func (h *reportRoundHost) Advance(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineDecision, time.Time) error {
	return nil
}

func TestRoundReportRechecksSeat(t *testing.T) {
	for _, change := range []string{"document", "round", "session", "machine", "head", "sibling"} {
		t.Run(change, func(t *testing.T) {
			p := parallelPipeline(t, 2, "@qa", "@sec")
			SeatStarted(p, 1, "@qa", "box", "original", time.Now())
			h := &reportRoundHost{testCASStore: newTestCASStore(p)}
			h.onLoad = func() {
				switch change {
				case "document":
					p.CreatedAt = p.CreatedAt.Add(time.Second)
				case "round":
					p.ReworkRounds++
				case "session":
					p.Stages[1].VerifySeats[0].SessionID = "replacement"
				case "machine":
					p.Stages[1].VerifySeats[0].MachineID = "another"
				case "head":
					p.Stages[1].VerifySeats[0].Head = strings.Repeat("b", 40)
				case "sibling":
					SeatStarted(p, 1, "@sec", "box", "other", time.Now())
				}
				if _, err := h.save(p, 0, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			out := HandleReport(t.Context(), h, "box", "original", "blocked", "", "", "", "stuck", nil, nil, time.Now())
			got, _ := h.load()
			stale := change != "sibling"
			if out.Refused != stale || (got.Stages[1].VerifySeats[0].State == assistantwire.RolePipelineSeatStateRunning) != stale {
				t.Fatalf("report=%+v, seat=%+v", out, got.Stages[1].VerifySeats[0])
			}
		})
	}
}

func TestRoundStaleSeatStart(t *testing.T) {
	for _, change := range []string{"document", "round", "generation", "head", "replaced"} {
		t.Run(change, func(t *testing.T) {
			p := parallelPipeline(t, 2, "@qa", "@sec")
			SeatStarted(p, 1, "@sec", "box", "other", time.Now())
			h := &roundHost{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(p)}}
			h.start = func() (proto.Session, error) {
				p, _ = h.load()
				if p.Stages[1].VerifySeats[0].StartKey == "" {
					t.Error("seat start was not claimed")
				}
				switch change {
				case "document":
					p.CreatedAt = p.CreatedAt.Add(time.Second)
				case "round":
					p.ReworkRounds++
				case "generation":
					EnterParallelStage(p, p.Current)
				case "head":
					p.Stages[1].VerifySeats[0].Head = strings.Repeat("b", 40)
				case "replaced":
					SeatStarted(p, 1, "@qa", "box", "replacement", time.Now())
				}
				if _, err := h.save(p, p.Revision, time.Now()); err != nil {
					t.Error(err)
				}
				if change == "replaced" {
					return proto.Session{}, errors.New("old start failed")
				}
				return proto.Session{SessionID: "stale"}, nil
			}
			initial, _ := h.load()
			DispatchParallel(t.Context(), h, initial)
			got, _ := h.load()
			if got.Revision != 2 || h.links != 0 || change != "replaced" && h.releases != 1 {
				t.Fatalf("stale start changed current seat: rev=%d seat=%+v links=%d released=%d", got.Revision, got.Stages[1].VerifySeats[0], h.links, h.releases)
			}
		})
	}
}

func TestParallelDispatchFencesDelayedJobsAndTimers(t *testing.T) {
	for _, change := range []string{"document", "round", "generation", "stage"} {
		t.Run(change, func(t *testing.T) {
			old := parallelPipeline(t, 2, "@qa", "@sec")
			current := Clone(old)
			switch change {
			case "document":
				current.CreatedAt = current.CreatedAt.Add(time.Second)
			case "round":
				current.ReworkRounds++
			case "generation":
				EnterParallelStage(current, current.Current)
			case "stage":
				current.Stages[1].ID = "replacement"
			}
			current.UpdatedAt = time.Now().Add(-SeatTimeout - time.Second)
			h := &roundHost{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(current)}}
			h.start = func() (proto.Session, error) {
				t.Error("stale dispatch started the replacement seats")
				return proto.Session{}, ErrConflict
			}
			DispatchParallelVerify(t.Context(), "t1", old, h, &Book{})
			expireVerifySeats(t.Context(), h, old, 0)
			got, _ := h.load()
			if got.Revision != 0 || h.next != 0 || h.releases != 0 || got.State != assistantwire.RolePipelineRunning {
				t.Fatalf("stale timer affected the new round: %+v", got)
			}
			expireVerifySeats(t.Context(), h, current, 0)
			got, _ = h.load()
			if got.State != assistantwire.RolePipelineNeedsUser || h.next != 1 {
				t.Fatalf("current timer did not fire: %+v", got)
			}
		})
	}
}

func TestParallelRedispatchPersistsKeysBeforeReturning(t *testing.T) {
	p := parallelPipeline(t, 2, "@qa", "@sec")
	h := &roundHost{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(p)}}
	var queued *assistantwire.RolePipeline
	manager := &managerHostAdapter{
		OnFn:       h.On,
		DeliveryFn: func(string) DeliveryHost { return h },
		ParallelDispatchFn: func(_ context.Context, _ string, p *assistantwire.RolePipeline) {
			queued = p
		},
	}
	h.failLoad = true
	if err := RedispatchStageWithKey(t.Context(), manager, "t1", p, "retry", time.Now()); err == nil || queued != nil {
		t.Fatalf("unclaimed dispatch acknowledged: %v, %+v", err, queued)
	}
	if err := RedispatchStageWithKey(t.Context(), manager, "t1", p, "retry", time.Now()); err != nil {
		t.Fatal(err)
	}
	restarted, _ := h.load()
	if queued == nil || !PendingParallelStarts(restarted) || len(Outstanding(map[string]*assistantwire.RolePipeline{"t1": restarted})) != 1 {
		t.Fatalf("unstarted seats not recoverable: %+v", restarted)
	}
	for i, seat := range restarted.Stages[1].VerifySeats {
		if _, err := seat.StartKey.IssuedAt(); err != nil || seat.StartKey != queued.Stages[1].VerifySeats[i].StartKey || seat.MachineID != "box" || seat.StartedAt.IsZero() {
			t.Fatalf("seat was queued without a durable key: %+v", seat)
		}
	}
	if seats := restarted.Stages[1].VerifySeats; seats[0].StartKey == seats[1].StartKey {
		t.Fatal("seats share a launch identity")
	}
	if err := RedispatchStageWithKey(t.Context(), manager, "t1", restarted, "retry", time.Now()); err != nil || queued.Revision != restarted.Revision {
		t.Fatalf("replaying a claim minted more starts: %+v %v", queued, err)
	}
	for i, seat := range restarted.Stages[1].VerifySeats {
		if seat.StartKey != queued.Stages[1].VerifySeats[i].StartKey {
			t.Fatalf("replay changed the start key: %+v", queued)
		}
	}
}

func TestParallelRetirementResolvesUnknownLaunchBeforeRelease(t *testing.T) {
	h := &deliveryFixture{}
	seat := assistantwire.RolePipelineVerifySeat{MachineID: "box", State: assistantwire.RolePipelineSeatStatePending, StartKey: proto.NewStartIdempotencyKey(time.Now())}
	status := proto.StartStatus{State: proto.StartStatusPending}
	h.call = func(method string, params, out any) error {
		if method != proto.MethodStartStatus || params.(proto.StartStatusParams).IdempotencyKey != seat.StartKey {
			t.Fatalf("wrong start probe: %s %+v", method, params)
		}
		*out.(*proto.StartStatus) = status
		return nil
	}
	if _, err := ResolveRetiredSeat(t.Context(), h, seat); !errors.Is(err, errSeatStartPending) {
		t.Fatalf("pending launch treated as released: %v", err)
	}
	status = proto.StartStatus{State: proto.StartStatusStarted, SessionID: "late"}
	if got, err := ResolveRetiredSeat(t.Context(), h, seat); err != nil || got.SessionID != "late" {
		t.Fatalf("lost seat after late start: %+v %v", got, err)
	}
}

func TestParallelRestartRetriesFailedLinkWithoutAnotherStart(t *testing.T) {
	p := parallelPipeline(t, 2, "@qa", "@sec")
	SeatStarted(p, 1, "@sec", "box", "sibling", time.Now())
	store := newTestCASStore(p)
	starts := 0
	start := func() (proto.Session, error) {
		starts++
		return proto.Session{SessionID: "first", Agent: "claude"}, nil
	}
	h := &roundHost{deliveryFixture: &deliveryFixture{testCASStore: store, linkErr: errors.New("unavailable")}, start: start}
	DispatchParallel(t.Context(), h, p)
	restarted, _ := store.load()
	pending := restarted.Stages[1].VerifySeats[0]
	if !PendingParallelStarts(restarted) || pending.SessionID != "first" || pending.PendingAgent != "claude" || pending.StartKey == "" || h.links != 1 {
		t.Fatalf("lost pending link: %+v", pending)
	}
	retry := &roundHost{deliveryFixture: &deliveryFixture{testCASStore: store}, start: start}
	DispatchParallelVerify(t.Context(), "t1", restarted, retry, &Book{})
	settled, _ := store.load()
	seat := settled.Stages[1].VerifySeats[0]
	if starts != 1 || retry.links != 1 || PendingParallelStarts(settled) || seat.State != assistantwire.RolePipelineSeatStateRunning ||
		seat.StartKey != pending.StartKey || seat.SessionID != pending.SessionID || !seat.StartedAt.Equal(pending.StartedAt) || seat.PendingAgent != "" {
		t.Fatalf("starts=%d links=%d seat=%+v", starts, retry.links, seat)
	}
}
