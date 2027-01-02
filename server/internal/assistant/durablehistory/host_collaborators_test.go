package durablehistory

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()

	variants := []struct {
		name string
		comp func(t *testing.T) *Component
	}{
		{
			name: "nil_component",
			comp: func(*testing.T) *Component { return nil },
		},
		{
			name: "omitted_options",
			comp: func(t *testing.T) *Component { return New(fakeHost{platformtest.NewBase(t)}) },
		},
		{
			name: "nil_option_and_nil_callbacks",
			comp: func(t *testing.T) *Component {
				return New(
					fakeHost{platformtest.NewBase(t)},
					nil,
					WithAvailability(nil, nil, nil),
					WithFleetSessions(nil, nil),
					WithLogicalHistory(nil, nil),
					WithMachineIdentity(nil, nil),
				)
			},
		},
		{
			name: "nil_returning_shadows",
			comp: func(t *testing.T) *Component {
				return New(
					fakeHost{platformtest.NewBase(t)},
					WithAvailability(nil, nil, func(context.Context) func(string, string) bool { return nil }),
				)
			},
		},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.comp(t)

			if err := c.conversationAvailable(ctx, "pc", "s1"); !errors.Is(err, errConversationAvailabilityUnavailable) {
				t.Fatalf("conversationAvailable = %v, want %v", err, errConversationAvailabilityUnavailable)
			}
			if c.eligible(ctx, "pc", "s1") {
				t.Fatal("eligible = true, want false")
			}
			shadowed := c.shadows(ctx)
			if shadowed == nil {
				t.Fatal("shadows returned nil predicate")
			}
			if !shadowed("pc", "s1") {
				t.Fatal("shadows(\"pc\", \"s1\") = false, want fail-closed true")
			}
			if sess, ok := c.listedSession(ctx, "pc", "s1"); ok || sess.SessionID != "" {
				t.Fatalf("listedSession = %+v, %v; want zero, false", sess, ok)
			}
			if list, ok := c.listedSessions(ctx, "pc"); ok || len(list) != 0 {
				t.Fatalf("listedSessions = %+v, %v; want nil, false", list, ok)
			}
			if conv, err := c.logicalConversation(ctx, "pc", "s1"); conv != nil || !errors.Is(err, errLogicalHistoryUnavailable) {
				t.Fatalf("logicalConversation = %+v, %v; want nil, %v", conv, err, errLogicalHistoryUnavailable)
			}
			if err := c.observeLogical(ctx, "pc", "s1", "h0", "h1", 2, 1); !errors.Is(err, errLogicalHistoryUnavailable) {
				t.Fatalf("observeLogical = %v, want %v", err, errLogicalHistoryUnavailable)
			}
			if got := c.physicalAliases("pc"); !slices.Equal(got, []string{"pc"}) {
				t.Fatalf("physicalAliases(\"pc\") = %v, want [pc]", got)
			}
			if got := c.physicalAliases(""); len(got) != 0 {
				t.Fatalf("physicalAliases(\"\") = %v, want empty", got)
			}
			if !c.sameMachine("pc", "pc") || c.sameMachine("pc", "mac") || c.sameMachine("", "") {
				t.Fatal("sameMachine fallback did not enforce strict non-empty equality")
			}
		})
	}

	// End-to-end fail-closed check: Answer and Remember refuse reads/writes when availability is unwired.
	t.Run("answer_and_remember_refuse_without_availability", func(t *testing.T) {
		base := platformtest.NewBase(t)
		st := newPageStore()
		base.SetStore(st)
		base.SetDevices(assistantwire.Device{ID: "pc", Online: true, Reachable: true})
		seedDeltaHistory(t, st, deltaItems(2), 10)

		c := New(fakeHost{base})
		raw, _ := json.Marshal(Params{SessionID: "s1", Turns: 1, LazyImages: true})
		out, handled, err := c.Answer(ctx, "pc", assistantwire.DeviceSessionItems, raw)
		if !handled || out != nil || !errors.Is(err, errConversationAvailabilityUnavailable) {
			t.Fatalf("Answer without availability = (%s, %v, %v), want (nil, true, %v)", out, handled, err, errConversationAvailabilityUnavailable)
		}

		to := 2
		if err := c.Remember(ctx, st, "pc", "s1", nil, Params{SessionID: "s1"}, Page{
			History: "h1",
			ToSeq:   &to,
			Items:   deltaItems(2),
		}, 10); !errors.Is(err, errConversationAvailabilityUnavailable) {
			t.Fatalf("Remember without availability = %v, want %v", err, errConversationAvailabilityUnavailable)
		}
	})

	// End-to-end fail-closed check: Sweep skips sessions when logical lookup or shadows are unwired.
	t.Run("sweep_skips_when_logical_unwired", func(t *testing.T) {
		base := platformtest.NewBase(t)
		st := newPageStore()
		base.SetStore(st)
		base.SetDevices(assistantwire.Device{ID: "pc", Online: true, Reachable: true})
		var nodeCalls int
		base.HandleCalls(func(context.Context, string, string, any) (any, error) {
			nodeCalls++
			return nil, errors.New("should not call node")
		})
		sess := proto.Session{MachineID: "pc", SessionID: "s1", Assistant: true, Rev: 5}
		c := New(
			fakeHost{base},
			WithAvailability(
				func(context.Context, string, string) error { return nil },
				func(context.Context, string, string) bool { return true },
				func(context.Context) func(string, string) bool { return func(string, string) bool { return false } },
			),
			WithFleetSessions(
				func(context.Context, string, string) (proto.Session, bool) { return sess, true },
				func(context.Context, string) ([]proto.Session, bool) { return []proto.Session{sess}, true },
			),
		)
		c.history.quiet.next = map[string]time.Time{"pc": c.historyNow().Add(time.Hour)}
		c.Sweep(ctx, st)
		if nodeCalls != 0 {
			t.Fatalf("Sweep called node %d times despite unwired LogicalConversation", nodeCalls)
		}
	})
}

