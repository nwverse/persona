import json
import os
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "src"))

from larkx_persona.connector import (
    Connector,
    TAG_FEED_GROUP,
    inbox_chat_hints,
    normalize_feed_groups_refresh_seconds,
    normalize_triage_feed_groups,
)
from larkx_persona.feed import (
    match_feed_groups,
    parse_feed_group_items_response,
    parse_feed_groups_response,
)
from larkx_persona.fixture import FixtureBackend, ME
from larkx_persona.main import Plugin
from larkx_persona.real import RealBackend
from larkx_persona.store import Store


class _RecordingHub:
    def __init__(self):
        self.calls = []
        self.events = []
        self.logs = []

    def call(self, method, params=None):
        self.calls.append((method, params))
        return {}

    def event(self, name, params=None):
        self.events.append((name, params))

    def log(self, message):
        self.logs.append(message)


class _FakeClientAPI:
    def __init__(self, handler):
        self._handler = handler
        self.calls = []

    def api(self, req_name, payload):
        self.calls.append((req_name, payload))
        return self._handler(req_name, payload)


class FeedGroupParserAndRealTests(unittest.TestCase):
    def test_parse_groups_and_match_skips_default_tabs_and_deleted(self):
        resp = {
            "feedGroups": [
                {"id": 100, "name": "listen", "type": "NORMAL", "isDefault": True},
                {"id": 201, "name": " listen ", "type": 1, "isDefault": False},
                {"id": 202, "name": "OnCall", "type": "NORMAL", "isDefault": False},
                {"id": 203, "name": "Removed", "type": 1, "isDefault": False},
            ],
            "deletedGroups": [{"id": 203}],
            "hasMore": False,
            "nextCursor": "",
        }
        groups, deleted, has_more, next_cursor, need_rebuilding = parse_feed_groups_response(resp)
        self.assertEqual(deleted, {"203"})
        self.assertFalse(has_more)
        self.assertEqual(next_cursor, "")
        self.assertFalse(need_rebuilding)
        active = [g for g in groups if g["id"] not in deleted]
        matched = match_feed_groups(active, ["LISTEN", "202"])
        self.assertEqual(matched, {"201": "listen", "202": "OnCall"})
        # Built-in default tab (id=100) must never match even when named "listen".
        self.assertNotIn("100", matched)

    def test_parse_group_items_admits_only_non_excluded_chats(self):
        resp = {
            "data": {
                201: {
                    "feedGroupItems": [
                        {"feedCardId": 7001, "feedCardType": 1, "exclude": False},
                        {"feedCardId": 7002, "feedCardType": "CHAT", "exclude": False},
                        {"feedCardId": 7003, "feedCardType": "CHAT", "exclude": True},
                        {"feedCardId": 7004, "feedCardType": "DOC", "exclude": False},
                    ],
                    "deletedFeedGroupItems": [
                        {"feedCardId": 7002, "feedCardType": 1},
                    ],
                    "hasMore": False,
                    "nextCursor": "",
                }
            }
        }
        found, added, removed, has_more, next_cursor, need_rebuilding = parse_feed_group_items_response(resp, "201")
        self.assertTrue(found)
        self.assertEqual(added, {"7001", "7002"})
        self.assertEqual(removed, {"7002", "7003"})
        self.assertEqual(added - removed, {"7001"})
        self.assertFalse(has_more)
        self.assertEqual(next_cursor, "")
        self.assertFalse(need_rebuilding)

    def test_real_feed_groups_paginates_and_resolves_complete_snapshot(self):
        def handler(req_name, payload):
            if req_name == "feed.PullFeedGroupsRequest":
                if not payload.get("cursor"):
                    return {
                        "feedGroups": [{"id": 501, "name": "listen", "type": 1, "isDefault": False}],
                        "hasMore": True,
                        "nextCursor": "g_p2",
                    }
                return {
                    "feedGroups": [{"id": 502, "name": "other", "type": 1, "isDefault": False}],
                    "hasMore": False,
                    "nextCursor": "",
                }
            if req_name == "feed.PullFeedGroupItemsRequest":
                args = payload["args"]["501"]
                if not args.get("cursor"):
                    return {
                        "data": {
                            "501": {
                                "feedGroupItems": [
                                    {"feedCardId": 9001, "feedCardType": 1},
                                    {"feedCardId": 9002, "feedCardType": 1},
                                ],
                                "hasMore": True,
                                "nextCursor": "i_p2",
                            }
                        }
                    }
                return {
                    "data": {
                        "501": {
                            "feedGroupItems": [
                                {"feedCardId": 9003, "feedCardType": "CHAT"},
                                {"feedCardId": 9002, "feedCardType": 1, "exclude": True},
                            ],
                            "hasMore": False,
                            "nextCursor": "",
                        }
                    }
                }
            raise AssertionError(f"unexpected rpc: {req_name}")

        real = RealBackend.__new__(RealBackend)
        real._lark = None
        real._client = _FakeClientAPI(handler)
        out = real.feed_groups(["listen"])
        self.assertTrue(out["complete"])
        self.assertEqual(out["groups"], {"listen": frozenset({"9001", "9003"})})
        self.assertEqual(out["group_ids"], {"listen": "501"})

    def test_real_feed_groups_fails_closed_on_half_page_or_stalled_cursor(self):
        def stalled_handler(req_name, payload):
            if req_name == "feed.PullFeedGroupsRequest":
                return {
                    "feedGroups": [{"id": 501, "name": "listen", "type": 1, "isDefault": False}],
                    "hasMore": False,
                }
            return {
                "data": {
                    "501": {
                        "feedGroupItems": [{"feedCardId": 9001, "feedCardType": 1}],
                        "hasMore": True,
                        "nextCursor": "",
                    }
                }
            }

        real = RealBackend.__new__(RealBackend)
        real._lark = None
        real._client = _FakeClientAPI(stalled_handler)
        out = real.feed_groups(["listen"])
        self.assertFalse(out["complete"])
        self.assertEqual(out["reason"], "group_items_cursor_stalled")

        def endless_handler(req_name, payload):
            if req_name == "feed.PullFeedGroupsRequest":
                c = int(payload.get("cursor") or 0) + 1
                return {"feedGroups": [], "hasMore": True, "nextCursor": str(c)}
            raise AssertionError("should not fetch items when groups incomplete")

        real._client = _FakeClientAPI(endless_handler)
        out2 = real.feed_groups(["listen"], max_pages=2)
        self.assertFalse(out2["complete"])
        self.assertEqual(out2["reason"], "groups_page_limit")

    def _strict_server_handler(self, groups_pages, items_pages_by_gid):
        """Enforce feed-group RPC count bounds: groups in 1..49, items in 1..199."""
        def handler(req_name, payload):
            if req_name == "feed.PullFeedGroupsRequest":
                count = payload.get("count")
                if not isinstance(count, int) or count <= 0 or count >= 50:
                    raise RuntimeError(f"HTTP 400 invalid PullFeedGroups count: {count!r}")
                cursor = payload.get("cursor", "")
                return groups_pages[cursor]
            if req_name == "feed.PullFeedGroupItemsRequest":
                args = payload.get("args") or {}
                if not args or len(args) > 10:
                    raise RuntimeError(f"HTTP 400 invalid PullFeedGroupItems args len: {len(args)}")
                data = {}
                for gid, item_args in args.items():
                    count = item_args.get("count")
                    if not isinstance(count, int) or count <= 0 or count >= 200:
                        raise RuntimeError(f"HTTP 400 invalid PullFeedGroupItems count: {count!r}")
                    cursor = item_args.get("cursor", "")
                    data[str(gid)] = items_pages_by_gid[str(gid)][cursor]
                return {"data": data}
            raise AssertionError(f"unexpected rpc: {req_name}")
        return handler

    def test_real_feed_groups_clamps_counts_independently_under_strict_server_bounds(self):
        groups_pages = {
            "": {
                "feedGroups": [{"id": 501, "name": "listen", "type": 1, "isDefault": False}],
                "hasMore": False,
                "nextCursor": "",
            }
        }
        items_pages = {
            "501": {
                "": {
                    "feedGroupItems": [{"feedCardId": 9001, "feedCardType": 1}],
                    "hasMore": False,
                    "nextCursor": "",
                }
            }
        }
        cases = [
            ({}, 49, 100),
            ({"page_size": None}, 49, 100),
            ({"page_size": 0}, 49, 100),
            ({"page_size": -5}, 1, 1),
            ({"page_size": 1}, 1, 1),
            ({"page_size": 20}, 20, 20),
            ({"page_size": 49}, 49, 49),
            ({"page_size": 50}, 49, 50),
            ({"page_size": 100}, 49, 100),
            ({"page_size": 199}, 49, 199),
            ({"page_size": 200}, 49, 199),
            ({"page_size": 500}, 49, 199),
        ]
        for kwargs, want_groups_count, want_items_count in cases:
            with self.subTest(kwargs=kwargs):
                real = RealBackend.__new__(RealBackend)
                real._lark = None
                fake_client = _FakeClientAPI(self._strict_server_handler(groups_pages, items_pages))
                real._client = fake_client
                out = real.feed_groups(["listen"], **kwargs)
                self.assertTrue(out["complete"])
                self.assertEqual(out["groups"], {"listen": frozenset({"9001"})})
                self.assertEqual(len(fake_client.calls), 2)
                req1_name, req1_payload = fake_client.calls[0]
                req2_name, req2_payload = fake_client.calls[1]
                self.assertEqual(req1_name, "feed.PullFeedGroupsRequest")
                self.assertEqual(req1_payload, {
                    "count": want_groups_count,
                    "isRebuilding": True,
                    "version": 1,
                })
                self.assertEqual(req2_name, "feed.PullFeedGroupItemsRequest")
                self.assertEqual(req2_payload, {
                    "args": {"501": {"count": want_items_count, "isRebuilding": True}},
                    "version": 1,
                })

    def test_real_feed_groups_small_page_multipage_and_six_group_set_match(self):
        expected_six = frozenset({"7001", "7002", "7003", "7004", "7005", "7006"})
        groups_pages = {
            "": {
                "feedGroups": [
                    {"id": 100, "name": "listen", "type": 1, "isDefault": True},
                    {"id": 502, "name": "temp", "type": 1, "isDefault": False},
                ],
                "hasMore": True,
                "nextCursor": "1000_502",
            },
            "1000_502": {
                "feedGroups": [
                    {"id": 501, "name": "listen", "type": 1, "isDefault": False},
                    {"id": 503, "name": "archived", "type": 1, "isDefault": False},
                ],
                "deletedGroups": [{"id": 503}],
                "hasMore": False,
                "nextCursor": "",
            },
        }
        items_pages = {
            "501": {
                "": {
                    "feedGroupItems": [
                        {"feedCardId": 7001, "feedCardType": 1},
                        {"feedCardId": 7002, "feedCardType": "CHAT"},
                    ],
                    "hasMore": True,
                    "nextCursor": "2000_7002",
                },
                "2000_7002": {
                    "feedGroupItems": [
                        {"feedCardId": 7003, "feedCardType": 1},
                        {"feedCardId": 7004, "feedCardType": 1},
                        {"feedCardId": 7099, "feedCardType": "DOC"},
                    ],
                    "hasMore": True,
                    "nextCursor": "2001_7004",
                },
                "2001_7004": {
                    "feedGroupItems": [
                        {"feedCardId": 7005, "feedCardType": 1},
                        {"feedCardId": 7006, "feedCardType": 1},
                        {"feedCardId": 7007, "feedCardType": 1, "exclude": True},
                    ],
                    "deletedFeedGroupItems": [{"feedCardId": 7008, "feedCardType": 1}],
                    "hasMore": False,
                    "nextCursor": "",
                },
            }
        }

        real = RealBackend.__new__(RealBackend)
        real._lark = None
        fake_client = _FakeClientAPI(self._strict_server_handler(groups_pages, items_pages))
        real._client = fake_client
        out = real.feed_groups(["listen"], page_size=2)
        self.assertTrue(out["complete"])
        resolved = out["groups"]["listen"]
        self.assertEqual(resolved, expected_six)
        self.assertEqual(len(resolved & expected_six), 6)
        self.assertEqual(len(resolved - expected_six), 0)
        self.assertEqual(len(expected_six - resolved), 0)

        group_calls = [p for name, p in fake_client.calls if name == "feed.PullFeedGroupsRequest"]
        item_calls = [p for name, p in fake_client.calls if name == "feed.PullFeedGroupItemsRequest"]
        self.assertEqual(group_calls, [
            {"count": 2, "isRebuilding": True, "version": 1},
            {"count": 2, "isRebuilding": True, "version": 1, "cursor": "1000_502"},
        ])
        self.assertEqual(item_calls, [
            {"args": {"501": {"count": 2, "isRebuilding": True}}, "version": 1},
            {"args": {"501": {"count": 2, "isRebuilding": True, "cursor": "2000_7002"}}, "version": 1},
            {"args": {"501": {"count": 2, "isRebuilding": True, "cursor": "2001_7004"}}, "version": 1},
        ])


