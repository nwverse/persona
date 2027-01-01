package memorydream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/access"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake and the owner's settings as binding, with no
// conversations, knowledge base, models or Inbox behind it, and every source blocked.
type fakeHost struct {
	*platformtest.FakeBase
	binding       Binding
	store         platform.Store
	allowKB       bool
	rowSpace      string
	rowSpaceKnown bool
	idle          bool
}

var errNoFake = errors.New("memorydream test: not faked")

func (h fakeHost) Store() platform.Store {
	if h.store != nil {
		return h.store
	}
	return h.FakeBase.Store()
}

func (h fakeHost) Binding(ctx context.Context) Binding {
	b := h.binding
	if b.manager == "" {
		b.manager = "manager"
	}
	if b.sameMachine == nil {
		b.sameMachine = h.SameMachine
	}
	if b.sessionBusy == nil {
		b.sessionBusy = h.SessionBusy
	}
	if b.spaceCwd == nil {
		b.spaceCwd = h.SpaceCwd
	}
	return b
}

func (fakeHost) ConversationAvailable(context.Context, string, string) (error, bool) {
	return errNoFake, false
}

func (h fakeHost) HistorySession(context.Context, string, string) (proto.Session, bool, bool) {
	return proto.Session{}, false, false
}

func (fakeHost) InboxConfig(context.Context, bool) (assistantwire.InboxConfig, error) {
	return assistantwire.InboxConfig{}, errNoFake
}

func (h fakeHost) KBWriteFacts(context.Context, string, string) (bool, bool, bool, bool, string) {
	return !h.allowKB, !h.allowKB, false, false, ""
}

func (fakeHost) ManagerID() string { return "manager" }

func (fakeHost) OriginMachineRow(context.Context, string, string) (proto.Session, bool, bool, string, bool, error) {
	return proto.Session{}, false, false, "", false, nil
}

func (fakeHost) OriginRecord(context.Context, string, *assistantwire.InboxVisibilityConfig) (bool, string, string, bool, bool, bool) {
	return true, "", "", true, true, false
}

func (fakeHost) OriginSpace(context.Context, string, func(string) string) (string, string, string) {
	return "", "", ""
}

func (fakeHost) OriginPolicy(context.Context, string) (bool, string, bool, error) {
	return true, "", false, nil
}

func (fakeHost) ReadNotedSpaces(context.Context, []string) (map[string]string, error) {
	return nil, errNoFake
}

func (h *fakeHost) rowSpaceOption() Option {
	return func(c *Component) {
		c.rowSpaceHook = func(context.Context, proto.Session) (string, bool) {
			return h.rowSpace, h.rowSpaceKnown
		}
	}
}

func (fakeHost) SameMachine(a, b string) bool { return a == b }

func (h fakeHost) SessionBusy(context.Context, string, string) bool {
	if h.idle {
		return false
	}
	return true
}

func (fakeHost) SpaceCwd(context.Context, assistantwire.Device, string) string { return "" }

func (fakeHost) UserText(proto.Item) (string, bool) { return "", false }

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's
// root package, which is what a component is for (docs/server/architecture.md "The assistant root package"); its
// routes are the memory dreaming's review routes.
func TestNewTakesNoService(t *testing.T) {
	h := fakeHost{FakeBase: platformtest.NewBase(t)}
	c := New(h)
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	c.Routes()
	want := []string{assistantwire.RouteGetMemoryQualitySettings, assistantwire.RoutePutMemoryQualitySettings,
		assistantwire.RouteGetMemoryQualityReport, assistantwire.RouteGetMemoryDreams, assistantwire.RouteUndoMemoryDream,
		assistantwire.RouteGetMemoryDreamProposals, assistantwire.RouteApproveMemoryDreamProposal,
		assistantwire.RouteRejectMemoryDreamProposal}
	if got := h.Patterns(); !slices.Equal(got, want) {
		t.Fatalf("routes %q, want %q", got, want)
	}
}

