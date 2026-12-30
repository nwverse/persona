"""Reaction triggers: only the user's own fresh reaction hands a message over, once, and nothing goes back to its chat.
Run them: python3 -m unittest discover -s tests, in extensions/larkx."""
import json
import os
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from test_agent import ChannelHub  # noqa: E402
from test_connector import ME, Backend, HTTPReactionError, message  # noqa: E402

from larkx_persona import connector as connector_mod  # noqa: E402
from larkx_persona import reaction_triggers as rt  # noqa: E402
from larkx_persona.connector import AGENT_SUFFIX, Connector  # noqa: E402
from larkx_persona.main import Plugin  # noqa: E402
from larkx_persona.real import own_reaction_events, own_reaction_status_events, reaction_seconds  # noqa: E402
from larkx_persona.store import Store  # noqa: E402
from larkx_persona.wire import RpcError  # noqa: E402

KEY = "VRHeadset"


class ReactionBackend(Backend):
    """Backend whose connection reports reactions, and that can be asked for them and for single messages."""

    def __init__(self):
        super().__init__()
        self.chats = {"c1": {"name": "", "kind": "dm", "last_position": 0},
                      "g1": {"name": "项目群", "kind": "group", "last_position": 0}}
        self.on_reaction = None
        self.on_link = None
        self.pulled = []
        self.pull_calls = []
        self.pull_error = None
        self.by_id = {}
        self.by_id_calls = []

    def listen(self, on_message, on_link, stop, on_reaction=None):
        self.on_reaction, self.on_link = on_reaction, on_link
        super().listen(on_message, on_link, stop)

    def own_reaction_times(self, ids):
        self.pull_calls.append(list(ids))
        if self.pull_error:
            raise self.pull_error
        return [e for e in self.pulled if e["message"] in ids]

    def message_by_id(self, msg_id):
        self.by_id_calls.append(msg_id)
        return self.by_id.get(msg_id)


class OwnReactionEventsTest(unittest.TestCase):
    def reactions(self, **fields):
        return [{"messageId": "m1", "reactions": [dict({"type": KEY, "count": 2}, **fields)]}]

    def test_only_my_reaction_is_reported_with_the_time_i_put_it_on(self):
        at = 1_800_000_000
        got = own_reaction_events(self.reactions(
            userIds=["u_a", ME], nanoUpdateTimes={"u_a": (at + 50) * 10 ** 9, ME: at * 10 ** 9}), ME)
        self.assertEqual(got, [{"message": "m1", "key": KEY, "at": float(at), "user": ME}])

    def test_somebody_else_s_reaction_is_never_reported(self):
        self.assertEqual(own_reaction_events(self.reactions(userIds=["u_a"], nanoUpdateTimes={"u_a": 1}), ME), [])
        self.assertEqual(own_reaction_events(self.reactions(userIds=["u_a", ""]), ""), [])
        self.assertEqual(own_reaction_status_events({"userReactionStatus": [
            {"userId": "u_a", "messageId": "m1", "reactionType": KEY, "nanoUpdateTime": 1}]}, ME), [])

    def test_typing_and_taken_off_reactions_are_not_reported(self):
        self.assertEqual(own_reaction_events(self.reactions(type="Typing", userIds=[ME]), ME), [])
        status = {"userId": ME, "messageId": "m1", "reactionType": KEY, "nanoUpdateTime": 1_800_000_000 * 10 ** 9}
        self.assertEqual(own_reaction_status_events({"userReactionStatus": [dict(status, isCancelled=True)]}, ME), [])
        self.assertEqual(own_reaction_status_events({"userReactionStatus": [dict(status, reactionType="Typing")]}, ME), [])
        got = own_reaction_status_events({"userReactionStatus": [status],
                                          "reactionStatusWithUsers": {"reactionStatus": status}}, ME)
        self.assertEqual(got, [{"message": "m1", "key": KEY, "at": 1_800_000_000.0, "user": ME}])

    def test_a_time_is_read_in_any_unit_and_a_missing_one_is_zero(self):
        for scale in (1, 10 ** 3, 10 ** 6, 10 ** 9):
            self.assertEqual(reaction_seconds(1_800_000_000 * scale), 1_800_000_000.0)
            self.assertEqual(reaction_seconds(str(1_800_000_000 * scale)), 1_800_000_000.0)
        for value in (0, None, "", "x", -5):
            self.assertEqual(reaction_seconds(value), 0.0)
        self.assertEqual(own_reaction_events(self.reactions(userIds=[ME]), ME)[0]["at"], 0.0)
        self.assertEqual(own_reaction_events(self.reactions(userIds=[ME], udpateTimes={ME: 1_800_000_000}), ME)[0]["at"],
                         1_800_000_000.0)


