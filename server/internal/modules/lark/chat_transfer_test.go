package lark

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"pgregory.net/rapid"
)

func chatSnapshot(st botState) map[string]json.RawMessage {
	raw, _ := json.Marshal(st)
	return map[string]json.RawMessage{
		botStateKey: raw, "bots.feishu": json.RawMessage(`{"app_id":"app","owner":{"open_id":"owner","chat_id":"dm","at":"2026-01-01T00:00:00Z"},"topic_chats":[{"chat_id":"group"}],"features":{"cards":true,"pushes":true,"reports":true}}`),
		"channels":       json.RawMessage(`{"another":{"target":{"kind":"main"}}}`),
		"channels.state": json.RawMessage(`{"asks":[{"channel":"feishu","id":"expired"},{"channel":"another","id":"keep"}],"seen":{"another":["1"]}}`),
	}
}

func testSequence() func() (int64, error) {
	var seq int64
	return func() (int64, error) { seq++; return seq, nil }
}

func TestRapidChatTransferRoundTrip(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		pair := "owner@1767225600"
		st := botState{Pairing: &pair, Current: botTarget{Kind: targetMain}, Threads: map[string]*botThread{}, TopicSessions: map[string]*botThread{}, Topics: map[string]*topicAnchor{}}
		n := rapid.IntRange(1, 30).Draw(rt, "conversations")
		for i := range n {
			key := fmt.Sprintf("om_%d", i)
			thread := &botThread{Target: botTarget{Kind: rapid.SampledFrom([]string{targetPersona, targetAgent}).Draw(rt, "kind"), MachineID: "machine", SessionID: fmt.Sprintf("s%d", i)}, Title: key, At: now.Add(time.Duration(i) * time.Minute)}
			st.Threads[key] = thread
			topic := "group/t" + key
			st.TopicSessions[topic] = thread
			st.Topics[topic] = &topicAnchor{MessageID: key, Fallbacks: []string{"prior"}, At: thread.At}
			st.Seen = append(st.Seen, key)
			if rapid.Bool().Draw(rt, "current") {
				st.Current = thread.Target
			}
		}
		snapshot := chatSnapshot(st)
		moved, err := ConvertBotChat(snapshot, capabilitywire.OwnerExtension, testSequence())
		if err != nil {
			rt.Fatal(err)
		}
		for key, v := range moved {
			snapshot[key], err = json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
		}
		var pref map[string]transferPrefs
		var shared transferState
		if json.Unmarshal(snapshot["channels"], &pref) != nil || json.Unmarshal(snapshot["channels.state"], &shared) != nil {
			rt.Fatal("unreadable successor state")
		}
		p := pref[channel.Feishu]
		if p.Topics == nil || len(p.Topics.Entities) != 2*n || !p.Features[channel.FeatureAsks] || !p.Features[channel.FeaturePushes] || pref["another"].Target == nil || len(shared.Asks) != 1 || shared.Asks[0].ID != "keep" || !reflect.DeepEqual(shared.Seen[channel.Feishu], st.Seen) {
			rt.Fatal("transfer lost receipts, bindings, settings or other channels")
		}
		for mid, thread := range st.Threads {
			a, ok := shared.Anchors.Lookup(thread.Target.MachineID, thread.Target.SessionID)
			if !ok || a.ReplyTo != mid || a.ChatID != "group" || a.Private {
				rt.Fatal("reply root dropped")
			}
			topic := channel.TopicKey("group", "t"+mid)
			if p.Topics.Aliases[topic] == p.Topics.Aliases[mid] || string(p.Topics.Entities[p.Topics.Aliases[topic]].Binding.SessionID) != thread.Target.SessionID {
				rt.Fatal("reply and topic merged")
			}
		}
		back, err := ConvertBotChat(snapshot, capabilitywire.OwnerBuiltin, testSequence())
		if err != nil {
			rt.Fatal(err)
		}
		var got botState
		if err := json.Unmarshal(back[botStateKey].(json.RawMessage), &got); err != nil || !reflect.DeepEqual(got, st) {
			rt.Fatalf("round trip differed: %v %+v", err, got)
		}
	})
}