func TestWiredCollaboratorsDelegateDirectly(t *testing.T) {
	ctx := t.Context()
	wantErr := errors.New("deleted")
	wantSess := proto.Session{MachineID: "pc", SessionID: "s1", Assistant: true, Rev: 42}
	wantConv := &db.LogicalConversation{
		MachineID: "pc",
		SessionID: "s1",
		Segments:  []logwire.Segment{{MachineID: "pc-old", SessionID: "s1", State: "active"}},
	}

	var observed struct {
		machine, sid, prev, hist string
		end                      int
		rev                      int64
	}
	c := New(
		fakeHost{platformtest.NewBase(t)},
		WithAvailability(
			func(_ context.Context, m, id string) error {
				if m == "pc" && id == "gone" {
					return wantErr
				}
				return nil
			},
			func(_ context.Context, m, sid string) bool { return m == "pc" && sid == "s1" },
			func(context.Context) func(string, string) bool {
				return func(m, sid string) bool { return m == "pc" && sid == "shadowed" }
			},
		),
		WithFleetSessions(
			func(_ context.Context, m, sid string) (proto.Session, bool) {
				if m == "pc" && sid == "s1" {
					return wantSess, true
				}
				return proto.Session{}, false
			},
			func(_ context.Context, m string) ([]proto.Session, bool) {
				if m == "pc" {
					return []proto.Session{wantSess}, true
				}
				return nil, false
			},
		),
		WithLogicalHistory(
			func(_ context.Context, m, sid string) (*db.LogicalConversation, error) {
				if m == "pc" && sid == "s1" {
					return wantConv, nil
				}
				return nil, nil
			},
			func(_ context.Context, m, sid, prev, hist string, end int, rev int64) error {
				observed.machine, observed.sid, observed.prev, observed.hist, observed.end, observed.rev = m, sid, prev, hist, end, rev
				return nil
			},
		),
		WithMachineIdentity(
			func(m string) []string { return []string{m, m + "-old"} },
			func(a, b string) bool { return a == b || (a == "pc" && b == "pc-old") || (a == "pc-old" && b == "pc") },
		),
	)

	if err := c.conversationAvailable(ctx, "pc", "gone"); !errors.Is(err, wantErr) {
		t.Fatalf("conversationAvailable(gone) = %v, want %v", err, wantErr)
	}
	if err := c.conversationAvailable(ctx, "pc", "s1"); err != nil {
		t.Fatalf("conversationAvailable(s1) = %v, want nil", err)
	}
	if !c.eligible(ctx, "pc", "s1") || c.eligible(ctx, "pc", "other") {
		t.Fatal("eligible did not delegate")
	}
	sh := c.shadows(ctx)
	if !sh("pc", "shadowed") || sh("pc", "s1") {
		t.Fatal("shadows did not delegate")
	}
	if got, ok := c.listedSession(ctx, "pc", "s1"); !ok || got.Rev != 42 {
		t.Fatalf("listedSession = %+v, %v", got, ok)
	}
	if list, ok := c.listedSessions(ctx, "pc"); !ok || len(list) != 1 || list[0].SessionID != "s1" {
		t.Fatalf("listedSessions = %+v, %v", list, ok)
	}
	if got, err := c.logicalConversation(ctx, "pc", "s1"); err != nil || got != wantConv {
		t.Fatalf("logicalConversation = %+v, %v", got, err)
	}
	if err := c.observeLogical(ctx, "pc", "s1", "h0", "h1", 9, 42); err != nil {
		t.Fatalf("observeLogical = %v", err)
	}
	if observed.machine != "pc" || observed.sid != "s1" || observed.prev != "h0" || observed.hist != "h1" || observed.end != 9 || observed.rev != 42 {
		t.Fatalf("observeLogical saw %+v", observed)
	}
	if got := c.physicalAliases("pc"); !slices.Equal(got, []string{"pc", "pc-old"}) {
		t.Fatalf("physicalAliases = %v, want [pc pc-old]", got)
	}
	if !c.sameMachine("pc", "pc-old") || c.sameMachine("pc", "other") {
		t.Fatal("sameMachine did not delegate")
	}
}
