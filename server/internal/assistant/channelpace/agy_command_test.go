package channelpace

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// agyCommandBook is the minimal CommandPort/ReceiveBook the /agy DM path calls.
type agyCommandBook struct {
	ReceiveBook
	view  channel.View
	main  Target
	runs  []*channel.Run
	order []string

	replyFound bool
	replyGone  bool
	replyMach  string
	replySess  string
	replyCwd   string

	threadMach string
	threadSess string
	threadCwd  string

	bindingStale bool
	prefErr      error
}

func (b *agyCommandBook) ThreadBinding(Binding) (string, string, bool) {
	if b.threadMach == "" {
		return "", "", false
	}
	return b.threadMach, b.threadSess, true
}
func (b *agyCommandBook) ThreadSessionGet(_ context.Context, _, session string) (proto.Session, bool, error) {
	if session == b.threadSess {
		return proto.Session{SessionID: session, Cwd: b.threadCwd}, true, nil
	}
	return proto.Session{}, false, nil
}

func (b *agyCommandBook) ThreadBindingCurrent(Binding) bool { return !b.bindingStale }
func (b *agyCommandBook) BotLang(context.Context) i18n.Lang { return i18n.En }
func (b *agyCommandBook) PluginView(context.Context, string) (channel.View, bool, error) {
	return b.view, true, nil
}
func (b *agyCommandBook) PrefTarget(_ context.Context, _ string, _ channel.View, m channel.Message, followReply bool) (channel.Target, bool, error) {
	if followReply && m.ReplyTo != "" && b.prefErr != nil {
		return channel.Target{}, false, b.prefErr
	}
	if followReply && b.replyFound && m.ReplyTo != "" {
		return channel.Target{Kind: channel.TargetConversation, MachineID: b.replyMach, SessionID: b.replySess}, true, nil
	}
	return channel.Target{}, false, nil
}
func (b *agyCommandBook) MainTarget(context.Context) (Target, error) { return b.main, nil }
func (b *agyCommandBook) StartRun(_ Binding, r *channel.Run)         { b.runs = append(b.runs, r) }
func (b *agyCommandBook) Session(_ context.Context, _, session string) (proto.Session, bool) {
	if session == "" || (b.replyGone && session == b.replySess) {
		return proto.Session{}, false
	}
	cwd := b.replyCwd
	if session == b.threadSess {
		cwd = b.threadCwd
	}
	return proto.Session{SessionID: session, Cwd: cwd}, true
}
func (b *agyCommandBook) DeviceName(_ context.Context, machine string) (string, string, bool) {
	return machine, machine, machine != ""
}
func (b *agyCommandBook) MainSetting(context.Context) string { return "" }
func (b *agyCommandBook) ConversationLabel(_ context.Context, _ proto.Session, _ string) string {
	return "Reply conversation"
}

// agyCommandData is the core behind the shared /agy command.
type agyCommandData struct {
	botcard.CommandData
	device     assistantwire.Device
	devices    map[string]assistantwire.Device
	catalog    assistantwire.ChatModelCatalog
	applyKind  string
	applyCalls int
	applied    map[string]any
	starts     []map[string]any
	order      *[]string
}

func (d *agyCommandData) Device(_ context.Context, id string) (assistantwire.Device, bool) {
	if dev, ok := d.devices[id]; ok {
		return dev, true
	}
	return d.device, true
}
func (d *agyCommandData) SessionModelCatalog(context.Context, assistantwire.ChatModelQuery) (assistantwire.ChatModelCatalog, error) {
	return d.catalog, nil
}
func (d *agyCommandData) ApplyModel(_ context.Context, kind string, params map[string]any) error {
	d.applyKind, d.applyCalls, d.applied = kind, d.applyCalls+1, params
	if d.order != nil {
		*d.order = append(*d.order, "apply")
	}
	return nil
}
func (d *agyCommandData) StartAgent(_ context.Context, machine string, params map[string]any) (proto.Session, error) {
	d.starts = append(d.starts, params)
	if d.order != nil {
		*d.order = append(*d.order, "start")
	}
	return proto.Session{MachineID: machine, SessionID: "agy-new", Cwd: "/work"}, nil
}
func (d *agyCommandData) UseHerdrTabName(context.Context) bool { return false }
func (d *agyCommandData) SessionNamesAs(s proto.Session, _ bool) (string, string) {
	return s.SessionID, ""
}

