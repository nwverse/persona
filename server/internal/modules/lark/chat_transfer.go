package lark

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/formats"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/wireids"
)

type transferPrefs struct {
	Target   *channel.Target                                `json:"target,omitempty"`
	Features map[string]bool                                `json:"features,omitempty"`
	Topics   *assistantwire.ChannelTopics                   `json:"thread_topics,omitempty"`
	Threads  map[string]*assistantwire.ChannelThreadBinding `json:"threads,omitempty"`
	Version  uint64                                         `json:"routing_version,omitempty"`
}

type transferState struct {
	Runs    []*channel.Run      `json:"runs"`
	Asks    []*channel.Ask      `json:"asks"`
	Seen    map[string][]string `json:"seen"`
	Anchors channel.Anchors     `json:"channel_anchor"`
}

func nativeTarget(t botTarget) (channel.Target, error) {
	if t.Task || t.TaskText != "" || t.Space != "" || t.TodoID != "" {
		return channel.Target{}, errors.New("a task or space cannot become a channel target")
	}
	dst := channel.Target{MachineID: t.MachineID, SessionID: t.SessionID}
	switch t.Kind {
	case "", targetMain:
		dst.Kind = channel.TargetMain
	case targetPersona:
		dst.Kind = channel.TargetConversation
		if t.SessionID == "" && t.MachineID == "" {
			dst.Kind = channel.TargetNew
		}
	case targetAgent:
		if t.MachineID == "" || t.SessionID == "" {
			return dst, errors.New("an agent has no conversation")
		}
		dst.Kind = channel.TargetAgent
		return dst, nil
	default:
		return dst, fmt.Errorf("unknown bot target %q", t.Kind)
	}
	return dst, dst.Check()
}

func restoredTarget(t channel.Target) (botTarget, error) {
	dst := botTarget{MachineID: t.MachineID, SessionID: t.SessionID}
	switch t.Kind {
	case channel.TargetMain:
		dst.Kind = targetMain
	case channel.TargetNew, channel.TargetConversation:
		dst.Kind = targetPersona
	case channel.TargetAgent:
		dst.Kind = targetAgent
	default:
		return dst, fmt.Errorf("unknown channel target %q", t.Kind)
	}
	back, err := nativeTarget(dst)
	if err != nil || back.Kind != t.Kind {
		return dst, errors.New("incomplete channel target")
	}
	return dst, nil
}