class RulesTest(unittest.TestCase):
    def test_no_rules_is_off_and_blank_fields_take_the_defaults(self):
        self.assertEqual(rt.normalize_reaction_triggers(None), ())
        self.assertEqual(rt.normalize_reaction_triggers([]), ())
        rule, = rt.normalize_reaction_triggers([{"emoji": " vrheadset ", "prompt": "  ", "scope": "", "reply_target": ""}])
        self.assertTrue(rule.matches("VRHeadset"))
        self.assertFalse(rule.matches("HEADSET"))
        self.assertEqual((rule.prompt, rule.scope, rule.reply_target, rule.context_messages),
                         (rt.DEFAULT_PROMPT, "all", "private", 6))

    def test_invalid_rules_are_refused(self):
        for bad in ("x", {"emoji": KEY}, [KEY], [{}], [{"emoji": ""}], [{"emoji": "a b"}], [{"emoji": 1}],
                    [{"emoji": "typing"}], [{"emoji": KEY, "scope": "chat"}], [{"emoji": KEY, "reply_target": "source"}],
                    [{"emoji": KEY, "context_messages": 21}], [{"emoji": KEY, "context_messages": -1}],
                    [{"emoji": KEY, "context_messages": True}], [{"emoji": KEY, "context_messages": "6"}],
                    [{"emoji": KEY, "prompt": 1}], [{"emoji": KEY, "prompt": "x" * 2001}], [{"emoji": KEY, "other": 1}],
                    [{"emoji": KEY}] * 21):
            with self.subTest(bad=str(bad)[:60]), self.assertRaises(ValueError):
                rt.normalize_reaction_triggers(bad)


class TriggerCase(unittest.TestCase):
    rules = [{"emoji": KEY, "prompt": "整理成待办并跟进"}]

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.path = os.path.join(self.dir.name, "x.db")
        self.start()

    def start(self, rules=None):
        """A program run: a new connector on the same store, signed in."""
        self.backend, self.hub = ReactionBackend(), ChannelHub()
        self.c = Connector(self.backend, Store(self.path), self.hub)
        self.c.configure_reaction_triggers(rt.normalize_reaction_triggers(rules or self.rules))
        self.c._ready.set()
        self.backend.poll = "done"
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.assertTrue(self.backend.linked_done.wait(5))
        self.c._catch_queue.join()
        self.addCleanup(self.c.close)

    def event(self, msg_id, key=KEY, at=None, user=ME):
        return {"message": msg_id, "key": key, "at": time.time() if at is None else at, "user": user}

    def settle(self):
        until = time.time() + 5
        while self.c.reaction_triggers._working:
            self.assertLess(time.time(), until, "a hand-over never ended")
            time.sleep(0.005)

    def react(self, msg_id, **kwargs):
        self.backend.on_reaction(self.event(msg_id, **kwargs))
        self.settle()
        return [p["message"] for p in self.hub.received]

    def poll(self, later=0):
        self.c.reaction_triggers.poll(time.time() + later, self.c._account_gen)
        self.settle()

    def assert_silent(self):
        """Nothing at all was done in Feishu."""
        self.assertEqual(self.backend.sent_calls, [])
        self.assertEqual(self.backend.reactions, [])