func agyTestMessage(text string, group bool) channel.Message {
	owner := true
	m := channel.Message{ID: "m1", Text: text, Owner: &owner}
	if group {
		m.ChatKind = channel.ChatKindGroup
		m.ChatID, m.Thread = "g1", "topic-1"
	}
	return m
}

func TestReceiveAgyOwnerDMStartsFreshSession(t *testing.T) {
	spec := proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy")}
	data := &agyCommandData{
		device:  assistantwire.Device{ID: "box", Name: "Box", Online: true, Home: "/home/box"},
		catalog: assistantwire.ChatModelCatalog{Choices: []proto.CombinationVerdict{{Spec: spec, Level: proto.CombinationAllowed}}},
	}
	book := &agyCommandBook{
		view: channel.View{ID: channel.Feishu, Kind: channel.KindIM},
		main: NewTarget("box", "Box", "Topic", proto.Session{SessionID: "s1", Cwd: "/work"}, true, false),
	}
	data.order = &book.order
	var replies []string
	var checkpoints int
	var routed []channel.Target
	hooks := ReceiveHooks{
		commandReply: func(text string) { replies = append(replies, text) },
		commandCheckpoint: func() error {
			checkpoints++
			book.order = append(book.order, "once")
			return nil
		},
		applyRoute: func(to channel.Target) (Binding, error) {
			routed = append(routed, to)
			return NewBinding(channel.Feishu, "", 0, 0, 0), nil
		},
	}
	binding := NewBinding(channel.Feishu, "", 0, 0, 0)

	run, handled, err := Receive(t.Context(), book, data, binding, agyTestMessage("/agy fix the flaky test", false), "", hooks)
	if err != nil || !handled || run != nil {
		t.Fatalf("Receive: run=%v handled=%v err=%v", run, handled, err)
	}
	if checkpoints != 1 || data.applyCalls != 1 || len(data.starts) != 1 {
		t.Fatalf("checkpoints=%d apply=%d starts=%d", checkpoints, data.applyCalls, len(data.starts))
	}
	// The idempotency checkpoint precedes model apply and start, in that order.
	if want := []string{"once", "apply", "start"}; !slices.Equal(book.order, want) {
		t.Fatalf("launch order %v, want %v", book.order, want)
	}
	p := data.starts[0]
	if p["host"] != proto.HostAgy || p["launcher"] != "agy" || p["runtime"] != "agy" ||
		p["machine_id"] != "box" || p["cwd"] != "/work" || p["prompt"] != "fix the flaky test" ||
		p["session_id"] != nil || p["permission_mode"] != nil {
		t.Fatalf("agy params %+v", p)
	}
	if data.applyKind != "agent.new" {
		t.Fatalf("ApplyModel kind %q", data.applyKind)
	}
	if len(routed) != 1 || routed[0].Kind != channel.TargetConversation ||
		routed[0].MachineID != "box" || routed[0].SessionID != "agy-new" {
		t.Fatalf("route %+v", routed)
	}
	if len(book.runs) != 1 || book.runs[0].SessionID != "agy-new" {
		t.Fatalf("runs %+v", book.runs)
	}
	if len(replies) != 1 || !strings.Contains(replies[0], "/work") || !strings.Contains(replies[0], "Box") {
		t.Fatalf("replies %q", replies)
	}
}

