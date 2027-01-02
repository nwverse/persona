package undelivered

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, every conversation available, no hub, computers,
// supervisor choice, relay or logical switch behind it, and a record of what the book asked.
type fakeHost struct {
	*platformtest.FakeBase
	mu        *sync.Mutex // the book's lock, as New was handed it
	record    sync.Mutex
	claims    []bool // per ClaimSupervisorSettleLocked: whether the book's lock was held
	drained   []string
	gone      error // what ConversationAvailable says
	reactions []assistantwire.ConversationSent

	withOwnerRelayLater func(context.Context, string, string, string, map[string]any, bool) (func(bool), error)
	messageParams       func(context.Context, assistantwire.SendParams, bool) (map[string]any, error)
	hub                 ports.Hub
	computers           ports.Devices

	disabledMu      sync.Mutex
	conversationOff bool
	disabledChecks  int
}

func (h *fakeHost) ClaimSupervisorSettleLocked(KeptMessage) func(context.Context) {
	held := !h.mu.TryLock()
	if !held {
		h.mu.Unlock()
	}
	h.record.Lock()
	h.claims = append(h.claims, held)
	h.record.Unlock()
	return func(context.Context) {}
}

func (h *fakeHost) ConversationAvailable(context.Context, string, string) error { return h.gone }

// ConversationDisabled models a health-disabled conversation; each call counts one due evaluation in a pass.
func (h *fakeHost) ConversationDisabled(context.Context, string, string) bool {
	h.disabledMu.Lock()
	defer h.disabledMu.Unlock()
	h.disabledChecks++
	return h.conversationOff
}

func (h *fakeHost) setConversationDisabled(off bool) {
	h.disabledMu.Lock()
	h.conversationOff = off
	h.disabledMu.Unlock()
}

func (h *fakeHost) conversationDisabledChecks() int {
	h.disabledMu.Lock()
	defer h.disabledMu.Unlock()
	return h.disabledChecks
}

func (h *fakeHost) DrainQueued(machine string, id string) {
	h.record.Lock()
	h.drained = append(h.drained, machine+"/"+id)
	h.record.Unlock()
}

func (h *fakeHost) MarkSupervisorSettleKept(assistantwire.SessionRef, string, time.Time) {}

func (h *fakeHost) MessageParams(ctx context.Context, p assistantwire.SendParams, owner bool) (map[string]any, error) {
	if h.messageParams != nil {
		return h.messageParams(ctx, p, owner)
	}
	return p.Params, nil
}

func (h *fakeHost) ReapSupervisorSettles(time.Time) {}

func (h *fakeHost) SettleReaction(_ context.Context, r assistantwire.ConversationSent) {
	h.record.Lock()
	h.reactions = append(h.reactions, r)
	h.record.Unlock()
}

func (h *fakeHost) WithOwnerRelayLater(ctx context.Context, machine, sid, mid string, p map[string]any, allowNew bool) (func(bool), error) {
	if h.withOwnerRelayLater != nil {
		return h.withOwnerRelayLater(ctx, machine, sid, mid, p, allowNew)
	}
	return func(bool) {}, nil
}

// newBook is the kept messages on a fake Host and a MemStore, under a lock of the test's, as the root hands its own.
func newBook(t *testing.T) (*Component, *fakeHost) {
	base := platformtest.NewBase(t)
	base.SetHello(assistantwire.Hello{Locale: string(i18n.En)})
	h := &fakeHost{FakeBase: base, mu: new(sync.Mutex)}
	return New(h, h.mu, WithCollaborators(
		func() ports.Devices { return h.computers },
		func() ports.Hub { return h.hub },
		nil, nil, nil, nil,
	)), h
}

func keep(t *testing.T, c *Component, id, text string) proto.UndeliveredMessage {
	t.Helper()
	m, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": text, "client_msg_id": id, "live_snapshot": "not kept"}, Human: true})
	if err != nil {
		t.Fatalf("keep %s: %v", id, err)
	}
	return m
}

// New builds the kept messages on a fake Host alone, so the component's tests compile and run without the assistant's
// root package (docs/server/architecture.md "The assistant root package"), and serves its three routes there.
func TestNewTakesNoService(t *testing.T) {
	c, h := newBook(t)
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	c.Routes()
	want := []string{"POST /api/v1/assistant/conversations/{id}/undelivered/{msg}/retry",
		"DELETE /api/v1/assistant/conversations/{id}/undelivered/{msg}", assistantwire.RouteUndeliveredStopAndSend}
	if got := h.Patterns(); !slices.Equal(got, want) {
		t.Fatalf("routes %q, want %q", got, want)
	}
	if own := New(h, nil); own.undelivered.mu == nil || own.undelivered.mu == h.mu {
		t.Fatal("New without a lock must give the book one of its own")
	}
}

