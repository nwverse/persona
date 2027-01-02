package channelpace

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type targetCapturePort struct {
	CommandPort
	gotMessage channel.Message
	newCalls   int
}

func (targetCapturePort) ThreadBindingCurrent(Binding) bool  { return true }
func (targetCapturePort) BotLang(context.Context) i18n.Lang  { return i18n.En }
func (targetCapturePort) MainSetting(context.Context) string { return "s-main" }
func (targetCapturePort) PrefTarget(context.Context, string, channel.View, channel.Message, bool) (channel.Target, bool, error) {
	return channel.Target{}, false, nil
}
func (targetCapturePort) ConversationLabel(context.Context, proto.Session, string) string {
	return "label"
}
func (targetCapturePort) DeviceName(_ context.Context, machine string) (string, string, bool) {
	return machine, "name-" + machine, true
}
func (targetCapturePort) Session(_ context.Context, machine, session string) (proto.Session, bool) {
	return proto.Session{MachineID: machine, SessionID: session, Assistant: true}, true
}
func (targetCapturePort) ThreadBinding(Binding) (string, string, bool) {
	return "m-thread", "s-thread", true
}
func (targetCapturePort) ThreadSessionGet(_ context.Context, machine, session string) (proto.Session, bool, error) {
	return proto.Session{MachineID: machine, SessionID: session, Assistant: true}, true, nil
}
func (p *targetCapturePort) NewTarget(_ context.Context, _ string, m channel.Message) (Target, error) {
	p.newCalls++
	p.gotMessage = m
	return NewTarget("m-new", "New", "new", proto.Session{MachineID: "m-new", SessionID: "s-new", Assistant: true}, false, true), nil
}

func TestPluginMessageTargetForwardsMessageToRoute(t *testing.T) {
	t.Run("preserves target override over thread binding", func(t *testing.T) {
		p := &targetCapturePort{}
		m := &pluginMessage{
			p:       p,
			binding: NewBinding("c1", "topic-1", 1, 1, 0),
			message: channel.Message{
				ID:             "msg-1",
				Text:           "/status",
				TargetOverride: &channel.Target{Kind: channel.TargetConversation, MachineID: "m-override", SessionID: "s-override"},
			},
			plugin: func() (channel.View, error) { return channel.View{ID: "c1", Kind: channel.KindIM}, nil },
		}
		target, resolved, err := m.Target(t.Context())
		if err != nil {
			t.Fatalf("Target returned unexpected error: %v", err)
		}
		if resolved.Machine != "m-override" || resolved.Session.SessionID != "s-override" || target.MachineID != "m-override" || target.SessionID != "s-override" {
			t.Fatalf("Target = (%+v, %+v), want override m-override/s-override", target, resolved)
		}
	})

	t.Run("forwards message fields to NewTarget", func(t *testing.T) {
		p := &targetCapturePort{}
		want := channel.Message{
			ID:                "msg-2",
			ReplyTo:           "parent-1",
			Text:              "/status",
			MachineID:         "m-req",
			CandidateMachines: []string{"m-req", "m-fallback"},
		}
		m := &pluginMessage{
			p:       p,
			binding: NewBinding("c1", "", 1, 1, 0),
			message: want,
			plugin:  func() (channel.View, error) { return channel.View{ID: "c1", Kind: channel.KindMention}, nil },
		}
		if _, _, err := m.Target(t.Context()); err != nil {
			t.Fatalf("Target returned unexpected error: %v", err)
		}
		if p.newCalls != 1 {
			t.Fatalf("NewTarget calls = %d, want 1", p.newCalls)
		}
		if p.gotMessage.ID != want.ID || p.gotMessage.ReplyTo != want.ReplyTo || p.gotMessage.Text != want.Text ||
			p.gotMessage.MachineID != want.MachineID || !slices.Equal(p.gotMessage.CandidateMachines, want.CandidateMachines) {
			t.Fatalf("NewTarget got message %+v, want %+v", p.gotMessage, want)
		}
	})
}