// Group topics keep the extension channel's command allowlist: /agy is answered unavailable and never launches.
func TestReceiveAgyGroupIsUnavailable(t *testing.T) {
	data := &agyCommandData{}
	book := &agyCommandBook{view: channel.View{ID: channel.Feishu, Kind: channel.KindIM}}
	var replies []string
	checkpoints := 0
	hooks := ReceiveHooks{
		commandReply:      func(text string) { replies = append(replies, text) },
		commandCheckpoint: func() error { checkpoints++; return nil },
	}
	binding := NewBinding(channel.Feishu, "topic-1", 0, 0, 0)

	_, handled, err := Receive(t.Context(), book, data, binding, agyTestMessage("/agy fix it", true), "", hooks)
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	want := i18n.T(i18n.En, "http-status.unavailable")
	if len(replies) != 1 || replies[0] != want {
		t.Fatalf("replies %q, want %q", replies, want)
	}
	if checkpoints != 0 || data.applyCalls != 0 || len(data.starts) != 0 {
		t.Fatalf("checkpoints=%d apply=%d starts=%d", checkpoints, data.applyCalls, len(data.starts))
	}
}

// The DM-only /agy rule applies to every plugin, including a non-reserved extension id without a ChannelHold: group
// and topic chats answer unavailable before the shared command runs.
func TestReceiveAgyRejectedForCustomPluginGroupAndTopic(t *testing.T) {
	for _, tc := range []struct {
		name     string
		chatKind channel.ChatKind
		chatID   string
		thread   string
	}{
		{name: "group", chatKind: channel.ChatKindGroup, chatID: "g1"},
		{name: "topic", chatKind: channel.ChatKindTopic, chatID: "g1", thread: "topic-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const pluginID = "custom-im"
			if hold := botport.ChannelHold(pluginID, 0); hold != nil {
				t.Fatalf("test id %q must be non-reserved, got hold %+v", pluginID, hold)
			}
			data := &agyCommandData{}
			book := &agyCommandBook{view: channel.View{ID: pluginID, Kind: channel.KindIM}}
			var replies []string
			checkpoints := 0
			hooks := ReceiveHooks{
				commandReply:      func(text string) { replies = append(replies, text) },
				commandCheckpoint: func() error { checkpoints++; return nil },
			}
			owner := true
			msg := channel.Message{
				ID: "m1", Text: "/agy fix it", Owner: &owner,
				ChatKind: tc.chatKind, ChatID: tc.chatID, Thread: tc.thread,
			}
			binding := NewBinding(pluginID, tc.thread, 0, 0, 0)

			_, handled, err := Receive(t.Context(), book, data, binding, msg, "", hooks)
			if err != nil || !handled {
				t.Fatalf("handled=%v err=%v", handled, err)
			}
			want := i18n.T(i18n.En, "http-status.unavailable")
			if len(replies) != 1 || replies[0] != want {
				t.Fatalf("replies %q, want %q", replies, want)
			}
			if checkpoints != 0 || data.applyCalls != 0 || len(data.starts) != 0 {
				t.Fatalf("checkpoints=%d apply=%d starts=%d", checkpoints, data.applyCalls, len(data.starts))
			}
		})
	}
}

// An unclassified message (empty chat kind) is still not a private reply when it names a chat or topic: the canonical
// channel.PrivateReply predicate fail-closes it, as group adapters that send chat_id without classifying the kind do.
func TestReceiveAgyUnclassifiedIdentifiedChatIsUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  channel.Message
	}{
		{name: "chat_id", msg: channel.Message{ChatID: "group-chat-1"}},
		{name: "chat", msg: channel.Message{Chat: "Group chat"}},
		{name: "topic", msg: channel.Message{Topic: "topic-name"}},
		{name: "topic_id", msg: channel.Message{TopicID: "topic-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const pluginID = "custom-im"
			if hold := botport.ChannelHold(pluginID, 0); hold != nil {
				t.Fatalf("test id %q must be non-reserved, got hold %+v", pluginID, hold)
			}
			data := &agyCommandData{}
			book := &agyCommandBook{view: channel.View{ID: pluginID, Kind: channel.KindIM}}
			var replies []string
			checkpoints := 0
			hooks := ReceiveHooks{
				commandReply:      func(text string) { replies = append(replies, text) },
				commandCheckpoint: func() error { checkpoints++; return nil },
			}
			owner := true
			msg := tc.msg
			msg.ID, msg.Text, msg.Owner = "m1", "/agy fix it", &owner
			binding := NewBinding(pluginID, "", 0, 0, 0)

			_, handled, err := Receive(t.Context(), book, data, binding, msg, "", hooks)
			if err != nil || !handled {
				t.Fatalf("handled=%v err=%v", handled, err)
			}
			want := i18n.T(i18n.En, "http-status.unavailable")
			if len(replies) != 1 || replies[0] != want {
				t.Fatalf("replies %q, want %q", replies, want)
			}
			if checkpoints != 0 || data.applyCalls != 0 || len(data.starts) != 0 {
				t.Fatalf("checkpoints=%d apply=%d starts=%d", checkpoints, data.applyCalls, len(data.starts))
			}
		})
	}
}

