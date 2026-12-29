"""Structured trusted-sender rules (agent_trusted_rules) for full /agent triggers in larkx.

All IDs and messages here are synthetic. Run from extensions/larkx:
python3 -I -B -m unittest discover -s tests
"""
import json
import os
import sys
import tempfile
import time
import unittest

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from test_agent import ChannelHub  # noqa: E402
from test_connector import ME, Backend, message  # noqa: E402

from larkx_persona import main  # noqa: E402
from larkx_persona.agent_trusted import (  # noqa: E402
    AGENT_TRUSTED_WILDCARD_SENDER,
    DEFAULT_TRUSTED_PREFIX,
    MAX_AGENT_TRUSTED_RULES,
    TrustedRule,
    classify_trusted_chat_kind,
    match_trusted_prefix,
    normalize_agent_trusted_rules,
)
from larkx_persona.command_routes import normalize_command_threads  # noqa: E402
from larkx_persona.guest_rules import GuestRules
from larkx_persona.connector import AGENT_EMPTY, AGENT_PREFIX, AGENT_SUFFIX, Connector  # noqa: E402
from larkx_persona.fixture import FixtureBackend  # noqa: E402
from larkx_persona.hooks import Hooks  # noqa: E402
from larkx_persona.main import Plugin  # noqa: E402
from larkx_persona.real import normalize  # noqa: E402
from larkx_persona.routes import load_route_config  # noqa: E402
from larkx_persona.store import Store  # noqa: E402
from larkx_persona.wire import RpcError  # noqa: E402

TRUSTED = "u_trusted_1"
TRUSTED_2 = "u_trusted_2"
OTHER = "u_other"
DM_CHAT = "c_dm_1"
DM_CHAT_2 = "c_dm_2"
GROUP_CHAT = "c_group_1"
GROUP_CHAT_2 = "c_group_2"
OWNER_LABEL = "@OwnerExample"
OTHER_LABEL = "@ColleagueExample"


def with_mentions(m, *pairs):
    """Attach exact structured AT spans (user_id, label) to message m."""
    text = m["text"]
    spans, cursor = [], 0
    for uid, label in pairs:
        start = text.index(label, cursor)
        cursor = start + len(label)
        spans.append({"id": uid, "start": start, "end": cursor, "label": label})
    m["mentions"] = spans
    return m


class TrustedRuleValidationTest(unittest.TestCase):
    def test_empty_and_none_return_empty_tuple(self):
        self.assertEqual(normalize_agent_trusted_rules(None), ())
        self.assertEqual(normalize_agent_trusted_rules([]), ())

    def test_valid_rules_across_all_scopes_and_prefix_formats(self):
        rules = normalize_agent_trusted_rules([
            {"sender_id": TRUSTED, "scope": "chat", "chat_id": GROUP_CHAT},
            {"sender_id": TRUSTED, "scope": "dm", "prefixes": "/agent, >>; !ai\n/ask", "allow_mention": True, "allow_bot": None},
            {"sender_id": TRUSTED_2, "scope": "group", "prefixes": "/ops，/helpme；>>", "require_mention": True, "allow_bot": True},
            {"sender_id": TRUSTED_2, "scope": "all", "prefixes": ["/agent", ">>"], "allow_mention": False, "require_mention": None, "allow_bot": False},
        ])
        self.assertEqual(len(rules), 4)
        self.assertEqual(rules[0].prefixes, (DEFAULT_TRUSTED_PREFIX,))
        self.assertFalse(rules[0].allow_mention)
        self.assertFalse(rules[0].require_mention)
        self.assertFalse(rules[0].allow_bot)
        self.assertEqual(rules[1].prefixes, ("/agent", ">>", "!ai", "/ask"))
        self.assertTrue(rules[1].allow_mention)
        self.assertFalse(rules[1].require_mention)
        self.assertFalse(rules[1].allow_bot)
        self.assertEqual(rules[2].prefixes, ("/ops", "/helpme", ">>"))
        self.assertTrue(rules[2].require_mention)
        self.assertTrue(rules[2].allow_bot)
        self.assertEqual(rules[3].prefixes, ("/agent", ">>"))
        self.assertFalse(rules[3].require_mention)
        self.assertFalse(rules[3].allow_bot)

    def test_allow_bot_validation_and_deduplication(self):
        # allow_bot=False and allow_bot=True for the same sender/scope are distinct rules (sig includes allow_bot).
        rules = normalize_agent_trusted_rules([
            {"sender_id": TRUSTED, "scope": "group", "prefixes": "/agent", "allow_bot": False},
            {"sender_id": TRUSTED, "scope": "group", "prefixes": "/agent", "allow_bot": True},
        ])
        self.assertEqual(len(rules), 2)
        self.assertFalse(rules[0].allow_bot)
        self.assertTrue(rules[1].allow_bot)

        # None normalizes to False and collides with explicit False in deduplication.
        with self.assertRaises(ValueError):
            normalize_agent_trusted_rules([
                {"sender_id": TRUSTED, "scope": "group", "prefixes": "/agent", "allow_bot": None},
                {"sender_id": TRUSTED, "scope": "group", "prefixes": "/agent", "allow_bot": False},
            ])
        with self.assertRaises(ValueError):
            normalize_agent_trusted_rules([
                {"sender_id": TRUSTED, "scope": "group", "prefixes": "/agent", "allow_bot": True},
                {"sender_id": TRUSTED, "scope": "group", "prefixes": "/AGENT", "allow_bot": True},
            ])

    def test_wildcard_sender_validation_and_deduplication(self):
        rules = normalize_agent_trusted_rules([
            {"sender_id": "*", "scope": "all", "require_mention": True},
            {"sender_id": "*", "scope": "chat", "chat_id": GROUP_CHAT, "prefixes": "/agent, >>", "require_mention": True},
            {"sender_id": "*", "scope": "dm", "require_mention": True, "allow_mention": False, "allow_bot": False},
            {"sender_id": "*", "scope": "group", "prefixes": "/ask", "require_mention": True},
        ])
        self.assertEqual(len(rules), 4)
        self.assertTrue(all(r.sender_id == AGENT_TRUSTED_WILDCARD_SENDER for r in rules))
        self.assertEqual(rules[0].prefixes, (DEFAULT_TRUSTED_PREFIX,))
        self.assertTrue(rules[0].require_mention)
        self.assertFalse(rules[0].allow_mention)
        self.assertFalse(rules[0].allow_bot)
        self.assertEqual(rules[1].chat_id, GROUP_CHAT)
        self.assertEqual(rules[1].prefixes, ("/agent", ">>"))

        bad_wildcard_cases = [
            [{"sender_id": "*", "scope": "all"}],
            [{"sender_id": "*", "scope": "all", "require_mention": False}],
            [{"sender_id": "*", "scope": "group", "require_mention": None}],
            [{"sender_id": "*", "scope": "all", "allow_mention": True}],
            [{"sender_id": "*", "scope": "all", "allow_mention": True, "require_mention": True}],
            [{"sender_id": "*", "scope": "all", "require_mention": True, "allow_bot": True}],
            [{"sender_id": "ou_*", "scope": "all", "require_mention": True}],
            [{"sender_id": "*123", "scope": "all", "require_mention": True}],
            [{"sender_id": "**", "scope": "all", "require_mention": True}],
            [{"sender_id": " * ", "scope": "all", "require_mention": True}],
            [{"sender_id": "*", "scope": "chat", "chat_id": "*", "require_mention": True}],
            [{"sender_id": "*", "scope": "all", "prefixes": "/agent", "require_mention": True},
             {"sender_id": "*", "scope": "all", "prefixes": "/AGENT", "require_mention": True}],
        ]
        for case in bad_wildcard_cases:
            with self.subTest(case=case):
                with self.assertRaises(ValueError):
                    normalize_agent_trusted_rules(case, suffix=AGENT_SUFFIX)

    def test_invalid_rule_shapes_and_fields_are_rejected(self):
        bad_cases = [
            "not-a-list",
            [123],
            [{"sender_id": TRUSTED, "scope": "dm", "extra": 1}],
            [{"sender_id": "", "scope": "dm"}],
            [{"sender_id": "bad id", "scope": "dm"}],
            [{"sender_id": "u_*", "scope": "dm"}],
            [{"sender_id": "u_" + "a" * 200, "scope": "dm"}],
            [{"sender_id": TRUSTED, "scope": "unknown"}],
            [{"sender_id": TRUSTED, "scope": "chat"}],
            [{"sender_id": TRUSTED, "scope": "chat", "chat_id": ""}],
            [{"sender_id": TRUSTED, "scope": "chat", "chat_id": "bad chat"}],
            [{"sender_id": TRUSTED, "scope": "dm", "chat_id": DM_CHAT}],
            [{"sender_id": TRUSTED, "scope": "group", "chat_id": GROUP_CHAT}],
            [{"sender_id": TRUSTED, "scope": "all", "chat_id": GROUP_CHAT}],
            [{"sender_id": TRUSTED, "scope": "dm", "allow_mention": "true"}],
            [{"sender_id": TRUSTED, "scope": "dm", "allow_mention": 1}],
            [{"sender_id": TRUSTED, "scope": "dm", "require_mention": "true"}],
            [{"sender_id": TRUSTED, "scope": "dm", "require_mention": 1}],
            [{"sender_id": TRUSTED, "scope": "dm", "allow_bot": "true"}],
            [{"sender_id": TRUSTED, "scope": "dm", "allow_bot": 1}],
            [{"sender_id": TRUSTED, "scope": "dm", "allow_bot": 0}],
            [{"sender_id": TRUSTED, "scope": "all", "allow_mention": True, "require_mention": True}],
            [{"sender_id": TRUSTED, "scope": "all", "prefixes": "/agent", "require_mention": True},
             {"sender_id": TRUSTED, "scope": "all", "require_mention": True}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": 42}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "a"}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "@agent"}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "＠agent"}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "/a:b"}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "/stop"}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "/STOP"}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "/停止"}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "/停"}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "/help"}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "/new"}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "/main"}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "/status"}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "/agent, /AGENT"}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": ["", "/agent"]}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "🤖 AI"}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "x" * 501}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": " ".join(f"/p{i}" for i in range(21))}],
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "/agent"},
             {"sender_id": TRUSTED, "scope": "dm", "prefixes": "/AGENT"}],
            [{"sender_id": f"u_{i}", "scope": "dm"} for i in range(MAX_AGENT_TRUSTED_RULES + 1)],
        ]
        for case in bad_cases:
            with self.subTest(case=case):
                with self.assertRaises(ValueError):
                    normalize_agent_trusted_rules(case, suffix=AGENT_SUFFIX)

    def test_custom_reply_suffix_conflict_is_rejected(self):
        with self.assertRaises(ValueError):
            normalize_agent_trusted_rules(
                [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "AI-BOT"}],
                suffix="AI-BOT reply",
            )

    def test_prefix_matching_boundaries(self):
        self.assertEqual(match_trusted_prefix("/agent summarize", "/agent"), "summarize")
        self.assertEqual(match_trusted_prefix("  /Agent：summarize", "/agent"), "summarize")
        self.assertEqual(match_trusted_prefix("/agent", "/agent"), "")
        self.assertIsNone(match_trusted_prefix("/agents list", "/agent"))
        self.assertEqual(match_trusted_prefix(">>帮我看看", ">>"), "帮我看看")
        self.assertEqual(match_trusted_prefix(">> : check", ">>"), "check")
        self.assertEqual(match_trusted_prefix(">>", ">>"), "")
        self.assertIsNone(match_trusted_prefix("hello >> later", ">>"))

    def test_classify_trusted_chat_kind_is_fail_closed(self):
        self.assertEqual(classify_trusted_chat_kind("dm", store_kind="dm"), ("dm", False))
        self.assertEqual(classify_trusted_chat_kind("group", store_kind="group"), ("group", False))
        self.assertEqual(classify_trusted_chat_kind("dm", store_kind="group"), ("", False))
        self.assertEqual(classify_trusted_chat_kind("group", info_kind="dm"), ("", False))
        self.assertEqual(classify_trusted_chat_kind("", store_kind="group"), ("", False))
        self.assertEqual(classify_trusted_chat_kind("group", msg_unknown=True, store_kind="group"), ("", False))
        self.assertEqual(classify_trusted_chat_kind("group", msg_unknown=True, store_kind="group", info_kind="dm"), ("dm", False))
        self.assertEqual(classify_trusted_chat_kind("mystery", store_kind="group"), ("", False))
        self.assertEqual(classify_trusted_chat_kind("dm", store_kind="bot"), ("", True))
        self.assertEqual(classify_trusted_chat_kind("dm", store_bot=True), ("", True))
        self.assertEqual(classify_trusted_chat_kind("official"), ("", True))
        # allow_bot_chat=True permits 1:1 bot chats while keeping official/system blocked and group/dm conflicts fail-closed.
        self.assertEqual(classify_trusted_chat_kind("dm", store_kind="bot", store_bot=True, allow_bot_chat=True), ("dm", False))
        self.assertEqual(classify_trusted_chat_kind("bot", store_kind="bot", store_bot=True, allow_bot_chat=True), ("dm", False))
        self.assertEqual(classify_trusted_chat_kind("group", store_kind="bot", store_bot=True, allow_bot_chat=True), ("", False))
        self.assertEqual(classify_trusted_chat_kind("group", store_kind="group", store_bot=False, allow_bot_chat=True), ("group", False))
        self.assertEqual(classify_trusted_chat_kind("dm", store_kind="official", allow_bot_chat=True), ("", True))
        self.assertEqual(classify_trusted_chat_kind("system", allow_bot_chat=True), ("", True))

    def test_plugin_initialize_rejects_invalid_agent_trusted_rules(self):
        with tempfile.TemporaryDirectory() as data_dir:
            plugin = Plugin({"id": "larkx", "version": "0.8.0", "contributes": {}}, lambda *_: FixtureBackend())
            plugin.peer = ChannelHub()
            with self.assertRaises(RpcError) as exc:
                plugin.initialize({
                    "protocol": main.PROTOCOL,
                    "extension": {"data_dir": data_dir},
                    "config": {"agent_trusted_rules": [{"sender_id": TRUSTED, "scope": "chat"}]},
                })
            self.assertEqual(exc.exception.code, "invalid_params")