func projectThreads(st *botState, p *transferPrefs, groups, defaultGroups map[string]bool, shared *transferState, next func() (int64, error)) error {
	// Private reply indexes and group topic-session bindings have separate native budgets.
	if len(st.Threads) > channel.ThreadsKeep || len(st.TopicSessions) > botThreadsKeep {
		return errors.New("channel thread capacity exceeded")
	}
	rows := map[string]*assistantwire.ChannelThreadBinding{}
	for _, group := range []bool{false, true} {
		threads := st.Threads
		if group {
			threads = st.TopicSessions
		}
		for key, b := range threads {
			if b == nil || key == "" || b.At.IsZero() {
				return fmt.Errorf("missing binding for %q", key)
			}
			if group {
				chat, topic, ok := strings.Cut(key, "/")
				if !ok || !groups[chat] || topic == "" || strings.Contains(topic, "/") {
					return fmt.Errorf("unknown group topic %q", key)
				}
				key = channel.TopicKey(chat, topic)
			} else if strings.HasPrefix(key, "v2:") {
				return fmt.Errorf("ambiguous reply %q", key)
			}
			target, err := nativeTarget(b.Target)
			if err != nil || target.SessionID == "" {
				return fmt.Errorf("unresolved reply %q", key)
			}
			rows[key] = &assistantwire.ChannelThreadBinding{MachineID: wireids.MachineID(target.MachineID), SessionID: wireids.SessionID(target.SessionID), At: b.At}
		}
	}
	keys := slices.Sorted(maps.Keys(st.Topics))
	unbound := map[string]bool{}
	for _, key := range keys {
		a := st.Topics[key]
		chat, topic, ok := strings.Cut(key, "/")
		if a == nil || a.MessageID == "" || !ok || !groups[chat] || topic == "" || strings.Contains(topic, "/") {
			return fmt.Errorf("invalid topic anchor %q", key)
		}
		if st.TopicSessions[key] == nil {
			// answer_only in a group without a space answers in the main conversation
			// and has no topic-session row. Its reply position stays in native state.
			if !defaultGroups[chat] {
				return fmt.Errorf("unbound topic anchor %q", key)
			}
			unbound[key] = true
		}
	}
	// Preserve the order of reply roots, including when two topics share a conversation.
	slices.SortStableFunc(keys, func(a, b string) int { return st.Topics[a].At.Compare(st.Topics[b].At) })
	for _, key := range keys {
		if unbound[key] {
			continue
		}
		a, target := st.Topics[key], st.TopicSessions[key].Target
		chat, topic, _ := strings.Cut(key, "/")
		seq, err := next()
		if err != nil {
			return err
		}
		anchor := assistantwire.ChannelAnchor{Contribution: channel.Feishu, ChatID: assistantwire.ChannelChatID(chat), TopicID: assistantwire.ChannelTopicID(topic), ReplyTo: a.MessageID, Sequence: seq}
		before := len(channel.StoredAnchors(shared.Anchors, target.MachineID, target.SessionID))
		shared.Anchors = shared.Anchors.With(target.MachineID, target.SessionID, anchor)
		if len(channel.StoredAnchors(shared.Anchors, target.MachineID, target.SessionID)) != before+1 {
			return fmt.Errorf("no free reply position for %q", key)
		}
	}
	for key, a := range st.Topics {
		if unbound[key] {
			continue
		}
		target := st.TopicSessions[key].Target
		saved, ok := shared.Anchors.Resolve(target.MachineID, target.SessionID, channel.AnchorID(channel.Feishu, a.MessageID))
		if !ok || string(saved.ChatID)+"/"+string(saved.TopicID) != key {
			return fmt.Errorf("ambiguous or excess reply anchor %q", key)
		}
	}
	p.Threads = rows
	// Each address keeps its own queue even if two bindings currently point
	// at the same conversation. A later /new must only reset one address.
	p.Topics = &assistantwire.ChannelTopics{Aliases: map[string]assistantwire.ChannelTopicID{}, Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{}}
	for key, b := range rows {
		id := assistantwire.ChannelTopicID(channel.AnchorID(channel.Feishu, key))
		topic := assistantwire.ChannelTopic{Generation: 1, Binding: *b}
		if strings.HasPrefix(key, "v2:") {
			topic.StructuredKey = key
		}
		p.Topics.Aliases[key] = id
		p.Topics.Entities[id] = topic
	}
	return nil
}

func restoreThreads(st *botState, p *transferPrefs, groups, defaultGroups map[string]bool, anchors channel.Anchors) error {
	rows := p.Threads
	knownTopics := map[string]bool{}
	if p.Topics != nil {
		markKnownTopic := func(routeKey string) {
			for group := range groups {
				if suffix, ok := strings.CutPrefix(routeKey, channel.TopicKey(group, "")); ok {
					knownTopics[group+"/"+suffix] = true
				}
			}
		}
		for key, id := range p.Topics.Aliases {
			entity, ok := p.Topics.Entities[id]
			if !ok {
				return fmt.Errorf("unknown topic binding %q", key)
			}
			markKnownTopic(key)
			markKnownTopic(entity.StructuredKey)
		}
		rows = channel.LegacyBindings(p.Topics)
		if p.Threads != nil && !maps.EqualFunc(rows, p.Threads, func(a, b *assistantwire.ChannelThreadBinding) bool { return a != nil && b != nil && *a == *b }) {
			return errors.New("channel topic and reply bindings disagree")
		}
	}
	privateRows, topicRows := 0, 0
	for key := range rows {
		if strings.HasPrefix(key, channel.TopicKeyPrefix) {
			topicRows++
		} else {
			privateRows++
		}
	}
	if privateRows > botThreadsKeep || topicRows > botThreadsKeep {
		return errors.New("bot thread capacity exceeded")
	}
	threads := map[string]*botThread{}
	sessions := map[string]*botThread{}
	topics := map[string]*topicAnchor{}
	for key, b := range rows {
		if b == nil || b.SessionID == "" || b.MachineID == "" || b.At.IsZero() {
			return fmt.Errorf("incomplete channel binding %q", key)
		}
		chat, topic := "", ""
		old := st.Threads[key]
		if strings.HasPrefix(key, "v2:") {
			for group := range groups {
				if suffix, ok := strings.CutPrefix(key, channel.TopicKey(group, "")); ok {
					chat, topic = group, suffix
					break
				}
			}
			if chat == "" || topic == "" || strings.Contains(topic, "/") {
				return fmt.Errorf("cannot identify group route %q", key)
			}
			key = chat + "/" + topic
			old = st.TopicSessions[key]
		}
		target := botTarget{Kind: targetPersona, MachineID: string(b.MachineID), SessionID: string(b.SessionID)}
		next := &botThread{Target: target, At: b.At}
		if old != nil && old.Target.MachineID == target.MachineID && old.Target.SessionID == target.SessionID {
			next.Target = old.Target
			next.Title = old.Title
		}
		if chat == "" {
			threads[key] = next
			continue
		}
		sessions[key] = next
		if a := st.Topics[key]; a != nil {
			topics[key] = a
		}
		for _, a := range channel.StoredAnchors(anchors, target.MachineID, target.SessionID) {
			if a.Contribution != channel.Feishu || string(a.ChatID) != chat || string(a.TopicID) != topic {
				continue
			}
			if prev := topics[key]; prev == nil || a.ReplyTo != prev.MessageID {
				next := &topicAnchor{MessageID: a.ReplyTo, At: b.At}
				if prev != nil {
					next.MessageID, next.Fallbacks = formats.PushTopicAnchor(prev.MessageID, prev.Fallbacks, a.ReplyTo)
				}
				topics[key] = next
			}
			break
		}
	}
	// Preserve default-topic reply positions that had no conversation route at
	// takeover. A binding created by the successor was handled above and wins.
	for key, a := range st.Topics {
		if st.TopicSessions[key] != nil || sessions[key] != nil || knownTopics[key] {
			continue
		}
		chat, topic, ok := strings.Cut(key, "/")
		if a == nil || a.MessageID == "" || !ok || !groups[chat] || topic == "" || strings.Contains(topic, "/") {
			return fmt.Errorf("invalid topic anchor %q", key)
		}
		if !defaultGroups[chat] {
			return fmt.Errorf("unbound topic anchor %q", key)
		}
		topics[key] = a
	}
	if len(topics) > formats.TopicAnchorsKeep {
		return errors.New("bot topic capacity exceeded")
	}
	st.Threads, st.TopicSessions, st.Topics = threads, sessions, topics
	return nil
}