// A classified direct chat carrying a chat id stays private: PrivateReply returns true for ChatKindDirect even when
// ChatID is present, so the shared /agy launch still runs.
func TestReceiveAgyDirectChatWithChatIDStarts(t *testing.T) {
	spec := proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy")}
	data := &agyCommandData{
		device:  assistantwire.Device{ID: "box", Name: "Box", Online: true, Home: "/home/box"},
		catalog: assistantwire.ChatModelCatalog{Choices: []proto.CombinationVerdict{{Spec: spec, Level: proto.CombinationAllowed}}},
	}
	book := &agyCommandBook{
		view: channel.View{ID: channel.Feishu, Kind: channel.KindIM},
		main: NewTarget("box", "Box", "Topic", proto.Session{SessionID: "s1", Cwd: "/work"}, true, false),
	}
	data.order = &book.order
	var replies []string
	var checkpoints int
	hooks := ReceiveHooks{
		commandReply:      func(text string) { replies = append(replies, text) },
		commandCheckpoint: func() error { checkpoints++; book.order = append(book.order, "once"); return nil },
		applyRoute: func(to channel.Target) (Binding, error) {
			return NewBinding(channel.Feishu, "", 0, 0, 0), nil
		},
	}
	msg := agyTestMessage("/agy fix the flaky test", false)
	msg.ChatKind = channel.ChatKindDirect
	msg.ChatID = "direct-chat-1"

	run, handled, err := Receive(t.Context(), book, data, NewBinding(channel.Feishu, "", 0, 0, 0), msg, "", hooks)
	if err != nil || !handled || run != nil {
		t.Fatalf("Receive: run=%v handled=%v err=%v", run, handled, err)
	}
	if checkpoints != 1 || data.applyCalls != 1 || len(data.starts) != 1 {
		t.Fatalf("checkpoints=%d apply=%d starts=%d", checkpoints, data.applyCalls, len(data.starts))
	}
	if want := []string{"once", "apply", "start"}; !slices.Equal(book.order, want) {
		t.Fatalf("launch order %v, want %v", book.order, want)
	}
	if len(replies) != 1 {
		t.Fatalf("replies %q", replies)
	}
}

func TestReceiveAgyReplyAnchorUsesQuotedConversation(t *testing.T) {
	spec := proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy")}
	data := &agyCommandData{
		device:  assistantwire.Device{ID: "box", Name: "Box", Online: true},
		devices: map[string]assistantwire.Device{"box2": {ID: "box2", Name: "Box 2", Online: true, Home: "/home/box2"}},
		catalog: assistantwire.ChatModelCatalog{Choices: []proto.CombinationVerdict{{Spec: spec, Level: proto.CombinationAllowed}}},
	}
	book := &agyCommandBook{
		view:       channel.View{ID: channel.Feishu, Kind: channel.KindIM},
		main:       NewTarget("box", "Box", "B", proto.Session{SessionID: "s1", Cwd: "/work"}, false, false),
		replyFound: true, replyMach: "box2", replySess: "old-a", replyCwd: "/project-a",
	}
	data.order = &book.order
	var replies []string
	hooks := ReceiveHooks{
		commandReply:      func(text string) { replies = append(replies, text) },
		commandCheckpoint: func() error { return nil },
		applyRoute: func(channel.Target) (Binding, error) {
			return NewBinding(channel.Feishu, "", 0, 0, 0), nil
		},
	}
	msg := agyTestMessage("/agy fix it", false)
	msg.ChatKind = channel.ChatKindDirect
	msg.ChatID, msg.ReplyTo = "chat-1", "om-bot-a"

	_, handled, err := Receive(t.Context(), book, data, NewBinding(channel.Feishu, "", 0, 0, 0), msg, "", hooks)
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	if len(data.starts) != 1 || data.starts[0]["machine_id"] != "box2" || data.starts[0]["cwd"] != "/project-a" {
		t.Fatalf("started on current route B: %+v", data.starts)
	}
	if len(replies) != 1 || !strings.Contains(replies[0], "Box 2") {
		t.Fatalf("replies=%q", replies)
	}
	if !slices.Contains(book.order, "apply") || !slices.Contains(book.order, "start") {
		t.Fatalf("order=%v", book.order)
	}
}