// A message is kept once with the app's own fields, shown waiting, saved, and read back by a book that starts again
// on the same store; a newer owner message to the conversation waits behind it.
func TestKeptOnceSavedAndAheadOfNewerOnes(t *testing.T) {
	c, h := newBook(t)
	if m := keep(t, c, "msg-1", "check the backup job"); m.State != proto.UndeliveredWaiting || m.Text != "check the backup job" || m.NextAt == nil {
		t.Fatalf("kept as %+v", m)
	}
	keep(t, c, "msg-1", "check the backup job")
	views, ok := c.Views(context.Background())
	if q := views["conv1"]; !ok || len(q) != 1 || q[0].Params["live_snapshot"] != nil || !c.HasWaiting("conv1") {
		t.Fatalf("kept %+v (%v): want one, with the app's own fields", q, ok)
	}
	if _, saved := h.MemStore().Raw(undeliveredKey); !saved {
		t.Fatal("the kept message is not saved")
	}
	again := New(h, new(sync.Mutex))
	if views, ok := again.Views(context.Background()); !ok || len(views["conv1"]) != 1 || views["conv1"][0].ID != "msg-1" {
		t.Fatalf("a book that starts again reads back %+v (%v)", views, ok)
	}
	newer := assistantwire.SendParams{MachineID: "server", SessionID: "conv1", Params: map[string]any{"text": "and then", "client_msg_id": "msg-2"}}
	if !c.KeepsBehind(context.Background(), newer) {
		t.Fatal("a newer owner message would overtake the kept one")
	}
	if c.KeepsBehind(context.Background(), assistantwire.SendParams{MachineID: "server", SessionID: "conv1", Params: map[string]any{"client_msg_id": "msg-3"}}) {
		t.Fatal("a message with neither words nor pictures waits behind kept ones")
	}
}

// A due message goes in under its own id, leaves the list, and the supervisor's choice waiting on it is claimed with
// the book's lock held: the lock New was handed, which the root's settle book takes too.
func TestKeptMessageGoesInAndIsClaimedUnderTheSharedLock(t *testing.T) {
	c, h := newBook(t)
	keep(t, c, "msg-1", "hello")
	var sent []map[string]any
	h.HandleCalls(func(_ context.Context, device, method string, params any) (any, error) {
		if method == assistantwire.DeviceSessionSend {
			sent = append(sent, params.(map[string]any))
		}
		return nil, nil
	})
	c.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if len(sent) != 1 || sent[0]["client_msg_id"] != "msg-1" || sent[0]["session_id"] != "conv1" || sent[0]["text"] != "hello" {
		t.Fatalf("sent %+v, want msg-1 once", sent)
	}
	if c.HasKept(context.Background(), "conv1", "msg-1") {
		t.Fatal("still kept after it went in")
	}
	h.record.Lock()
	defer h.record.Unlock()
	if !slices.Equal(h.claims, []bool{true}) {
		t.Fatalf("claims %v: want one, under the book's lock", h.claims)
	}
	if !slices.Equal(h.drained, []string{"server/conv1"}) {
		t.Fatalf("drained %v: the conversation's queue goes once nothing is kept ahead of it", h.drained)
	}
}

