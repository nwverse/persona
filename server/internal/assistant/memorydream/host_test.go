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

	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/access"
	"github.com/nwverse/persona/server/internal/assistant/infotagwait"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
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

func (h fakeHost) KBWriteFacts(context.Context, string, string) (bool, bool, bool, bool, string) {
	return !h.allowKB, !h.allowKB, false, false, ""
}

func (fakeHost) ManagerID() string { return "manager" }

func (fakeHost) OriginSpace(context.Context, string, func(string) string) (string, string, string) {
	return "", "", ""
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

type testOriginHost struct {
	store origins.Store
}

func (h testOriginHost) OriginStore() origins.Store { return h.store }
func (testOriginHost) Logf(string, ...any)          {}
func (testOriginHost) SameMachine(a, b string) bool { return a == b }
func (testOriginHost) AssistantRow(proto.Session) bool {
	return true
}
func (testOriginHost) SideStarting(string) bool                { return false }
func (testOriginHost) MainConversation(context.Context) string { return "" }
func (testOriginHost) TitledBy(string) string                  { return "" }
func (testOriginHost) FirstMessage(context.Context, string, string) (string, bool, bool) {
	return "", false, false
}
func (testOriginHost) Evidence(context.Context) origins.Evidence { return origins.Evidence{} }
func (testOriginHost) Backfilled(context.Context, []origins.InboxConversation) {
}

type testCategoryStore struct {
	platform.Store
	rows map[string][]db.InfoCategory
	err  error
}

func (s *testCategoryStore) AddInfoCategories(context.Context, string, string, []string, string, string) error {
	return nil
}
func (s *testCategoryStore) RemoveInfoCategories(context.Context, string, string, []string) error {
	return nil
}
func (s *testCategoryStore) InfoCategories(_ context.Context, _ string, _ []string) (map[string][]db.InfoCategory, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.rows, nil
}

// TestNilCollaboratorsFailClosed verifies that nil or zero collaborator getters never panic and always fail closed
// (matching literal Service tests before full assembly).
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	base.SetSessions("m1", proto.Session{SessionID: "s1", MachineID: "m1", Assistant: true, Status: proto.StatusDone})
	h := fakeHost{FakeBase: base}
	for _, tc := range []struct {
		name string
		c    *Component
	}{
		{"zero component", &Component{}},
		{"no options", New(h)},
		{"nil WithOriginCollaborators args", New(h,
			WithCollaborators(nil, nil, nil, nil, nil, nil, nil),
			WithOriginCollaborators(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil),
		)},
		{"getters returning nil", New(h, WithCollaborators(
			func() *knowledge.Component { return nil },
			func() *models.Component { return nil },
			func() *ownerstyle.Component { return nil },
			func() *logicalhistory.Component { return nil },
			func() *access.Access { return nil },
			nil,
			func() func() { return nil },
		), WithOriginCollaborators(
			func() *origins.Book { return nil },
			func() *meetingsessionapp.Service { return nil },
			nil,
			nil,
			nil,
			nil,
			nil,
			func() *todobook.Book { return nil },
			nil,
			nil,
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
			if _, err := c.inboxConfig(ctx, true); !errors.Is(err, errCollaboratorUnavailable) {
				t.Fatalf("inboxConfig(cache=true) err = %v, want %v", err, errCollaboratorUnavailable)
			}
			if _, err := c.inboxConfig(ctx, false); !errors.Is(err, errCollaboratorUnavailable) {
				t.Fatalf("inboxConfig(cache=false) err = %v, want %v", err, errCollaboratorUnavailable)
			}
			if _, err := c.readNotedSpaces(ctx, []string{"s1"}); !errors.Is(err, errCollaboratorUnavailable) {
				t.Fatalf("readNotedSpaces err = %v, want %v", err, errCollaboratorUnavailable)
			}
			guest, _, _, untrusted, waiting, _ := c.originRecord(ctx, "s1", nil)
			if !guest || !untrusted || !waiting {
				t.Fatalf("originRecord with nil meetingSession = guest:%v untrusted:%v waiting:%v, want all true", guest, untrusted, waiting)
			}
			_, _, _, _, _, delErr := c.originMachineRow(ctx, "m1", "s1")
			if delErr == nil {
				t.Fatal("originMachineRow must fail closed with error when collaborators are nil")
			}
			_, _, todosBlocked, polErr := c.originPolicy(ctx, "s1")
			if polErr == nil && !todosBlocked {
				t.Fatal("originPolicy must fail closed when collaborators are nil")
			}
			b := NewBinding("m1", "s1", true, nil).WithExecution(func(a, b string) bool { return a == b }, nil, nil)
			if !c.originBlocked(ctx, b, "m1", "s1", nil, nil) {
				t.Fatal("originBlocked must fail closed when collaborators are nil")
			}
			release := c.holdDeletes()
			if release == nil {
				t.Fatal("holdDeletes returned nil release func")
			}
			release()
		})
	}

	// Verify individual missing origin collaborators fail closed even when all other origin collaborators are wired.
	t.Run("partial origin collaborators fail closed", func(t *testing.T) {
		ms := meetingsessionapp.NewService(nil)
		ob := origins.NewBook(testOriginHost{store: base.Store()})
		if _, err := ob.Note(ctx, "s-user", origins.New("m1", conversationhistory.OriginUser, "")); err != nil {
			t.Fatal(err)
		}
		if _, err := ob.Note(ctx, "s-inbox", origins.New("m1", conversationhistory.OriginInbox, "item-1")); err != nil {
			t.Fatal(err)
		}
		var waitingBook infotagwait.Book
		var notedMu sync.Mutex
		notedCache := map[string]string{"s-user": ""}
		tb := todobook.New(todobook.NewConfig())
		lh := logicalhistory.New(dreamLogicalHost{base: base})

		// 1. Nil origins book -> untrusted=true.
		cNoOrigins := New(h, WithOriginCollaborators(nil, func() *meetingsessionapp.Service { return ms }, &waitingBook, nil, nil, nil, nil, nil, nil, nil))
		guest, _, _, untrusted, _, _ := cNoOrigins.originRecord(ctx, "s-user", nil)
		if guest || !untrusted {
			t.Fatalf("nil origins: guest=%v untrusted=%v, want false/true", guest, untrusted)
		}

		// 2. OriginInbox with ref and nil inboxAccess -> inboxExcluded=true.
		cNoInbox := New(h, WithOriginCollaborators(
			func() *origins.Book { return ob },
			func() *meetingsessionapp.Service { return ms },
			&waitingBook, nil, nil, nil, nil, nil, nil, nil,
		))
		guest, kind, ref, untrusted, waiting, excluded := cNoInbox.originRecord(ctx, "s-inbox", nil)
		if guest || untrusted || waiting || kind != conversationhistory.OriginInbox || ref != "item-1" || !excluded {
			t.Fatalf("nil inboxAccess on OriginInbox = guest:%v kind:%q ref:%q untrusted:%v waiting:%v excluded:%v",
				guest, kind, ref, untrusted, waiting, excluded)
		}

		// 3. Nil infoTagWaiting -> waiting=true.
		cNoWait := New(h, WithOriginCollaborators(
			func() *origins.Book { return ob },
			func() *meetingsessionapp.Service { return ms },
			nil, nil, nil, nil, nil, nil, nil, nil,
		))
		guest, _, _, untrusted, waiting, excluded = cNoWait.originRecord(ctx, "s-user", nil)
		if guest || untrusted || excluded || !waiting {
			t.Fatalf("nil infoTagWaiting = guest:%v untrusted:%v waiting:%v excluded:%v, want waiting=true",
				guest, untrusted, waiting, excluded)
		}

		// 4. infoTagWaiting marks session -> waiting=true; cleared -> waiting=false.
		waitingBook.Set("s-user", true)
		cWait := New(h, WithOriginCollaborators(
			func() *origins.Book { return ob },
			func() *meetingsessionapp.Service { return ms },
			&waitingBook, &notedCache, &notedMu,
			func(context.Context, string, string) (string, bool, error) { return "", false, nil },
			func(context.Context) error { return nil },
			func() *todobook.Book { return tb },
			nil, nil,
		))
		if _, _, _, _, w, _ := cWait.originRecord(ctx, "s-user", nil); !w {
			t.Fatal("originRecord with active infoTagWaiting must report waiting=true")
		}
		waitingBook.Set("s-user", false)
		if g, _, _, u, w, ex := cWait.originRecord(ctx, "s-user", nil); g || u || w || ex {
			t.Fatalf("originRecord after clearing wait = %v/%v/%v/%v, want all false", g, u, w, ex)
		}

		// 5. Partial notedSpaces (nil mu or nil cache) fails closed.
		cNoMu := New(h, WithOriginCollaborators(nil, nil, nil, &notedCache, nil, nil, nil, nil, nil, nil))
		if _, err := cNoMu.readNotedSpaces(ctx, []string{"s-user"}); !errors.Is(err, errCollaboratorUnavailable) {
			t.Fatalf("readNotedSpaces with nil mu = %v, want %v", err, errCollaboratorUnavailable)
		}
		cNoCache := New(h, WithOriginCollaborators(nil, nil, nil, nil, &notedMu, nil, nil, nil, nil, nil))
		if _, err := cNoCache.readNotedSpaces(ctx, []string{"s-user"}); !errors.Is(err, errCollaboratorUnavailable) {
			t.Fatalf("readNotedSpaces with nil cache = %v, want %v", err, errCollaboratorUnavailable)
		}

		// 6. originMachineRow with logicalHistory wired but nil deletedSpaceFn fails closed.
		cNoDel := New(h, WithCollaborators(nil, nil, nil, func() *logicalhistory.Component { return lh }, nil, nil, nil))
		if _, _, _, _, _, err := cNoDel.originMachineRow(ctx, "m1", "s1"); !errors.Is(err, errCollaboratorUnavailable) {
			t.Fatalf("originMachineRow with nil deletedSpaceFn err = %v, want %v", err, errCollaboratorUnavailable)
		}

		// 7. originMachineRow with nil logicalHistory on an existing personal row fails closed.
		cNoLH := New(h, WithOriginCollaborators(
			nil, nil, nil, nil, nil,
			func(context.Context, string, string) (string, bool, error) { return "", false, nil },
			nil, nil, nil, nil,
		))
		if _, _, offline, _, _, err := cNoLH.originMachineRow(ctx, "m1", "s1"); !offline || !errors.Is(err, errLogicalHistoryUnavailable) {
			t.Fatalf("originMachineRow with nil logicalHistory = offline:%v err:%v, want true/%v", offline, err, errLogicalHistoryUnavailable)
		}

		// 8. originPolicy with CategoryStore error fails closed.
		catErr := errors.New("category db down")
		hCatErr := fakeHost{FakeBase: base, store: &testCategoryStore{Store: base.Store(), err: catErr}}
		cCatErr := New(hCatErr, WithOriginCollaborators(
			nil, nil, nil, nil, nil, nil,
			func(context.Context) error { return nil },
			func() *todobook.Book { return tb },
			nil, nil,
		))
		if _, _, _, err := cCatErr.originPolicy(ctx, "s-user"); !errors.Is(err, catErr) {
			t.Fatalf("originPolicy with CategoryStore error = %v, want %v", err, catErr)
		}

		// 9. originPolicy with sensitive category blocks before todo check.
		hCatSens := fakeHost{FakeBase: base, store: &testCategoryStore{
			Store: base.Store(),
			rows:  map[string][]db.InfoCategory{"s-user": {{Category: "health"}}},
		}}
		cCatSens := New(hCatSens)
		if catsBlocked, _, _, err := cCatSens.originPolicy(ctx, "s-user"); err != nil || !catsBlocked {
			t.Fatalf("originPolicy with health category = blocked:%v err:%v, want true/nil", catsBlocked, err)
		}

		// 10. originPolicy with nil ensureTodosLoaded or nil todoBook fails closed.
		cNoEnsure := New(h, WithOriginCollaborators(nil, nil, nil, nil, nil, nil, nil, func() *todobook.Book { return tb }, nil, nil))
		if _, _, _, err := cNoEnsure.originPolicy(ctx, "s-user"); !errors.Is(err, errCollaboratorUnavailable) {
			t.Fatalf("originPolicy with nil ensureTodosLoaded = %v, want %v", err, errCollaboratorUnavailable)
		}
		cNoBook := New(h, WithOriginCollaborators(nil, nil, nil, nil, nil, nil, func(context.Context) error { return nil }, nil, nil, nil))
		if _, _, _, err := cNoBook.originPolicy(ctx, "s-user"); !errors.Is(err, errCollaboratorUnavailable) {
			t.Fatalf("originPolicy with nil todoBook = %v, want %v", err, errCollaboratorUnavailable)
		}

		// 11. originPolicy with a related todo and nil inboxAccess fails closed (todosBlocked=true).
		tbWithTodo := todobook.New(todobook.NewConfig())
		if _, err := tbWithTodo.LoadInventory(ctx, todobook.NewInventoryDeps()); err != nil {
			t.Fatal(err)
		}
		tbWithTodo.AddRow(ctx, db.TodoRow{ID: "todo_1", Origin: "s-user"})
		cNoIAForTodo := New(h, WithOriginCollaborators(
			nil, nil, nil, nil, nil, nil,
			func(context.Context) error { return nil },
			func() *todobook.Book { return tbWithTodo },
			nil, nil,
		))
		if _, _, blocked, err := cNoIAForTodo.originPolicy(ctx, "s-user"); err != nil || !blocked {
			t.Fatalf("originPolicy with related todo and nil inboxAccess = blocked:%v err:%v, want true/nil", blocked, err)
		}

		// 12. originPolicy with a related todo carrying a non-empty space returns that space before TodoBlocked.
		tbWithSpaceTodo := todobook.New(todobook.NewConfig())
		if _, err := tbWithSpaceTodo.LoadInventory(ctx, todobook.NewInventoryDeps()); err != nil {
			t.Fatal(err)
		}
		tbWithSpaceTodo.AddRow(ctx, db.TodoRow{ID: "todo_2", Origin: "s-user"})
		if _, err := tbWithSpaceTodo.AttachSpace(ctx, "todo_2", "m1", "health"); err != nil {
			t.Fatal(err)
		}
		cSpaceTodo := New(h, WithOriginCollaborators(
			nil, nil, nil, nil, nil, nil,
			func(context.Context) error { return nil },
			func() *todobook.Book { return tbWithSpaceTodo },
			nil, nil,
		))
		if _, todoSpace, _, err := cSpaceTodo.originPolicy(ctx, "s-user"); err != nil || todoSpace != "health" {
			t.Fatalf("originPolicy with spaced todo = space:%q err:%v, want health/nil", todoSpace, err)
		}

		// 13. originRecord with empty session fails closed without touching collaborators.
		if g, _, _, u, w, _ := cWait.originRecord(ctx, "", nil); !g || !u || !w {
			t.Fatalf("originRecord(\"\") = guest:%v untrusted:%v waiting:%v, want all true", g, u, w)
		}

		// 14. originRecord with extension/LarkAgent origin fails closed as untrusted.
		if _, err := ob.Note(ctx, "s-ext", origins.New("m1", conversationhistory.OriginExtension, "")); err != nil {
			t.Fatal(err)
		}
		if g, _, _, u, _, _ := cWait.originRecord(ctx, "s-ext", nil); g || !u {
			t.Fatalf("originRecord(extension) = guest:%v untrusted:%v, want false/true", g, u)
		}
	})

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
