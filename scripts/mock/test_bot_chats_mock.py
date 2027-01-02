#!/usr/bin/env python3
"""The bot chats mock (scripts/mock/bot_chats_mock.py, #50237): two questions in two chats, the list, one chat per clientId
through a lost answer, an answer about another bot refused, a closed chat opened, and a Home Chat that moves on.

    python3 -B -m unittest scripts/mock/test_bot_chats_mock.py
"""
import importlib
import json
import os
from pathlib import Path
import sys
import unittest
from unittest.mock import patch
from urllib.parse import quote

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import mock_domains  # noqa: E402
from test_orca_bots_mock import Handler  # noqa: E402

SWITCHES = {"MOCK_ORCA_BOTS": "1", "MOCK_BOT_CHATS": "1", "MOCK_SESSIONS_LIST": ""}


def mount():
    pushed = []
    namespace = {
        "MACHINES": [{"id": m, "name": n, "online": True, "home": "/home/me"} for m, n in (("server", "Server"), ("macbook", "MacBook"), ("studio", "Mac Studio"))],
        "SESSIONS": [], "ITEMS": {}, "INTERACTIONS": [], "AGENT_DIRS_HIDDEN": {},
        "sess": lambda mid, sid, title, cwd, status, state, space, index, *rest, **kw: {
            "machine_id": mid, "session_id": sid, "title": title, "cwd": cwd, "state": state, "space_index": index, **kw},
        "it": lambda role, kind, minutes, **kw: {"role": role, "kind": kind, **kw},
        "tool": lambda name, given, result, minutes: [{"kind": "tool_use"}],
        "ago": lambda **kw: "2026-01-01T00:00:00Z", "later": lambda **kw: "2026-01-02T00:00:00Z",
        "personal_listed": lambda hidden: [], "personal_sources": lambda: [], "broadcast": pushed.append,
    }
    registry = mock_domains.Registry(namespace)
    with patch.dict(os.environ, SWITCHES):
        bots = importlib.reload(importlib.import_module("orca_bots_mock"))
        bots.register(mock_domains.Domain(registry, "orca_bots_mock"))
        module = importlib.reload(importlib.import_module("bot_chats_mock"))
        module.register(mock_domains.Domain(registry, "bot_chats_mock"))

    def call(method, path, body=None):
        h = Handler(path)
        if not registry.http(h, method, path.split("?")[0], json.dumps(body).encode() if body is not None else b""):
            return None
        return h.sent.pop()

    return namespace, call, bots, module, pushed


class BotChatsMockTests(unittest.TestCase):
    def setUp(self):
        self.hub, self.call, self.bots, self.module, self.pushed = mount()
        self.path = "/api/v1/agents/sessions/" + quote(self.bots.source_of("release") + ":endpoint", safe="") + "/chats"
        self.about = {"machineId": "macbook", "botId": self.bots.source_of("release")}

    def row(self, title="Release bot"):
        rows = self.call("GET", "/api/v1/agents/sessions")[1]["sessions"]
        return next(r for r in rows if r["title"] == title)["bot"]

    def test_two_questions_wait_in_two_chats(self):
        bot = self.row()
        self.assertEqual([(w["id"], w["sessionId"]) for w in bot["waiting"]],
                         [("orcaitem_branch", self.module.BRANCH), ("orcaitem_release", self.bots.chat_of("release"))])
        self.assertEqual((bot["status"], bot["needsYou"], bot["chatsAvailable"]), ("needs_you", 2, True))
        cards = {i["id"]: i["session_id"] for i in self.hub["INTERACTIONS"]}
        for question in bot["waiting"]:
            self.assertEqual(cards[question["id"]], question["sessionId"], "the card is in the chat the row names")
        self.assertFalse(self.row("Travel desk")["chatsAvailable"])

    def test_a_chat_starts_once_through_a_lost_answer(self):
        before = len(self.hub["SESSIONS"])
        body = {**self.about, "clientId": "c-1"}
        self.call("GET", "/mock/bot-chats?lose=1")
        self.assertEqual(self.call("POST", self.path, body)[0], 502)
        status, answer = self.call("POST", self.path, body)
        self.assertEqual((status, answer["botId"]), (200, self.about["botId"]))
        self.assertEqual(self.call("POST", self.path, body)[1], answer)
        self.assertEqual(len(self.hub["SESSIONS"]), before + 1)
        self.assertNotEqual(self.call("POST", self.path, {**self.about, "clientId": "c-2"})[1]["chatId"], answer["chatId"])
        self.assertEqual(self.call("GET", "/mock/bot-chats")[1]["starts"], ["c-1"] * 3 + ["c-2"])

    def test_refusals(self):
        self.assertEqual(self.call("POST", self.path, {**self.about, "botId": "other", "clientId": "c"})[0], 400)
        self.call("GET", "/mock/bot-chats?unresolved=1")
        self.assertEqual(self.call("POST", self.path, {**self.about, "clientId": "c"})[1]["code"], "bot_chat_unresolved")
        self.call("GET", "/mock/bot-chats?readonly=1")
        self.assertFalse(self.call("GET", self.path)[1]["canCreate"])
        self.assertEqual(self.call("POST", self.path, {**self.about, "clientId": "c"})[0], 403)

    def test_a_closed_chat_opens_and_home_moves_on(self):
        closed = next(c for c in self.call("GET", self.path)[1]["chats"] if c["chatId"] == "closed")
        self.assertTrue(closed["canOpen"] and "sessionId" not in closed)
        self.assertEqual(self.call("POST", self.path + "/open", {**self.about, "chatId": "closed"})[1]["sessionId"], self.module.CLOSED)
        old = self.bots.chat_of("release")
        moved = self.call("GET", "/mock/bot-chats?move_home=1")[1]["home"]
        homes = {s["session_id"]: s["bot"]["home"] for s in self.hub["SESSIONS"] if s.get("bot", {}).get("id") == self.about["botId"]}
        self.assertEqual((homes[old], homes[moved], self.row()["sessionId"]), (False, True, moved))
        self.call("GET", "/mock/bot-chats?reset=1")
        self.assertEqual(self.row()["sessionId"], old)


if __name__ == "__main__":
    unittest.main()
