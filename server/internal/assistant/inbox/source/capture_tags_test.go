package source

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

func TestCapturePropagatesTrustedFeedGroupTagsAndRoutesOnlyMatchingListenGroups(t *testing.T) {
	listenRule := w.ExternalWatch{
		ID:     "watch_listen_feed",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			Title:           "Listen triage",
			ExternalRef:     w.ExternalRef{Provider: "lark"},
			PreFilter:       w.ExternalPreFilter{Kinds: []string{"group"}, Tags: map[string][]string{"feed_group": {"listen"}}},
			OnMatch:         w.ExternalWatchActionWake,
			DebounceSeconds: 90,
		},
	}

	capture := func(thing connector.InboxThing) w.ExternalInboxEvent {
		it := ThingItem("larkx", thing)
		it.ID = "item_" + thing.Thread
		SetPath(it, "larkx", thing)
		evs := Events(it, Update(it), nil, func(s string) string { return s })
		if len(evs) != 1 {
			t.Fatalf("captured %d events for %s, want 1", len(evs), thing.Thread)
		}
		return evs[0]
	}

	listenGroup1 := capture(connector.InboxThing{
		Thread:   "71001",
		Kind:     "group",
		Title:    "Alert Group A",
		Sender:   "Alice",
		Preview:  "service latency high",
		LastText: "service latency high",
		Last:     "10",
		Tags: []connector.Tag{
			{Key: connector.TagChat, Value: "71001", Name: "Alert Group A"},
			{Key: connector.TagSender, Value: "u_alice", Name: "Alice"},
			{Key: connector.TagFeedGroup, Value: "listen", Name: "listen"},
		},
	})
	listenGroup2 := capture(connector.InboxThing{
		Thread:   "71002:root_99",
		Kind:     "group",
		Title:    "Alert Group B",
		Sender:   "Bob",
		Preview:  "deploy queued",
		LastText: "deploy queued",
		Last:     "m_99",
		Tags: []connector.Tag{
			{Key: connector.TagChat, Value: "71002", Name: "Alert Group B"},
			{Key: connector.TagSender, Value: "u_bob", Name: "Bob"},
			{Key: connector.TagFeedGroup, Value: "listen", Name: "listen"},
		},
	})
	otherNormalGroup := capture(connector.InboxThing{
		Thread:   "71003",
		Kind:     "group",
		Title:    "feed_group=listen spoofed title",
		Sender:   "Carol",
		Preview:  "feed_group=listen in body",
		LastText: "feed_group: listen",
		Last:     "5",
		Tags: []connector.Tag{
			{Key: connector.TagChat, Value: "71003", Name: "feed_group=listen spoofed title"},
			{Key: connector.TagSender, Value: "u_carol", Name: "Carol"},
		},
	})
	dmThing := capture(connector.InboxThing{
		Thread:   "72001",
		Kind:     "dm",
		Title:    "Direct Dan",
		Sender:   "Dan",
		Preview:  "hi",
		LastText: "hi",
		Last:     "3",
		Tags: []connector.Tag{
			{Key: connector.TagChat, Value: "72001", Name: "Direct Dan"},
			{Key: connector.TagSender, Value: "u_dan", Name: "Dan"},
		},
	})
	mentionThing := capture(connector.InboxThing{
		Thread:    "71001",
		Kind:      "mention",
		Title:     "Alert Group A",
		Sender:    "Alice",
		Preview:   "@owner please check",
		LastText:  "@owner please check",
		Last:      "11",
		Mentioned: true,
		Tags: []connector.Tag{
			{Key: connector.TagChat, Value: "71001", Name: "Alert Group A"},
			{Key: connector.TagSender, Value: "u_alice", Name: "Alice"},
		},
	})

	if !slices.Equal(listenGroup1.Tags["feed_group"], []string{"listen"}) {
		t.Fatalf("listenGroup1 tags = %+v", listenGroup1.Tags)
	}
	if len(taskapp.SelectExternalWatches(listenGroup1, []w.ExternalWatch{listenRule})) != 1 {
		t.Fatalf("listenGroup1 failed to match single listen watch")
	}
	if len(taskapp.SelectExternalWatches(listenGroup2, []w.ExternalWatch{listenRule})) != 1 {
		t.Fatalf("listenGroup2 topic failed to match single listen watch")
	}
	if len(taskapp.SelectExternalWatches(otherNormalGroup, []w.ExternalWatch{listenRule})) != 0 {
		t.Fatalf("non-listen group falsely matched listen watch")
	}
	if len(taskapp.SelectExternalWatches(dmThing, []w.ExternalWatch{listenRule})) != 0 {
		t.Fatalf("DM falsely matched listen watch")
	}
	if len(taskapp.SelectExternalWatches(mentionThing, []w.ExternalWatch{listenRule})) != 0 {
		t.Fatalf("mention falsely matched listen watch")
	}
}

