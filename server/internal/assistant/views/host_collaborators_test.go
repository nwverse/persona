package views

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type failClosedPageStore struct {
	platform.Store
	PageStore
}

func (failClosedPageStore) Setting(context.Context, string, any) (bool, error) { return false, nil }

type wiredLogicalStore struct {
	failClosedPageStore
	ports.LogicalConversationStore
}

type failClosedViewsHost struct {
	*fakeHub
	store platform.Store
}

func (h failClosedViewsHost) Store() platform.Store { return h.store }

func (failClosedViewsHost) ViewSettings(context.Context) SettingsView {
	return NewSettingsView(true, true, "UTC")
}
func (failClosedViewsHost) PageCallerBlock(context.Context, string, string, bool, bool) PageCallerGuard {
	return PageCallerAllowed
}
func (failClosedViewsHost) AgentCallerSpace(context.Context, string, string) string { return "" }

type stubFailClosedRoutines struct{ PageRoutines }

func (stubFailClosedRoutines) Of(context.Context, string, string) (string, string, bool, error) {
	return "", "", false, nil
}
func (stubFailClosedRoutines) RoutineConversation(context.Context, string, string) (bool, error) {
	return false, nil
}

type aliasPhysicalDevices struct {
	ports.Devices
	aliases map[string]string
}

func (d aliasPhysicalDevices) Canonical(id string) string {
	if c, ok := d.aliases[id]; ok {
		return c
	}
	return id
}

type stubLogicalHistory struct {
	canonical map[string]string
	phys      ports.Devices
	pageItems []proto.Item
	pageMore  bool
	pageErr   error
	pageCalls int
}

func (s *stubLogicalHistory) Page(_ context.Context, _ ports.LogicalConversationStore, _ *db.LogicalConversation, _ durablehistory.Params) (durablehistory.Page, error) {
	s.pageCalls++
	var more *bool
	if s.pageMore {
		t := true
		more = &t
	}
	return durablehistory.Page{Items: s.pageItems, HasMore: more}, s.pageErr
}

func (s *stubLogicalHistory) CanonicalMachine(machine string) string {
	if c, ok := s.canonical[machine]; ok {
		return c
	}
	return machine
}

func (s *stubLogicalHistory) PhysicalDevices() ports.Devices { return s.phys }

type stubOutboundGate struct {
	allowed bool
	outcome string
	err     error
	calls   int
}

func (g *stubOutboundGate) ConfirmTo(_ context.Context, _, _, _, _ string, _ bool, _, _, _ string, _ json.RawMessage) (bool, string, error) {
	g.calls++
	return g.allowed, g.outcome, g.err
}

// Missing or nil-returning construction collaborators (WithLogicalHistory, WithOutboundGate, WithTimelineSignals,
// WithMainChat, nil Options) must never panic and must strictly fail closed / degrade safely.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()

	cases := []struct {
		name string
		opts []Option
	}{
		{name: "omitted", opts: []Option{nil}},
		{name: "explicit_nil_funcs", opts: []Option{
			WithLogicalHistory(nil),
			WithOutboundGate(nil),
			WithTimelineSignals(nil, nil),
			WithMainChat(nil),
		}},
		{name: "nil_returning_getters", opts: []Option{
			WithLogicalHistory(func() LogicalHistory { return nil }),
			WithOutboundGate(func() OutboundConfirmer { return nil }),
			WithTimelineSignals(nil, nil),
			WithMainChat(func(context.Context) (string, string) { return "", "" }),
		}},
		{name: "logical_history_with_nil_physical_devices", opts: []Option{
			WithLogicalHistory(func() LogicalHistory { return &stubLogicalHistory{phys: nil} }),
			WithOutboundGate(func() OutboundConfirmer { return nil }),
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFakeHub().withMachine()
			fh.base.SetSessions("server", proto.Session{SessionID: "conv-1", Assistant: true})
			h := failClosedViewsHost{fakeHub: fh, store: failClosedPageStore{}}
			opts := append([]Option{
				WithAssistantID(func() string { return "" }),
				WithPageRoutines(func() PageRoutines { return stubFailClosedRoutines{} }),
			}, tc.opts...)
			c := New(h, opts...)

			// LogicalHistory fallbacks: canonicalMachine keeps machine as-is; sameMachine rejects empty and uses exact match.
			if got := c.canonicalMachine("alias-1"); got != "alias-1" {
				t.Fatalf("canonicalMachine = %q, want alias-1", got)
			}
			if c.sameMachine("", "") || c.sameMachine("server", "") || c.sameMachine("", "server") {
				t.Fatal("sameMachine must return false for empty machine ids")
			}
			if !c.sameMachine("server", "server") || c.sameMachine("server", "other") {
				t.Fatal("sameMachine fallback must compare exact non-empty machine ids")
			}

			// LogicalTimelinePage degrades safely to empty with no panic.
			items, hasMore, err := c.logicalTimelinePage(ctx, &db.LogicalConversation{SessionID: "conv-1"}, nil, 10)
			if err != nil || hasMore || len(items) != 0 {
				t.Fatalf("logicalTimelinePage = (%d, %v, %v), want (0, false, nil)", len(items), hasMore, err)
			}

			// OutboundGate fails closed on dashboard mutation without touching storage.
			if err := c.confirmOutboundOrErr(ctx, "server", "conv-1", "", "", PageToolName, "hi", "page create", json.RawMessage(`{}`), "the dashboard was not changed"); !errors.Is(err, errOutboundGateUnavailable) {
				t.Fatalf("confirmOutboundOrErr = %v, want %v", err, errOutboundGateUnavailable)
			}
			if _, err := c.ToolPage(ctx, "server", "conv-1", json.RawMessage(`{"action":"create","title":"T","view":{"fallback":"T","sections":[]}}`)); !errors.Is(err, errOutboundGateUnavailable) {
				t.Fatalf("ToolPage(create) without outbound gate = %v, want %v", err, errOutboundGateUnavailable)
			}

			// TimelineSignals degrade safely to empty without panic.
			if got := c.pendingInteractionsForSession("server", "conv-1"); len(got) != 0 {
				t.Fatalf("pendingInteractionsForSession = %+v, want empty", got)
			}
			if got := c.openTaskPlansForSession(ctx, "conv-1"); len(got) != 0 {
				t.Fatalf("openTaskPlansForSession = %+v, want empty", got)
			}
			rawIndex := json.RawMessage(`{"history":"h1","inputs":[{"id":"u1#0","seq":1,"text":"hi"}]}`)
			if got := c.OverlayTimelineHighlights(ctx, "server", "conv-1", rawIndex); len(got) == 0 {
				t.Fatal("OverlayTimelineHighlights returned empty payload")
			}

			// MainChat fails closed: no conversation is mistaken for main, and main tap delivery fails cleanly.
			if m, s := c.mainChat(ctx); m != "" || s != "" {
				t.Fatalf("mainChat = (%q, %q), want empty", m, s)
			}
			caller, err := c.PageCallerOf(ctx, "server", "conv-1", false)
			if err != nil || caller.main {
				t.Fatalf("PageCallerOf = (%+v, %v), want main=false", caller, err)
			}
			d := c.sendPageTap(ctx, &db.AssistantPageRow{OwnerKind: db.AssistantPageOwnerMain}, &db.AssistantPageActionRow{}, db.AssistantPageDelivery{Status: db.AssistantPageTapPending})
			if d.Status != db.AssistantPageTapFailed || d.Error != "no main conversation" {
				t.Fatalf("sendPageTap(main) without MainChat = %+v, want failed/no main conversation", d)
			}
		})
	}
}