class HandOverTest(TriggerCase):
    def test_my_reaction_hands_the_message_over_privately_with_its_context(self):
        for i in range(1, 10):
            self.c.on_message(message("m%d" % i, "g1", i, kind="group", text="第%d句" % i))
        self.c.on_message(message("m10", "g1", 10, kind="group", text="见 https://example.com/spec", parent="m2", root="m2"))
        self.c.on_message(message("m11", "g1", 11, kind="group", sender=ME, text="收到"))
        got, = self.react("m10")
        self.assertEqual(self.hub.received[0]["contribution"], "larkx_reaction")
        self.assertEqual(got["text"], "【飞书表情 VRHeadset】整理成待办并跟进")
        # Without these the hub uses the channel's target and treats the answer as private to the user.
        for field in ("chat", "chat_id", "chat_kind", "topic", "topic_id", "thread", "reply_to"):
            self.assertNotIn(field, got)
        self.assertNotIn("m10", got["id"])
        context = got["forward"]
        for part in ("贴了表情 VRHeadset", "不会发回原会话", "飞书群「项目群」", "chat_id=g1 chat_kind=group",
                     "目标消息 id=m10 发送人：小明（id=u_a）", "https://example.com/spec", "它引用的消息：小明（",
                     "目标消息之前的 6 条：", "目标消息之后的 1 条：", "我（"):
            self.assertIn(part, context)
        self.assertIn("第4句", context)
        self.assertNotIn("第3句", context)
        self.assertRegex(context, r"时间：\d{4}-\d\d-\d\dT")
        self.assertRegex(context, r"目标消息：小明（[^）]+）：见 ")
        self.assert_silent()

    def test_my_own_message_in_a_direct_chat_works_too(self):
        self.c.on_message(message("m1", "c1", 1, text="在吗"))
        self.c.on_message(message("m2", "c1", 2, sender=ME, text="我周五给你"))
        got, = self.react("m2")
        self.assertIn("飞书私聊「小明」", got["forward"])
        self.assertIn("chat_kind=direct", got["forward"])
        self.assertIn("发送人：用户本人", got["forward"])
        self.assert_silent()

    def test_the_context_size_is_the_rule_s(self):
        for i in range(1, 60):
            self.c.on_message(message("m%d" % i, "g1", i, kind="group", text="第%d句" % i))
        self.c.reaction_triggers.rules = rt.normalize_reaction_triggers([{"emoji": KEY, "context_messages": 0}])
        self.assertNotIn("目标消息之前", self.react("m30")[-1]["forward"])
        self.c.reaction_triggers.rules = rt.normalize_reaction_triggers([{"emoji": KEY, "context_messages": 20}])
        context = self.react("m31")[-1]["forward"]
        self.assertIn("目标消息之前的 20 条：", context)
        self.assertIn("目标消息之后的 20 条：", context)

    def test_a_topic_reply_brings_its_topic_not_the_main_stream(self):
        self.c.on_message(message("m1", "g1", 1, kind="group", text="话题开头"))
        self.c.on_message(message("m2", "g1", 2, kind="group", text="主群闲聊"))
        for i, mid in enumerate(("t1", "t2", "t3")):
            self.c.on_message(message(mid, "g1", -3 + i, kind="group", text="话题内%d" % i, root="m1", in_topic=True))
        context = self.react("t2")[-1]["forward"]
        self.assertIn("所在话题的根消息：小明", context)
        for text in ("话题开头", "话题内0", "话题内2"):
            self.assertIn(text, context)
        self.assertNotIn("主群闲聊", context)

    def test_a_message_not_stored_yet_is_fetched_by_id(self):
        self.backend.by_id["m7"] = message("m7", "g1", 7, kind="group", text="旧消息", at=time.time() - 90 * 86400)
        got, = self.react("m7")
        self.assertIn("旧消息", got["forward"])
        self.assertEqual(self.backend.by_id_calls, ["m7"])
        self.assertEqual(self.c.store.message("m7")["history_only"], 1)

    def test_pictures_of_the_message_come_along(self):
        self.c.on_message(message("m1", "c1", 1, text="[图片]", msg_type="IMAGE", media=[{"kind": "image", "key": "k1"}]))
        self.assertEqual(len(self.react("m1")[0]["images"]), 1)

    def test_scope_picks_the_first_rule_that_covers_the_chat(self):
        self.c.reaction_triggers.rules = rt.normalize_reaction_triggers([
            {"emoji": KEY, "scope": "dm", "prompt": "私聊规则"}, {"emoji": KEY, "scope": "group", "prompt": "群规则"},
            {"emoji": "Pin", "scope": "dm"}])
        self.c.on_message(message("m1", "c1", 1))
        self.c.on_message(message("m2", "g1", 1, kind="group"))
        self.assertIn("私聊规则", self.react("m1")[-1]["text"])
        self.assertIn("群规则", self.react("m2")[-1]["text"])
        self.assertEqual(len(self.react("m2", key="Pin")), 2)