func TestReceiveAgyGoneReplyAnchorFailsClosed(t *testing.T) {
	spec := proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy")}
	data := &agyCommandData{
		device:  assistantwire.Device{ID: "box", Name: "Box", Online: true},
		catalog: assistantwire.ChatModelCatalog{Choices: []proto.CombinationVerdict{{Spec: spec, Level: proto.CombinationAllowed}}},
	}
	book := &agyCommandBook{
		view:       channel.View{ID: channel.Feishu, Kind: channel.KindIM},
		main:       NewTarget("box", "Box", "B", proto.Session{SessionID: "s1", Cwd: "/work"}, false, false),
		replyFound: true, replyGone: true, replyMach: "box2", replySess: "gone",
	}
	data.order = &book.order
	var replies []string
	hooks := ReceiveHooks{commandReply: func(text string) { replies = append(replies, text) }}
	msg := agyTestMessage("/agy fix it", false)
	msg.ChatKind = channel.ChatKindDirect
	msg.ChatID, msg.ReplyTo = "chat-1", "om-bot-gone"

	_, handled, err := Receive(t.Context(), book, data, NewBinding(channel.Feishu, "", 0, 0, 0), msg, "", hooks)
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	want := i18n.T(i18n.En, "assistant-channels_plugin.chat_gone")
	if len(replies) != 1 || replies[0] != want {
		t.Fatalf("replies=%q, want %q", replies, want)
	}
	if len(data.starts) != 0 || len(book.order) != 0 {
		t.Fatalf("must not start on route B: starts=%v order=%v", data.starts, book.order)
	}
}

func TestReplyRouteKeepsThreadBinding(t *testing.T) {
	book := &agyCommandBook{
		view:       channel.View{ID: channel.Feishu, Kind: channel.KindIM},
		threadMach: "box", threadSess: "thread-s1", threadCwd: "/thread-cwd",
	}
	binding := NewBinding(channel.Feishu, "topic-1", 0, 0, 0)
	rt, found, err := ReplyRoute(t.Context(), book, binding, book.view, channel.Message{Text: "/agy x"})
	if err != nil || !found || rt.Session().SessionID != "thread-s1" || rt.Session().Cwd != "/thread-cwd" {
		t.Fatalf("thread route: found=%v err=%v rt=%+v", found, err, rt)
	}
}

func TestReplyRouteTargetOverrideWinsInThread(t *testing.T) {
	book := &agyCommandBook{
		view:       channel.View{ID: channel.Feishu, Kind: channel.KindIM},
		threadMach: "box", threadSess: "thread-s1", threadCwd: "/thread-cwd",
	}
	binding := NewBinding(channel.Feishu, "topic-1", 0, 0, 0)
	m := channel.Message{TargetOverride: &channel.Target{Kind: channel.TargetConversation, MachineID: "box2", SessionID: "ov-s"}}
	rt, found, err := ReplyRoute(t.Context(), book, binding, book.view, m)
	if err != nil || !found || rt.Session().SessionID != "ov-s" {
		t.Fatalf("override must win: found=%v err=%v rt=%+v", found, err, rt)
	}
}

func TestReplyRouteNonThreadMissReportsNotFound(t *testing.T) {
	book := &agyCommandBook{view: channel.View{ID: channel.Feishu, Kind: channel.KindIM}}
	binding := NewBinding(channel.Feishu, "", 0, 0, 0)
	_, found, err := ReplyRoute(t.Context(), book, binding, book.view, channel.Message{})
	if err != nil || found {
		t.Fatalf("no reply anchor: found=%v err=%v", found, err)
	}
}