func TestChatHandbackReadsNewProgress(t *testing.T) {
	snapshot := chatSnapshot(botState{Current: botTarget{Kind: targetMain}, Seen: []string{"old"}})
	moved, err := ConvertBotChat(snapshot, capabilitywire.OwnerExtension, testSequence())
	if err != nil {
		t.Fatal(err)
	}
	for key, v := range moved {
		snapshot[key], err = json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
	}
	snapshot["channels"] = json.RawMessage(`{"feishu":{"target":{"kind":"conversation","machine_id":"m","session_id":"next"},"features":{"pushes":false},"threads":{"v2:topic:5:group:topic":{"machine_id":"m","session_id":"second","at":"2026-01-01T11:11:11Z"}}}}`)
	snapshot["channels.state"] = json.RawMessage(`{"seen":{"feishu":["old","new"]},"channel_anchor":{"m/second":{"contribution":"feishu","chat_id":"group","topic_id":"topic","reply_to":"latest","sequence":2}}}`)
	got, err := ConvertBotChat(snapshot, capabilitywire.OwnerBuiltin, testSequence())
	if err != nil {
		t.Fatal(err)
	}
	var restored botState
	var config struct {
		Features map[string]bool `json:"features"`
	}
	if json.Unmarshal(got[botStateKey].(json.RawMessage), &restored) != nil || json.Unmarshal(got["bots.feishu"].(json.RawMessage), &config) != nil {
		t.Fatal("invalid native state")
	}
	if restored.Current.SessionID != "next" || restored.TopicSessions["group/topic"].Target.SessionID != "second" || restored.Topics["group/topic"].MessageID != "latest" || len(restored.Seen) != 2 || config.Features["pushes"] || !config.Features["reports"] {
		t.Fatalf("stale native state %+v", restored)
	}
}

func applyChatUpdates(t *testing.T, raw map[string]json.RawMessage, updates map[string]any) {
	t.Helper()
	for key, value := range updates {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		raw[key] = data
	}
}

func convertChatRoundTrip(t *testing.T, st botState, mutatePlugin func(*transferPrefs, *transferState)) (botState, transferPrefs, transferPrefs) {
	t.Helper()
	raw := chatSnapshot(st)
	moved, err := ConvertBotChat(raw, capabilitywire.OwnerExtension, testSequence())
	if err != nil {
		t.Fatalf("takeover: %v", err)
	}
	applyChatUpdates(t, raw, moved)
	var before, after transferPrefs
	var shared transferState
	var all map[string]transferPrefs
	if err := json.Unmarshal(raw["channels"], &all); err != nil {
		t.Fatal(err)
	}
	before = all[channel.Feishu]
	if mutatePlugin != nil {
		if err := json.Unmarshal(raw["channels.state"], &shared); err != nil {
			t.Fatal(err)
		}
		mutatePlugin(&before, &shared)
		all[channel.Feishu] = before
		raw["channels"], _ = json.Marshal(all)
		raw["channels.state"], _ = json.Marshal(shared)
	}
	back, err := ConvertBotChat(raw, capabilitywire.OwnerBuiltin, testSequence())
	if err != nil {
		t.Fatalf("handback: %v", err)
	}
	applyChatUpdates(t, raw, back)
	var got botState
	if err := json.Unmarshal(raw[botStateKey], &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw["channels"], &all); err != nil {
		t.Fatal(err)
	}
	after = all[channel.Feishu]
	return got, before, after
}