// The preferences pass works out the computer holding the main conversation only when memory dreaming is on, and
// records why it waits: no conversation when none is confirmed, an offline computer when the confirmed one is gone.
func TestPreferencesPassReadsTheBindingOnlyWhenOn(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		dreaming bool
		confirm  string
		asked    int
		want     assistantwire.MemoryDreamReason
	}{
		{"off", false, "mac", 0, ""},
		{"no main machine", true, "", 1, assistantwire.MemoryDreamReasonNoConversation},
		{"computer offline", true, "mac", 1, assistantwire.MemoryDreamReasonComputerOffline},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := 0
			confirm := func(context.Context) string { asked++; return tc.confirm }
			h := fakeHost{FakeBase: platformtest.NewBase(t), binding: NewBinding("mac", "main", tc.dreaming, confirm)}
			New(h).memoryDream(ctx)
			if asked != tc.asked {
				t.Fatalf("the confirmed main machine was worked out %d times, want %d", asked, tc.asked)
			}
			status, err := At(h.Store()).Status(ctx, true, "", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if puts := h.MemStore().Puts(); puts != 0 {
					t.Fatalf("a pass with memory dreaming off wrote %d settings", puts)
				}
				return
			}
			if status.Current.State != assistantwire.MemoryDreamPhaseWaiting || status.Current.Reason != tc.want {
				t.Fatalf("current = %+v, want waiting for %q", status.Current, tc.want)
			}
		})
	}
}

// The zero Binding has no main conversation and memory dreaming off, and works out no main machine.
func TestZeroBindingIsOff(t *testing.T) {
	var b Binding
	if b.dreaming || b.main != "" || b.mainMachine(context.Background()) != "" {
		t.Fatalf("zero binding = %+v", b)
	}
}

// blockingDreamStore pauses the first GlobalBoundariesKey write until released, allowing deterministic interleaving
// of RecoverDreamRunsNow mid-approval or mid-undo without sleeps.
type blockingDreamStore struct {
	platform.Store
	mu             sync.Mutex
	block          bool
	entered        chan struct{}
	release        chan struct{}
	boundaryWrites atomic.Int32
}

func (s *blockingDreamStore) armBlock() (entered, release chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entered, release = make(chan struct{}), make(chan struct{})
	s.block = true
	s.entered = entered
	s.release = release
	return entered, release
}

func (s *blockingDreamStore) maybeBlockBoundaryWrite() {
	s.boundaryWrites.Add(1)
	s.mu.Lock()
	if !s.block {
		s.mu.Unlock()
		return
	}
	s.block = false
	entered, release := s.entered, s.release
	s.mu.Unlock()
	close(entered)
	<-release
}

func (s *blockingDreamStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == GlobalBoundariesKey {
		s.maybeBlockBoundaryWrite()
	}
	return s.Store.PutSetting(ctx, key, v)
}

func (s *blockingDreamStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	if rs, ok := s.Store.(revisionStore); ok {
		return rs.SettingWithRevision(ctx, key, out)
	}
	found, err := s.Store.Setting(ctx, key, out)
	return 0, found, err
}

func (s *blockingDreamStore) CompareSettingsRevisions(ctx context.Context, expect map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	if _, touchesBoundary := values[GlobalBoundariesKey]; touchesBoundary {
		s.maybeBlockBoundaryWrite()
	}
	if rs, ok := s.Store.(revisionStore); ok {
		return rs.CompareSettingsRevisions(ctx, expect, values)
	}
	for k, v := range values {
		if err := s.Store.PutSetting(ctx, k, v); err != nil {
			return nil, false, err
		}
	}
	return map[string]int64{}, true, nil
}

