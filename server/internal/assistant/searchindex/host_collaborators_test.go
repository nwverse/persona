package searchindex

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type panicOnNilLocker struct {
	mu sync.Mutex
}

func (l *panicOnNilLocker) Lock()   { l.mu.Lock() }
func (l *panicOnNilLocker) Unlock() { l.mu.Unlock() }

type trackingLocker struct {
	locks   atomic.Int32
	unlocks atomic.Int32
	mu      sync.Mutex
}

func (l *trackingLocker) Lock() {
	l.mu.Lock()
	l.locks.Add(1)
}

func (l *trackingLocker) Unlock() {
	l.unlocks.Add(1)
	l.mu.Unlock()
}

// TestNilCollaboratorsFailClosed verifies that nil/zero Component, nil/typed-nil Host, omitted Options, explicit nil
// Options/callbacks, and nil/typed-nil DeletionFence returns never panic and fail closed for every deletion,
// availability, and security boundary.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()

	var typedNilHost *fakeHost
	var typedNilLocker *panicOnNilLocker

	variants := []struct {
		name string
		comp func(t *testing.T) *Component
	}{
		{
			name: "nil_component",
			comp: func(*testing.T) *Component { return nil },
		},
		{
			name: "zero_component",
			comp: func(*testing.T) *Component { return &Component{} },
		},
		{
			name: "nil_host_omitted_options",
			comp: func(*testing.T) *Component { return New(nil) },
		},
		{
			name: "typed_nil_host_normalized",
			comp: func(*testing.T) *Component { return New(typedNilHost) },
		},
		{
			name: "omitted_options",
			comp: func(t *testing.T) *Component { return New(platformtest.NewBase(t)) },
		},
		{
			name: "explicit_nil_option_and_nil_callbacks",
			comp: func(t *testing.T) *Component {
				return New(
					platformtest.NewBase(t),
					nil,
					WithDeletionGate(nil, nil, nil, nil),
					WithConversations(nil, nil),
					WithIndexPolicy(nil, nil),
				)
			},
		},
		{
			name: "nil_returning_deletion_fence",
			comp: func(t *testing.T) *Component {
				return New(
					platformtest.NewBase(t),
					WithDeletionGate(nil, nil, func() sync.Locker { return nil }, nil),
				)
			},
		},
		{
			name: "typed_nil_returning_deletion_fence",
			comp: func(t *testing.T) *Component {
				return New(
					platformtest.NewBase(t),
					WithDeletionGate(nil, nil, func() sync.Locker { return typedNilLocker }, nil),
				)
			},
		},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.comp(t)

			if tc.name == "typed_nil_host_normalized" && c.host != nil {
				t.Fatal("typed-nil Host was not normalized to nil")
			}

			// Fail-closed availability: never returns nil.
			if err := c.conversationAvailable(ctx, "pc", "s1"); !errors.Is(err, errConversationAvailabilityUnavailable) {
				t.Fatalf("conversationAvailable = %v, want %v", err, errConversationAvailabilityUnavailable)
			}

			// Fail-closed deletion check: conservatively deleted + error.
			if deleted, err := c.conversationDeleted(ctx, "pc", "s1"); !deleted || !errors.Is(err, errConversationDeletionUnavailable) {
				t.Fatalf("conversationDeleted = (%v, %v), want (true, %v)", deleted, err, errConversationDeletionUnavailable)
			}

			// Fail-closed deletion ledger: unwired predicate conservatively marks everything deleted (never nil).
			ledger := c.deletionLedger(ctx)
			if ledger == nil {
				t.Fatal("deletionLedger returned nil when unwired")
			}
			if !ledger("pc", "s1") {
				t.Fatal("unwired deletionLedger(\"pc\", \"s1\") = false, want fail-closed true")
			}

			// DeletionFence: always returns a real, usable sync.Locker and never panics under concurrent lock/unlock.
			fence := c.deletionFence()
			if fence == nil {
				t.Fatal("deletionFence returned nil")
			}
			var wg sync.WaitGroup
			for range 4 {
				wg.Go(func() {
					l := c.deletionFence()
					l.Lock()
					l.Unlock()
				})
			}
			wg.Wait()

			// StoreDurable defaults to false; Conversations / MachineID / OwnerLines degrade safely.
			if c.storeDurable() {
				t.Fatal("storeDurable = true, want false")
			}
			if list, main := c.conversations(ctx); list != nil || main != "" {
				t.Fatalf("conversations = (%v, %q), want (nil, \"\")", list, main)
			}
			if mid := c.machineID(ctx); mid != "" {
				t.Fatalf("machineID = %q, want \"\"", mid)
			}
			c.ownerLines(ctx, proto.Session{MachineID: "pc", SessionID: "s1"}, nil, nil)

			// Nil-safe host accessors never panic even on nil/zero Component or nil/typed-nil Host.
			c.hostLogf("probe %s", tc.name)
			_ = c.hostHello(ctx)
			if c == nil || c.host == nil {
				if c.hostStore() != nil {
					t.Fatal("hostStore != nil on nil host")
				}
				if err := c.hostCall(ctx, "pc", "session.items", nil, nil); !errors.Is(err, errHostUnavailable) {
					t.Fatalf("hostCall on nil host = %v, want %v", err, errHostUnavailable)
				}
				c.Routes()
				c.RoutesOn(nil)
			}
		})
	}

	t.Run("end_to_end_fail_closed_refuses_writes_cursors_and_answers", func(t *testing.T) {
		base := platformtest.NewBase(t)
		st := newMemIndexStore()
		c := New(base)
		c.UseIndexFakes(func(context.Context, string, string, int) (searchPage, error) {
			t.Fatal("searchFetch should not be called when ConversationAvailable is unwired")
			return searchPage{}, nil
		}, st)

		// Unwired ConversationAvailable blocks reads/writes before any fetch or DB write.
		sess := proto.Session{MachineID: "server", SessionID: "deleted-chat", Title: "Secret", Assistant: true, Rev: 1}
		if _, done, err := c.searchRead(ctx, st, sess, searchCursor{}, false); done || !errors.Is(err, errConversationAvailabilityUnavailable) {
			t.Fatalf("searchRead without availability = (done=%v, err=%v), want (false, %v)", done, err, errConversationAvailabilityUnavailable)
		}
		if rows := st.rows(true, "deleted-chat"); len(rows) != 0 {
			t.Fatalf("searchRead wrote rows without availability: %+v", rows)
		}

		// Unwired DeletionLedger treats existing cursor keys as deleted so sweeps drop them instead of leaking.
		keys := []searchKey{{machine: "server", session: "deleted-chat"}}
		deletedKeys := c.deletedSearchKeys(ctx, keys)
		if !deletedKeys[keys[0]] {
			t.Fatalf("deletedSearchKeys without ledger = %v, want key marked deleted", deletedKeys)
		}

		// Unwired ConversationDeleted refuses writeSearchAnswer with an HTTP error instead of serving candidates.
		w := httptest.NewRecorder()
		c.writeSearchAnswer(ctx, w, searchAnswer{
			candidates: []proto.Session{sess},
			Results:    []searchResult{{MachineID: "server", SessionID: "deleted-chat", Title: "Secret", TitleMatch: true}},
		})
		if w.Code == http.StatusOK {
			t.Fatalf("writeSearchAnswer without ConversationDeleted returned 200: %s", w.Body.String())
		}
	})

	t.Run("typed_nil_host_sweep_and_drop_do_not_panic", func(t *testing.T) {
		var h *fakeHost
		c := New(h)
		if next := c.searchSweep(ctx); next != searchRetryAfter {
			t.Fatalf("searchSweep on typed-nil host = %v, want %v", next, searchRetryAfter)
		}
		if err := c.Drop(ctx, "server", "s1"); err != nil {
			t.Fatalf("Drop on typed-nil host = %v, want nil", err)
		}
		if list, main := c.Conversations(ctx); len(list) != 0 || main != "" {
			t.Fatalf("Conversations on typed-nil host = (%v, %q), want empty", list, main)
		}
	})
}

