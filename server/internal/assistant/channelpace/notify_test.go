package channelpace_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type mirrorDelivery struct {
	id, ref, text string
}

// mirrorPort models the Send contract: a successful ref replays its result
// and a failed ref remains eligible. It also records every call to the seam.
type mirrorPort struct {
	channelpace.NotifyPort
	items      []proto.Item
	channels   []string
	failOnce   string
	mu         sync.Mutex
	attempts   []mirrorDelivery
	deliveries []mirrorDelivery
	sent       map[string]bool
}

func (p *mirrorPort) TextChannels(context.Context) []channel.View {
	var views []channel.View
	for _, id := range p.channels {
		views = append(views, channel.View{
			ID: id, Name: id, Capabilities: channel.Capabilities{Push: true},
			Features: []channel.Feature{{ID: channel.FeatureSync, On: true}},
		})
	}
	return views
}

func (*mirrorPort) IsMainOn(context.Context, string, string) bool             { return true }
func (*mirrorPort) TaskOfConversation(context.Context, string, string) string { return "" }
func (*mirrorPort) QuietTaskTurn(context.Context, string, string) bool        { return false }
func (*mirrorPort) Session(context.Context, string, string) (proto.Session, bool) {
	return proto.Session{}, true
}
func (*mirrorPort) MirrorRedact(context.Context, proto.Session) bool       { return false }
func (*mirrorPort) TransientRetryTurn(context.Context, proto.Session) bool { return false }
func (*mirrorPort) BotLang(context.Context) i18n.Lang                      { return i18n.En }
func (*mirrorPort) Logf(string, ...any)                                    {}

func (p *mirrorPort) Items(context.Context, string, string) ([]proto.Item, error) {
	return p.items, nil
}
func (*mirrorPort) WatchedMirror(context.Context, []proto.Item, string, string) bool {
	return false
}
func (p *mirrorPort) LastTurn(ctx context.Context, machine, session string) (string, string, string, bool) {
	return channelpace.LastTurnOf(ctx, p, machine, session)
}

func (p *mirrorPort) Tell(ctx context.Context, id, replyTo, text, kind string) error {
	return p.Send(ctx, id, "", text, kind, replyTo)
}
func (p *mirrorPort) Send(_ context.Context, id, ref, text, kind, replyTo string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	msg := mirrorDelivery{id: id, ref: ref, text: text}
	p.attempts = append(p.attempts, msg)
	if id == p.failOnce {
		p.failOnce = ""
		return errors.New("channel unavailable")
	}
	if ref != "" {
		if p.sent[ref] {
			return nil
		}
		if p.sent == nil {
			p.sent = make(map[string]bool)
		}
		p.sent[ref] = true
	}
	p.deliveries = append(p.deliveries, msg)
	return nil
}

func answerItem(id, text string) proto.Item {
	return proto.Item{ID: id, Role: "assistant", Kind: proto.KindText, Text: text}
}

func TestMirrorCheckedIgnoresCompactionAndSendsTheNextAnswer(t *testing.T) {
	p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{
		answerItem("a1", "The checks passed."),
		answerItem("a2", "The update is ready."),
	}}
	mirror := func() { channelpace.MirrorChecked(t.Context(), p, "machine", "session", false) }
	mirror()
	p.items = append(p.items,
		proto.Item{ID: "n1", Role: "system", Kind: proto.KindNotice, Text: "Context compacted"},
		proto.Item{ID: "n2", Role: "system", Kind: proto.KindNotice, Text: "Resumed from compacted context"})
	mirror()
	if len(p.deliveries) != 1 || len(p.attempts) != 2 || p.attempts[0] != p.attempts[1] ||
		!strings.HasSuffix(p.deliveries[0].text, "The checks passed.\n\nThe update is ready.") {
		t.Fatalf("compaction changed the mirror: attempts=%+v, deliveries=%+v", p.attempts, p.deliveries)
	}
	p.items = append(p.items, answerItem("a3", "The rollout finished."))
	mirror()
	if len(p.deliveries) != 2 || !strings.HasSuffix(p.deliveries[1].text, "The rollout finished.") {
		t.Fatalf("the next answer was not delivered: %+v", p.deliveries)
	}
}

func TestMirrorCheckedDistinguishesTurnsWithTheSameWords(t *testing.T) {
	p := &mirrorPort{channels: []string{"chat"}}
	turns := []struct{ machine, session, id string }{
		{"machine", "session", "a1"},
		{"machine", "session", "a2"},
		{"other-machine", "session", "a1"},
		{"machine", "other-session", "a1"},
	}
	for _, turn := range turns {
		p.items = []proto.Item{answerItem(turn.id, "No changes.")}
		for range 2 { // the second trigger sees an unchanged transcript
			channelpace.MirrorChecked(t.Context(), p, turn.machine, turn.session, false)
		}
	}
	if len(p.deliveries) != len(turns) {
		t.Fatalf("want one delivery per turn with the same text: %+v", p.deliveries)
	}
}