// TestNilCollaboratorsFailClosed locks down construction with no options, a nil option, WithCollaborators(all nil),
// and nil-returning getters: every collaborator access must be panic-free and fail closed (in particular, a kept
// message carrying a CredentialID must fail its revocation check rather than delivering when no hub is wired).
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()

	cases := []struct {
		name string
		make func(h *fakeHost) *Component
	}{
		{"no_options", func(h *fakeHost) *Component { return New(h, h.mu) }},
		{"nil_option", func(h *fakeHost) *Component { return New(h, h.mu, nil) }},
		{"all_nil_collaborators", func(h *fakeHost) *Component {
			return New(h, h.mu, WithCollaborators(nil, nil, nil, nil, nil, nil))
		}},
		{"nil_returning_getters", func(h *fakeHost) *Component {
			return New(h, h.mu, WithCollaborators(
				func() ports.Devices { return nil },
				func() ports.Hub { return nil },
				func() *relay.Ledger { return nil },
				nil, nil,
				nil,
			))
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := platformtest.NewBase(t)
			base.SetHello(assistantwire.Hello{Locale: string(i18n.En)})
			h := &fakeHost{FakeBase: base, mu: new(sync.Mutex)}
			c := tc.make(h)

			// AppLang localizes via platform.Base.Lang and i18n.Lang.Or.
			if got := c.appLang(ctx, "ja"); got != i18n.Ja {
				t.Fatalf("appLang(ja) = %q, want %q", got, i18n.Ja)
			}
			if got := c.appLang(ctx, ""); got != i18n.En {
				t.Fatalf("appLang('') = %q, want %q", got, i18n.En)
			}

			// Logical switch check fails closed (false) without store/logical collaborator.
			if c.logicalSwitchUnderWay(ctx, "server", "conv1") {
				t.Fatal("logicalSwitchUnderWay returned true with nil collaborators")
			}

			// Credential revocation check MUST fail closed when hub is nil and CredentialID is non-empty,
			// so deliverKept refuses to send without verifying revocation.
			sendCalls := 0
			h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
				if method == assistantwire.DeviceSessionSend {
					sendCalls++
				}
				return nil, nil
			})
			revoked, err := c.keptCredentialRevoked(ctx, "cred-1")
			if revoked || err == nil {
				t.Fatalf("keptCredentialRevoked(cred-1) = (%v, %v), want (false, non-nil error)", revoked, err)
			}
			doubt, _, err := c.deliverKept(ctx, KeptMessage{
				ID: "m-cred", Machine: "server", Session: "conv1",
				CredentialID: "cred-1", Human: true, Params: map[string]any{"text": "secret"},
			})
			if doubt || !errors.Is(err, errKeptCredentialCheck) {
				t.Fatalf("deliverKept with nil hub = (doubt=%v, err=%v), want errKeptCredentialCheck", doubt, err)
			}
			if sendCalls != 0 {
				t.Fatalf("deliverKept sent %d times despite missing hub credential check", sendCalls)
			}

			// A locally recorded revocation still reports revoked=true even with a nil hub.
			c.RecordRevocationOnly("cred-revoked")
			revoked, err = c.keptCredentialRevoked(ctx, "cred-revoked")
			if !revoked || err == nil {
				t.Fatalf("keptCredentialRevoked(cred-revoked) = (%v, %v), want (true, non-nil error)", revoked, err)
			}

			// Nil computers/relays/humanSends/logical collaborators are panic-free and return safe empty results.
			if _, _, ok := c.RetainedViews(ctx, nil); !ok {
				t.Fatal("RetainedViews failed with nil computers")
			}
			c.forgetOwnerRelayLater(ctx, "conv1", "msg-1")
			c.relayLaterOwnerOutcome(ctx, "conv1", "msg-1", true)
			c.voidHumanSend("conv1", "msg-1")

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodDelete, "/api/v1/assistant/conversations/conv1/undelivered/msg-1", nil)
			if c.logicalOwnerAction(rec, req, "conv1", "msg-1", false) {
				t.Fatal("logicalOwnerAction returned true with nil logical collaborator")
			}
			if c.heldAction(rec, req, "conv1", "msg-1", false) {
				t.Fatal("heldAction returned true with nil computers collaborator")
			}
		})
	}
}

// TestWiredVoidHumanSendClearsHumanSendsAndShareTurn verifies that the wired sharedelegation.HumanSends and
// sharedelegation.Book collaborators are both cleared when a kept message's credential is revoked after preparation.
func TestWiredVoidHumanSendClearsHumanSendsAndShareTurn(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	base.SetHello(assistantwire.Hello{Locale: string(i18n.En)})
	h := &fakeHost{FakeBase: base, mu: new(sync.Mutex)}
	var humanSends sharedelegation.HumanSends
	var shareTurns sharedelegation.Book
	humanSends.Note("conv1", "m-void", "hello owner")
	shareTurns.Set("conv1", "m-void", sharedelegation.NewTurnToken("tok-1", "iss-1", "sub-1"))

	c := New(h, h.mu, WithCollaborators(nil, func() ports.Hub { return activeCredentialHub{} }, nil, &humanSends, &shareTurns, nil))
	h.withOwnerRelayLater = func(context.Context, string, string, string, map[string]any, bool) (func(bool), error) {
		c.RecordRevocationOnly("cred-void")
		return func(bool) {}, nil
	}
	doubt, _, err := c.deliverKept(ctx, KeptMessage{
		ID: "m-void", Machine: "server", Session: "conv1",
		CredentialID: "cred-void", Human: true, Params: map[string]any{"text": "hello owner"},
	})
	if doubt || !errors.Is(err, errKeptSignedOut) {
		t.Fatalf("deliverKept = (doubt=%v, err=%v), want errKeptSignedOut", doubt, err)
	}
	if humanSends.Has("conv1", "m-void", "hello owner", false, "line-1") {
		t.Fatal("humanSends entry was not voided on revocation")
	}
	if _, ok := shareTurns.Get("conv1", "m-void"); ok {
		t.Fatal("shareTurns entry was not cleared on revocation")
	}
}