func TestChatTransferDefaultGroupAnchorRoundTrip(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	anchor := &topicAnchor{MessageID: "om_default", Fallbacks: []string{"om_previous"}, At: at}
	st := botState{
		Current: botTarget{Kind: targetMain},
		Threads: map[string]*botThread{}, TopicSessions: map[string]*botThread{},
		Topics: map[string]*topicAnchor{"group/omt_default": anchor},
		Seen:   []string{"om_default"},
	}
	got, before, _ := convertChatRoundTrip(t, st, nil)
	if !reflect.DeepEqual(got.Topics, st.Topics) {
		t.Fatalf("topic positions changed:\n got %+v\nwant %+v", got.Topics, st.Topics)
	}
	if len(before.Threads) != 0 || before.Topics != nil && len(before.Topics.Aliases) != 0 {
		t.Fatalf("unbound default topic became a conversation route: %+v", before)
	}
	if !reflect.DeepEqual(got.Seen, st.Seen) {
		t.Fatalf("receipts changed: %v", got.Seen)
	}

	t.Run("observing a command keeps the reply position", func(t *testing.T) {
		got, _, _ := convertChatRoundTrip(t, st, func(p *transferPrefs, _ *transferState) {
			key := channel.TopicKey("group", "omt_default")
			p.Topics.Aliases[key] = "observed"
			p.Topics.Entities["observed"] = assistantwire.ChannelTopic{
				Generation: 1, StructuredKey: key, Binding: assistantwire.ChannelThreadBinding{At: at.Add(time.Minute)},
			}
		})
		if !reflect.DeepEqual(got.Topics, st.Topics) || len(got.TopicSessions) != 0 {
			t.Fatalf("command changed the dormant topic: %+v", got)
		}
	})

	t.Run("a space binding still requires a session", func(t *testing.T) {
		raw := chatSnapshot(st)
		raw["bots.feishu"] = json.RawMessage(`{"owner":{"open_id":"owner","chat_id":"dm","at":"2026-01-01T00:00:00Z"},"topic_chats":[{"chat_id":"group","space":"research"}]}`)
		if updates, err := ConvertBotChat(raw, capabilitywire.OwnerExtension, testSequence()); err == nil || len(updates) != 0 {
			t.Fatalf("space-bound orphan accepted: %+v %v", updates, err)
		}
	})
	t.Run("plugin binding wins on handback", func(t *testing.T) {
		got, _, _ := convertChatRoundTrip(t, st, func(p *transferPrefs, shared *transferState) {
			key := channel.TopicKey("group", "omt_default")
			binding := &assistantwire.ChannelThreadBinding{MachineID: "m", SessionID: "s-plugin", At: at.Add(time.Minute)}
			p.Threads = map[string]*assistantwire.ChannelThreadBinding{key: binding}
			p.Topics = &assistantwire.ChannelTopics{Aliases: map[string]assistantwire.ChannelTopicID{}, Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{}}
			id := assistantwire.ChannelTopicID("plugin-topic")
			p.Topics.Aliases[key] = id
			p.Topics.Entities[id] = assistantwire.ChannelTopic{Generation: 1, StructuredKey: key, Binding: *binding}
			shared.Anchors = shared.Anchors.With("m", "s-plugin", assistantwire.ChannelAnchor{Contribution: channel.Feishu, ChatID: "group", TopicID: "omt_default", ReplyTo: "om_plugin", Sequence: 100})
		})
		session := got.TopicSessions["group/omt_default"]
		if session == nil || session.Target.SessionID != "s-plugin" || got.Topics["group/omt_default"].MessageID != "om_plugin" {
			t.Fatalf("plugin route was overwritten: session=%+v topic=%+v", session, got.Topics["group/omt_default"])
		}
	})
	t.Run("a reset topic is not restored from the old anchor", func(t *testing.T) {
		got, _, _ := convertChatRoundTrip(t, st, func(p *transferPrefs, _ *transferState) {
			key := channel.TopicKey("group", "omt_default")
			p.Threads = nil
			p.Topics = &assistantwire.ChannelTopics{Aliases: map[string]assistantwire.ChannelTopicID{}, Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{}}
			id := assistantwire.ChannelTopicID("plugin-reset")
			p.Topics.Aliases[key] = id
			p.Topics.Entities[id] = assistantwire.ChannelTopic{Generation: 2, StructuredKey: key, Binding: assistantwire.ChannelThreadBinding{At: at.Add(time.Minute)}}
		})
		if _, exists := got.Topics["group/omt_default"]; exists {
			t.Fatalf("old anchor revived after successor reset: %+v", got.Topics)
		}
		if got.TopicSessions["group/omt_default"] != nil {
			t.Fatalf("reset topic regained an old session: %+v", got.TopicSessions)
		}
	})
}

func TestChatTransferPrivateReplies(t *testing.T) {
	current := botTarget{Kind: targetPersona, MachineID: "m", SessionID: "elsewhere"}
	for _, tc := range []struct {
		id     string
		thread botThread
	}{
		{"digest", botThread{Target: botTarget{Kind: targetMain}, Title: "Summary", At: time.Now().UTC()}},
		{"undated", botThread{Target: botTarget{Kind: targetAgent, MachineID: "m", SessionID: "agent"}, Title: "Older card"}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			st := botState{Current: current, Threads: map[string]*botThread{tc.id: &tc.thread}}
			start := time.Now().UTC()
			got, prefs, _ := convertChatRoundTrip(t, st, nil)
			entity := prefs.Topics.Entities[prefs.Topics.Aliases[tc.id]]
			if entity.Generation != 1 || got.Current != current || got.Threads[tc.id] == nil {
				t.Fatalf("lost reply or changed private target: %+v %+v", entity, got)
			}
			if tc.thread.Target.Kind == targetMain && (!entity.Binding.Main || entity.Binding.SessionID != "" || prefs.Threads[tc.id] != nil) {
				t.Fatalf("main reply became a fixed session: %+v", entity)
			}
			thread := *got.Threads[tc.id]
			if tc.thread.At.IsZero() {
				if entity.Binding.At.Before(start) || !thread.At.Equal(entity.Binding.At) || prefs.Threads[tc.id] == nil {
					t.Fatalf("undated reply would expire on first use: %+v", entity)
				}
				thread.At = time.Time{}
			}
			if !reflect.DeepEqual(thread, tc.thread) {
				t.Fatalf("reply changed: got %+v want %+v", thread, tc.thread)
			}
		})
	}
}