class RedLineTest(TriggerCase):
    def test_nobody_else_can_trigger(self):
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.assertEqual(self.react("m1", user="u_a"), [])
        self.assertEqual(self.react("m1", user=""), [])
        self.assertEqual(len(self.react("m1")), 1)

    def test_other_emoji_and_typing_do_nothing(self):
        self.c.on_message(message("m1", "c1", 1))
        self.assertEqual(self.react("m1", key="THUMBSUP"), [])
        self.c.reaction_triggers.rules = (rt.ReactionRule("typing"),)
        self.assertEqual(self.react("m1", key="Typing"), [])

    def test_reactions_from_before_the_sign_in_stale_ones_and_future_ones_are_ignored(self):
        self.c.on_message(message("m1", "c1", 1))
        now = time.time()
        for at in (now - 60, now + 3600):
            self.assertEqual(self.react("m1", at=at), [])
        self.c.reaction_triggers._since = now - 86400
        self.assertEqual(self.react("m1", at=now - rt.FRESH_SECONDS - 5), [])
        self.assertEqual(len(self.react("m1", at=now - rt.FRESH_SECONDS + 30)), 1)

    def test_without_a_time_only_a_message_newer_than_the_sign_in_counts(self):
        self.c.on_message(message("m1", "c1", 1, at=time.time() - 30))
        self.c.on_message(message("m2", "c1", 2, at=time.time() + 1))
        self.assertEqual(self.react("m1", at=0), [])
        self.assertEqual(len(self.react("m2", at=0)), 1)

    def test_a_reaction_works_once_also_when_taken_off_put_back_and_after_a_restart(self):
        self.c.on_message(message("m1", "c1", 1))
        self.assertEqual(len(self.react("m1")), 1)
        self.assertEqual(len(self.react("m1")), 1)
        self.assertEqual(len(self.react("m1", key=KEY.upper())), 1)
        self.c.close()
        self.start()
        self.assertEqual(self.react("m1"), [])
        self.backend.pulled = [self.event("m1")]
        self.poll()
        self.assertEqual(self.backend.pull_calls, [["m1"]])
        self.assertEqual(self.hub.received, [])

    def test_the_store_grants_a_claim_once_unless_the_hand_over_failed(self):
        claim = lambda account="a": self.c.store.claim_reaction_trigger(account, "m1", "pin", "r-" + account, "private", 1)
        self.assertTrue(claim())
        self.assertFalse(claim())
        self.c.store.finish_reaction_trigger("r-a", True)
        self.assertFalse(claim())
        self.c.store.finish_reaction_trigger("r-a", False)
        self.assertTrue(claim())
        self.assertTrue(claim("b"))

    def test_two_pushes_at_the_same_time_hand_over_once(self):
        self.c.on_message(message("m1", "c1", 1))
        threads = [threading.Thread(target=self.backend.on_reaction, args=(self.event("m1"),)) for _ in range(12)]
        for t in threads:
            t.start()
        for t in threads:
            t.join()
        self.settle()
        self.assertEqual(len(self.hub.received), 1)

    def test_the_claim_outlives_the_message(self):
        self.c.on_message(message("m1", "c1", 1))
        self.react("m1")
        self.c.store.prune(time.time() + 10)
        self.assertIsNone(self.c.store.message("m1"))
        self.backend.by_id["m1"] = message("m1", "c1", 1)
        self.assertEqual(len(self.react("m1")), 1)

    def test_excluded_chats_never_trigger_and_are_not_stored(self):
        self.c.inbox_exclude_chats = frozenset(("g1",))
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.backend.by_id["m9"] = message("m9", "g1", 9, kind="group")
        self.backend.chat_info_calls.clear()
        self.assertEqual(self.react("m1"), [])
        self.assertEqual(self.react("m9"), [])
        self.assertEqual(self.backend.chat_info_calls, [])
        self.assertIsNone(self.c.store.message("m9"))
        self.c.inbox_exclude_chats, self.c.inbox_exclude_direct_chats = frozenset(), True
        self.c.on_message(message("d1", "c1", 1))
        self.backend.by_id["d9"] = message("d9", "c1", 9)
        self.assertEqual(self.react("d1"), [])
        self.assertEqual(self.react("d9"), [])
        self.assertIsNone(self.c.store.message("d9"))
        self.assertEqual(len(self.react("m1")), 1)

    def test_a_direct_chat_stored_as_a_group_is_still_excluded_and_an_unknown_kind_never_triggers(self):
        self.c.inbox_exclude_direct_chats = True
        self.c.on_message(message("m1", "c1", 1, kind="group"))
        self.assertEqual(self.react("m1"), [])
        self.c.inbox_exclude_direct_chats = False
        self.backend.chats["c1"].pop("kind")
        self.assertEqual(self.react("m1"), [])

    def test_a_recalled_or_missing_message_does_nothing(self):
        self.c.on_message(dict(message("m1", "c1", 1), recalled=True))
        self.assertEqual(self.react("m1"), [])
        self.assertEqual(self.react("nowhere"), [])

    def test_a_signed_out_or_replaced_session_hands_nothing_over(self):
        self.c.on_message(message("m1", "c1", 1))
        old = self.backend.on_reaction
        self.c.logout({})
        old(self.event("m1"))
        self.settle()
        self.c.login_step({"step": "scan"})
        old(self.event("m1"))
        self.settle()
        self.assertEqual(self.hub.received, [])
        self.assertEqual(len(self.react("m1")), 1)

    def test_a_sign_out_while_the_message_is_fetched_stops_the_hand_over(self):
        def fetch(msg_id):
            self.c.logout({})
            return message(msg_id, "c1", 1)

        self.backend.message_by_id = fetch
        self.assertEqual(self.react("m1"), [])
        self.assertIsNone(self.c.store.message("m1"))

    def test_reactions_persona_puts_on_itself_do_not_trigger(self):
        self.c.reaction_triggers.rules = rt.normalize_reaction_triggers(
            [{"emoji": "OnIt"}, {"emoji": "DONE"}, {"emoji": "OK"}])
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/agent 看看", at=time.time()))
        self.assertTrue(self.hub.got.wait(2))
        self.c.channel_send({"ref": "r1", "reply_to": "m1", "text": "好了", "kind": "answer"})
        self.assertEqual([r[2] for r in self.backend.reactions], ["OnIt", "OnIt", "DONE"])
        self.c.auto_react_enabled = True
        self.c._on_live(message("m2", "c1", 2, at=time.time()))
        self.assertIn(("+", "m2", "OK"), self.backend.reactions)
        for mid, key in (("m1", "OnIt"), ("m1", "DONE"), ("m2", "OK")):
            self.react(mid, key=key)
        self.assertEqual([p["contribution"] for p in self.hub.received], ["larkx"])


