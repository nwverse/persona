package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type stubSenderConnector struct {
	id           string
	name         string
	prepareFn    func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error)
	sendFn       func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error)
	mu           sync.Mutex
	prepareCalls int
	sent         []connector.OutboundSend
}

func (s *stubSenderConnector) ID() string   { return s.id }
func (s *stubSenderConnector) Name() string { return s.name }
func (s *stubSenderConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapOutboundSend}}
}
func (s *stubSenderConnector) PrepareOutbound(ctx context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
	s.mu.Lock()
	s.prepareCalls++
	s.mu.Unlock()
	if s.prepareFn != nil {
		return s.prepareFn(ctx, req)
	}
	return connector.OutboundPrepareResult{Supported: false}, nil
}
func (s *stubSenderConnector) SendOutbound(ctx context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
	s.mu.Lock()
	s.sent = append(s.sent, req)
	s.mu.Unlock()
	if s.sendFn != nil {
		return s.sendFn(ctx, req)
	}
	return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent}, nil
}
func (s *stubSenderConnector) sentList() []connector.OutboundSend {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]connector.OutboundSend(nil), s.sent...)
}
func (s *stubSenderConnector) prepares() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prepareCalls
}

func TestOutboundSenderSecurityWhitelistAndNoAutoPromotion(t *testing.T) {
	t.Run("disabled default bot never auto-promotes to user and rejects unupgraded allow with 400", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		botConn := &stubSenderConnector{
			id: "larkcli", name: "Lark via lark-cli",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:         "bot",
						Label:             "Bot (lark-cli)",
						Identity:          connector.OutboundIdentityBot,
						ChatScope:         connector.OutboundChatScopeGroup,
						ResolvedName:      "Project Group",
						Disabled:          true,
						UnavailableReason: "The bot is not in this chat.",
					}},
				}, nil
			},
		}
		plugConn := &stubSenderConnector{
			id: "plugone", name: "Example Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:      "user",
						Label:          "Me (Example)",
						Identity:       connector.OutboundIdentityUser,
						ChatScope:      connector.OutboundChatScopeGroup,
						ResolvedTarget: "feed_example_1",
						ResolvedName:   "Project Group",
					}},
				}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{
					Outcome:      connector.OutboundOutcomeSent,
					MessageRef:   "om_plug_1",
					RecallAction: "outbound_send",
					Target:       map[string]string{"conversation": "feed_example_1", "account": "1"},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{botConn, plugConn}

		done := make(chan error, 1)
		go func() {
			_, err := h.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Deploy complete.","idempotency_key":"sec-1"}`))
			done <- err
		}()

		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing approval card")
		}
		if len(card.SenderOptions) != 2 {
			t.Fatalf("SenderOptions = %+v, want 2", card.SenderOptions)
		}
		// CRITICAL INVARIANT: DefaultSender MUST remain disabled larkcli:bot, NEVER auto-promoted to plugone:user.
		if card.DefaultSender != "larkcli:bot" {
			t.Fatalf("DefaultSender = %q, want larkcli:bot (never auto-promote to personal user)", card.DefaultSender)
		}

		handler := h.fleetHandler(http.NotFoundHandler())
		postResolve := func(body any) int {
			t.Helper()
			raw, _ := json.Marshal(body)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+card.ID+"/resolve", bytes.NewReader(raw))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			return rec.Code
		}
		yes, no := true, false

		// 1) Older client omitting selected_sender hits disabled default -> HTTP 400, card stays pending, nothing sent.
		if code := postResolve(proto.Resolution{Allow: &yes}); code != http.StatusBadRequest {
			t.Fatalf("unupgraded allow status = %d, want 400", code)
		}
		// 2) Explicitly selecting disabled option -> HTTP 400.
		if code := postResolve(proto.Resolution{Allow: &yes, SelectedSender: "larkcli:bot"}); code != http.StatusBadRequest {
			t.Fatalf("disabled sender allow status = %d, want 400", code)
		}
		// 3) Unknown sender key -> HTTP 400.
		if code := postResolve(proto.Resolution{Allow: &yes, SelectedSender: "evil:user"}); code != http.StatusBadRequest {
			t.Fatalf("unknown sender allow status = %d, want 400", code)
		}
		// 4) Always: true on SenderOptions card -> HTTP 400.
		if code := postResolve(proto.Resolution{Allow: &yes, Always: true, SelectedSender: "plugone:user"}); code != http.StatusBadRequest {
			t.Fatalf("always allow status = %d, want 400", code)
		}
		// 5) Deny carrying selected_sender -> HTTP 400.
		if code := postResolve(proto.Resolution{Allow: &no, SelectedSender: "plugone:user"}); code != http.StatusBadRequest {
			t.Fatalf("deny with selected_sender status = %d, want 400", code)
		}
		// 6) Channel resolve omitting selected_sender -> rejected BEFORE consuming owner action; card stays pending.
		if _, err := h.channelResolveAt(context.Background(), "lark", card.ID, proto.Resolution{Allow: &yes}, "act_1", nil); !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("channelResolveAt disabled default = %v, want errInvalidSenderSelection", err)
		}
		if _, pending := h.pendingIx(card.ID); !pending {
			t.Fatal("card was consumed after invalid sender resolutions")
		}
		if len(plugConn.sentList()) != 0 || len(botConn.sentList()) != 0 || len(st.audit) != 0 {
			t.Fatalf("invalid resolutions triggered send or audit: plug=%d bot=%d audit=%d", len(plugConn.sentList()), len(botConn.sentList()), len(st.audit))
		}

		// 7) Explicit selection of enabled plugone:user succeeds!
		if code := postResolve(proto.Resolution{Allow: &yes, SelectedSender: "plugone:user"}); code != http.StatusOK {
			t.Fatalf("valid selected_sender status = %d, want 200", code)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("toolMessageSend failed: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("toolMessageSend did not finish")
		}
		if len(plugConn.sentList()) != 1 || len(botConn.sentList()) != 0 {
			t.Fatalf("expected 1 plugone send and 0 bot sends: plug=%d bot=%d", len(plugConn.sentList()), len(botConn.sentList()))
		}
	})

	t.Run("only personal plugin available leaves DefaultSender empty and rejects omitted selected_sender", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		plugConn := &stubSenderConnector{
			id: "plugonly", name: "User Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "user",
						Label:     "Me (Plugin)",
						Identity:  connector.OutboundIdentityUser,
						ChatScope: connector.OutboundChatScopeGroup,
					}},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{plugConn}

		done := make(chan error, 1)
		go func() {
			_, err := h.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Hello.","idempotency_key":"sec-2"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		if card.DefaultSender != "" {
			t.Fatalf("DefaultSender = %q, want empty when only user plugin exists", card.DefaultSender)
		}
		yes, no := true, false
		if _, err := h.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes}),
		}); !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("omitted selected_sender with empty default = %v, want errInvalidSenderSelection", err)
		}
		// Cleanly deny to finish goroutine.
		if _, err := h.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("toolMessageSend did not settle after deny")
		}
	})

	t.Run("non-sender card rejects any SelectedSender and nodeInteraction scrubs untrusted fields", func(t *testing.T) {
		yes := true
		plainCard := proto.Interaction{
			ID: "ix_plain", Kind: proto.IxPermission, EditableText: "hello",
		}
		if editedAnswerAllowed(plainCard, proto.Resolution{Allow: &yes, EditedText: "edited", SelectedSender: "plug:user"}) {
			t.Fatal("editedAnswerAllowed must reject SelectedSender on non-sender card")
		}
		if err := validateSenderSelection(plainCard, proto.Resolution{Allow: &yes, SelectedSender: "plug:user"}); !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("validateSenderSelection on non-sender card = %v, want errInvalidSenderSelection", err)
		}

		// nodeInteraction scrubs forged SenderOptions and DefaultSender.
		ft := newFleetTest(t)
		s := ft.s
		forged := alwaysIx("ix_forged_sender", "conv")
		forged.SenderOptions = []proto.SenderOption{{
			Key: "evil:user", Label: "Evil", Connector: "evil", Identity: proto.OutboundIdentityUser,
		}}
		forged.DefaultSender = "evil:user"
		go func() {
			_, _ = s.nodeInteraction(context.Background(), forged)
		}()
		got := ft.waitPending(1)[0]
		if len(got.SenderOptions) != 0 || got.DefaultSender != "" {
			t.Fatalf("nodeInteraction did not scrub SenderOptions/DefaultSender: %+v / %q", got.SenderOptions, got.DefaultSender)
		}
		no := false
		_ = s.resolve("ix_forged_sender", proto.Resolution{Allow: &no})
		ft.waitPending(0)
	})
}

