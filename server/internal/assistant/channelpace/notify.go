package channelpace

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/pushrefuse"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// NotifyPort is what the push / sync-mirror / interaction fan-out orchestration needs from the root. Every method is a
// narrow question or effect; the root's channels_channelpace_wire.go implements it over Service.
type NotifyPort interface {
	// ChannelsNow reports the plugin channels the hub currently lists (the push cluster probes it for reachability).
	ChannelsNow(ctx context.Context) ([]channel.View, error)
	// TextChannels are the connected IM plugin channels with their settings.
	TextChannels(ctx context.Context) []channel.View
	// Tell sends one line to a channel owner, logging a failure without returning it.
	Tell(ctx context.Context, id, replyTo, text, kind string) error
	// Send sends a named piece to a channel owner and returns the raw send error.
	Send(ctx context.Context, id, ref, text, kind, replyTo string) error
	// MarkPushed records a delivered notify_user copy for one channel/conversation.
	MarkPushed(ch, machine, session string)
	// PushedLately reports whether that copy arrived within the recent window.
	PushedLately(ch, machine, session string) bool
	// RepliedLately reports whether channel_reply delivered a reply to one channel/conversation in the recent window.
	RepliedLately(ch, machine, session string) bool
	// IsMainOn reports whether machine/session is the assistant's main conversation.
	IsMainOn(ctx context.Context, machine, session string) bool
	// TaskOfConversation names the scheduled task whose own conversation this is ("" when none).
	TaskOfConversation(ctx context.Context, machine, session string) (label, groupChannel string)
	// QuietTaskTurn reports a quiet task agent's turn that must not reach channels.
	QuietTaskTurn(ctx context.Context, machine, session string) bool
	// Session reads one conversation row from the hub.
	Session(ctx context.Context, machine, session string) (proto.Session, bool)
	// MirrorRedact reports whether the session's track policy redacts channel mirrors.
	MirrorRedact(ctx context.Context, sess proto.Session) bool
	// TransientRetryTurn reports a transient retry turn that must not be mirrored.
	TransientRetryTurn(ctx context.Context, machine string, sess proto.Session) bool
	// LastTurn reads the conversation's last asked/answer pair and its turn identity.
	LastTurn(ctx context.Context, machine, session string) (asked, answer, turn string, ok bool)
	// BotLang is the owner's current language.
	BotLang(ctx context.Context) i18n.Lang
	// IxSensitive reports whether an interaction's card content is sensitive.
	IxSensitive(ctx context.Context, ix proto.Interaction) bool
	// Drives reports whether channel id targets or runs machine/session.
	Drives(ctx context.Context, id, machine, session string) bool
	// AskInChannel sends one interaction card as text to a channel.
	AskInChannel(ctx context.Context, id string, ix proto.Interaction)
	// Logf records a channel diagnostics line.
	Logf(format string, args ...any)
}

// PushTold reports one copy per eligible destination. An addressed group job never becomes a private copy.
func PushTold(parent context.Context, p NotifyPort, machine, session, title, body, ref string, took func(id string) bool,
	r *pushgrade.CopyReport) (map[string]error, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	if _, err := p.ChannelsNow(ctx); err != nil && !pushrefuse.Answered(err) {
		r.Going()
		return nil, err
	}
	_, group := p.TaskOfConversation(ctx, machine, session)
	var to []string
	var copies []pushgrade.Copy
	for _, v := range p.TextChannels(ctx) {
		if v.ID != group && v.Capabilities.Push && FeatureOn(v, channel.FeaturePushes) && (took == nil || !took(v.ID)) {
			to = append(to, v.ID)
			copies = append(copies, pushgrade.Copy{Channel: v.ID, Name: cmp.Or(v.Name, v.ID)})
		}
	}
	r.Going(copies...)
	text := strings.TrimSpace("🔔 " + title + "\n\n" + body)
	var mu sync.Mutex
	out := map[string]error{}
	FanOut(parent, to, func(ctx context.Context, id string) {
		var err error
		if ref == "" {
			err = p.Tell(ctx, id, "", text, channel.OutPush)
		} else if err = p.Send(ctx, id, ref+":"+id, text, channel.OutPush, ""); err != nil {
			p.Logf("channels: %s: send: %v", id, err)
		}
		if err == nil {
			p.MarkPushed(id, machine, session)
		}
		r.Went(id, err)
		mu.Lock()
		out[id] = err
		mu.Unlock()
	})
	return out, nil
}

// TopicBindingSource reverse-looks-up the Lark topic bound to an exact conversation.
type TopicBindingSource interface {
	TopicBindingForSession(ctx context.Context, machine, session string) (chatID, threadID string, ok bool)
}