class AnswerTest(TriggerCase):
    rules = [{"emoji": KEY}, {"emoji": "Pin", "reply_target": "self_chat"}]

    def ask(self, key):
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        return self.react("m1", key=key)[-1]["id"]

    def answer(self, request, **more):
        return self.c.reaction_channel_send(dict({"ref": "r1", "reply_to": request, "text": "结果", "kind": "answer"}, **more))

    def test_a_private_answer_is_sent_nowhere(self):
        request = self.ask(KEY)
        for kind in ("answer", "note", "ask", "push"):
            self.assertEqual(self.answer(request, kind=kind, work_pending=True), {"suppressed": True})
        self.assert_silent()

    def test_a_self_chat_answer_goes_only_to_the_chat_with_myself_once(self):
        request = self.ask("Pin")
        self.assertEqual(self.answer(request), {"message_id": "m_new"})
        self.assertEqual(self.answer(request), {"message_id": "m_new"})
        self.assertEqual([(s["chat"], s["text"], s["root"]) for s in self.backend.sent_calls],
                         [("c_me", "结果\n\n" + AGENT_SUFFIX, None)])
        self.assertEqual(self.backend.reactions, [])

    def test_a_self_chat_answer_never_falls_back_to_another_chat(self):
        request = self.ask("Pin")
        self.backend.own_chat = lambda: None
        with self.assertRaises(RpcError) as raised:
            self.answer(request)
        self.assertEqual(raised.exception.code, "cannot_send")
        self.assert_silent()

    def test_no_other_way_leads_an_answer_into_a_chat(self):
        request = self.ask(KEY)
        # The /agent channel does not know the request, and the reaction channel does not take a Feishu message id.
        with self.assertRaises(RpcError):
            self.c.channel_send({"ref": "r2", "reply_to": request, "text": "结果", "kind": "answer"})
        for reply_to in ("m1", "", None, "reaction-unknown"):
            with self.subTest(reply_to=reply_to), self.assertRaises(RpcError):
                self.answer(reply_to)
        self.assert_silent()

    def test_an_answer_for_another_account_is_not_sent(self):
        request = self.ask("Pin")
        self.c._account_id = "u_other"
        with self.assertRaises(RpcError):
            self.answer(request)
        self.assert_silent()