func readTransfer(raw json.RawMessage, dst any) error {
	if raw == nil {
		return nil
	}
	if string(raw) == "null" {
		return errors.New("missing bot handover state")
	}
	return json.Unmarshal(raw, dst)
}

// ConvertBotChat builds the complete replacement before any settings are
// written. The dormant native record supplies only historical titles, agent
// kinds and reply fallbacks. Active routes always come from the current side.
func ConvertBotChat(raw map[string]json.RawMessage, to capabilitywire.Owner, next func() (int64, error)) (map[string]any, error) {
	const bot = "bots.feishu"
	const prefs = "channels"
	const state = "channels.state"
	var cfg struct {
		Owner *struct {
			ID   string    `json:"open_id"`
			Chat string    `json:"chat_id"`
			At   time.Time `json:"at"`
		} `json:"owner"`
		Groups []struct {
			ID       string                      `json:"chat_id"`
			Space    string                      `json:"space"`
			TodoMode assistantwire.TopicTodoMode `json:"todo_mode"`
		} `json:"topic_chats"`
		Features map[string]bool `json:"features"`
	}
	cfg.Features = map[string]bool{"cards": true}
	var chat botState
	var shared transferState
	channels := map[string]json.RawMessage{}
	for k, dst := range map[string]any{bot: &cfg, botStateKey: &chat, prefs: &channels, state: &shared} {
		if err := readTransfer(raw[k], dst); err != nil {
			return nil, fmt.Errorf("read %s: %w", k, err)
		}
	}
	if cfg.Owner == nil || cfg.Owner.ID == "" || cfg.Owner.Chat == "" || cfg.Owner.At.IsZero() {
		return nil, errors.New("a paired owner and private chat are required")
	}
	pair := cfg.Owner.ID + "@" + strconv.FormatInt(cfg.Owner.At.Unix(), 10)
	if chat.Pairing != nil && *chat.Pairing != pair {
		return nil, errors.New("bot pairing changed")
	}
	if len(chat.Runs) != 0 || len(chat.Forwards) != 0 || slices.ContainsFunc(shared.Runs, func(r *channel.Run) bool { return r != nil && r.Channel == channel.Feishu }) {
		return nil, errors.New("bot has pending deliveries")
	}
	groups := map[string]bool{}
	defaultGroups := map[string]bool{}
	for _, g := range cfg.Groups {
		groups[g.ID] = true
		if strings.TrimSpace(g.Space) == "" && g.TodoMode.Effective() == assistantwire.TopicAnswerOnly {
			defaultGroups[g.ID] = true
		}
	}
	var p transferPrefs
	if err := readTransfer(channels[channel.Feishu], &p); err != nil {
		return nil, err
	}
	if shared.Seen == nil {
		shared.Seen = map[string][]string{}
	}
	if cfg.Features == nil {
		cfg.Features = map[string]bool{}
	}
	features := map[string]string{channel.FeatureAsks: "cards", channel.FeatureAllAsks: "all_cards", channel.FeaturePushes: "pushes", channel.FeatureSync: "sync"}
	updates := map[string]any{prefs: channels}
	if to == capabilitywire.OwnerExtension {
		if p.Target != nil || len(p.Threads) != 0 || p.Topics != nil && len(p.Topics.Aliases) != 0 {
			return nil, errors.New("the successor already has a route")
		}
		target, err := nativeTarget(chat.Current)
		if err != nil {
			return nil, err
		}
		p.Target = &target
		if err := projectThreads(&chat, &p, groups, defaultGroups, &shared, next); err != nil {
			return nil, err
		}
		seen := shared.Seen[channel.Feishu]
		for _, id := range chat.Seen {
			if !slices.Contains(seen, id) {
				seen = append(seen, id)
			}
		}
		if len(seen) > botSeenKeep {
			return nil, errors.New("channel receipt capacity exceeded")
		}
		shared.Seen[channel.Feishu] = seen
		p.Features = map[string]bool{}
		for feature, key := range features {
			p.Features[feature] = cfg.Features[key]
		}
	} else {
		if p.Target == nil || chat.Pairing == nil {
			return nil, errors.New("missing handover target or pairing")
		}
		target, err := restoredTarget(*p.Target)
		if err != nil {
			return nil, err
		}
		chat.Current = target
		if err := restoreThreads(&chat, &p, groups, defaultGroups, shared.Anchors); err != nil {
			return nil, err
		}
		chat.Seen = shared.Seen[channel.Feishu]
		if len(chat.Seen) > botSeenKeep {
			return nil, errors.New("bot receipt capacity exceeded")
		}
		delete(shared.Seen, channel.Feishu)
		shared.Anchors = shared.Anchors.Without(channel.Feishu)
		for feature, key := range features {
			if enabled, ok := p.Features[feature]; ok {
				cfg.Features[key] = enabled
			}
		}
		settings, err := patchTransfer(raw[bot], map[string]any{"features": cfg.Features})
		if err != nil {
			return nil, err
		}
		updates[bot] = settings
		p.Target, p.Threads, p.Topics = nil, nil, nil
	}
	p.Version++
	var err error
	channels[channel.Feishu], err = patchTransfer(channels[channel.Feishu], map[string]any{"target": p.Target, "features": p.Features, "thread_topics": p.Topics, "threads": p.Threads, "routing_version": p.Version})
	if err != nil {
		return nil, err
	}
	// Pending questions stay with the assistant; only their Feishu transport
	// locations and card buttons are cleared. The switch does not post the
	// questions again in the chat; the owner answers them in the Persona App
	// (docs/extensions/lark-migration.md).
	shared.Asks = slices.DeleteFunc(shared.Asks, func(a *channel.Ask) bool { return a != nil && a.Channel == channel.Feishu })
	updates[state], err = patchTransfer(raw[state], map[string]any{"seen": shared.Seen, "channel_anchor": shared.Anchors, "asks": shared.Asks})
	if err != nil {
		return nil, err
	}
	updates[botStateKey], err = patchTransfer(raw[botStateKey], map[string]any{"pairing": pair, "current": chat.Current, "threads": chat.Threads, "topics": chat.Topics, "topic_sessions": chat.TopicSessions, "seen": chat.Seen, "cards": nil, "board": nil})
	return updates, err
}

func patchTransfer(raw json.RawMessage, fields map[string]any) (json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	if err := readTransfer(raw, &out); err != nil {
		return nil, err
	}
	for key, value := range fields {
		data, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		if string(data) == "null" {
			delete(out, key)
		} else {
			out[key] = data
		}
	}
	return json.Marshal(out)
}

// WithChatTransfer holds only the native chat snapshot, after the shared
// route lock. A pending ordered delivery prevents migration.
func WithChatTransfer(l *Layer, change func() error) error {
	b := l.chat().fbot()
	if !b.mu.TryLock() {
		return errors.New("bot state is in use")
	}
	defer b.mu.Unlock()
	if b.line != nil {
		select {
		case <-b.line:
		default:
			return errors.New("bot message in progress")
		}
	}
	err := change()
	b.loaded, b.st, b.cards, b.status = false, botState{}, nil, nil
	b.ended, b.pressAt = nil, nil
	return err
}