func TestMirrorCheckedDeliversAnAnswerThatGrows(t *testing.T) {
	p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{answerItem("a1", "The check started.")}}
	mirror := func() { channelpace.MirrorChecked(t.Context(), p, "machine", "session", false) }
	mirror()
	p.items[0].Text = "The check started and passed."
	mirror()
	mirror()
	if len(p.deliveries) != 2 || !strings.HasSuffix(p.deliveries[1].text, p.items[0].Text) {
		t.Fatalf("the complete answer was not delivered once: %+v", p.deliveries)
	}
}

func TestMirrorCheckedRetriesOnlyTheFailedChannel(t *testing.T) {
	p := &mirrorPort{
		channels: []string{"unavailable", "available"},
		failOnce: "unavailable",
		items:    []proto.Item{answerItem("a1", "The checks passed.")},
	}
	mirror := func() { channelpace.MirrorChecked(t.Context(), p, "machine", "session", false) }
	mirror()
	if len(p.deliveries) != 1 || p.deliveries[0].id != "available" {
		t.Fatalf("want the available channel to receive the first send: %+v", p.deliveries)
	}
	mirror()
	if len(p.deliveries) != 2 || p.deliveries[1].id != "unavailable" ||
		p.deliveries[0].ref == p.deliveries[1].ref {
		t.Fatalf("want only the failed channel to receive the retry: %+v", p.deliveries)
	}
	refs := make(map[string]string)
	for _, msg := range p.attempts {
		if ref := refs[msg.id]; msg.ref == "" || ref != "" && msg.ref != ref {
			t.Fatalf("want a stable ref for each channel: %+v", p.attempts)
		}
		refs[msg.id] = msg.ref
	}
}

func TestMirrorCheckedWithNoAnswerItemID(t *testing.T) {
	p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{answerItem("", "No changes.")}}
	p.items[0].TS = time.Unix(100, 123)
	mirror := func() { channelpace.MirrorChecked(t.Context(), p, "machine", "session", false) }
	mirror()
	p.items = append(p.items,
		proto.Item{ID: "d1", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 5}},
		proto.Item{ID: "n1", Role: "system", Kind: proto.KindNotice, Task: &proto.TaskNote{}, Text: "Background task finished"},
	)
	mirror()
	if _, _, turn, ok := p.LastTurn(t.Context(), "machine", "session"); !ok || turn != "1970-01-01T00:01:40.000000123Z" {
		t.Fatalf("want the answer timestamp as identity, got %q", turn)
	}
	p.items[0].TS = p.items[0].TS.Add(time.Second)
	mirror()
	if len(p.deliveries) != 2 {
		t.Fatalf("distinct timestamped answers should each arrive once: %+v", p.deliveries)
	}
}

func TestMirrorCheckedWithNoAnswerIdentity(t *testing.T) {
	p := &mirrorPort{channels: []string{"chat"}}
	for _, answer := range []string{"The checks passed.", "The rollout finished."} {
		p.items = []proto.Item{answerItem("", answer)}
		channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
	}
	if len(p.deliveries) != 2 || p.deliveries[0].ref != "" || p.deliveries[1].ref != "" {
		t.Fatalf("unidentified answers should go out independently: %+v", p.deliveries)
	}
}

func TestLastTurnUsesRetainedAnswerItem(t *testing.T) {
	const report = "## Report\n\nThe checks passed."
	p := &mirrorPort{items: []proto.Item{
		answerItem("report", report),
		{ID: "tool", Role: "assistant", Kind: proto.KindToolUse},
		{ID: "placeholder", Role: "assistant", Kind: proto.KindThinking, Text: "No response requested."},
		{ID: "notice", Role: "system", Kind: proto.KindNotice},
	}}
	_, answer, turn, ok := p.LastTurn(t.Context(), "machine", "session")
	if !ok || answer != report || turn != "report" {
		t.Fatalf("want the retained report and its item ID, got answer=%q turn=%q ok=%v", answer, turn, ok)
	}
}

func TestChannelPushMarksAreIsolatedAndExpire(t *testing.T) {
	notified := channelpace.EnsureNotified(nil)
	now := time.Unix(100, 0)
	key := [3]string{"examplechat", "server", "s1"}
	channelpace.MarkPushed(notified, key, now)
	for _, other := range [][3]string{{"otherchat", "server", "s1"}, {"examplechat", "other", "s1"}, {"examplechat", "server", "s2"}} {
		if channelpace.PushedLately(notified, other, now) {
			t.Fatalf("another channel or conversation inherited the push: %v", other)
		}
	}
	if !channelpace.PushedLately(notified, key, now) {
		t.Fatal("the delivered push was not recorded")
	}
	now = now.Add(3 * time.Minute)
	if channelpace.PushedLately(notified, key, now) {
		t.Fatal("the delivered push outlived the three-minute window")
	}
	now = now.Add(time.Hour)
	channelpace.MarkPushed(notified, [3]string{"otherchat", "server", "s2"}, now)
	if len(notified) != 1 {
		t.Fatalf("old channel marks were not swept: %v", notified)
	}
}