// topicStatusSource reports the live group authorization snapshot (the module's cached Feishu status).
type topicStatusSource interface {
	StatusKept(ctx context.Context) (assistantwire.FeishuStatus, error)
}

type topicAnchorPort interface {
	TopicAnchor(ctx context.Context, chatID, threadID string) string
}

// SpaceTopicForSession is the only gate that turns a background turn into an explicit topic destination: a non-main
// conversation without a scheduled task, with space provenance, an exact persona-conversation route, and a target
// group that is currently bound to that same space. Scheduled deliveries keep their separate existing path, and a
// missing/empty route or a group rebound to another space never authorizes a DM fallback.
func SpaceTopicForSession(ctx context.Context, source TopicBindingSource, machine, session, task string, main bool, sess proto.Session) (chatID, threadID string, ok bool) {
	space := spacework.SpaceOf(sess)
	if main || task != "" || space == "" || source == nil {
		return "", "", false
	}
	if sess.MachineID != "" {
		machine = sess.MachineID
	}
	chatID, threadID, bound := source.TopicBindingForSession(ctx, machine, session)
	if !bound || chatID == "" || threadID == "" {
		return "", "", false
	}
	statusSource, hasStatus := source.(topicStatusSource)
	if !hasStatus {
		return "", "", false
	}
	st, err := statusSource.StatusKept(ctx)
	if err != nil {
		return "", "", false
	}
	// The group must still be opted in to this conversation's space; a group unbound or rebound to another space
	// keeps its old TopicSessions entry but must not receive this space's background result.
	if strings.TrimSpace(st.TopicSpaces[chatID]) != space {
		return "", "", false
	}
	return chatID, threadID, true
}

// MirrorChecked sends a finished turn to the plugin channels whose sync/push feature is on, unless a push already
// reached them or the turn is the channel's own message. A space conversation with an existing Lark topic binding is
// different: the explicit topic destination itself is the opt-in, so its copy does not depend on the global switches.
// It still passes every privacy, quiet-turn, retry, reply and recent-push guard, and an unusable topic fails closed
// instead of degrading to the owner's DM. It is the moved body of extensionMirrorChecked.
func MirrorChecked(ctx context.Context, p NotifyPort, machine, session string, quietCleared bool) {
	parent := ctx // each channel's send gets its own time from the fan-out parent
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// No plugin push channel: skip every session, privacy and topic lookup on the hot path.
	channels := p.TextChannels(ctx)
	hasPushChannel := false
	feishuPlugin := false
	for _, v := range channels {
		if v.Capabilities.Push {
			hasPushChannel = true
		}
		if v.ID == channel.Feishu && v.Source == channel.SourcePlugin {
			feishuPlugin = true
		}
	}
	if !hasPushChannel {
		return
	}
	main := p.IsMainOn(ctx, machine, session)
	task, group := p.TaskOfConversation(ctx, machine, session)
	if !quietCleared && p.QuietTaskTurn(ctx, machine, session) {
		return
	}
	sess, ok := p.Session(ctx, machine, session)
	if !ok || p.MirrorRedact(ctx, sess) {
		return // the runs of a space that redacts stay off the channels (track_registry.go)
	}
	if p.TransientRetryTurn(ctx, machine, sess) {
		return
	}

	// A plugin-owned Feishu channel owns its own routes and authorization; the built-in bots.feishu.state it
	// reverse-looks-up is dormant. Never let that stale state bypass the global switches or WokeByTask.
	binder, _ := p.(TopicBindingSource)
	if feishuPlugin {
		binder = nil
	}
	topicChat, topicThread, spaceTopic := SpaceTopicForSession(ctx, binder, machine, session, task, main, sess)
	topicReply := ""
	if spaceTopic {
		if anchors, ok := p.(topicAnchorPort); ok {
			topicReply = anchors.TopicAnchor(ctx, topicChat, topicThread)
		}
		if topicReply == "" && strings.HasPrefix(topicThread, "om_") {
			topicReply = topicThread // a root message is itself a valid reply anchor
		}
		spaceTopic = topicReply != ""
	}
	if !main && task == "" && !spaceTopic {
		return
	}
	if sess.WokeByTask && !main && !spaceTopic {
		return // only an exact space-topic binding releases a background-held turn
	}

	eligible := false
	for _, v := range channels {
		if v.Capabilities.Push && (spaceTopic && v.ID == channel.Feishu || FeatureOn(v, channel.FeatureSync) || FeatureOn(v, channel.FeaturePushes)) {
			eligible = true
			break
		}
	}
	if !eligible {
		return
	}

	asked, answer, turn, ok := p.LastTurn(ctx, machine, session)
	if !ok {
		return
	}
	var ids []string
	for _, v := range channels {
		if !v.Capabilities.Push {
			continue
		}
		topicCopy := spaceTopic && v.ID == channel.Feishu
		if !topicCopy && !(FeatureOn(v, channel.FeatureSync) || FeatureOn(v, channel.FeaturePushes)) {
			continue
		}
		switch {
		case v.ID == group:
			continue // an explicit group target never becomes a private copy
		case p.RepliedLately(v.ID, machine, session):
			continue // channel_reply already answered this channel
		case (topicCopy || FeatureOn(v, channel.FeaturePushes)) && p.PushedLately(v.ID, machine, session):
			continue // its notify_user copy already reached this channel
		case strings.Contains(asked, `title="`+v.Name+`机器人"`): // i18n-ignore: matches the title prompts/channel/message.md writes
			continue // its own message: answered by the run
		case topicCopy:
			// The bound topic is an explicit destination even with both global switches off.
		case main && FeatureOn(v, channel.FeatureSync):
		case task != "" && FeatureOn(v, channel.FeaturePushes):
		default:
			continue
		}
		ids = append(ids, v.ID)
	}
	if len(ids) == 0 {
		return
	}
	l := p.BotLang(ctx)
	head := ""
	if main {
		head = i18n.T(l, "assistant-channels_plugin.main_chat")
		if q := MirrorQuestion(asked); q != "" {
			head += i18n.T(l, "assistant-channels_plugin.asked_elsewhere", i18n.Args{"asked": q})
		}
	} else if task != "" {
		head = i18n.T(l, "assistant-channels_plugin.scheduled_task", i18n.Args{"task": task})
	}
	text := answer
	if head != "" {
		text = head + "\n\n" + answer
	}
	FanOut(parent, ids, func(ctx context.Context, id string) {
		replyTo, destination := "", ""
		if spaceTopic && id == channel.Feishu {
			replyTo = topicReply
			destination = topicChat + "\x00" + topicThread + "\x00" + replyTo
		}
		if turn == "" && replyTo == "" {
			_ = p.Tell(ctx, id, "", text, channel.OutPush)
			return
		}
		// An answer can grow in place after an early trigger, keeping its last item ID. A topic destination is part
		// of the identity so an earlier DM or another topic cannot make this key suppress the explicit topic copy.
		identity := id + "\x00" + machine + "\x00" + session + "\x00" + turn + "\x00" + answer
		if destination != "" {
			identity += "\x00" + destination
		}
		sum := sha256.Sum256([]byte(identity))
		if err := p.Send(ctx, id, "mirror:"+hex.EncodeToString(sum[:16]), text, channel.OutPush, replyTo); err != nil {
			p.Logf("channels: %s: send: %v", id, err)
		}
	})
}