// TestWiredCollaboratorsDelegateDirectly verifies that all 8 collaborators wired via WithDeletionGate,
// WithConversations, and WithIndexPolicy delegate directly with exact arguments and return values, including the
// intentional nil-returning DeletionLedger snapshot contract when nothing is deleted.
func TestWiredCollaboratorsDelegateDirectly(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	base.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{Machines: []string{"mac-1"}}})

	var (
		availMachine, availID string
		delMachine, delID     string
		ownerSess             proto.Session
		ownerRows             []db.SearchItemRow
		ownerItems            []proto.Item
		ledgerCalls           int
		ledgerReturnNil       bool
		durable               bool
	)
	fence := &trackingLocker{}
	availErr := errors.New("avail-sentinel")
	delErr := errors.New("del-sentinel")
	sessions := []proto.Session{{SessionID: "chat-1", Title: "Trip", Assistant: true}}

	c := New(
		base,
		WithDeletionGate(
			func(_ context.Context, machine, id string) error {
				availMachine, availID = machine, id
				return availErr
			},
			func(_ context.Context, machine, id string) (bool, error) {
				delMachine, delID = machine, id
				return true, delErr
			},
			func() sync.Locker { return fence },
			func(context.Context) func(string, string) bool {
				ledgerCalls++
				if ledgerReturnNil {
					return nil
				}
				return func(m, s string) bool { return m == "mac-1" && s == "gone" }
			},
		),
		WithConversations(
			func(context.Context) ([]proto.Session, string) { return slices.Clone(sessions), "main-1" },
			func(context.Context) string { return "mac-1" },
		),
		WithIndexPolicy(
			func() bool { return durable },
			func(_ context.Context, sess proto.Session, rows []db.SearchItemRow, items []proto.Item) {
				ownerSess, ownerRows, ownerItems = sess, rows, items
			},
		),
	)

	if err := c.conversationAvailable(ctx, "mac-1", "s1"); !errors.Is(err, availErr) || availMachine != "mac-1" || availID != "s1" {
		t.Fatalf("conversationAvailable = (%v, %q, %q), want (%v, mac-1, s1)", err, availMachine, availID, availErr)
	}
	if deleted, err := c.conversationDeleted(ctx, "mac-2", "s2"); !deleted || !errors.Is(err, delErr) || delMachine != "mac-2" || delID != "s2" {
		t.Fatalf("conversationDeleted = (%v, %v, %q, %q), want (true, %v, mac-2, s2)", deleted, err, delMachine, delID, delErr)
	}

	gotFence := c.deletionFence()
	if gotFence != fence {
		t.Fatalf("deletionFence returned %T, want wired trackingLocker", gotFence)
	}
	gotFence.Lock()
	gotFence.Unlock()
	if fence.locks.Load() != 1 || fence.unlocks.Load() != 1 {
		t.Fatalf("fence locks/unlocks = %d/%d, want 1/1", fence.locks.Load(), fence.unlocks.Load())
	}

	ledger := c.deletionLedger(ctx)
	if ledger == nil || !ledger("mac-1", "gone") || ledger("mac-1", "live") {
		t.Fatal("wired deletionLedger did not delegate")
	}
	ledgerReturnNil = true
	if got := c.deletionLedger(ctx); got != nil {
		t.Fatal("wired deletionLedger returning nil should preserve nil (nothing deleted) contract")
	}
	if ledgerCalls != 2 {
		t.Fatalf("ledgerCalls = %d, want 2", ledgerCalls)
	}

	gotList, gotMain := c.conversations(ctx)
	if len(gotList) != 1 || gotList[0].SessionID != "chat-1" || gotMain != "main-1" {
		t.Fatalf("conversations = (%+v, %q), want ([chat-1], main-1)", gotList, gotMain)
	}
	if got := c.machineID(ctx); got != "mac-1" {
		t.Fatalf("machineID = %q, want mac-1", got)
	}

	if c.storeDurable() {
		t.Fatal("storeDurable = true before toggle, want false")
	}
	durable = true
	if !c.storeDurable() {
		t.Fatal("storeDurable = false after toggle, want true")
	}

	wantSess := proto.Session{MachineID: "mac-1", SessionID: "chat-1"}
	wantRows := []db.SearchItemRow{{ItemID: "i1", Seq: 1, Body: "hello"}}
	wantItems := []proto.Item{{ID: "i1", Seq: 1, Text: "hello"}}
	c.ownerLines(ctx, wantSess, wantRows, wantItems)
	if ownerSess.SessionID != "chat-1" || len(ownerRows) != 1 || ownerRows[0].ItemID != "i1" || len(ownerItems) != 1 || ownerItems[0].ID != "i1" {
		t.Fatalf("ownerLines did not delegate: sess=%+v rows=%+v items=%+v", ownerSess, ownerRows, ownerItems)
	}

	if got := c.hostHello(ctx).Assistant.Machines; !slices.Equal(got, []string{"mac-1"}) {
		t.Fatalf("hostHello machines = %v, want [mac-1]", got)
	}
	if c.hostStore() == nil {
		t.Fatal("hostStore returned nil on non-nil FakeBase")
	}
}