class FallbackTest(TriggerCase):
    def test_a_reaction_that_was_not_pushed_is_found(self):
        self.c.on_message(message("m1", "c1", 1))
        self.backend.pulled = [self.event("m1")]
        self.c.inbox_collect({})
        self.settle()
        self.assertEqual(len(self.hub.received), 1)
        self.assertEqual(len(self.react("m1")), 1)

    def test_lookups_are_bounded_take_turns_and_skip_excluded_chats(self):
        self.c.inbox_exclude_chats = frozenset(("g1",))
        self.c.on_message(message("x1", "g1", 1, kind="group"))
        self.c.on_message(message("old", "c1", 1, at=time.time() - 7 * 3600))
        for i in range(2, 32):
            self.c.on_message(message("m%d" % i, "c1", i))
        self.poll()
        self.poll(later=30)
        self.assertEqual(len(self.backend.pull_calls), 1)
        self.poll(later=60)
        first, second = self.backend.pull_calls
        self.assertEqual((len(first), len(second)), (20, 20))
        self.assertEqual(set(first) | set(second), {"m%d" % i for i in range(2, 32)})

    def test_it_asks_less_often_once_a_push_came_and_again_after_a_reconnect(self):
        self.c.on_message(message("m1", "c1", 1))
        self.poll()
        self.react("m1", key="THUMBSUP")
        self.poll(later=120)
        self.assertEqual(len(self.backend.pull_calls), 1)
        self.poll(later=300)
        self.assertEqual(len(self.backend.pull_calls), 2)
        self.backend.on_link("down")
        self.backend.on_link("up")
        self.poll(later=301)
        self.assertEqual(len(self.backend.pull_calls), 3)

    def test_failures_share_the_reaction_backoff(self):
        self.c.on_message(message("m1", "c1", 1))
        self.backend.pull_error = HTTPReactionError(status_code=429)
        self.poll()
        self.assertEqual(self.c._reaction_failure["category"], "recoverable")
        self.c._reaction_failure["next_at"] = time.time() + 1000
        self.poll(later=120)
        self.assertEqual(len(self.backend.pull_calls), 1)
        self.c._read_owner_reactions([self.c.store.message("m1")], time.time())
        self.assertEqual(self.backend.reaction_lookups, [])
        self.backend.pull_error = None
        self.poll(later=1100)
        self.assertIsNone(self.c._reaction_failure)

    def test_a_failed_hand_over_is_tried_again_and_a_done_one_is_not(self):
        self.c.on_message(message("m1", "c1", 1))
        self.backend.pulled = [self.event("m1")]
        call = self.hub.call
        with mock.patch.object(connector_mod, "AGENT_RETRY_SECONDS", []):
            self.hub.call = mock.Mock(side_effect=RuntimeError("hub away"))
            self.react("m1")
        failed = self.hub.call.call_args.args[1]["message"]["id"]
        self.hub.call = call
        self.poll()
        self.assertEqual([p["message"]["id"] for p in self.hub.received], [failed])
        self.poll(later=60)
        self.assertEqual(len(self.hub.received), 1)


