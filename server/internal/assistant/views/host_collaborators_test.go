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
	"github.com/nwverse/persona/server/internal/i18n"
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

func (failClosedViewsHost) PageCallerBlock(context.Context, string, string, bool, bool) PageCallerGuard {
	return PageCallerAllowed
}
func (failClosedViewsHost) PageOwnerSpaceHidden(_ context.Context, callerSpace, ownerRef string) bool {
	return ownerRef == "private-conv" && callerSpace != "health"
}
func (failClosedViewsHost) RedactPageAlert(_ context.Context, _ i18n.Lang, _, title, body string) (string, string) {
	return title, body
}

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
// WithMainChat, WithViewSettings, WithConversationDelivery, WithSidebar, WithCallerSpace, nil Options) must never
// panic and must strictly fail closed / degrade safely.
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
			WithViewSettings(nil),
			WithConversationDelivery(nil, nil, nil, nil),
			WithSidebar(nil),
			WithCallerSpace(nil),
		}},
		{name: "nil_returning_getters", opts: []Option{
			WithLogicalHistory(func() LogicalHistory { return nil }),
			WithOutboundGate(func() OutboundConfirmer { return nil }),
			WithTimelineSignals(nil, nil),
			WithMainChat(func(context.Context) (string, string) { return "", "" }),
			WithViewSettings(nil),
			WithConversationDelivery(nil, nil, nil, nil),
			WithSidebar(nil),
			WithCallerSpace(nil),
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

			// ViewSettings fails closed: dashboards off, timeline highlights off, empty zone (LogPageTaps falls back to UTC).
			if sv := c.viewSettings(ctx); sv.dashboardsOn() || sv.timelineHighlightsOn() || sv.zone() != "" {
				t.Fatalf("viewSettings = %+v, want zero SettingsView", sv)
			}
			if c.DashboardsOn(ctx) {
				t.Fatal("DashboardsOn must fail closed when ViewSettings is unwired")
			}
			if _, err := c.PageCallerOf(ctx, "server", "conv-1", false); err == nil || !strings.Contains(err.Error(), "Dashboards are off") {
				t.Fatalf("PageCallerOf without ViewSettings = %v, want dashboards-off refusal", err)
			}

			// ConversationDelivery fails closed on availability and sends, and treats events as a safe no-op.
			if err := c.conversationAvailable(ctx, "server", "conv-1"); !errors.Is(err, errConversationDeliveryUnavailable) {
				t.Fatalf("conversationAvailable = %v, want %v", err, errConversationDeliveryUnavailable)
			}
			c.conversationEvent(ctx, "conv-1", map[string]any{"type": "noop"})
			if err := c.prepareOwnerSend(ctx, "server", "conv-1", map[string]any{}, i18n.En, false); !errors.Is(err, errConversationDeliveryUnavailable) {
				t.Fatalf("prepareOwnerSend = %v, want %v", err, errConversationDeliveryUnavailable)
			}
			if _, err := c.ViewActionParams(ctx, db.AssistantViewActionRow{MachineID: "server", Conversation: "conv-1", Text: "hi"}); !errors.Is(err, errConversationDeliveryUnavailable) {
				t.Fatalf("ViewActionParams without delivery = %v, want %v", err, errConversationDeliveryUnavailable)
			}
			if _, err := c.PageTapParams(ctx, "server", "conv-1", &db.AssistantPageActionRow{Text: "hi"}); !errors.Is(err, errConversationDeliveryUnavailable) {
				t.Fatalf("PageTapParams without delivery = %v, want %v", err, errConversationDeliveryUnavailable)
			}
			if err := c.sendOnce(ctx, "server", map[string]any{}); !errors.Is(err, errConversationDeliveryUnavailable) {
				t.Fatalf("sendOnce = %v, want %v", err, errConversationDeliveryUnavailable)
			}

			// Sidebar fails closed with unavailable error.
			if err := c.showInSidebar(ctx, []string{"p:k"}); !errors.Is(err, errSidebarUnavailable) {
				t.Fatalf("showInSidebar = %v, want %v", err, errSidebarUnavailable)
			}
			if err := c.showPagesInSidebar(ctx, "pg_1"); !errors.Is(err, errSidebarUnavailable) {
				t.Fatalf("showPagesInSidebar = %v, want %v", err, errSidebarUnavailable)
			}

			// CallerSpace returns "" (no space claimed), keeping PageOwnerSpaceHidden fail-closed for private space pages.
			if got := c.agentCallerSpace(ctx, "server", "conv-1"); got != "" {
				t.Fatalf("agentCallerSpace = %q, want empty", got)
			}
			if !c.pageOwnerSpaceHidden(ctx, c.agentCallerSpace(ctx, "server", "conv-1"), &db.AssistantPageRow{
				OwnerKind: db.AssistantPageOwnerConversation, OwnerRef: "private-conv",
			}) {
				t.Fatal("private space page must remain hidden when CallerSpace is unwired")
			}

			// OutboundGate fails closed on dashboard mutation without touching storage (enable Dashboards via a separate
			// component so ToolPage reaches the OutboundGate check).
			cDash := New(h, append(opts, WithViewSettings(func(context.Context) SettingsView {
				return NewSettingsView(true, false, "UTC")
			}))...)
			if err := cDash.confirmOutboundOrErr(ctx, "server", "conv-1", "", "", PageToolName, "hi", "page create", json.RawMessage(`{}`), "the dashboard was not changed"); !errors.Is(err, errOutboundGateUnavailable) {
				t.Fatalf("confirmOutboundOrErr = %v, want %v", err, errOutboundGateUnavailable)
			}
			if _, err := cDash.ToolPage(ctx, "server", "conv-1", json.RawMessage(`{"action":"create","title":"T","view":{"fallback":"T","sections":[]}}`)); !errors.Is(err, errOutboundGateUnavailable) {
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
			if m, s := cDash.mainChat(ctx); m != "" || s != "" {
				t.Fatalf("mainChat = (%q, %q), want empty", m, s)
			}
			caller, err := cDash.PageCallerOf(ctx, "server", "conv-1", false)
			if err != nil || caller.main || caller.space != "" {
				t.Fatalf("PageCallerOf = (%+v, %v), want main=false space=\"\"", caller, err)
			}
			d := cDash.sendPageTap(ctx, &db.AssistantPageRow{OwnerKind: db.AssistantPageOwnerMain}, &db.AssistantPageActionRow{}, db.AssistantPageDelivery{Status: db.AssistantPageTapPending})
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

	var (
		availCalls   int
		eventConv    string
		preparePreem bool
		sendMachine  string
		sidebarKeys  []string
		callerSpace  string
	)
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
		WithViewSettings(func(context.Context) SettingsView {
			return NewSettingsView(true, true, "Asia/Tokyo")
		}),
		WithConversationDelivery(
			func(_ context.Context, machine, id string) error {
				availCalls++
				if machine == "server" && id == "s1" {
					return nil
				}
				return errors.New("gone")
			},
			func(_ context.Context, conversation string, _ any) {
				eventConv = conversation
			},
			func(_ context.Context, _, _ string, params map[string]any, _ i18n.Lang, preempt bool) error {
				preparePreem = preempt
				params["prepared"] = true
				return nil
			},
			func(_ context.Context, machine string, _ map[string]any) error {
				sendMachine = machine
				return nil
			},
		),
		WithSidebar(func(_ context.Context, keys []string) error {
			sidebarKeys = append([]string(nil), keys...)
			return nil
		}),
		WithCallerSpace(func(_ context.Context, machine, self string) string {
			callerSpace = machine + "/" + self
			return "health"
		}),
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
	if sv := c.viewSettings(ctx); !sv.dashboardsOn() || !sv.timelineHighlightsOn() || sv.zone() != "Asia/Tokyo" {
		t.Fatalf("viewSettings = %+v, want dashboards+highlights+Asia/Tokyo", sv)
	}
	if err := c.conversationAvailable(ctx, "server", "s1"); err != nil || availCalls != 1 {
		t.Fatalf("conversationAvailable = %v (calls=%d)", err, availCalls)
	}
	c.conversationEvent(ctx, "s1", "ev")
	if eventConv != "s1" {
		t.Fatalf("conversationEvent saw %q, want s1", eventConv)
	}
	params := map[string]any{}
	if err := c.prepareOwnerSend(ctx, "server", "s1", params, i18n.En, true); err != nil || !preparePreem || params["prepared"] != true {
		t.Fatalf("prepareOwnerSend = %v preempt=%v params=%+v", err, preparePreem, params)
	}
	if err := c.sendOnce(ctx, "server", params); err != nil || sendMachine != "server" {
		t.Fatalf("sendOnce = %v machine=%q", err, sendMachine)
	}
	if err := c.showInSidebar(ctx, []string{"p:a", "p:b"}); err != nil || len(sidebarKeys) != 2 || sidebarKeys[0] != "p:a" || sidebarKeys[1] != "p:b" {
		t.Fatalf("showInSidebar = %v keys=%v", err, sidebarKeys)
	}
	if got := c.agentCallerSpace(ctx, "server", "s1"); got != "health" || callerSpace != "server/s1" {
		t.Fatalf("agentCallerSpace = %q (seen %q), want health", got, callerSpace)
	}
}