func TestRapidChatTransferDormantAnchor(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		at := time.Unix(100, 0).UTC()
		anchor := &topicAnchor{MessageID: "root", Fallbacks: []string{"older"}, At: at}
		st := botState{Topics: map[string]*topicAnchor{"group/topic": anchor}}
		key := channel.TopicKey("group", "topic")
		entity := assistantwire.ChannelTopic{Generation: rapid.Uint64Range(0, 4).Draw(rt, "generation"), StructuredKey: key}
		bound := rapid.Bool().Draw(rt, "bound")
		if bound {
			entity.Binding = assistantwire.ChannelThreadBinding{MachineID: "m", SessionID: "s", At: at}
		}
		if rapid.Bool().Draw(rt, "opaque alias") {
			key = "message"
		}
		p := &transferPrefs{Topics: &assistantwire.ChannelTopics{
			Aliases:  map[string]assistantwire.ChannelTopicID{key: "id"},
			Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{"id": entity},
		}}
		groups := map[string]bool{"group": true}
		if err := restoreThreads(&st, p, groups, groups, nil, nil); err != nil {
			rt.Fatal(err)
		}
		want := !bound && entity.Generation <= 1
		if got := st.Topics["group/topic"]; (got != nil) != want || want && !reflect.DeepEqual(got, anchor) {
			rt.Fatalf("dormant anchor after %+v: %+v", entity, got)
		}
	})
}

func TestChatTransferChatRoutes(t *testing.T) {
	at := time.Now().UTC()
	st := botState{Current: botTarget{Kind: targetMain}}
	rows := map[string]*assistantwire.ChannelThreadBinding{
		"v2:group:group": {MachineID: "m", SessionID: "group-session", At: at},
		"v2:direct:dm":   {MachineID: "m", SessionID: "private-session", At: at},
	}
	got, _, cleared := convertChatRoundTrip(t, st, func(p *transferPrefs, _ *transferState) {
		p.Threads, p.Topics = rows, nil
	})
	if got.Current != st.Current || len(got.Topics) != 0 || cleared.Threads != nil || cleared.Topics != nil {
		t.Fatalf("chat routes changed the private target or created a topic: %+v %+v", got, cleared)
	}
	again, prefs, _ := convertChatRoundTrip(t, got, nil)
	if !reflect.DeepEqual(prefs.Threads, rows) || !reflect.DeepEqual(again, got) {
		t.Fatalf("chat route drift: %+v %+v", prefs, again)
	}
	for key := range rows {
		if topic := prefs.Topics.Entities[prefs.Topics.Aliases[key]]; topic.StructuredKey != "" || topic.Binding != *rows[key] {
			t.Fatalf("chat route became a topic: %s %+v", key, topic)
		}
	}
}