// MirrorQuestion returns the owner's clipped one-line question for the "asked elsewhere"
// mirror header/footer, or "" when the turn was opened by a non-owner/internal delivery
// (such as a conversation_send relay or injected message) or carries only context blocks.
func MirrorQuestion(asked string) string {
	if asked == "" || prompts.DeliveredSource(asked) != nil || prompts.ParseInjected(asked) != nil {
		return ""
	}
	return textfmt.Clip(textfmt.OneLine(ClipContext(asked)), 80)
}

// InteractionFanout decides the plugin channels that drive an interaction's conversation and asks each, with buttons or in
// text. It is the moved body of channelInteraction.
func InteractionFanout(ctx context.Context, p NotifyPort, ix proto.Interaction) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Decided once for every channel, and only when one needs it.
	redacted := sync.OnceValue(func() bool { return p.IxSensitive(ctx, ix) })
	var to []string
	for _, v := range p.TextChannels(ctx) {
		if asksOf(ctx, p, v, ix, redacted) {
			to = append(to, v.ID)
		}
	}
	FanOut(context.Background(), to, func(ctx context.Context, id string) { p.AskInChannel(ctx, id, ix) })
}

// asksOf says whether channel v is asked ix.
func asksOf(ctx context.Context, p NotifyPort, v channel.View, ix proto.Interaction, redacted func() bool) bool {
	if v.Capabilities.Asks != channel.AsksText && v.Capabilities.Asks != channel.AsksButtons || !FeatureOn(v, channel.FeatureAsks) {
		return false
	}
	if ix.Private {
		return false // a Just me turn's card: never in a channel (meeting_justme.go)
	}
	// "All questions" does not take a card that says something sensitive: only one the channel drives itself
	// (track_registry.go, info_use.go).
	return p.Drives(ctx, v.ID, ix.MachineID, ix.SessionID) || FeatureOn(v, channel.FeatureAllAsks) && !redacted()
}