// Periodic recovery (RecoverDreamRunsNow / memoryDreamTick) must not abort an in-flight proposal approval or
// double-execute an in-flight HTTP undo on the same Component (#29072).
func TestRecoverSkipsInFlightApprovalAndUndo(t *testing.T) {
	ctx := context.Background()
	base := platformtest.NewBase(t)
	bs := &blockingDreamStore{Store: base.Store()}
	h := fakeHost{FakeBase: base, allowKB: true, store: bs}
	c := New(h)
	c.Routes()

	now := time.Now().UTC()
	pattern := assistantwire.MemoryDreamBoundaryPatternUnpromptedCommitment
	changed, _, err := EnqueueGlobalBoundary(
		ctx, bs, pattern, assistantwire.MemoryDreamProposalLangEn,
		[]assistantwire.MemoryDreamFewShotPair{{
			Before: "Thanks for the update. Would you like me to go ahead and modify the deployment configs for you right now?",
			After:  "Thanks for the update.",
		}},
		[]int64{42},
		[]assistantwire.MemoryDreamSource{{Href: "persona://chat/m1/s1", Kind: "conversation"}},
		42, 1, now.AddDate(0, 0, -90), now, "race1",
	)
	if err != nil || !changed {
		t.Fatalf("EnqueueGlobalBoundary: changed=%v err=%v", changed, err)
	}
	pending, err := ProposalsAt(bs).ListPending(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("ListPending = (%d, %v), want 1", len(pending), err)
	}
	seeded := pending[0]

	// 1. Pause approval right after Prepare persisted b.Active and right before bs.Apply commits GlobalBoundariesKey.
	entered, release := bs.armBlock()
	type approveResult struct {
		resp assistantwire.MemoryDreamProposalDecisionResponse
		err  error
	}
	done := make(chan approveResult, 1)
	go func() {
		resp, err := c.approveMemoryDreamProposal(ctx, seeded.ID)
		done <- approveResult{resp, err}
	}()
	select {
	case <-entered:
	case res := <-done:
		t.Fatalf("approveMemoryDreamProposal exited before Apply: resp=%+v err=%v", res.resp, res.err)
	}

	// Periodic tick fires mid-approval: must skip the live in-process run instead of marking it failed/interrupted.
	c.RecoverDreamRunsNow(ctx)
	close(release)

	res := <-done
	if res.err != nil {
		t.Fatalf("approveMemoryDreamProposal failed after concurrent recovery: %v", res.err)
	}
	if res.resp.Proposal.Status != assistantwire.MemoryDreamProposalStatusApproved {
		t.Fatalf("proposal status = %q, want approved", res.resp.Proposal.Status)
	}
	gotProp, ok, err := ProposalsAt(bs).Get(ctx, seeded.ID)
	if err != nil || !ok || gotProp.Status != assistantwire.MemoryDreamProposalStatusApproved || gotProp.ApplyingRunID != "" {
		t.Fatalf("stored proposal = (%+v, ok=%v, err=%v), want approved and unlocked", gotProp, ok, err)
	}
	status, err := At(bs).Status(ctx, true, "", time.Now())
	if err != nil || len(status.History) != 1 {
		t.Fatalf("history = %+v (err=%v), want 1 changed entry", status.History, err)
	}
	if status.History[0].State != assistantwire.MemoryDreamStateChanged || status.History[0].Change == nil ||
		status.History[0].Change.Undo != assistantwire.MemoryDreamUndoAvailable {
		t.Fatalf("history[0] = %+v, want changed with available undo", status.History[0])
	}
	guidance, err := GlobalBoundariesAt(bs).CurrentGuidance(ctx, pattern)
	if err != nil || guidance != seeded.After {
		t.Fatalf("guidance = (%q, %v), want %q", guidance, err, seeded.After)
	}

	// 2. Pause HTTP undo right before GlobalBoundariesKey undo writes, and run RecoverDreamRunsNow concurrently.
	bs.boundaryWrites.Store(0)
	enteredUndo, releaseUndo := bs.armBlock()
	mux := http.NewServeMux()
	mux.Handle(assistantwire.RouteUndoMemoryDream, base.Route(assistantwire.RouteUndoMemoryDream))
	undoPath := "/api/v1/assistant/memory/dreams/" + string(res.resp.AppliedRun.ID) + "/undo"
	undoCode := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, undoPath, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		undoCode <- rec.Code
	}()
	select {
	case <-enteredUndo:
	case code := <-undoCode:
		t.Fatalf("HTTP undo exited before GlobalBoundariesKey write: status=%d", code)
	}

	c.RecoverDreamRunsNow(ctx)
	close(releaseUndo)

	if code := <-undoCode; code != http.StatusOK {
		t.Fatalf("HTTP undo status = %d, want 200", code)
	}
	if got := bs.boundaryWrites.Load(); got != 1 {
		t.Fatalf("GlobalBoundariesKey undo writes = %d, want 1 (concurrent recovery must skip in-flight undo)", got)
	}
}