func TestWiredCollaboratorsDelegateDirectly(t *testing.T) {
	ctx := t.Context()
	lh := &stubLogicalHistory{
		canonical: map[string]string{"alias-a": "logical-root"},
		phys:      aliasPhysicalDevices{aliases: map[string]string{"alias-a": "phys-1", "alias-b": "phys-1"}},
		pageItems: []proto.Item{{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"}},
		pageMore:  true,
	}
	gate := &stubOutboundGate{allowed: false, outcome: "declined"}
	pending := []proto.Interaction{{ID: "ix_1", ToolUseID: "tu_1"}}
	planTime := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)

	c := New(failClosedViewsHost{fakeHub: newFakeHub().withMachine(), store: wiredLogicalStore{}},
		WithLogicalHistory(func() LogicalHistory { return lh }),
		WithOutboundGate(func() OutboundConfirmer { return gate }),
		WithTimelineSignals(
			func(machine, session string) []proto.Interaction {
				if machine == "server" && session == "s1" {
					return pending
				}
				return nil
			},
			func(_ context.Context, session string) []time.Time {
				if session == "s1" {
					return []time.Time{planTime}
				}
				return nil
			},
		),
		WithMainChat(func(context.Context) (string, string) { return "phys-1", "main-1" }),
	)

	if got := c.canonicalMachine("alias-a"); got != "logical-root" {
		t.Fatalf("canonicalMachine = %q, want logical-root", got)
	}
	if !c.sameMachine("alias-a", "alias-b") || c.sameMachine("alias-a", "other") {
		t.Fatal("sameMachine did not delegate to PhysicalDevices")
	}
	if items, hasMore, err := c.logicalTimelinePage(ctx, &db.LogicalConversation{SessionID: "s1"}, nil, 10); err != nil || !hasMore || len(items) != 1 || items[0].ID != "u1#0" || lh.pageCalls != 1 {
		t.Fatalf("logicalTimelinePage = (%+v, %v, %v, calls=%d)", items, hasMore, err, lh.pageCalls)
	}
	if err := c.confirmOutboundOrErr(ctx, "server", "s1", "", "", PageToolName, "x", "summary", nil, "the dashboard was not changed"); err == nil || !strings.Contains(err.Error(), "the dashboard was not changed") || gate.calls != 1 {
		t.Fatalf("confirmOutboundOrErr declined = %v (calls=%d)", err, gate.calls)
	}
	gate.allowed = true
	if err := c.confirmOutboundOrErr(ctx, "server", "s1", "", "", PageToolName, "x", "summary", nil, "the dashboard was not changed"); err != nil || gate.calls != 2 {
		t.Fatalf("confirmOutboundOrErr allowed = %v (calls=%d)", err, gate.calls)
	}
	if got := c.pendingInteractionsForSession("server", "s1"); len(got) != 1 || got[0].ID != "ix_1" {
		t.Fatalf("pendingInteractionsForSession = %+v", got)
	}
	if got := c.openTaskPlansForSession(ctx, "s1"); len(got) != 1 || !got[0].Equal(planTime) {
		t.Fatalf("openTaskPlansForSession = %+v", got)
	}
	if m, s := c.mainChat(ctx); m != "phys-1" || s != "main-1" {
		t.Fatalf("mainChat = (%q, %q), want (phys-1, main-1)", m, s)
	}
}