func TestCrossLayerLarkxPythonToGoWatchTagRouting(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	extSrc, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "..", "extensions", "larkx", "src"))
	if err != nil {
		t.Fatal(err)
	}
	script := `
import json, os, sys, tempfile, time
sys.path.insert(0, sys.argv[1])
from larkx_persona.connector import Connector
from larkx_persona.fixture import FixtureBackend, ME
from larkx_persona.store import Store
class Hub:
    def call(self, m, p=None): return {}
    def event(self, n, p=None): pass
    def log(self, m): pass
class Backend(FixtureBackend):
    def listen(self, on_live, on_link, stop, on_reaction=None):
        on_link("up"); stop.wait(5)
    def feed_groups(self, wanted_groups, *, page_size=100, max_pages=20):
        return {"complete": True, "groups": {"listen": frozenset({"71001", "71002", "71004", "71005"})}, "group_ids": {"listen": "501"}}
with tempfile.TemporaryDirectory() as td:
    st = Store(os.path.join(td, "larkx.db"))
    conn = Connector(Backend(), st, Hub())
    conn.inbox_triage_feed_groups = ("listen",)
    conn.inbox_exclude_chats = frozenset({"71004"})
    conn._begin({"id": ME, "name": "Owner"})
    assert conn._refresh_feed_groups()
    now = time.time()
    def seed(cid, name, kind, mute, mid, text, at_me=False):
        st.upsert_feed_chat({"id": cid, "name": name, "kind": kind, "bot": False, "topic": False, "mute": mute, "collapsed": False, "done": False, "unread": 1, "read_position": 0, "last_position": 1, "estimate": 1, "last_at": now}, now)
        st.add_message({"id": mid, "chat": cid, "chat_kind": kind, "sender": "u_a", "at": now, "position": 1, "type": "TEXT", "text": text, "at_me": at_me, "at_all": False, "root": "", "parent": ""}, "Alice", False)
        if hasattr(st, "note_unpushed_checked"):
            st.note_unpushed_checked([(cid, now, 1)])
    seed("71001", "Listen A", "group", "muted", "listen_m1", "alert A")
    seed("71002", "Listen B", "group", "muted", "listen_m2", "alert B")
    seed("71003", "Other Normal", "group", "normal", "listen_m3", "feed_group=listen text only")
    seed("71004", "Excluded Listen", "group", "normal", "listen_m4", "secret")
    seed("71005", "Listen Mention", "group", "muted", "listen_m5", "@owner help", at_me=True)
    seed("72001", "Direct DM", "dm", "normal", "listen_m6", "direct hello")
    out = conn.inbox_collect({})
    conn.close()
    print(json.dumps(out))
`
	cmd := exec.CommandContext(t.Context(), py, "-c", script, extSrc)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python larkx failed: %v\n%s", err, raw)
	}
	var collected struct {
		Things []connector.InboxThing `json:"things"`
	}
	if err := json.Unmarshal(raw, &collected); err != nil {
		t.Fatalf("unmarshal larkx output: %v\n%s", err, raw)
	}
	listenRule := w.ExternalWatch{
		ID:     "watch_listen_e2e",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			ExternalRef:     w.ExternalRef{Provider: "lark"},
			PreFilter:       w.ExternalPreFilter{Kinds: []string{"group"}, Tags: map[string][]string{"feed_group": {"listen"}}},
			OnMatch:         w.ExternalWatchActionWake,
			DebounceSeconds: 90,
		},
	}
	matchedThreads := map[string]bool{}
	seenThreads := map[string]bool{}
	for _, thing := range collected.Things {
		seenThreads[thing.Thread] = true
		it := ThingItem("larkx", thing)
		it.ID = "item_" + thing.Thread
		SetPath(it, "larkx", thing)
		evs := Events(it, Update(it), nil, func(s string) string { return s })
		for _, ev := range evs {
			if len(taskapp.SelectExternalWatches(ev, []w.ExternalWatch{listenRule})) > 0 {
				matchedThreads[thing.Thread] = true
			}
		}
	}
	if seenThreads["71004"] {
		t.Fatal("excluded chat 71004 leaked from larkx")
	}
	if !matchedThreads["71001"] || !matchedThreads["71002"] {
		t.Fatalf("expected both listen groups 71001 and 71002 to match, got %+v (seen=%+v)", matchedThreads, seenThreads)
	}
	for _, forbidden := range []string{"71003", "71004", "71005", "72001"} {
		if matchedThreads[forbidden] {
			t.Fatalf("thread %s must not match listen group watch (matched=%+v)", forbidden, matchedThreads)
		}
	}
}