// TestNilCollaboratorsFailClosed verifies that nil or zero collaborator getters never panic and always fail closed
// (matching literal Service tests before full assembly).
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	h := fakeHost{FakeBase: base}
	for _, tc := range []struct {
		name string
		c    *Component
	}{
		{"zero component", &Component{}},
		{"no options", New(h)},
		{"getters returning nil", New(h, WithCollaborators(
			func() *knowledge.Component { return nil },
			func() *models.Component { return nil },
			func() *ownerstyle.Component { return nil },
			func() *logicalhistory.Component { return nil },
			func() *access.Access { return nil },
			nil,
			func() func() { return nil },
		))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.c
			if _, err := c.knowledgeGet(ctx); !errors.Is(err, errCollaboratorUnavailable) {
				t.Fatalf("knowledgeGet err = %v, want %v", err, errCollaboratorUnavailable)
			}
			if c.knowledgeWritable(ctx) {
				t.Fatal("knowledgeWritable returned true with nil knowledge collaborator")
			}
			if c.kbModel() != nil {
				t.Fatal("kbModel returned non-nil with nil models collaborator")
			}
			if _, err := (dreamHost{c: c}).Generate(ctx, "{}"); !errors.Is(err, errCollaboratorUnavailable) {
				t.Fatalf("Generate err = %v, want %v", err, errCollaboratorUnavailable)
			}
			if _, err := (dreamHost{c: c}).GenerateEvidence(ctx, "{}"); !errors.Is(err, errCollaboratorUnavailable) {
				t.Fatalf("GenerateEvidence err = %v, want %v", err, errCollaboratorUnavailable)
			}
			if !c.ownerStyleChatDirectPeopleExcluded(ctx, nil, nil, nil) {
				t.Fatal("ownerStyleChatDirectPeopleExcluded must fail closed on nil collaborator")
			}
			if !c.ownerStylePersonDMExcluded(ctx, nil, nil, nil) {
				t.Fatal("ownerStylePersonDMExcluded must fail closed on nil collaborator")
			}
			if !c.ownerStyleVisibilityExcluded(ctx, ownerstyle.Target{}, nil, nil, nil) {
				t.Fatal("ownerStyleVisibilityExcluded must fail closed on nil collaborator")
			}
			if space, known := c.conversationRowSpace(ctx, proto.Session{SessionID: "s1"}); known || space != "" {
				t.Fatalf("conversationRowSpace = (%q, %v), want (\"\", false)", space, known)
			}
			if _, err := c.logicalIndex(); !errors.Is(err, errLogicalHistoryUnavailable) {
				t.Fatalf("logicalIndex err = %v, want %v", err, errLogicalHistoryUnavailable)
			}
			if _, err := c.physicalLogicalIndex(nil, "m1", "s1"); !errors.Is(err, errLogicalHistoryUnavailable) {
				t.Fatalf("physicalLogicalIndex err = %v, want %v", err, errLogicalHistoryUnavailable)
			}
			if !c.hasBotInboxItem(ctx, ownerstyle.Target{}, nil, nil) {
				t.Fatal("hasBotInboxItem must fail closed on nil collaborator")
			}
			if !c.justMeNow("m1", "s1") {
				t.Fatal("justMeNow must fail closed on nil collaborator")
			}
			release := c.holdDeletes()
			if release == nil {
				t.Fatal("holdDeletes returned nil release func")
			}
			release()
		})
	}

	// Verify meetingHooksOf returning a guarded Hooks (recording off) answers false without panicking.
	offComp := New(h, WithCollaborators(nil, nil, nil, nil, nil, func() meetingbook.Hooks {
		return meetingbook.NewHooks(func() bool { return false }, nil)
	}, nil))
	if offComp.justMeNow("m1", "s1") {
		t.Fatal("justMeNow with recording-off meetingbook.Hooks should be false")
	}

	// Verify holdDeletes invokes the wired release callback.
	var held, released bool
	fenceComp := New(h, WithCollaborators(nil, nil, nil, nil, nil, nil, func() func() {
		held = true
		return func() { released = true }
	}))
	rel := fenceComp.holdDeletes()
	if !held || released {
		t.Fatalf("holdDeletes state = held:%v released:%v, want true/false", held, released)
	}
	rel()
	if !released {
		t.Fatal("holdDeletes release did not run")
	}
}

// TestInFlightTrackingConcurrentRace exercises concurrent trackInFlight* and isInFlight* starting from nil maps under
// -race to verify the map field read is serialized under inFlightMu.
func TestInFlightTrackingConcurrentRace(t *testing.T) {
	c := New(fakeHost{FakeBase: platformtest.NewBase(t)})
	const opID = assistantwire.MemoryDreamOperationID("op-concurrent")
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			relRun := c.trackInFlightRun(opID)
			relUndo := c.trackInFlightUndo(opID)
			relRun()
			relUndo()
		}()
		go func() {
			defer wg.Done()
			<-start
			_ = c.isInFlightRun(opID)
			_ = c.isInFlightUndo(opID)
		}()
	}
	close(start)
	wg.Wait()
	if c.isInFlightRun(opID) || c.isInFlightUndo(opID) {
		t.Fatal("in-flight counters leaked after all releases")
	}
}