func TestChatTransferRejectsForeignRoutes(t *testing.T) {
	for _, key := range []string{"v2:unknown:group", "v2:group:", "v2:group:other", "v2:direct:", "v2:direct:group", "v2:direct:dm:extra", "v2:topic:4:group:t", "v2:topic:5:group:"} {
		t.Run(key, func(t *testing.T) {
			at := time.Now().UTC()
			raw := chatSnapshot(botState{Threads: map[string]*botThread{key: {Target: botTarget{Kind: targetPersona, MachineID: "m", SessionID: "s"}, At: at}}})
			if updates, err := ConvertBotChat(raw, capabilitywire.OwnerExtension, testSequence()); err == nil || updates != nil {
				t.Fatalf("imported reserved reply key %q", key)
			}
			raw = chatSnapshot(botState{})
			moved, err := ConvertBotChat(raw, capabilitywire.OwnerExtension, testSequence())
			if err != nil {
				t.Fatal(err)
			}
			applyChatUpdates(t, raw, moved)
			p := transferPrefs{Target: &channel.Target{Kind: channel.TargetMain}, Threads: map[string]*assistantwire.ChannelThreadBinding{
				key: {MachineID: "m", SessionID: "s", At: at},
			}}
			raw["channels"], _ = json.Marshal(map[string]transferPrefs{channel.Feishu: p})
			if updates, err := ConvertBotChat(raw, capabilitywire.OwnerBuiltin, testSequence()); err == nil || updates != nil {
				t.Fatalf("restored foreign route %q", key)
			}
			p.Threads = nil
			p.Topics = &assistantwire.ChannelTopics{
				Aliases:  map[string]assistantwire.ChannelTopicID{key: "unbound"},
				Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{"unbound": {Generation: 1}},
			}
			raw["channels"], _ = json.Marshal(map[string]transferPrefs{channel.Feishu: p})
			if updates, err := ConvertBotChat(raw, capabilitywire.OwnerBuiltin, testSequence()); err == nil || updates != nil {
				t.Fatalf("accepted unknown unbound alias %q", key)
			}
		})
	}
}

func TestChatTransferHeavyPrivateRepliesAndTopic(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	thread := &botThread{Target: botTarget{Kind: targetPersona, MachineID: "m", SessionID: "s-topic"}, At: at}
	st := botState{Current: botTarget{Kind: targetMain}, Threads: map[string]*botThread{}, TopicSessions: map[string]*botThread{}, Topics: map[string]*topicAnchor{}}
	for i := range botThreadsKeep {
		st.Threads[fmt.Sprintf("om_reply_%03d", i)] = &botThread{Target: botTarget{Kind: targetPersona, MachineID: "m", SessionID: fmt.Sprintf("s%d", i)}, At: at}
		st.Seen = append(st.Seen, fmt.Sprintf("seen-%03d", i%botSeenKeep))
	}
	// Keep exactly the native receipt budget while making all 300 ids distinct.
	st.Seen = nil
	for i := range botSeenKeep {
		st.Seen = append(st.Seen, fmt.Sprintf("seen-%03d", i))
	}
	st.TopicSessions["group/omt_bound"] = thread
	st.Topics["group/omt_bound"] = &topicAnchor{MessageID: "om_bound", At: at}
	got, before, _ := convertChatRoundTrip(t, st, nil)
	if len(before.Threads) != botThreadsKeep+1 || len(got.Threads) != botThreadsKeep || len(got.TopicSessions) != 1 {
		t.Fatalf("routes after round trip: shared=%d private=%d topics=%d", len(before.Threads), len(got.Threads), len(got.TopicSessions))
	}
	if !reflect.DeepEqual(got.Seen, st.Seen) {
		t.Fatalf("receipts differ: got %d want %d", len(got.Seen), len(st.Seen))
	}
	for key, original := range st.Threads {
		if got.Threads[key] == nil || got.Threads[key].Target.SessionID != original.Target.SessionID {
			t.Fatalf("private route %s lost: %+v", key, got.Threads[key])
		}
	}
	if got.TopicSessions["group/omt_bound"].Target.SessionID != "s-topic" || got.Topics["group/omt_bound"].MessageID != "om_bound" {
		t.Fatalf("bound topic changed: %+v %+v", got.TopicSessions, got.Topics)
	}

	t.Run("a real overflow is still refused", func(t *testing.T) {
		raw := chatSnapshot(st)
		rawState, _ := json.Marshal(st)
		var overflow botState
		_ = json.Unmarshal(rawState, &overflow)
		overflow.TopicSessions["group/omt_extra"] = thread
		for i := 1; i < botThreadsKeep; i++ {
			overflow.TopicSessions[fmt.Sprintf("group/omt_%03d", i)] = thread
		}
		raw[botStateKey], _ = json.Marshal(overflow)
		if updates, err := ConvertBotChat(raw, capabilitywire.OwnerExtension, testSequence()); err == nil || len(updates) != 0 {
			t.Fatalf("topic overflow accepted: %v", err)
		}
	})
}

