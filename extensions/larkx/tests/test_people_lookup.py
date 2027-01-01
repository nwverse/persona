import json
import os
import sys
import tempfile
import threading
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SRC = str(ROOT / "src")
if SRC not in sys.path:
    sys.path.insert(0, SRC)

from larkx_persona.connector import Connector
from larkx_persona.fixture import FixtureBackend
from larkx_persona.main import Plugin
from larkx_persona.people_lookup import PeopleLookup, parse_lark_person_query
from larkx_persona.store import Store


class FakeHub:
    def __init__(self):
        self.logs = []
        self.events = []

    def call(self, method, params):
        return {}

    def emit(self, event, params):
        self.events.append((event, params))

    def log(self, line):
        self.logs.append(line)


class CountingBackend(FixtureBackend):
    def __init__(self, records):
        super().__init__()
        self.records = records
        self.search_calls = []

    def search(self, query):
        self.search_calls.append(query)
        q = (query or "").strip().lower()
        out = []
        for r in self.records:
            hay = " ".join(str(r.get(k) or "") for k in ("id", "title", "name", "handle", "email", "en_name")).lower()
            if q and q in hay:
                out.append(dict(r))
        return out


class PeopleLookupTest(unittest.TestCase):
    def test_parse_lark_person_query(self):
        self.assertEqual(parse_lark_person_query("alice"), "alice")
        self.assertEqual(parse_lark_person_query("@alice"), "alice")
        self.assertEqual(parse_lark_person_query("lark:alice"), "alice")
        self.assertEqual(parse_lark_person_query("feishu:u_1"), "u_1")
        self.assertEqual(parse_lark_person_query("persona://person/alice"), "alice")
        self.assertEqual(parse_lark_person_query("persona://person/"), "")
        self.assertEqual(parse_lark_person_query("persona://person/lark/alice"), "alice")
        self.assertEqual(parse_lark_person_query("persona://person/github/octocat"), "")
        self.assertEqual(parse_lark_person_query("github:octocat"), "")
        self.assertEqual(parse_lark_person_query("src/app.py"), "")

    def test_exact_unique_resolve_cache_and_card(self):
        now = [1000.0]
        records = [
            {
                "type": "user",
                "id": "u_alice",
                "title": "Alice Zhang",
                "handle": "alice.z",
                "email": "alice.z@example.com",
                "department": "Engineering",
                "description": "Builds Persona",
                "avatar_url": "https://avatars.example.com/alice.png",
            },
            # Ambiguous duplicate name: must NOT match when queried by "Alex"
            {"type": "user", "id": "u_alex_1", "title": "Alex", "handle": "alex1"},
            {"type": "user", "id": "u_alex_2", "title": "Alex", "handle": "alex2"},
            # Group chat with matching title: must NOT match as a person
            {"type": "chat", "id": "c_eng", "title": "engineering"},
        ]
        backend = CountingBackend(records)
        with tempfile.TemporaryDirectory() as tmp:
            store = Store(os.path.join(tmp, "larkx.db"))
            store.set_name("u_local", "Local Contact")
            conn = Connector(backend, store, FakeHub())
            conn._signed_in = True
            lookup = PeopleLookup(conn, clock=lambda: now[0])

            res = lookup.resolve({
                "contribution": "larkx",
                "queries": [
                    "@alice.z",
                    "alice.z@example.com",
                    "Alex",
                    "engineering",
                    "Local Contact",
                    "alice",  # partial substring only -> must NOT match
                    "persona://person/lark/u_alice",
                    "persona://person/github/octocat",
                ],
            })
            by_query = {m["query"]: m for m in res["matches"]}
            self.assertEqual(set(by_query.keys()), {
                "@alice.z",
                "alice.z@example.com",
                "Local Contact",
                "persona://person/lark/u_alice",
            })
            alice = by_query["@alice.z"]
            self.assertEqual(alice["id"], "u_alice")
            self.assertEqual(alice["name"], "Alice Zhang")
            self.assertEqual(alice["handle"], "alice.z")
            self.assertEqual(alice["subtitle"], "Engineering")
            self.assertEqual(alice["avatar_ref"], "https://avatars.example.com/alice.png")
            self.assertEqual(alice["source_label"], "Lark")
            self.assertTrue(alice["has_card"])
            self.assertTrue(any(a["kind"] == "open_chat" and a["user_id"] == "u_alice" for a in alice["actions"]))

            # Repeat query within TTL hits cache without calling backend.search again.
            calls_before = len(backend.search_calls)
            res2 = lookup.resolve({"contribution": "larkx", "queries": ["@alice.z", "Alex", "alice"]})
            self.assertEqual(len(res2["matches"]), 1)
            self.assertEqual(len(backend.search_calls), calls_before)

            # Card fetches cached detail without extra backend call and localizes by ui_lang.
            card = lookup.card({"contribution": "larkx", "id": "u_alice"})
            self.assertTrue(card["found"])
            self.assertEqual(card["name"], "Alice Zhang")
            self.assertEqual(card["subtitle"], "Engineering")
            self.assertEqual(len(backend.search_calls), calls_before)

            card_zh = lookup.card({"contribution": "larkx", "id": "u_alice", "ui_lang": "zh-Hans"})
            self.assertEqual(card_zh["source_label"], "飞书")
            self.assertEqual([f["label"] for f in card_zh["card_fields"]], ["部门", "邮箱", "简介"])
            self.assertEqual([a["label"] for a in card_zh["actions"]], ["发消息", "复制 ID"])
            self.assertEqual(len(backend.search_calls), calls_before)

            card_ja = lookup.card({"contribution": "larkx", "id": "u_alice", "ui_lang": "ja"})
            self.assertEqual([f["label"] for f in card_ja["card_fields"]], ["部署", "メール", "自己紹介"])
            self.assertEqual([a["label"] for a in card_ja["actions"]], ["メッセージ", "ID をコピー"])

            res_zh = lookup.resolve({"contribution": "larkx", "queries": ["@alice.z"], "ui_lang": "zh-CN"})
            self.assertEqual(res_zh["matches"][0]["source_label"], "飞书")
            self.assertEqual(res_zh["matches"][0]["card_fields"][0]["label"], "部门")
            self.assertEqual(res_zh["matches"][0]["actions"][0]["label"], "发消息")

            # Negative cache expires after 60s; positive stays cached for 300s.
            now[0] += 70.0
            lookup.resolve({"contribution": "larkx", "queries": ["@alice.z", "alice"]})
            self.assertEqual(len(backend.search_calls), calls_before + 1)
            self.assertEqual(backend.search_calls[-1], "alice")

            store.close()

    def test_plugin_rpc_dispatch(self):
        manifest = json.loads((ROOT / "persona-extension.json").read_text(encoding="utf-8"))
        self.assertIn("people_lookup", manifest["contributes"])
        with tempfile.TemporaryDirectory() as tmp:
            plugin = Plugin(manifest, lambda data_dir, region: FixtureBackend())
            plugin.initialize({
                "protocol": 1,
                "extension": {"data_dir": tmp},
                "config": {},
            })
            plugin.connector._signed_in = True
            res = plugin.handle("people_lookup.resolve", {
                "contribution": "larkx",
                "queries": ["example_contact", "nonexistent_var"],
            })
            self.assertEqual(len(res["matches"]), 1)
            self.assertEqual(res["matches"][0]["name"], "示例联系人")
            card = plugin.handle("people_lookup.card", {
                "contribution": "larkx",
                "id": "u_a",
            })
            self.assertTrue(card["found"])
            self.assertEqual(card["name"], "示例联系人")
            plugin.connector.close()

    def test_parallel_batch_and_partial_results_on_deadline(self):
        lock = threading.Lock()
        in_flight = [0]
        max_in_flight = [0]
        two_entered = threading.Event()
        release_fast = threading.Event()
        release_slow = threading.Event()

        class ParallelBackend(FixtureBackend):
            def search(self, query):
                q = (query or "").strip().lower()
                if q in ("alice", "bob"):
                    with lock:
                        in_flight[0] += 1
                        if in_flight[0] > max_in_flight[0]:
                            max_in_flight[0] = in_flight[0]
                        if in_flight[0] >= 2:
                            two_entered.set()
                    release_fast.wait(timeout=2.0)
                    with lock:
                        in_flight[0] -= 1
                    return [{"type": "user", "id": "u_" + q, "title": q.capitalize(), "handle": q}]
                if q == "slow":
                    release_slow.wait(timeout=2.0)
                    return [{"type": "user", "id": "u_slow", "title": "Slow", "handle": "slow"}]
                return []

        def releaser():
            if two_entered.wait(timeout=1.0):
                release_fast.set()

        t = threading.Thread(target=releaser, daemon=True)
        t.start()
        try:
            with tempfile.TemporaryDirectory() as tmp:
                store = Store(os.path.join(tmp, "larkx.db"))
                conn = Connector(ParallelBackend(), store, FakeHub())
                conn._signed_in = True
                lookup = PeopleLookup(conn, batch_budget=0.25, max_workers=4)
                res = lookup.resolve({
                    "contribution": "larkx",
                    "queries": ["alice", "bob", "slow"],
                })
                self.assertGreaterEqual(max_in_flight[0], 2)
                self.assertEqual([m["query"] for m in res["matches"]], ["alice", "bob"])
                release_slow.set()
                store.close()
        finally:
            release_fast.set()
            release_slow.set()
            t.join(timeout=1.0)

    def test_backend_search_exception_is_not_negatively_cached(self):
        now = [1000.0]

        class FlakyBackend(FixtureBackend):
            def __init__(self):
                super().__init__()
                self.calls = 0

            def search(self, query):
                self.calls += 1
                if self.calls == 1:
                    raise RuntimeError("transient rate limit")
                return [
                    {
                        "type": "user",
                        "id": "u_flaky",
                        "title": "Flaky User",
                        "handle": "flaky_user",
                    }
                ]

        backend = FlakyBackend()
        with tempfile.TemporaryDirectory() as tmp:
            store = Store(os.path.join(tmp, "larkx.db"))
            conn = Connector(backend, store, FakeHub())
            conn._signed_in = True
            lookup = PeopleLookup(conn, clock=lambda: now[0])

            # First call fails transiently -> miss, but must NOT populate the 60s negative cache.
            res1 = lookup.resolve({"contribution": "larkx", "queries": ["@flaky_user"]})
            self.assertEqual(res1["matches"], [])
            self.assertEqual(backend.calls, 1)

            # Immediate retry at the exact same clock timestamp must re-query and resolve cleanly.
            res2 = lookup.resolve({"contribution": "larkx", "queries": ["@flaky_user"]})
            self.assertEqual(len(res2["matches"]), 1)
            self.assertEqual(res2["matches"][0]["id"], "u_flaky")
            self.assertEqual(res2["matches"][0]["name"], "Flaky User")
            self.assertEqual(backend.calls, 2)

            # Positive result is now cached.
            res3 = lookup.resolve({"contribution": "larkx", "queries": ["@flaky_user"]})
            self.assertEqual(len(res3["matches"]), 1)
            self.assertEqual(backend.calls, 2)
            store.close()


if __name__ == "__main__":
    unittest.main()