func TestMessageSendExternalPluginEditMentionsPruningAndSettlement(t *testing.T) {
	h, st, _, _ := outboundTestHub(t)

	larkConn := &stubSenderConnector{
		id: "larkcli", name: "Lark via lark-cli",
		prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported: true,
				Options: []connector.OutboundOption{{
					OptionKey:    "bot",
					Label:        "Bot (lark-cli)",
					Identity:     connector.OutboundIdentityBot,
					ChatScope:    connector.OutboundChatScopeGroup,
					ResolvedName: "Release Group",
				}},
			}, nil
		},
		sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
			return connector.OutboundSendResult{
				Outcome:      connector.OutboundOutcomeSent,
				MessageRef:   "om_bot_1",
				RecallAction: "message_send",
				Target:       map[string]string{"chat": "oc_example_group", "identity": "bot"},
			}, nil
		},
	}

	plugConn := &stubSenderConnector{
		id: "plugone", name: "Example Plugin",
		prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported: true,
				Options: []connector.OutboundOption{{
					OptionKey:      "user",
					Label:          "Me (Example)",
					Identity:       connector.OutboundIdentityUser,
					ChatScope:      connector.OutboundChatScopeGroup,
					ResolvedTarget: "feed_release_7",
					ResolvedName:   "Release Group",
				}},
			}, nil
		},
		sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
			return connector.OutboundSendResult{
				Outcome:      connector.OutboundOutcomeSent,
				MessageRef:   "om_plug_777",
				RecallAction: "outbound_send",
				Target: map[string]string{
					"conversation": "feed_release_7",
					"account":      "1",
					"identity":     "bot", // hub key "user" must win
				},
			}, nil
		},
	}
	h.in.conns = []connector.Connector{larkConn, plugConn}

	// Subtest 1: Owner chooses external plugin AND edits text removing @Bob -> plugin receives XML-free text + ONLY @Alice,
	// and ledger settles under plugone with recall metadata.
	t.Run("external plugin gets xml-free edited text and only surviving mentions", func(t *testing.T) {
		done := make(chan struct {
			out string
			err error
		}, 1)
		go func() {
			out, err := h.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"<at user_id=\"ou_example_alice\">Alice</at> and <at user_id=\"ou_example_bob\">Bob</at> please review.","idempotency_key":"plug-edit-1"}`))
			done <- struct {
				out string
				err error
			}{out, err}
		}()

		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		if card.EditableText != "@Alice and @Bob please review." {
			t.Fatalf("EditableText = %q", card.EditableText)
		}
		yes := true
		if _, err := h.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer: standingJSON(t, proto.Resolution{
				Allow:          &yes,
				EditedText:     "@Alice please review only.",
				SelectedSender: "plugone:user",
			}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err != nil {
				t.Fatalf("message_send failed: %v", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("message_send timed out")
		}

		sent := plugConn.sentList()
		if len(sent) != 1 {
			t.Fatalf("plugone sent %d messages, want 1", len(sent))
		}
		if sent[0].Text != "@Alice please review only." || strings.Contains(sent[0].Text, "<at ") {
			t.Fatalf("plugin text = %q, want XML-free edited text", sent[0].Text)
		}
		if sent[0].ResolvedTarget != "feed_release_7" {
			t.Fatalf("ResolvedTarget = %q, want feed_release_7", sent[0].ResolvedTarget)
		}
		if len(sent[0].Mentions) != 1 || sent[0].Mentions[0].Ref != "ou_example_alice" || sent[0].Mentions[0].Name != "Alice" {
			t.Fatalf("surviving mentions = %+v, want only Alice", sent[0].Mentions)
		}
		if len(larkConn.sentList()) != 0 {
			t.Fatalf("larkcli must not be called when plugone selected: %+v", larkConn.sentList())
		}

		if len(st.audit) != 1 {
			t.Fatalf("audit rows = %d, want 1", len(st.audit))
		}
		row := st.audit[0]
		if row.Connector != "plugone" || row.Action != "outbound_send" || row.MessageRef != "om_plug_777" {
			t.Fatalf("settled audit row = %+v", row)
		}
		var target map[string]string
		_ = json.Unmarshal(row.Target, &target)
		if target["conversation"] != "feed_release_7" || target["account"] != "1" ||
			target["identity"] != "user" || target["connector"] != "plugone" || target["chat"] != "oc_example_group" {
			t.Fatalf("settled target = %+v", target)
		}
		var through map[string]string
		_ = json.Unmarshal(row.LetThrough, &through)
		if through["selected_sender"] != "plugone:user" || through["outcome"] != "sent" ||
			through["edited_from"] != "@Alice and @Bob please review." {
			t.Fatalf("settled let_through = %+v", through)
		}
	})

	// Subtest 2: Owner chooses built-in larkcli -> receives PR A1 <at> XML wireText.
	t.Run("builtin larkcli gets PR A1 at-XML wireText", func(t *testing.T) {
		done := make(chan error, 1)
		go func() {
			_, err := h.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"<at user_id=\"ou_example_alice\">Alice</at> ready.","idempotency_key":"bot-xml-1"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		yes := true
		if _, err := h.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "larkcli:bot"}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("bot send failed: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("bot send timed out")
		}
		sent := larkConn.sentList()
		if len(sent) != 1 || sent[0].Text != `<at user_id="ou_example_alice">Alice</at> ready.` {
			t.Fatalf("larkcli wire text = %+v", sent)
		}
	})
}

func TestMessageSendStandingGrantNeverSwitchesSenderAndFailureNeverFallsBack(t *testing.T) {
	t.Run("standing authorization never calls prepare and never switches to external plugin", func(t *testing.T) {
		h, st, larkInbox, _ := outboundTestHub(t)
		putMessageGrant(t, st, "assistant_message")
		plugConn := &stubSenderConnector{
			id: "plugone", name: "Example Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "user", Label: "Me", Identity: connector.OutboundIdentityUser,
					}},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{larkInbox, plugConn}
		if _, err := h.runTool(context.Background(), "server", "s1", "message_send",
			json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Automated update.","idempotency_key":"grant-1"}`)); err != nil {
			t.Fatalf("standing grant send failed: %v", err)
		}
		if plugConn.prepares() != 0 || len(plugConn.sentList()) != 0 {
			t.Fatalf("standing grant touched external plugin: prepares=%d sends=%d", plugConn.prepares(), len(plugConn.sentList()))
		}
		if len(larkInbox.got) != 1 {
			t.Fatalf("larkcli inbox sends = %d, want 1", len(larkInbox.got))
		}
	})

	t.Run("single-channel refusal never falls back to another sender", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		var plugCalls atomic.Int32
		botConn := &stubSenderConnector{
			id: "larkcli", name: "Lark via lark-cli",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "bot", Label: "Bot", Identity: connector.OutboundIdentityBot,
					}},
				}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeRefused, Reason: "bot removed from group"}, nil
			},
		}
		plugConn := &stubSenderConnector{
			id: "plugone", name: "Example Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "user", Label: "Me", Identity: connector.OutboundIdentityUser,
					}},
				}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				plugCalls.Add(1)
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent}, nil
			},
		}
		h.in.conns = []connector.Connector{botConn, plugConn}

		done := make(chan error, 1)
		go func() {
			_, err := h.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Try bot only.","idempotency_key":"nofallback-1"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		yes := true
		if _, err := h.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "larkcli:bot"}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "bot removed from group") {
				t.Fatalf("expected refusal error, got: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("send did not finish")
		}
		if plugCalls.Load() != 0 {
			t.Fatalf("refused bot send fell back to plugin (%d calls)", plugCalls.Load())
		}
		if len(st.audit) != 1 || st.audit[0].MessageRef != "" || !strings.Contains(string(st.audit[0].LetThrough), `"outcome":"failed_or_unknown"`) {
			t.Fatalf("unexpected audit after refusal: %+v", st.audit)
		}
	})
}

func TestSurvivingOutboundMentionsRespectsProtectedSpans(t *testing.T) {
	prepared, err := prepareOutboundMessage(
		`<at user_id="ou_example_alice">Alice</at> and <at user_id="ou_example_bob">Bob</at> and <at user_id="all">all</at>`,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	// @Alice remains in prose; @Bob is moved inside inline code; @all is removed.
	got := survivingOutboundMentions("Hi @Alice check `@Bob` and user@Alice.example.com", prepared.bindings)
	if len(got) != 1 || got[0].Ref != "ou_example_alice" || got[0].Name != "Alice" {
		t.Fatalf("survivingOutboundMentions = %+v, want only Alice", got)
	}
	// None survive if all moved into fenced code block.
	none := survivingOutboundMentions("```\n@Alice @Bob @all\n```", prepared.bindings)
	if len(none) != 0 {
		t.Fatalf("expected 0 surviving mentions inside code fence, got %+v", none)
	}
}

// Verify connectorwire.OutboundMention helper stays aligned with prepared bindings.
var _ = connectorwire.OutboundMention{}