class _FeedGroupBackend(FixtureBackend):
    def __init__(self, feed_groups_fn=None):
        super().__init__()
        self._feed_groups_fn = feed_groups_fn
        self.feed_group_calls = 0
        self._seeded_infos = {}

    def listen(self, on_live, on_link, stop, on_reaction=None):
        on_link("up")
        stop.wait(10)

    def chat_info(self, chat):
        if chat in self._seeded_infos:
            return dict(self._seeded_infos[chat])
        return super().chat_info(chat)

    def feed_groups(self, wanted_groups, *, page_size=100, max_pages=20):
        self.feed_group_calls += 1
        if self._feed_groups_fn is not None:
            return self._feed_groups_fn(wanted_groups)
        return super().feed_groups(wanted_groups, page_size=page_size, max_pages=max_pages)


class ConnectorFeedGroupsTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.db_path = os.path.join(self.tmp.name, "larkx.db")
        self.store = Store(self.db_path)
        self.hub = _RecordingHub()

    def tearDown(self):
        self.store.close()
        self.tmp.cleanup()

    def _seed_chat_message(self, conn, *, chat_id, name, kind="group", mute="muted",
                           msg_id="fg_default", sender="u_other", sender_name="Alice",
                           text="hello", at_me=False, pos=1):
        now = time.time()
        if hasattr(conn.backend, "_seeded_infos"):
            conn.backend._seeded_infos[chat_id] = {"name": name, "last_position": pos, "mute": mute}
        conn.store.upsert_feed_chat({
            "id": chat_id,
            "name": name,
            "kind": kind,
            "bot": False,
            "topic": False,
            "mute": mute,
            "collapsed": False,
            "done": False,
            "unread": 1,
            "read_position": 0,
            "last_position": pos,
            "estimate": pos,
            "last_at": now,
        }, now)
        conn.store.add_message({
            "id": msg_id,
            "chat": chat_id,
            "chat_kind": kind,
            "sender": sender,
            "at": now,
            "position": pos,
            "type": "TEXT",
            "text": text,
            "at_me": at_me,
            "at_all": False,
            "root": "",
            "parent": "",
        }, sender_name, sender == ME)

    def test_default_off_makes_zero_feed_group_calls_and_preserves_legacy_behavior(self):
        backend = _FeedGroupBackend()
        conn = Connector(backend, self.store, self.hub)
        try:
            conn._begin({"id": ME, "name": "Owner"})
            self._seed_chat_message(conn, chat_id="g_muted", name="Muted Group", mute="muted", msg_id="m_1")
            self._seed_chat_message(conn, chat_id="g_manual", name="Manual Group", mute="muted", msg_id="m_2")
            conn.inbox_triage_chats = frozenset({"g_manual"})
            things = {t["thread"]: t for t in conn.inbox_collect({})["things"]}
            self.assertNotIn("g_muted", things)
            self.assertIn("g_manual", things)
            self.assertEqual([t for t in things["g_manual"]["tags"] if t["key"] == TAG_FEED_GROUP], [])
            self.assertEqual(backend.feed_group_calls, 0)
        finally:
            conn.close()

    def test_feed_group_admission_tags_union_exclusion_dm_mention_and_settle(self):
        backend = _FeedGroupBackend(
            feed_groups_fn=lambda wanted: {
                "complete": True,
                "groups": {"listen": frozenset({"g_listen_muted", "g_listen_mention", "g_excluded"})},
                "group_ids": {"listen": "501"},
            }
        )
        conn = Connector(backend, self.store, self.hub)
        conn.inbox_triage_feed_groups = ("listen",)
        conn.inbox_triage_chats = frozenset({"g_manual_only"})
        conn.inbox_exclude_chats = frozenset({"g_excluded"})
        try:
            conn._begin({"id": ME, "name": "Owner"})
            self.assertTrue(conn._refresh_feed_groups())

            self._seed_chat_message(conn, chat_id="g_listen_muted", name="Listen Muted", mute="muted", msg_id="fg_m1", text="prod alert")
            self._seed_chat_message(conn, chat_id="g_listen_mention", name="Listen Mention", mute="muted", msg_id="fg_m2", text="@owner check", at_me=True)
            self._seed_chat_message(conn, chat_id="g_excluded", name="Excluded Listen", mute="normal", msg_id="fg_m3", text="private")
            self._seed_chat_message(conn, chat_id="g_manual_only", name="Manual Only", mute="muted", msg_id="fg_m4", text="manual update")
            self._seed_chat_message(conn, chat_id="g_other_normal", name="Other Normal", mute="normal", msg_id="fg_m5", text="chatting")
            self._seed_chat_message(conn, chat_id="g_other_muted", name="Other Muted", mute="muted", msg_id="fg_m6", text="noise")
            self._seed_chat_message(conn, chat_id="dm_1", name="Direct Bob", kind="dm", mute="normal", msg_id="fg_m7", text="hi")

            things = {t["thread"]: t for t in conn.inbox_collect({})["things"]}

            self.assertIn("g_listen_muted", things)
            listen_thing = things["g_listen_muted"]
            self.assertEqual(listen_thing["kind"], "group")
            self.assertNotEqual(listen_thing.get("tier"), "noise")
            self.assertIn({"key": TAG_FEED_GROUP, "value": "listen", "name": "listen"}, listen_thing["tags"])

            self.assertIn("g_listen_mention", things)
            mention_thing = things["g_listen_mention"]
            self.assertEqual(mention_thing["kind"], "mention")
            self.assertEqual([t for t in mention_thing["tags"] if t["key"] == TAG_FEED_GROUP], [])

            self.assertNotIn("g_excluded", things)
            self.assertFalse(conn._is_triage_opted_in("g_excluded"))
            self.assertEqual(conn._feed_groups_for_chat("g_excluded"), ())

            self.assertIn("g_manual_only", things)
            self.assertEqual(things["g_manual_only"]["kind"], "group")
            self.assertEqual([t for t in things["g_manual_only"]["tags"] if t["key"] == TAG_FEED_GROUP], [])

            self.assertIn("g_other_normal", things)
            self.assertEqual([t for t in things["g_other_normal"]["tags"] if t["key"] == TAG_FEED_GROUP], [])
            self.assertNotIn("g_other_muted", things)

            self.assertIn("dm_1", things)
            self.assertEqual(things["dm_1"]["kind"], "dm")
            self.assertEqual([t for t in things["dm_1"]["tags"] if t["key"] == TAG_FEED_GROUP], [])

            settled = conn.inbox_settle({
                "threads": ["g_listen_muted", "g_manual_only", "g_other_muted", "g_excluded"]
            })["settled"]
            self.assertNotIn("g_listen_muted", settled)
            self.assertNotIn("g_manual_only", settled)
            self.assertEqual(settled.get("g_other_muted"), "muted")
            self.assertEqual(settled.get("g_excluded"), "excluded")
        finally:
            conn.close()

    def test_multi_group_tags_topic_reply_and_removal_re_enables_mute_settle(self):
        state = {
            "groups": {
                "ops": frozenset({"g_multi"}),
                "listen": frozenset({"g_multi", "g_topic"}),
            },
            "group_ids": {"ops": "502", "listen": "501"},
        }
        backend = _FeedGroupBackend(feed_groups_fn=lambda wanted: {"complete": True, **state})
        conn = Connector(backend, self.store, self.hub)
        conn.inbox_triage_feed_groups = ("listen", "ops")
        try:
            conn._begin({"id": ME, "name": "Owner"})
            self.assertTrue(conn._refresh_feed_groups())
            now = time.time()
            self._seed_chat_message(conn, chat_id="g_multi", name="Multi Group", mute="muted", msg_id="m_multi", text="hello")
            conn.store.upsert_feed_chat({
                "id": "g_topic", "name": "Topic Group", "kind": "group", "bot": False, "topic": True,
                "mute": "muted", "collapsed": False, "done": False, "unread": 1,
                "read_position": 0, "last_position": 2, "estimate": 2, "last_at": now,
            }, now)
            conn.store.add_message({
                "id": "m_root", "chat": "g_topic", "chat_kind": "group", "sender": "u_a",
                "at": now - 5, "position": 1, "type": "TEXT", "text": "topic root",
                "at_me": False, "at_all": False, "root": "", "parent": "",
            }, "Alice", False)
            conn.store.add_message({
                "id": "m_reply", "chat": "g_topic", "chat_kind": "group", "sender": "u_b",
                "at": now, "position": 0, "type": "TEXT", "text": "topic reply",
                "at_me": False, "at_all": False, "root": "m_root", "parent": "m_root",
            }, "Bob", False)

            things = {t["thread"]: t for t in conn.inbox_collect({})["things"]}
            multi_tags = [t["value"] for t in things["g_multi"]["tags"] if t["key"] == TAG_FEED_GROUP]
            self.assertEqual(multi_tags, ["listen", "ops"])
            self.assertIn("g_topic:m_root", things)
            topic_tags = [t["value"] for t in things["g_topic:m_root"]["tags"] if t["key"] == TAG_FEED_GROUP]
            self.assertEqual(topic_tags, ["listen"])

            # Remove g_multi from all feed groups on next refresh -> muted group is no longer admitted and settles as muted.
            state["groups"] = {"listen": frozenset({"g_topic"}), "ops": frozenset()}
            self.assertTrue(conn._refresh_feed_groups())
            things_after = {t["thread"]: t for t in conn.inbox_collect({})["things"]}
            self.assertNotIn("g_multi", things_after)
            settled_after = conn.inbox_settle({"threads": ["g_multi", "g_topic:m_root"]})["settled"]
            self.assertEqual(settled_after.get("g_multi"), "muted")
            self.assertNotIn("g_topic:m_root", settled_after)
        finally:
            conn.close()

    def test_error_and_half_page_fail_closed_and_preserve_prior_snapshot(self):
        responses = [
            {"complete": False, "reason": "groups_page_limit"},
            {"complete": True, "groups": {"listen": frozenset({"g1"})}, "group_ids": {"listen": "501"}},
            RuntimeError("upstream timeout"),
        ]
        idx = {"n": 0}

        def fn(wanted):
            i = idx["n"]
            idx["n"] += 1
            item = responses[min(i, len(responses) - 1)]
            if isinstance(item, Exception):
                raise item
            return item

        backend = _FeedGroupBackend(feed_groups_fn=fn)
        conn = Connector(backend, self.store, self.hub)
        conn.inbox_triage_feed_groups = ("listen",)
        try:
            with conn._lock:
                conn._signed_in = True
                conn._account_id = ME
                conn._account_gen = 1
            self.assertFalse(conn._refresh_feed_groups(generation=1))
            self.assertEqual(conn._feed_groups_for_chat("g1"), ())

            self.assertTrue(conn._refresh_feed_groups(generation=1))
            self.assertEqual(conn._feed_groups_for_chat("g1"), ("listen",))

            self.assertFalse(conn._refresh_feed_groups(generation=1))
            self.assertEqual(conn._feed_groups_for_chat("g1"), ("listen",))
            self.assertEqual(conn._feed_groups_for_chat("g2"), ())
        finally:
            conn.close()

    def test_account_switch_and_in_flight_refresh_isolation(self):
        started = threading.Event()
        release = threading.Event()

        def slow_fn(wanted):
            started.set()
            release.wait(5)
            return {"complete": True, "groups": {"listen": frozenset({"g_acct_a"})}, "group_ids": {"listen": "501"}}

        backend = _FeedGroupBackend(feed_groups_fn=slow_fn)
        conn = Connector(backend, self.store, self.hub)
        conn.inbox_triage_feed_groups = ("listen",)
        try:
            with conn._lock:
                conn._signed_in = True
                conn._account_id = "u_account_a"
                conn._account_gen = 1
            t = threading.Thread(target=conn._refresh_feed_groups, kwargs={"generation": 1})
            t.start()
            self.assertTrue(started.wait(2))

            conn._invalidate_session(clear_reactions=False)
            with conn._lock:
                conn._signed_in = True
                conn._account_id = "u_account_b"
                conn._account_gen = 2
            release.set()
            t.join(2)

            self.assertEqual(conn._feed_groups_for_chat("g_acct_a"), ())
            self.assertFalse(conn._is_triage_opted_in("g_acct_a"))
        finally:
            conn.close()

    def test_account_switch_connect_refresh_waits_for_stale_inflight_refresh(self):
        started = threading.Event()
        release = threading.Event()
        calls = {"n": 0}

        def fn(wanted):
            calls["n"] += 1
            if calls["n"] == 1:
                started.set()
                release.wait(5)
                return {"complete": True, "groups": {"listen": frozenset({"g_acct_a"})}, "group_ids": {"listen": "501"}}
            return {"complete": True, "groups": {"listen": frozenset({"g_acct_b"})}, "group_ids": {"listen": "502"}}

        backend = _FeedGroupBackend(feed_groups_fn=fn)
        conn = Connector(backend, self.store, self.hub)
        conn.inbox_triage_feed_groups = ("listen",)
        try:
            with conn._lock:
                conn._signed_in = True
                conn._account_id = "u_account_a"
                conn._account_gen = 1
            t_old = threading.Thread(target=conn._refresh_feed_groups, kwargs={"generation": 1, "wait": False})
            t_old.start()
            self.assertTrue(started.wait(2))

            conn._invalidate_session(clear_reactions=False)
            with conn._lock:
                conn._signed_in = True
                conn._account_id = "u_account_b"
                conn._account_gen = 2

            res = {"ok": False}
            t_new = threading.Thread(
                target=lambda: res.__setitem__("ok", conn._refresh_feed_groups(generation=2, wait=True))
            )
            t_new.start()
            release.set()
            t_old.join(2)
            t_new.join(2)

            self.assertTrue(res["ok"])
            self.assertEqual(conn._feed_groups_for_chat("g_acct_a"), ())
            self.assertEqual(conn._feed_groups_for_chat("g_acct_b"), ("listen",))
        finally:
            conn.close()

    def test_reconnect_and_background_refresh_do_not_block_live_messages(self):
        current = {"chats": frozenset({"g1"})}
        refreshed = threading.Event()

        def fn(wanted):
            refreshed.set()
            return {"complete": True, "groups": {"listen": current["chats"]}, "group_ids": {"listen": "501"}}

        backend = _FeedGroupBackend(feed_groups_fn=fn)
        conn = Connector(backend, self.store, self.hub)
        conn.inbox_triage_feed_groups = ("listen",)
        try:
            conn._begin({"id": ME, "name": "Owner"})
            self.assertTrue(refreshed.wait(3))
            self.assertEqual(conn._feed_groups_for_chat("g1"), ("listen",))
            calls_before = backend.feed_group_calls
            conn._on_live({
                "id": "m_live_1", "chat": "g1", "chat_kind": "group", "sender": "u_other",
                "sender_name": "Bob", "at": time.time(), "position": 10, "type": "TEXT",
                "text": "fast live msg", "at_me": False, "at_all": False, "root": "", "parent": "",
            })
            self.assertEqual(backend.feed_group_calls, calls_before)
            current["chats"] = frozenset({"g1", "g2"})
            refreshed.clear()
            conn._sync_feed_on_connect(generation=conn._account_gen)
            self.assertEqual(conn._feed_groups_for_chat("g2"), ("listen",))
        finally:
            conn.close()

    def test_config_normalization_manifest_l10n_and_plugin_initialize(self):
        self.assertEqual(
            normalize_triage_feed_groups([" listen ", "", "LISTEN", "ops\nbad", "ops", "x" * 101]),
            ("listen", "ops"),
        )
        self.assertEqual(normalize_feed_groups_refresh_seconds(None), 300)
        self.assertEqual(normalize_feed_groups_refresh_seconds(10), 60)
        self.assertEqual(normalize_feed_groups_refresh_seconds(9999), 3600)
        self.assertEqual(normalize_feed_groups_refresh_seconds(120), 120)
        hints = inbox_chat_hints({"inbox_triage_feed_groups": ["listen", "  "]}, frozenset(), frozenset())
        self.assertTrue(any("inbox_triage_feed_groups" in h for h in hints))

        root = Path(__file__).resolve().parents[1]
        manifest = json.loads((root / "persona-extension.json").read_text(encoding="utf-8"))
        props = manifest["configuration"]["properties"]
        self.assertEqual(props["inbox_triage_feed_groups"]["default"], [])
        self.assertEqual(props["inbox_triage_feed_groups_refresh_seconds"]["default"], 300)
        for lang in ("en", "zh-Hans", "ja"):
            cfg_l10n = json.loads((root / "l10n" / f"{lang}.json").read_text(encoding="utf-8"))["configuration"]
            for key in ("inbox_triage_feed_groups", "inbox_triage_feed_groups_refresh_seconds"):
                self.assertTrue(cfg_l10n[key]["title"], f"missing title for {lang}.{key}")
                self.assertTrue(cfg_l10n[key]["description"], f"missing description for {lang}.{key}")

        class _Peer:
            def call(self, m, p=None):
                return {}
            def event(self, n, p=None):
                pass

        plugin = Plugin(manifest, lambda data_dir, region: _FeedGroupBackend())
        plugin.peer = _Peer()
        plugin.initialize({
            "protocol": 1,
            "data_dir": self.tmp.name,
            "config": {
                "inbox_triage_feed_groups": ["listen"],
                "inbox_triage_feed_groups_refresh_seconds": 180,
            },
        })
        try:
            self.assertEqual(plugin.connector.inbox_triage_feed_groups, ("listen",))
            self.assertEqual(plugin.connector.inbox_triage_feed_groups_refresh_seconds, 180)
        finally:
            plugin.connector.close()


if __name__ == "__main__":
    unittest.main()