func TestReplyTargetAbortsOnStaleBinding(t *testing.T) {
	book := &agyCommandBook{
		view:         channel.View{ID: channel.Feishu, Kind: channel.KindIM},
		bindingStale: true,
	}
	m := &pluginMessage{
		p:       book,
		binding: NewBinding(channel.Feishu, "", 0, 0, 0),
		message: channel.Message{ID: "m1", Text: "/agy fix it", ReplyTo: "om-a"},
		plugin:  func() (channel.View, error) { return book.view, nil },
	}
	_, _, found, err := m.ReplyTarget(t.Context())
	if found || err == nil {
		t.Fatalf("found=%v err=%v, want abort error", found, err)
	}
	if !errors.Is(err, botcard.ErrCommandAborted) || !errors.Is(err, ErrAdmissionChanged) {
		t.Fatalf("err=%v, want ErrCommandAborted wrapping ErrAdmissionChanged", err)
	}
}

func TestReplyRoutePropagatesUnreadState(t *testing.T) {
	book := &agyCommandBook{
		view:    channel.View{ID: channel.Feishu, Kind: channel.KindIM},
		prefErr: ErrStateUnread,
	}
	_, found, err := ReplyRoute(t.Context(), book, NewBinding(channel.Feishu, "", 0, 0, 0), book.view,
		channel.Message{ReplyTo: "om-1"})
	if !errors.Is(err, ErrStateUnread) || found {
		t.Fatalf("found=%v err=%v, want ErrStateUnread", found, err)
	}
}

func TestReplyTargetUnreadStateAbortsWithRetry(t *testing.T) {
	book := &agyCommandBook{
		view:    channel.View{ID: channel.Feishu, Kind: channel.KindIM},
		prefErr: ErrStateUnread,
	}
	m := &pluginMessage{
		p:       book,
		binding: NewBinding(channel.Feishu, "", 0, 0, 0),
		message: channel.Message{ReplyTo: "om-a"},
		plugin:  func() (channel.View, error) { return book.view, nil },
	}
	_, _, found, err := m.ReplyTarget(t.Context())
	if found || err == nil {
		t.Fatalf("found=%v err=%v, want abort error", found, err)
	}
	if !errors.Is(err, botcard.ErrCommandAborted) || !errors.Is(err, ErrStateUnread) {
		t.Fatalf("err=%v, want ErrCommandAborted wrapping ErrStateUnread", err)
	}
	var retry *Retry
	if !errors.As(err, &retry) {
		t.Fatalf("err=%v, want a Retry", err)
	}
}

// Unreadable reply state makes /agy retry without a checkpoint, model apply or agent start: it must not fall back to
// the current route.
func TestReceiveAgyUnreadReplyStateRetriesWithoutStart(t *testing.T) {
	data := &agyCommandData{}
	book := &agyCommandBook{
		view:    channel.View{ID: channel.Feishu, Kind: channel.KindIM},
		prefErr: ErrStateUnread,
	}
	var replies []string
	checkpoints := 0
	hooks := ReceiveHooks{
		commandReply:      func(text string) { replies = append(replies, text) },
		commandCheckpoint: func() error { checkpoints++; return nil },
	}
	msg := agyTestMessage("/agy fix it", false)
	msg.ReplyTo = "om-1"

	_, _, err := Receive(t.Context(), book, data, NewBinding(channel.Feishu, "", 0, 0, 0), msg, "", hooks)
	if err == nil {
		t.Fatal("expected a retry error for unreadable reply state")
	}
	var retry *Retry
	if !errors.As(err, &retry) {
		t.Fatalf("err=%v, want a Retry", err)
	}
	if checkpoints != 0 || data.applyCalls != 0 || len(data.starts) != 0 {
		t.Fatalf("checkpoints=%d apply=%d starts=%d, want no launch side effects", checkpoints, data.applyCalls, len(data.starts))
	}
	if len(replies) != 0 {
		t.Fatalf("retry must not answer unavailable: %q", replies)
	}
}
