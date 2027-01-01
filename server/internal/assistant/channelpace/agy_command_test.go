package channelpace

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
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
}

func (b *agyCommandBook) ThreadBindingCurrent(Binding) bool { return true }
func (b *agyCommandBook) BotLang(context.Context) i18n.Lang { return i18n.En }
func (b *agyCommandBook) PluginView(context.Context, string) (channel.View, bool, error) {
	return b.view, true, nil
}
func (b *agyCommandBook) PrefTarget(context.Context, string) (channel.Target, bool) {
	return channel.Target{}, false
}
func (b *agyCommandBook) MainTarget(context.Context) (Target, error) { return b.main, nil }
func (b *agyCommandBook) StartRun(_ Binding, r *channel.Run)         { b.runs = append(b.runs, r) }

// agyCommandData is the core behind the shared /agy command.
type agyCommandData struct {
	botcard.CommandData
	device     assistantwire.Device
	catalog    assistantwire.ChatModelCatalog
	applyKind  string
	applyCalls int
	applied    map[string]any
	starts     []map[string]any
}

func (d *agyCommandData) Device(context.Context, string) (assistantwire.Device, bool) {
	return d.device, true
}
func (d *agyCommandData) SessionModelCatalog(context.Context, assistantwire.ChatModelQuery) (assistantwire.ChatModelCatalog, error) {
	return d.catalog, nil
}
func (d *agyCommandData) ApplyModel(_ context.Context, kind string, params map[string]any) error {
	d.applyKind, d.applyCalls, d.applied = kind, d.applyCalls+1, params
	return nil
}
func (d *agyCommandData) StartAgent(_ context.Context, machine string, params map[string]any) (proto.Session, error) {
	d.starts = append(d.starts, params)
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
	// The idempotency checkpoint precedes the launch.
	if len(book.order) != 1 {
		t.Fatalf("checkpoint order %v", book.order)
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