class PluginTest(unittest.TestCase):
    def plugin(self, config):
        with open(os.path.join(os.path.dirname(__file__), "..", "persona-extension.json"), encoding="utf-8") as f:
            manifest = json.load(f)
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.backend = Backend()  # its listen takes no on_reaction
        plugin = Plugin(manifest, lambda *_: self.backend)
        plugin.peer = mock.Mock()
        plugin.peer.call.return_value = {}
        plugin.initialize({"protocol": 1, "extension": {"data_dir": folder.name}, "config": config})
        self.addCleanup(plugin.connector.close)
        return plugin

    def test_it_is_off_by_default_and_then_the_connection_is_used_as_before(self):
        c = self.plugin({}).connector
        self.assertIsNone(c.reaction_triggers)
        self.assertTrue(c._ready.wait(5))
        self.backend.poll = "done"
        self.assertTrue(c.login_step({"step": "scan"})["done"])
        self.assertTrue(self.backend.linked_done.wait(5))

    def test_a_bad_rule_is_refused_at_the_handshake(self):
        with self.assertRaises(RpcError) as raised:
            self.plugin({"reaction_triggers": [{"emoji": "no spaces"}]})
        self.assertEqual(raised.exception.code, "invalid_params")

    def test_each_channel_only_answers_its_own_requests(self):
        plugin = self.plugin({"reaction_triggers": [{"emoji": KEY}]})
        c = plugin.connector
        c.store.claim_reaction_trigger(ME, "m1", KEY.casefold(), "reaction-1", "private", time.time())
        send = {"ref": "r1", "reply_to": "reaction-1", "text": "结果", "kind": "answer"}
        self.assertEqual(plugin.handle("channel.send", dict(send, contribution="larkx_reaction")), {"suppressed": True})
        self.assertEqual(plugin.handle("channel.typing", {"contribution": "larkx_reaction", "on": True}), {})
        for method, contribution, code in (("channel.send", "larkx", "cannot_send"),
                                           ("channel.send", "other", "no_contribution"),
                                           ("channel.edit", "larkx_reaction", "unknown_method"),
                                           ("connector.status", "larkx_reaction", "no_contribution")):
            with self.subTest(method=method, contribution=contribution), self.assertRaises(RpcError) as raised:
                plugin.handle(method, dict(send, contribution=contribution))
            self.assertEqual(raised.exception.code, code)
        self.assertEqual(self.backend.sent_calls, [])


if __name__ == "__main__":
    unittest.main()