func TestChatTransferRefusesLoss(t *testing.T) {
	stale := "unrelated"
	many := map[string]*botThread{}
	for i := range botThreadsKeep + 1 {
		many[fmt.Sprint(i)] = &botThread{}
	}
	for name, st := range map[string]botState{
		"pair":                {Pairing: &stale},
		"threads":             {Threads: many},
		"missing destination": {TopicSessions: map[string]*botThread{"other/group": nil}},
		"orphan anchor":       {Topics: map[string]*topicAnchor{"other/group": {MessageID: "x"}}},
		"task":                {Current: botTarget{Kind: targetPersona, Task: true}},
		"incomplete agent":    {Current: botTarget{Kind: targetAgent}},
		"empty reply":         {Threads: map[string]*botThread{"om": {}}},
		"new conversation":    {Threads: map[string]*botThread{"om": {Target: botTarget{Kind: targetPersona}}}},
		"main with a session": {Threads: map[string]*botThread{"om": {Target: botTarget{Kind: targetMain, SessionID: "s"}}}},
		"main group topic":    {TopicSessions: map[string]*botThread{"group/t": {Target: botTarget{Kind: targetMain}}}},
		"foreign chat root": {Threads: map[string]*botThread{"v2:direct:dm": {
			Target:    botTarget{Kind: targetPersona, MachineID: "m", SessionID: "s"},
			ChatRoots: []assistantwire.ChannelAnchor{{Contribution: channel.Feishu, ChatID: "group", ReplyTo: "om", Sequence: 1}},
		}}},
		"receipts": {Seen: func() []string {
			var ids []string
			for i := range botSeenKeep + 1 {
				ids = append(ids, fmt.Sprint(i))
			}
			return ids
		}()},
	} {
		t.Run(name, func(t *testing.T) {
			raw := chatSnapshot(st)
			before := maps.Clone(raw)
			if updates, err := ConvertBotChat(raw, capabilitywire.OwnerExtension, testSequence()); err == nil || len(updates) > 0 || !reflect.DeepEqual(before, raw) {
				t.Fatalf("unsafe state accepted %+v, err=%v", updates, err)
			}
		})
	}
}

func TestChatTransferPreservesSharedConversation(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	thread := &botThread{Target: botTarget{Kind: targetPersona, MachineID: "m", SessionID: "s"}, At: at}
	native := botState{Current: botTarget{Kind: targetMain}, TopicSessions: map[string]*botThread{"group/a": thread, "group/b": thread}, Topics: map[string]*topicAnchor{
		"group/a": {MessageID: "first", At: at}, "group/b": {MessageID: "second", At: at},
	}}
	t.Run("full conversation belongs to another channel", func(t *testing.T) {
		raw := chatSnapshot(native)
		var saved channel.Anchors
		next := testSequence()
		for i := range 64 {
			seq, _ := next()
			saved = saved.With("m", "s", assistantwire.ChannelAnchor{Contribution: "another", ReplyTo: fmt.Sprint(i), Sequence: seq})
		}
		raw["channels.state"], _ = json.Marshal(transferState{Anchors: saved})
		if writes, err := ConvertBotChat(raw, capabilitywire.OwnerExtension, next); err == nil || len(writes) > 0 {
			t.Fatal("import displaced other replies")
		}
	})
	t.Run("both topics advance", func(t *testing.T) {
		raw := chatSnapshot(native)
		next := testSequence()
		moved, err := ConvertBotChat(raw, capabilitywire.OwnerExtension, next)
		if err != nil {
			t.Fatal(err)
		}
		for key, value := range moved {
			raw[key], _ = json.Marshal(value)
		}
		var shared transferState
		if err := json.Unmarshal(raw["channels.state"], &shared); err != nil {
			t.Fatal(err)
		}
		for _, topic := range []string{"a", "b"} {
			seq, _ := next()
			shared.Anchors = shared.Anchors.With("m", "s", assistantwire.ChannelAnchor{Contribution: channel.Feishu, ChatID: "group", TopicID: assistantwire.ChannelTopicID(topic), ReplyTo: "new-" + topic, Sequence: seq})
		}
		raw["channels.state"], _ = json.Marshal(shared)
		back, err := ConvertBotChat(raw, capabilitywire.OwnerBuiltin, next)
		if err != nil {
			t.Fatal(err)
		}
		var got botState
		if err := json.Unmarshal(back[botStateKey].(json.RawMessage), &got); err != nil {
			t.Fatal(err)
		}
		for topic, original := range map[string]string{"a": "first", "b": "second"} {
			a := got.Topics["group/"+topic]
			if a == nil || a.MessageID != "new-"+topic || len(a.Fallbacks) != 1 || a.Fallbacks[0] != original {
				t.Fatalf("topic %s lost its own reply: %+v", topic, a)
			}
		}
	})
}