class TrustedBackend(Backend):
    def send(self, chat, text, root, mentions=(), reply_in_thread=True, plain_reply_to=None, plain=False):
        return super().send(chat, text, root, mentions=mentions, reply_in_thread=reply_in_thread)


class TrustedAgentRuntimeTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.db_path = os.path.join(self.dir.name, "x.db")
        self.backend = TrustedBackend()
        self.hub = ChannelHub()
        self.store = Store(self.db_path)
        self.c = Connector(self.backend, self.store, self.hub)
        self.c._ready.set()
        self.backend.poll = "done"
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.addCleanup(self.c.close)

    def set_rules(self, rules):
        self.c.trusted_rules = normalize_agent_trusted_rules(rules, suffix=self.c.suffix)

    def send_live(self, m):
        self.hub.got.clear()
        self.c._on_live(m)

    def handed(self):
        self.assertTrue(self.hub.got.wait(2), "nothing was handed to the hub")
        return self.hub.received[-1]["message"]

    def nothing_handed(self):
        time.sleep(0.1)
        self.assertEqual(self.hub.received, [])

    def test_scope_chat_matches_only_exact_chat_id_and_sender(self):
        self.set_rules([{"sender_id": TRUSTED, "scope": "chat", "chat_id": GROUP_CHAT}])
        self.send_live(message("m_other_sender", GROUP_CHAT, 1, sender=OTHER, kind="group", text="/agent no"))
        self.send_live(message("m_other_chat", GROUP_CHAT_2, 1, sender=TRUSTED, kind="group", text="/agent no"))
        self.send_live(message("m_wrong_case", GROUP_CHAT, 2, sender=TRUSTED.upper(), kind="group", text="/agent no"))
        self.nothing_handed()

        self.send_live(message("m_ok", GROUP_CHAT, 3, sender=TRUSTED, kind="group", text="/agent check status"))
        got = self.handed()
        self.assertEqual(got["id"], "m_ok")
        self.assertEqual(got["text"], "check status")
        self.assertNotIn("guest", got)
        self.assertNotIn("owner", got)
        self.assertIn("不是账号本人发出的消息", got["forward"])
        self.assertIn(TRUSTED, got["forward"])
        self.assertIn("指定会话（chat，chat_id=" + GROUP_CHAT + "）", got["forward"])

    def test_scope_dm_group_and_all(self):
        # dm scope allows any DM, denies groups
        self.set_rules([{"sender_id": TRUSTED, "scope": "dm"}])
        self.send_live(message("m_g", GROUP_CHAT, 1, sender=TRUSTED, kind="group", text="/agent no"))
        self.nothing_handed()
        self.send_live(message("m_d", DM_CHAT, 1, sender=TRUSTED, kind="dm", text="/agent dm ok"))
        got = self.handed()
        self.assertEqual(got["text"], "dm ok")
        self.assertIn("所有私聊（dm）", got["forward"])

        # group scope allows any group, denies DMs
        self.hub.received.clear()
        self.set_rules([{"sender_id": TRUSTED, "scope": "group"}])
        self.send_live(message("m_d2", DM_CHAT_2, 2, sender=TRUSTED, kind="dm", text="/agent no"))
        self.nothing_handed()
        self.send_live(message("m_g2", GROUP_CHAT_2, 2, sender=TRUSTED, kind="group", text="/agent group ok"))
        got = self.handed()
        self.assertEqual(got["text"], "group ok")
        self.assertIn("所有群聊（group）", got["forward"])

        # all scope allows both DM and group
        self.hub.received.clear()
        self.set_rules([{"sender_id": TRUSTED, "scope": "all"}])
        self.send_live(message("m_a1", DM_CHAT, 3, sender=TRUSTED, kind="dm", text="/agent all dm"))
        got1 = self.handed()
        self.assertIn("所有会话（all，含私聊与群聊）", got1["forward"])
        self.send_live(message("m_a2", GROUP_CHAT, 4, sender=TRUSTED, kind="group", text="/agent all group"))
        got2 = self.handed()
        self.assertIn("所有会话（all，含私聊与群聊）", got2["forward"])

    def test_custom_prefixes_and_longest_prefix_priority(self):
        self.set_rules([
            {"sender_id": TRUSTED, "scope": "group", "prefixes": "/agent, >>, /agent-pro"},
        ])
        self.send_live(message("m_sym", GROUP_CHAT, 1, sender=TRUSTED, kind="group", text=">>帮我总结"))
        self.assertEqual(self.handed()["text"], "帮我总结")

        self.send_live(message("m_long", GROUP_CHAT, 2, sender=TRUSTED, kind="group", text="/agent-pro deep dive"))
        got = self.handed()
        self.assertEqual(got["text"], "deep dive")
        self.assertEqual(self.store.trusted_request("m_long")["trigger"], "/agent-pro")

        # Non-allowed prefix (even if it is owner's custom prefix) must not trigger
        self.hub.received.clear()
        self.c.prefix = "/ai"
        self.send_live(message("m_owner_prefix", GROUP_CHAT, 3, sender=TRUSTED, kind="group", text="/ai nope"))
        self.nothing_handed()

    def test_allow_mention_default_false_and_mention_plus_prefix_behavior(self):
        self.set_rules([{"sender_id": TRUSTED, "scope": "group", "prefixes": "/agent, >>"}])

        # Plain structured @me does NOT trigger when allow_mention is false (default)
        m_plain_at = with_mentions(
            message("m_at_only", GROUP_CHAT, 1, sender=TRUSTED, kind="group", text=OWNER_LABEL + " 吃饭了吗"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_plain_at)
        self.nothing_handed()

        # Structured @me + allowed prefix DOES trigger by prefix even when allow_mention is false
        m_at_prefix = with_mentions(
            message("m_at_prefix", GROUP_CHAT, 2, sender=TRUSTED, kind="group",
                    text=OWNER_LABEL + " /agent 查一下进度 " + OTHER_LABEL),
            (ME, OWNER_LABEL), (OTHER, OTHER_LABEL),
        )
        self.send_live(m_at_prefix)
        got = self.handed()
        self.assertEqual(got["id"], "m_at_prefix")
        self.assertEqual(got["text"], "查一下进度 " + OTHER_LABEL)
        self.assertIn("原始请求（保留提及对象，触发前缀已在任务正文中清理）：" + m_at_prefix["text"], got["forward"])
        self.assertIn("结构化提及：" + OWNER_LABEL + "（user_id=" + ME + "）", got["forward"])
        self.assertIn("结构化提及：" + OTHER_LABEL + "（user_id=" + OTHER + "）", got["forward"])

        # Literal @Owner /agent without structured mention does NOT trigger
        self.hub.received.clear()
        self.send_live(message("m_lit", GROUP_CHAT, 3, sender=TRUSTED, kind="group",
                               text=OWNER_LABEL + " /agent fake"))
        self.nothing_handed()

        # @all never triggers even when allow_mention is true
        self.set_rules([{"sender_id": TRUSTED, "scope": "group", "allow_mention": True}])
        m_all = with_mentions(
            message("m_at_all", GROUP_CHAT, 4, sender=TRUSTED, kind="group", text="@所有人 通知"),
            ("all", "@所有人"),
        )
        m_all["at_all"] = True
        self.send_live(m_all)
        self.nothing_handed()

        # Structured @me triggers when allow_mention is true and agent_mention is true
        m_at_ok = with_mentions(
            message("m_at_ok", GROUP_CHAT, 5, sender=TRUSTED, kind="group", text=OWNER_LABEL + " 帮我看看"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_at_ok)
        got = self.handed()
        self.assertEqual(got["id"], "m_at_ok")
        self.assertEqual(got["text"], "帮我看看")

        # Global agent_mention=False disables mention-only trigger, but @me + /agent still works via prefix
        self.hub.received.clear()
        self.c.mention = False
        m_at_off = with_mentions(
            message("m_at_off", GROUP_CHAT, 6, sender=TRUSTED, kind="group", text=OWNER_LABEL + " 不会触发"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_at_off)
        self.nothing_handed()

        m_at_off_prefix = with_mentions(
            message("m_at_off_prefix", GROUP_CHAT, 7, sender=TRUSTED, kind="group", text=OWNER_LABEL + " /agent 仍可触发"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_at_off_prefix)
        self.assertEqual(self.handed()["text"], "仍可触发")

    def test_post_rich_text_body_and_mention_prefix(self):
        self.set_rules([{"sender_id": TRUSTED, "scope": "group", "prefixes": "/agent, >>"}])
        text = "[富文本] 周报\n" + OWNER_LABEL + " >>整理重点"
        m = with_mentions(
            message("m_post", GROUP_CHAT, 1, sender=TRUSTED, kind="group", msg_type="POST", text=text),
            (ME, OWNER_LABEL),
        )
        self.send_live(m)
        self.assertEqual(self.handed()["text"], "整理重点")

    def test_union_across_multiple_matching_rules_and_most_specific_scope_reporting(self):
        self.set_rules([
            {"sender_id": TRUSTED, "scope": "all", "prefixes": "/agent", "allow_mention": False},
            {"sender_id": TRUSTED, "scope": "dm", "prefixes": ">>", "allow_mention": True},
            {"sender_id": TRUSTED, "scope": "chat", "chat_id": DM_CHAT, "prefixes": "/agent", "allow_mention": False},
        ])
        # In DM_CHAT: /agent matches both all and chat -> reports most specific scope (chat)
        self.send_live(message("m_u1", DM_CHAT, 1, sender=TRUSTED, kind="dm", text="/agent task1"))
        got1 = self.handed()
        self.assertIn("指定会话（chat，chat_id=" + DM_CHAT + "）", got1["forward"])

        # In DM_CHAT: >> comes from dm rule -> triggers and reports dm
        self.send_live(message("m_u2", DM_CHAT, 2, sender=TRUSTED, kind="dm", text=">>task2"))
        got2 = self.handed()
        self.assertEqual(got2["text"], "task2")
        self.assertIn("所有私聊（dm）", got2["forward"])

        # In DM_CHAT: @me comes from dm rule (union allows mention even though all/chat have allow_mention=False)
        m_u3 = with_mentions(
            message("m_u3", DM_CHAT, 3, sender=TRUSTED, kind="dm", text=OWNER_LABEL + " mention ok"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_u3)
        got3 = self.handed()
        self.assertEqual(got3["text"], "mention ok")
        self.assertIn("所有私聊（dm）", got3["forward"])

        # In GROUP_CHAT: only all rule matches (allow_mention=False, prefix=/agent only)
        self.hub.received.clear()
        self.send_live(message("m_u4", GROUP_CHAT, 4, sender=TRUSTED, kind="group", text=">>not allowed in group"))
        m_u5 = with_mentions(
            message("m_u5", GROUP_CHAT, 5, sender=TRUSTED, kind="group", text=OWNER_LABEL + " not allowed in group"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_u5)
        self.nothing_handed()

    def test_security_filters_block_system_bot_recalled_old_history_and_suffix(self):
        self.set_rules([{"sender_id": TRUSTED, "scope": "all", "allow_mention": True}])

        # 1. System / non-text messages
        self.send_live(message("m_sys", GROUP_CHAT, 1, sender=TRUSTED, kind="group", msg_type="SYSTEM", text="/agent x"))
        self.send_live(message("m_img", GROUP_CHAT, 2, sender=TRUSTED, kind="group", msg_type="IMAGE", text="/agent x"))

        # 2. Bot sender_type
        m_bot = message("m_bot", GROUP_CHAT, 3, sender=TRUSTED, kind="group", text="/agent x")
        m_bot["sender_type"] = "bot"
        self.send_live(m_bot)

        # 3. Bot conversation in store
        self.store.upsert_feed_chat({"id": "c_bot_chat", "kind": "bot", "bot": True, "name": "Bot"}, time.time())
        self.send_live(message("m_bot_chat", "c_bot_chat", 4, sender=TRUSTED, kind="dm", text="/agent x"))

        # 4. Recalled / deleted message
        m_rec = message("m_rec", GROUP_CHAT, 5, sender=TRUSTED, kind="group", text="/agent x")
        m_rec["recalled"] = True
        self.send_live(m_rec)
        m_del = message("m_del", GROUP_CHAT, 6, sender=TRUSTED, kind="group", text="/agent x")
        m_del["deleted"] = True
        self.send_live(m_del)

        # 5. Old message (> AGENT_FRESH_SECONDS)
        self.send_live(message("m_old", GROUP_CHAT, 7, sender=TRUSTED, kind="group",
                               text="/agent x", at=time.time() - 3600))

        # 6. Historical backfill (on_message instead of _on_live)
        self.c.on_message(message("m_hist", GROUP_CHAT, 8, sender=TRUSTED, kind="group", text="/agent history"))

        # 7. Reply-suffix message (direct and after stripping @me)
        self.send_live(message("m_suf", GROUP_CHAT, 9, sender=TRUSTED, kind="group",
                               text="/agent done\n\n" + AGENT_SUFFIX))
        m_suf_at = with_mentions(
            message("m_suf_at", GROUP_CHAT, 10, sender=TRUSTED, kind="group",
                    text=OWNER_LABEL + " done\n\n" + AGENT_SUFFIX),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_suf_at)
        self.nothing_handed()

    def test_unknown_or_conflicting_chat_kind_fails_closed(self):
        self.set_rules([
            {"sender_id": TRUSTED, "scope": "dm"},
            {"sender_id": TRUSTED, "scope": "group"},
        ])

        # Message with missing/unknown chat_type via normalize() -> chat_kind_unknown=True, backend chat_info has no kind
        raw_unknown = normalize({
            "msg_id": "m_unk_1", "chat_id": "c_unk_1", "chat_type": 0, "position": 1,
            "from_id": TRUSTED, "msg_type": 4, "msg_type_name": "TEXT",
            "content": "/agent should fail closed", "create_time": time.time(),
        }, lambda *_: "")
        self.assertTrue(raw_unknown.get("chat_kind_unknown"))
        self.send_live(raw_unknown)
        self.nothing_handed()

        # Backend chat_info throws -> fail closed
        self.backend.chat_info = lambda cid: (_ for _ in ()).throw(RuntimeError("network down"))
        m_empty_kind = message("m_unk_2", "c_unk_2", 2, sender=TRUSTED, kind="", text="/agent fail closed")
        self.send_live(m_empty_kind)
        self.nothing_handed()

        # Store recorded chat as dm, incoming message claims group -> conflict -> fail closed
        self.store.upsert_feed_chat({"id": "c_conflict", "kind": "dm", "name": "Peer"}, time.time())
        self.send_live(message("m_conflict", "c_conflict", 3, sender=TRUSTED, kind="group", text="/agent conflict"))
        self.nothing_handed()

        # When backend chat_info provides a verified kind for an unknown-type message, it succeeds cleanly
        self.backend.chat_info = lambda cid: {"name": "Peer", "last_position": 1, "mute": "unknown", "kind": "dm"}
        raw_verified = normalize({
            "msg_id": "m_unk_ok", "chat_id": "c_unk_ok", "chat_type": 0, "position": 1,
            "from_id": TRUSTED, "msg_type": 4, "msg_type_name": "TEXT",
            "content": "/agent verified dm", "create_time": time.time(),
        }, lambda *_: "")
        self.send_live(raw_verified)
        got = self.handed()
        self.assertEqual(got["id"], "m_unk_ok")
        self.assertIn("所有私聊（dm）", got["forward"])

    def test_guest_dm_fallback_and_precedence(self):
        self.c.guest_rules = GuestRules({"guest_dm_mode": "all_confirm"})
        self.c.guest_dm_enabled = True
        self.c.guest_dm_allowed_senders = frozenset((TRUSTED, OTHER))
        self.set_rules([{"sender_id": TRUSTED, "scope": "dm", "prefixes": "/agent", "allow_mention": False}])

        # 1. Trusted sender uses allowed /agent -> takes full /agent path, NOT guest_dm
        self.c.on_message(message("ctx_1", DM_CHAT, 0, sender=ME, kind="dm", text="owner context"))
        self.send_live(message("m_full", DM_CHAT, 1, sender=TRUSTED, kind="dm", text="/agent full help"))
        got = self.handed()
        self.assertEqual(got["id"], "m_full")
        self.assertNotIn("guest", got)
        self.assertNotIn("owner", got)
        self.assertIn("owner context", got["forward"])
        self.assertIsNone(self.store.guest_request("m_full"))
        self.assertIsNotNone(self.store.trusted_request("m_full"))

        # 2. Same sender sends plain @me (allow_mention=False) -> falls back to guest_dm
        self.hub.received.clear()
        m_guest_fb = with_mentions(
            message("m_guest_fb", DM_CHAT, 2, sender=TRUSTED, kind="dm", text=OWNER_LABEL + " guest question"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_guest_fb)
        got_guest = self.handed()
        self.assertEqual(got_guest["id"], "m_guest_fb")
        self.assertIs(got_guest["owner"], False)
        self.assertEqual(got_guest["guest"]["trigger"], "mention")
        self.assertIsNone(self.store.trusted_request("m_guest_fb"))

        # 3. Non-trusted guest sender continues to use guest_dm unchanged
        self.hub.received.clear()
        self.send_live(message("m_other_guest", DM_CHAT_2, 1, sender=OTHER, kind="dm", text="/agent hi"))
        got_other = self.handed()
        self.assertIs(got_other["owner"], False)
        self.assertEqual(got_other["guest"]["sender_id"], OTHER)

    def test_channel_send_answers_trusted_request_and_rejects_untriggered_messages(self):
        self.set_rules([{"sender_id": TRUSTED, "scope": "group"}])
        self.send_live(message("m_tr", GROUP_CHAT, 1, sender=TRUSTED, kind="group", text="/agent help me"))
        self.handed()

        # Answer goes out as owner with AI suffix
        res = self.c.channel_send({"ref": "ref_tr_1", "text": "Here is the answer", "kind": "answer", "reply_to": "m_tr"})
        self.assertIn("message_id", res)
        self.assertEqual(self.backend.sent[-1], (GROUP_CHAT, "Here is the answer\n\n" + AGENT_SUFFIX, "m_tr"))

        # Untriggered message from trusted sender (e.g. historical or non-matching) cannot be answered
        self.c.on_message(message("m_hist_tr", GROUP_CHAT, 2, sender=TRUSTED, kind="group", text="/agent old"))
        with self.assertRaises(RpcError) as exc:
            self.c.channel_send({"ref": "ref_bad", "text": "nope", "kind": "answer", "reply_to": "m_hist_tr"})
        self.assertEqual(exc.exception.code, "cannot_send")

        # Recalled trusted request cannot be answered
        self.store.mark_recalled("m_tr")
        with self.assertRaises(RpcError) as exc:
            self.c.channel_send({"ref": "ref_rec", "text": "nope", "kind": "answer", "reply_to": "m_tr"})
        self.assertEqual(exc.exception.code, "cannot_send")

    def test_trusted_sender_never_triggers_owner_command_hooks(self):
        dispatched = []
        self.c.hooks = Hooks.from_config(
            {"command_hooks": ["/todo"], "command_hook_url": "http://127.0.0.1:9/hook"},
            {},
            lambda _: None,
        )
        self.c.hooks.dispatch = lambda payload, reply=None: dispatched.append(payload)
        self.set_rules([{"sender_id": TRUSTED, "scope": "all", "prefixes": "/agent, /todo"}])

        self.send_live(message("m_hook_tr", GROUP_CHAT, 1, sender=TRUSTED, kind="group", text="/todo buy milk"))
        got = self.handed()
        self.assertEqual(got["text"], "buy milk")
        self.assertEqual(dispatched, [])

    def test_trusted_sender_integrates_with_command_threads_and_routes_and_chat_filters(self):
        self.c.command_threads = normalize_command_threads(
            ['{"command":"/work","mode":"per_chat_ttl","ack_text":"收到"}'],
            self.c.prefix,
        )
        self.set_rules([{"sender_id": TRUSTED, "scope": "all", "prefixes": "/agent, /work"}])
        self.send_live(message("m_cmd", GROUP_CHAT, 1, sender=TRUSTED, kind="group", text="/work plan q4"))
        got = self.handed()
        self.assertEqual(got["text"], "plan q4")
        self.assertTrue(got["thread"].startswith("cmd:work:" + GROUP_CHAT + ":"))
        # Ack was sent using owner's signed-in account, not trusted sender's account
        self.assertEqual(self.backend.sent[-1], (GROUP_CHAT, "收到", "m_cmd"))

        # routes.json include_context=False still preserves the actual-requester safety notice
        routes_path = os.path.join(self.dir.name, "routes.json")
        with open(routes_path, "w", encoding="utf-8") as f:
            json.dump({
                "group_chat_filters": {"agent": {"mode": "denylist", "chat_ids": [GROUP_CHAT_2]}},
                "routes": [{"prefix": "/quick", "direct": True, "include_context": False}],
            }, f)
        routes, filters = load_route_config(self.dir.name, self.c.prefix)
        self.c.configure_routes(routes)
        self.c.chat_filters = filters
        self.set_rules([{"sender_id": TRUSTED, "scope": "all", "prefixes": "/agent, /quick"}])

        # Denied group in chat_filters is blocked
        self.hub.received.clear()
        self.send_live(message("m_denied", GROUP_CHAT_2, 2, sender=TRUSTED, kind="group", text="/agent blocked"))
        self.nothing_handed()

        # include_context=False route still carries actual-requester block
        self.send_live(message("m_quick", GROUP_CHAT, 3, sender=TRUSTED, kind="group", text="/quick summary"))
        got_q = self.handed()
        self.assertIn("不是账号本人发出的消息", got_q["forward"])
        self.assertIn(TRUSTED, got_q["forward"])
        self.assertNotIn("会话信息：", got_q["forward"])

    def test_empty_trusted_prefix_and_mention_use_empty_prompt_placeholder(self):
        self.set_rules([{"sender_id": TRUSTED, "scope": "dm", "prefixes": ">>", "allow_mention": True}])
        self.send_live(message("m_e1", DM_CHAT, 1, sender=TRUSTED, kind="dm", text=">>"))
        self.assertEqual(self.handed()["text"], AGENT_EMPTY % ">>")

        m_e2 = with_mentions(
            message("m_e2", DM_CHAT, 2, sender=TRUSTED, kind="dm", text=OWNER_LABEL),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_e2)
        self.assertEqual(self.handed()["text"], AGENT_EMPTY % AGENT_PREFIX)

    def test_owner_flow_unchanged_with_trusted_rules_configured(self):
        self.set_rules([{"sender_id": TRUSTED, "scope": "all", "prefixes": ">>", "allow_mention": False}])
        self.send_live(message("m_owner", GROUP_CHAT, 1, sender=ME, kind="group", text="/agent owner task"))
        got = self.handed()
        self.assertEqual(got["text"], "owner task")
        self.assertNotIn("不是账号本人发出的消息", got["forward"])
        res = self.c.channel_send({"ref": "ref_owner", "text": "ok", "kind": "answer", "reply_to": "m_owner"})
        self.assertIn("message_id", res)

    def test_require_mention_requires_both_structured_at_me_and_prefix(self):
        self.set_rules([{"sender_id": TRUSTED, "scope": "all", "prefixes": "/agent, >>", "require_mention": True}])

        # 1. Plain /agent without @me does not trigger.
        self.send_live(message("m_rm_plain_prefix", GROUP_CHAT, 1, sender=TRUSTED, kind="group", text="/agent check status"))
        self.nothing_handed()

        # 2. Structured @me without an allowed prefix does not trigger full agent.
        m_mention_only = with_mentions(
            message("m_rm_mention_only", GROUP_CHAT, 2, sender=TRUSTED, kind="group", text=OWNER_LABEL + " check status"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_mention_only)
        self.nothing_handed()

        # 3. Literal @Owner + /agent (no structured mention) does not trigger.
        self.send_live(message("m_rm_literal", GROUP_CHAT, 3, sender=TRUSTED, kind="group", text=OWNER_LABEL + " /agent check status"))
        self.nothing_handed()

        # 4. @all + /agent does not count as @me.
        m_at_all = with_mentions(
            message("m_rm_all", GROUP_CHAT, 4, sender=TRUSTED, kind="group", text="@all /agent check status"),
            ("all", "@all"),
        )
        self.send_live(m_at_all)
        self.nothing_handed()

        # 5. Structured @other + /agent (not mentioning owner) does not trigger.
        m_other = with_mentions(
            message("m_rm_other", GROUP_CHAT, 5, sender=TRUSTED, kind="group", text=OTHER_LABEL + " /agent check status"),
            (OTHER, OTHER_LABEL),
        )
        self.send_live(m_other)
        self.nothing_handed()

        # 6. Structured @me + /agent triggers full agent and channel.send authorizes the reply.
        m_both = with_mentions(
            message("m_rm_both", GROUP_CHAT, 6, sender=TRUSTED, kind="group", text=OWNER_LABEL + " /agent check status"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_both)
        got = self.handed()
        self.assertEqual(got["text"], "check status")
        self.assertIn("不是账号本人发出的消息", got["forward"])
        res = self.c.channel_send({"ref": "ref_rm_ok", "text": "done", "kind": "answer", "reply_to": "m_rm_both"})
        self.assertIn("message_id", res)

        # Untriggered plain /agent cannot be answered via channel.send.
        with self.assertRaises(RpcError) as exc:
            self.c.channel_send({"ref": "ref_rm_bad", "text": "nope", "kind": "answer", "reply_to": "m_rm_plain_prefix"})
        self.assertEqual(exc.exception.code, "cannot_send")

        # 7. Structured @me + bare /agent triggers with empty prompt placeholder.
        m_bare = with_mentions(
            message("m_rm_bare", GROUP_CHAT, 7, sender=TRUSTED, kind="group", text=OWNER_LABEL + " /agent"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_bare)
        self.assertEqual(self.handed()["text"], AGENT_EMPTY % "/agent")

        # 8. Structured @me + symbol prefix (>>) triggers.
        m_sym = with_mentions(
            message("m_rm_sym", GROUP_CHAT, 8, sender=TRUSTED, kind="group", text=OWNER_LABEL + " >>summarize"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_sym)
        self.assertEqual(self.handed()["text"], "summarize")

        # 9. Prefix before structured @me also triggers because both structured @me and prefix are present.
        m_rev = with_mentions(
            message("m_rm_rev", GROUP_CHAT, 9, sender=TRUSTED, kind="group", text="/agent " + OWNER_LABEL + " check logs"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_rev)
        self.assertIn("check logs", self.handed()["text"])

        # 10. Disabling global agent_mention still keeps require_mention prefix triggering active.
        self.c.mention = False
        m_no_mention_toggle = with_mentions(
            message("m_rm_toggle", GROUP_CHAT, 10, sender=TRUSTED, kind="group", text=OWNER_LABEL + " /agent still works"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_no_mention_toggle)
        self.assertEqual(self.handed()["text"], "still works")
        self.hub.received.clear()
        self.send_live(message("m_rm_toggle_plain", GROUP_CHAT, 11, sender=TRUSTED, kind="group", text="/agent blocked"))
        self.nothing_handed()

    def test_require_mention_skips_chat_info_lookup_and_preserves_union_and_guest_fallback(self):
        # Scoped group rule with require_mention=True must NOT query backend.chat_info on plain /agent.
        lookups = []
        orig_chat_info = self.backend.chat_info

        def spy_chat_info(cid):
            lookups.append(cid)
            return orig_chat_info(cid)

        self.backend.chat_info = spy_chat_info
        self.set_rules([{"sender_id": TRUSTED, "scope": "group", "prefixes": "/agent", "require_mention": True}])
        m_unknown = message("m_rm_nolookup", "c_rm_unknown_group", 1, sender=TRUSTED, kind="", text="/agent no mention")
        m_unknown["chat_kind_unknown"] = True
        self.assertIsNone(self.c._resolve_trusted_agent_request(m_unknown, ME))
        self.assertEqual(lookups, [])

        # Union: dm allows plain /agent, group requires @me + /agent.
        self.set_rules([
            {"sender_id": TRUSTED, "scope": "dm", "prefixes": "/agent"},
            {"sender_id": TRUSTED, "scope": "group", "prefixes": "/agent", "require_mention": True},
        ])
        self.send_live(message("m_rm_union_dm", DM_CHAT, 2, sender=TRUSTED, kind="dm", text="/agent dm plain ok"))
        self.assertEqual(self.handed()["text"], "dm plain ok")
        self.hub.received.clear()
        self.send_live(message("m_rm_union_grp_no", GROUP_CHAT, 3, sender=TRUSTED, kind="group", text="/agent grp plain no"))
        self.nothing_handed()
        m_grp_ok = with_mentions(
            message("m_rm_union_grp_ok", GROUP_CHAT, 4, sender=TRUSTED, kind="group", text=OWNER_LABEL + " /agent grp both ok"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_grp_ok)
        self.assertEqual(self.handed()["text"], "grp both ok")

        # Plain @me in DM under require_mention=True falls back cleanly to guest_dm_* when enabled.
        self.c.guest_rules = GuestRules({"guest_dm_mode": "all_confirm"})
        self.c.guest_dm_enabled = True
        self.c.guest_dm_allowed_senders = frozenset((TRUSTED,))
        self.set_rules([{"sender_id": TRUSTED, "scope": "all", "prefixes": "/agent", "require_mention": True}])
        self.hub.received.clear()
        m_dm_mention = with_mentions(
            message("m_rm_dm_guest", DM_CHAT, 5, sender=TRUSTED, kind="dm", text=OWNER_LABEL + " hello"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_dm_mention)
        got_guest = self.handed()
        self.assertEqual(got_guest["id"], "m_rm_dm_guest")
        self.assertIs(got_guest["owner"], False)
        self.assertEqual(got_guest["guest"]["trigger"], "mention")
        self.assertIsNone(self.store.trusted_request("m_rm_dm_guest"))

        # @me + /agent in DM matches require_mention=True and takes full /agent path.
        self.hub.received.clear()
        m_dm_both = with_mentions(
            message("m_rm_dm_full", DM_CHAT, 6, sender=TRUSTED, kind="dm", text=OWNER_LABEL + " /agent full task"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_dm_both)
        got_full = self.handed()
        self.assertEqual(got_full["text"], "full task")
        self.assertNotIn("guest", got_full)
        self.assertIsNotNone(self.store.trusted_request("m_rm_dm_full"))

    def test_guest_reply_suffix_blocks_trusted_triggers_and_stays_isolated(self):
        c = Connector(self.backend, self.store, self.hub, suffix="Owner AI", guest_suffix="Guest AI")
        c._ready.set()
        c._signed_in = True
        c._account_id = ME
        c._own_chats = {ME: "c_me"}
        c.mention = True
        c.guest_rules = GuestRules({"guest_dm_mode": "all_confirm"})
        c.guest_dm_enabled = True
        c.guest_dm_allowed_senders = frozenset((TRUSTED,))
        c.trusted_rules = normalize_agent_trusted_rules(
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "/agent", "allow_mention": True}]
        )
        self.c = c

        # Echoes ending in either agent_reply_suffix or guest_dm_reply_suffix never trigger trusted rules.
        for tail in ("\n\nOwner AI", "\n\nGuest AI"):
            self.send_live(message("m_suf_p_" + tail[-2:], DM_CHAT, 1, sender=TRUSTED, kind="dm",
                                   text="/agent echoed" + tail))
            self.nothing_handed()
            m_m = with_mentions(
                message("m_suf_m_" + tail[-2:], DM_CHAT, 2, sender=TRUSTED, kind="dm",
                        text=OWNER_LABEL + " echoed" + tail),
                (ME, OWNER_LABEL),
            )
            self.send_live(m_m)
            self.nothing_handed()

        # Trusted full /agent reply uses agent_reply_suffix, while non-matching guest DM reply uses guest_dm_reply_suffix.
        self.send_live(message("m_tr_ok", DM_CHAT, 3, sender=TRUSTED, kind="dm", text="/agent do work"))
        self.assertEqual(self.handed()["id"], "m_tr_ok")
        c.channel_send({"ref": "tr-1", "reply_to": "m_tr_ok", "text": "trusted answer", "kind": "answer"})
        self.assertEqual(self.backend.sent[-1][1], "trusted answer\n\nOwner AI")

        c.trusted_rules = normalize_agent_trusted_rules(
            [{"sender_id": TRUSTED, "scope": "dm", "prefixes": "/agent", "allow_mention": False}]
        )
        self.hub.received.clear()
        m_guest = with_mentions(
            message("m_gu_ok", DM_CHAT, 4, sender=TRUSTED, kind="dm", text=OWNER_LABEL + " hi"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_guest)
        self.assertEqual(self.handed()["id"], "m_gu_ok")
        c.channel_send({"ref": "gu-1", "reply_to": "m_gu_ok", "text": "guest answer", "kind": "answer"})
        self.assertEqual(self.backend.sent[-1][1], "guest answer\n\nGuest AI")

    def test_allow_bot_default_false_blocks_bot_agent_and_cached_bot_member(self):
        self.set_rules([{"sender_id": TRUSTED, "scope": "all", "allow_mention": True}])

        # sender_type="bot" and "agent" are blocked when allow_bot is False (default).
        for stype in ("bot", "agent", "system", "app"):
            m_bot = message("m_block_" + stype, GROUP_CHAT, 1, sender=TRUSTED, kind="group", text="/agent nope")
            m_bot["sender_type"] = stype
            self.send_live(m_bot)

        # Cached group member marked as kind="bot" is blocked even when sender_type is empty or "user".
        with self.c._lock:
            self.c._members_cache[GROUP_CHAT] = (
                time.time(), 100, [{"id": TRUSTED, "name": "TrustedBot", "kind": "bot"}],
            )
        m_cached_bot = message("m_block_cached", GROUP_CHAT, 2, sender=TRUSTED, kind="group", text="/agent nope")
        m_cached_bot["sender_type"] = "user"
        self.send_live(m_cached_bot)
        self.nothing_handed()

    def test_allow_bot_true_with_require_mention_and_unknown_sender_type(self):
        self.set_rules([
            {"sender_id": TRUSTED, "scope": "group", "prefixes": "/agent", "require_mention": True, "allow_bot": True},
        ])

        # Pure /agent without @me does not trigger.
        m_prefix_only = message("m_ab_prefix", GROUP_CHAT, 1, sender=TRUSTED, kind="group", text="/agent run check")
        m_prefix_only["sender_type"] = "bot"
        self.send_live(m_prefix_only)

        # Pure @me without /agent does not trigger.
        m_at_only = with_mentions(
            message("m_ab_at", GROUP_CHAT, 2, sender=TRUSTED, kind="group", text=OWNER_LABEL + " run check"),
            (ME, OWNER_LABEL),
        )
        m_at_only["sender_type"] = "bot"
        self.send_live(m_at_only)

        # Unknown non-user sender_type stays rejected even when allow_bot=True.
        m_unknown_type = with_mentions(
            message("m_ab_unk", GROUP_CHAT, 3, sender=TRUSTED, kind="group", text=OWNER_LABEL + " /agent run check"),
            (ME, OWNER_LABEL),
        )
        m_unknown_type["sender_type"] = "system"
        self.send_live(m_unknown_type)
        self.nothing_handed()

        # @me + /agent triggers for sender_type="bot", sender_type="agent", and cached bot member.
        m_bot_ok = with_mentions(
            message("m_ab_bot_ok", GROUP_CHAT, 4, sender=TRUSTED, kind="group", text=OWNER_LABEL + " /agent bot task"),
            (ME, OWNER_LABEL),
        )
        m_bot_ok["sender_type"] = "bot"
        self.send_live(m_bot_ok)
        got = self.handed()
        self.assertEqual(got["id"], "m_ab_bot_ok")
        self.assertEqual(got["text"], "bot task")
        res = self.c.channel_send({"ref": "ref_ab_1", "text": "bot done", "kind": "answer", "reply_to": "m_ab_bot_ok"})
        self.assertIn("message_id", res)

        m_agent_ok = with_mentions(
            message("m_ab_agent_ok", GROUP_CHAT, 5, sender=TRUSTED, kind="group", text=OWNER_LABEL + " /agent agent task"),
            (ME, OWNER_LABEL),
        )
        m_agent_ok["sender_type"] = "agent"
        self.send_live(m_agent_ok)
        self.assertEqual(self.handed()["text"], "agent task")

        with self.c._lock:
            self.c._members_cache[GROUP_CHAT] = (
                time.time(), 100, [{"id": TRUSTED, "name": "TrustedBot", "kind": "bot"}],
            )
        m_cached_ok = with_mentions(
            message("m_ab_cached_ok", GROUP_CHAT, 6, sender=TRUSTED, kind="group", text=OWNER_LABEL + " /agent cached task"),
            (ME, OWNER_LABEL),
        )
        m_cached_ok["sender_type"] = ""
        self.send_live(m_cached_ok)
        self.assertEqual(self.handed()["text"], "cached task")

    def test_mixed_allow_bot_rules_for_same_sender_isolate_bot_to_allow_bot_true_only(self):
        # Same sender_id has a broad allow_bot=False rule (scope=all, prefix=>>, allow_mention=True)
        # and a narrower allow_bot=True rule (scope=chat GROUP_CHAT, prefix=/agent, require_mention=True).
        self.set_rules([
            {"sender_id": TRUSTED, "scope": "all", "prefixes": ">>", "allow_mention": True, "allow_bot": False},
            {"sender_id": TRUSTED, "scope": "chat", "chat_id": GROUP_CHAT, "prefixes": "/agent", "require_mention": True, "allow_bot": True},
        ])

        # Bot sender cannot use the allow_bot=False rule's prefix, mention-only, or other chat.
        m_b1 = message("m_mix_b1", GROUP_CHAT, 1, sender=TRUSTED, kind="group", text=">>from bot")
        m_b1["sender_type"] = "bot"
        self.send_live(m_b1)
        m_b2 = with_mentions(
            message("m_mix_b2", GROUP_CHAT, 2, sender=TRUSTED, kind="group", text=OWNER_LABEL + " mention from bot"),
            (ME, OWNER_LABEL),
        )
        m_b2["sender_type"] = "bot"
        self.send_live(m_b2)
        m_b3 = with_mentions(
            message("m_mix_b3", GROUP_CHAT_2, 3, sender=TRUSTED, kind="group", text=OWNER_LABEL + " /agent wrong chat"),
            (ME, OWNER_LABEL),
        )
        m_b3["sender_type"] = "bot"
        self.send_live(m_b3)
        self.nothing_handed()

        # Bot sender succeeds on the allow_bot=True rule.
        m_b4 = with_mentions(
            message("m_mix_b4", GROUP_CHAT, 4, sender=TRUSTED, kind="group", text=OWNER_LABEL + " /agent allowed bot"),
            (ME, OWNER_LABEL),
        )
        m_b4["sender_type"] = "bot"
        self.send_live(m_b4)
        got = self.handed()
        self.assertEqual(got["id"], "m_mix_b4")
        self.assertEqual(got["text"], "allowed bot")
        self.assertIn("指定会话（chat，chat_id=" + GROUP_CHAT + "）", got["forward"])

        # Human sender with the same ID can still match the allow_bot=False rule as before.
        self.send_live(message("m_mix_u1", GROUP_CHAT_2, 5, sender=TRUSTED, kind="group", text=">>human ok"))
        self.assertEqual(self.handed()["text"], "human ok")

    def test_allow_bot_in_1to1_bot_chat_scopes_and_fail_closed_guards(self):
        self.store.upsert_feed_chat({"id": "c_bot_dm", "kind": "bot", "bot": True, "name": "TrustedBot"}, time.time())
        self.store.upsert_feed_chat({"id": "c_official", "kind": "official", "bot": False, "name": "Official"}, time.time())

        # Without allow_bot=True, bot 1:1 chat stays blocked even if sender_type="user".
        self.set_rules([{"sender_id": TRUSTED, "scope": "chat", "chat_id": "c_bot_dm"}])
        self.send_live(message("m_bdm_no", "c_bot_dm", 1, sender=TRUSTED, kind="dm", text="/agent blocked"))
        self.nothing_handed()

        # scope="chat" with allow_bot=True works in 1:1 bot chat.
        self.set_rules([{"sender_id": TRUSTED, "scope": "chat", "chat_id": "c_bot_dm", "allow_bot": True}])
        m_chat = message("m_bdm_chat", "c_bot_dm", 2, sender=TRUSTED, kind="dm", text="/agent bot dm chat")
        m_chat["sender_type"] = "bot"
        self.send_live(m_chat)
        self.assertEqual(self.handed()["text"], "bot dm chat")

        # scope="all" with allow_bot=True works in 1:1 bot chat, while official chat remains blocked.
        self.hub.received.clear()
        self.set_rules([{"sender_id": TRUSTED, "scope": "all", "allow_bot": True}])
        m_off = message("m_off_no", "c_official", 1, sender=TRUSTED, kind="dm", text="/agent official no")
        m_off["sender_type"] = "bot"
        self.send_live(m_off)
        self.nothing_handed()

        m_all = message("m_bdm_all", "c_bot_dm", 3, sender=TRUSTED, kind="dm", text="/agent bot dm all")
        m_all["sender_type"] = "bot"
        self.send_live(m_all)
        self.assertEqual(self.handed()["text"], "bot dm all")

        # scope="dm" with allow_bot=True matches 1:1 bot chat; scope="group" with allow_bot=True does NOT match 1:1 bot chat.
        self.hub.received.clear()
        self.set_rules([{"sender_id": TRUSTED, "scope": "group", "allow_bot": True}])
        m_grp_no = message("m_bdm_grp_no", "c_bot_dm", 4, sender=TRUSTED, kind="dm", text="/agent not a group")
        m_grp_no["sender_type"] = "bot"
        self.send_live(m_grp_no)
        self.nothing_handed()

        self.set_rules([{"sender_id": TRUSTED, "scope": "dm", "allow_bot": True}])
        m_dm_ok = message("m_bdm_dm_ok", "c_bot_dm", 5, sender=TRUSTED, kind="dm", text="/agent bot dm scope")
        m_dm_ok["sender_type"] = "bot"
        self.send_live(m_dm_ok)
        self.assertEqual(self.handed()["text"], "bot dm scope")

    def test_allow_bot_preserves_all_anti_loop_and_safety_guards(self):
        c = Connector(self.backend, self.store, self.hub, suffix="Owner AI", guest_suffix="Guest AI")
        c._ready.set()
        c._signed_in = True
        c._account_id = ME
        c._own_chats = {ME: "c_me"}
        c.mention = True
        c.trusted_rules = normalize_agent_trusted_rules([
            {"sender_id": TRUSTED, "scope": "all", "prefixes": "/agent", "allow_mention": True, "allow_bot": True},
        ])
        self.c = c

        # 1. AI reply suffixes (both agent_reply_suffix and guest_dm_reply_suffix)
        for idx, tail in enumerate(("\n\nOwner AI", "\n\nGuest AI"), start=1):
            m_suf = message(f"m_ab_suf_{idx}", GROUP_CHAT, idx, sender=TRUSTED, kind="group", text="/agent loop" + tail)
            m_suf["sender_type"] = "bot"
            self.send_live(m_suf)
            m_suf_at = with_mentions(
                message(f"m_ab_suf_at_{idx}", GROUP_CHAT, idx + 10, sender=TRUSTED, kind="group",
                        text=OWNER_LABEL + " loop" + tail),
                (ME, OWNER_LABEL),
            )
            m_suf_at["sender_type"] = "bot"
            self.send_live(m_suf_at)

        # 2. Recalled and deleted messages
        m_rec = message("m_ab_rec", GROUP_CHAT, 20, sender=TRUSTED, kind="group", text="/agent recalled")
        m_rec["sender_type"] = "bot"
        m_rec["recalled"] = True
        self.send_live(m_rec)
        m_del = message("m_ab_del", GROUP_CHAT, 21, sender=TRUSTED, kind="group", text="/agent deleted")
        m_del["sender_type"] = "bot"
        m_del["deleted"] = True
        self.send_live(m_del)

        # 3. System / non-text messages
        m_sys = message("m_ab_sys", GROUP_CHAT, 22, sender=TRUSTED, kind="group", msg_type="SYSTEM", text="/agent sys")
        m_sys["sender_type"] = "bot"
        self.send_live(m_sys)

        # 4. Old message & history backfill
        m_old = message("m_ab_old", GROUP_CHAT, 23, sender=TRUSTED, kind="group",
                        text="/agent old", at=time.time() - 3600)
        m_old["sender_type"] = "bot"
        self.send_live(m_old)
        m_hist = message("m_ab_hist", GROUP_CHAT, 24, sender=TRUSTED, kind="group", text="/agent hist")
        m_hist["sender_type"] = "bot"
        self.c.on_message(m_hist)

        # 5. Claimed hook message
        self.store.claim_send("hook:m_ab_hook")
        m_hook = message("m_ab_hook", GROUP_CHAT, 25, sender=TRUSTED, kind="group", text="/agent hooked")
        m_hook["sender_type"] = "bot"
        self.send_live(m_hook)

        # 6. Chat filters still block denied chats for allow_bot rules
        self.c.chat_filters = {("group_chat_filters", "agent"): ("denylist", frozenset((GROUP_CHAT_2,)))}
        m_filt = message("m_ab_filt", GROUP_CHAT_2, 26, sender=TRUSTED, kind="group", text="/agent filtered")
        m_filt["sender_type"] = "bot"
        self.send_live(m_filt)

        self.nothing_handed()

    def test_wildcard_sender_allows_any_human_with_structured_mention_and_prefix(self):
        self.set_rules([{"sender_id": "*", "scope": "all", "prefixes": "/agent", "require_mention": True}])
        # Even when global agent_mention is False, structured @me + /agent still works on wildcard require_mention rules.
        self.c.mention = False

        # Group message with structured @me + /agent from any non-owner human triggers.
        m_grp = with_mentions(
            message("m_wc_grp", GROUP_CHAT, 1, sender=OTHER, kind="group", text=OWNER_LABEL + " /agent summarize thread"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_grp)
        got = self.handed()
        self.assertEqual(got["id"], "m_wc_grp")
        self.assertEqual(got["text"], "summarize thread")
        self.assertIn(OTHER, got["forward"])
        self.assertIn("所有会话（all，含私聊与群聊）", got["forward"])
        res = self.c.channel_send({"ref": "ref_wc_1", "text": "summary ready", "kind": "answer", "reply_to": "m_wc_grp"})
        self.assertIn("message_id", res)

        # Direct message with structured @me + /agent from another human triggers.
        m_dm = with_mentions(
            message("m_wc_dm", DM_CHAT, 1, sender="u_any_colleague", kind="dm", text=OWNER_LABEL + " /agent check calendar"),
            (ME, OWNER_LABEL),
        )
        self.send_live(m_dm)
        got_dm = self.handed()
        self.assertEqual(got_dm["id"], "m_wc_dm")
        self.assertEqual(got_dm["text"], "check calendar")
        self.assertIn("u_any_colleague", got_dm["forward"])

    def test_wildcard_sender_blocks_missing_mention_at_all_plain_text_and_non_human_senders(self):
        self.set_rules([{"sender_id": "*", "scope": "all", "prefixes": "/agent", "require_mention": True}])
        self.c.mention = True
        self.store.upsert_feed_chat({"id": "c_bot_wc", "kind": "bot", "bot": True, "name": "SomeBot"}, time.time())
        self.store.upsert_feed_chat({"id": "c_off_wc", "kind": "official", "bot": False, "name": "Official"}, time.time())

        # 1. /agent without structured @me is blocked.
        self.send_live(message("m_wc_no_at", GROUP_CHAT, 1, sender=OTHER, kind="group", text="/agent no mention"))

        # 2. Structured @me without /agent is blocked.
        self.send_live(with_mentions(
            message("m_wc_at_only", GROUP_CHAT, 2, sender=OTHER, kind="group", text=OWNER_LABEL + " hello there"),
            (ME, OWNER_LABEL),
        ))

        # 3. @all + /agent is blocked.
        m_all = with_mentions(
            message("m_wc_at_all", GROUP_CHAT, 3, sender=OTHER, kind="group", text="@所有人 /agent broadcast"),
            ("all", "@所有人"),
        )
        m_all["at_all"] = True
        self.send_live(m_all)

        # 4. Plain-text @name + /agent without structured AT span is blocked.
        self.send_live(message("m_wc_plain_at", GROUP_CHAT, 4, sender=OTHER, kind="group", text=OWNER_LABEL + " /agent plain"))

        # 5. Structured mention of someone else + /agent is blocked.
        self.send_live(with_mentions(
            message("m_wc_other_at", GROUP_CHAT, 5, sender=OTHER, kind="group", text=OTHER_LABEL + " /agent wrong person"),
            ("u_someone_else", OTHER_LABEL),
        ))

        # 6. Non-human senders (bot, agent, system, official, app, cached bot) and bot/official chats are blocked.
        for idx, stype in enumerate(("bot", "agent", "system", "official", "app"), start=10):
            m_nh = with_mentions(
                message(f"m_wc_nh_{stype}", GROUP_CHAT, idx, sender="b_any", kind="group", text=OWNER_LABEL + " /agent no"),
                (ME, OWNER_LABEL),
            )
            m_nh["sender_type"] = stype
            self.send_live(m_nh)

        with self.c._lock:
            self.c._members_cache[GROUP_CHAT] = (
                time.time(), 100, [{"id": "b_cached", "name": "CachedBot", "kind": "bot"}],
            )
        m_cbot = with_mentions(
            message("m_wc_cbot", GROUP_CHAT, 20, sender="b_cached", kind="group", text=OWNER_LABEL + " /agent no"),
            (ME, OWNER_LABEL),
        )
        m_cbot["sender_type"] = "user"
        self.send_live(m_cbot)

        for chat_id, mid in (("c_bot_wc", "m_wc_bot_chat"), ("c_off_wc", "m_wc_off_chat")):
            self.send_live(with_mentions(
                message(mid, chat_id, 1, sender=OTHER, kind="dm", text=OWNER_LABEL + " /agent no"),
                (ME, OWNER_LABEL),
            ))

        self.nothing_handed()

    def test_wildcard_sender_runtime_defense_in_depth_against_unvalidated_rule(self):
        # Even if a TrustedRule with sender_id="*" were injected bypassing normalize_agent_trusted_rules,
        # runtime evaluation still refuses allow_mention, allow_bot, and missing structured @me.
        self.c.trusted_rules = (
            TrustedRule(sender_id="*", scope="all", prefixes=("/agent",), allow_mention=True, require_mention=False, allow_bot=True),
        )
        self.c.mention = True
        self.send_live(message("m_def_no_at", GROUP_CHAT, 1, sender=OTHER, kind="group", text="/agent no at"))
        self.send_live(with_mentions(
            message("m_def_at_only", GROUP_CHAT, 2, sender=OTHER, kind="group", text=OWNER_LABEL + " mention only"),
            (ME, OWNER_LABEL),
        ))
        m_bot = with_mentions(
            message("m_def_bot", GROUP_CHAT, 3, sender="b_1", kind="group", text=OWNER_LABEL + " /agent bot"),
            (ME, OWNER_LABEL),
        )
        m_bot["sender_type"] = "bot"
        self.send_live(m_bot)
        self.nothing_handed()

        # Only human sender with structured @me + /agent passes.
        self.send_live(with_mentions(
            message("m_def_ok", GROUP_CHAT, 4, sender=OTHER, kind="group", text=OWNER_LABEL + " /agent human ok"),
            (ME, OWNER_LABEL),
        ))
        self.assertEqual(self.handed()["text"], "human ok")

    def test_wildcard_sender_union_precedence_and_guest_dm_fallback(self):
        # Exact rule has scope="all" (less specific scope rank) with /agent; wildcard has scope="chat" (more specific
        # scope rank) with /agent. On same-length prefix tie, exact sender_id must beat "*".
        self.set_rules([
            {"sender_id": "*", "scope": "chat", "chat_id": GROUP_CHAT, "prefixes": "/agent", "require_mention": True},
            {"sender_id": TRUSTED, "scope": "all", "prefixes": "/agent", "require_mention": True},
            {"sender_id": "*", "scope": "group", "prefixes": "/agent, >>", "require_mention": True},
            {"sender_id": TRUSTED, "scope": "dm", "prefixes": "/work", "allow_mention": False},
        ])
        self.c.guest_rules = GuestRules({"guest_dm_mode": "all_confirm"})
        self.c.guest_dm_enabled = True
        self.c.guest_dm_allowed_senders = frozenset((OTHER, TRUSTED))

        # 1. Same-length prefix tie in GROUP_CHAT: exact TRUSTED (scope=all) beats wildcard "*" (scope=chat).
        self.send_live(with_mentions(
            message("m_tie_exact", GROUP_CHAT, 1, sender=TRUSTED, kind="group", text=OWNER_LABEL + " /agent tie check"),
            (ME, OWNER_LABEL),
        ))
        got_tie = self.handed()
        self.assertEqual(got_tie["id"], "m_tie_exact")
        self.assertIn("所有会话（all，含私聊与群聊）", got_tie["forward"])

        # 2. Union: exact TRUSTED also inherits wildcard's extra prefix ">>" in GROUP_CHAT_2 when mentioning @me.
        self.hub.received.clear()
        self.send_live(with_mentions(
            message("m_union_wc", GROUP_CHAT_2, 1, sender=TRUSTED, kind="group", text=OWNER_LABEL + " >>from union"),
            (ME, OWNER_LABEL),
        ))
        got_union = self.handed()
        self.assertEqual(got_union["text"], "from union")
        self.assertIn("所有群聊（group）", got_union["forward"])

        # 3. Non-matching DM from OTHER (plain /agent without @me, or plain @me without /agent) falls back to guest_dm.
        self.hub.received.clear()
        self.send_live(message("m_guest_1", DM_CHAT, 1, sender=OTHER, kind="dm", text="/agent visitor ask"))
        got_g1 = self.handed()
        self.assertEqual(got_g1["id"], "m_guest_1")
        self.assertIs(got_g1["owner"], False)
        self.assertEqual(got_g1["guest"]["trigger"], "agent")
        self.assertIsNone(self.store.trusted_request("m_guest_1"))

        self.hub.received.clear()
        self.send_live(with_mentions(
            message("m_guest_2", DM_CHAT, 2, sender=OTHER, kind="dm", text=OWNER_LABEL + " visitor mention"),
            (ME, OWNER_LABEL),
        ))
        got_g2 = self.handed()
        self.assertEqual(got_g2["id"], "m_guest_2")
        self.assertIs(got_g2["owner"], False)
        self.assertEqual(got_g2["guest"]["trigger"], "mention")
        self.assertIsNone(self.store.trusted_request("m_guest_2"))

        # 4. Wildcard DM rule with @me + /agent takes precedence over guest_dm as a full /agent turn.
        self.hub.received.clear()
        self.set_rules([{"sender_id": "*", "scope": "dm", "prefixes": "/agent", "require_mention": True}])
        self.send_live(with_mentions(
            message("m_wc_dm_full", DM_CHAT, 3, sender=OTHER, kind="dm", text=OWNER_LABEL + " /agent full dm"),
            (ME, OWNER_LABEL),
        ))
        got_full = self.handed()
        self.assertEqual(got_full["id"], "m_wc_dm_full")
        self.assertNotIn("guest", got_full)
        self.assertIsNotNone(self.store.trusted_request("m_wc_dm_full"))
        self.assertIsNone(self.store.guest_request("m_wc_dm_full"))

        # 5. Wildcard scoped DM/group rule without @me does not trigger an unnecessary backend chat_info lookup.
        self.hub.received.clear()
        lookups = []
        orig_chat_info = self.backend.chat_info
        self.backend.chat_info = lambda cid: (lookups.append(cid), orig_chat_info(cid))[1]
        m_unk = message("m_wc_unk", "c_unknown_chat", 1, sender=OTHER, kind="group", text="/agent no mention")
        m_unk["chat_kind_unknown"] = True
        self.send_live(m_unk)
        self.nothing_handed()
        # Only _name_chat may inspect the unknown chat once when storing; the trusted check itself must not run extra lookups.
        lookups_after_store = len(lookups)
        m_unk2 = message("m_wc_unk_2", "c_unknown_chat", 2, sender=OTHER, kind="group", text="/agent still no mention")
        m_unk2["chat_kind_unknown"] = True
        self.send_live(m_unk2)
        self.nothing_handed()
        self.assertEqual(len(lookups), lookups_after_store)


if __name__ == "__main__":
    unittest.main()
