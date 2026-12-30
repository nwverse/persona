"""External outbound-sender echo registry and text normalization."""
import os
import random
import sys
import tempfile
import time
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import test_connector as tc
from larkx_persona.connector import Connector, echo_fingerprints
from larkx_persona.real import normalize
from larkx_persona.store import Store

ME = tc.ME
VISITOR = "u_visitor"


def echo_message(msg_id, chat, text, *, sender=ME, **extra):
    m = tc.message(msg_id, chat, 2, sender=sender, text=text)
    m.update(extra)
    return m


def delivery(ref="channel:r1", *, account=ME, chat="c1", text="answer", now=1_000_000.0, ttl=3600):
    return {"ref": ref, "account": account, "chat": chat, "fingerprint": echo_fingerprints(text).pop(),
            "extension": "example-sender", "created_at": now, "deadline": now + ttl}


class EchoTextTest(unittest.TestCase):
    def test_markdown_and_rich_text_readback_have_one_fingerprint(self):
        source = (
            "# Report\n"
            "- **done** `foo_bar` and [docs](https://example.com/a)\n"
            "1. first\n"
            "> quoted"
        )
        readback = "Report\ndone foo_bar and docs\nfirst\nquoted"
        self.assertEqual(echo_fingerprints(source), echo_fingerprints(readback))

    def test_whitespace_and_newlines_are_normalized(self):
        self.assertEqual(echo_fingerprints("hello   world\n\n\there"),
                         echo_fingerprints("hello world here"))

    def test_different_words_never_match(self):
        self.assertNotEqual(echo_fingerprints("请确认订单号"),
                            echo_fingerprints("请确认订单号吗"))
        self.assertNotEqual(echo_fingerprints("meeting at 3"),
                            echo_fingerprints("meeting at 4"))
        self.assertNotEqual(echo_fingerprints("/agent deploy"),
                            echo_fingerprints("/agent deploy now"))

    def test_markdown_field_is_a_second_variant(self):
        forms = echo_fingerprints("Report", "## Report\n- **done**")
        self.assertIn("Report", forms)
        self.assertIn("Report done", forms)

    def test_empty_text_has_no_fingerprint(self):
        self.assertEqual(echo_fingerprints("   "), set())


class DeliveryStoreTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.path = os.path.join(self.directory.name, "larkx.db")
        self.store = Store(self.path)
        self.now = 1_000_000.0

    def tearDown(self):
        self.store.close()

    def create(self, **kwargs):
        row = delivery(**kwargs)
        self.store.create_outbound_delivery(row)
        return row

    def test_consume_records_the_message_id_and_marks_matched(self):
        self.create()
        ref = self.store.consume_external_echo(
            ME, "c1", echo_fingerprints("answer"), "m1", now=self.now)
        self.assertEqual(ref, "channel:r1")
        self.assertTrue(self.store.sent_message("m1", ME))
        row = self.store.outbound_delivery("channel:r1")
        self.assertEqual(row["message_id"], "m1")
        self.assertTrue(row["matched_at"])

    def test_account_and_chat_are_isolated(self):
        self.create()
        self.assertEqual("", self.store.consume_external_echo(
            "other", "c1", echo_fingerprints("answer"), "m1", now=self.now))
        self.assertEqual("", self.store.consume_external_echo(
            ME, "other-chat", echo_fingerprints("answer"), "m1", now=self.now))
        self.assertEqual("channel:r1", self.store.consume_external_echo(
            ME, "c1", echo_fingerprints("answer"), "m1", now=self.now))

    def test_only_a_confirmed_delivery_matches_after_its_deadline(self):
        for state, before, after in (("offered", True, False), ("succeeded", True, True), ("closed", False, False)):
            for now, matches in ((self.now + 9, before), (self.now + 11, after)):
                with self.subTest(state=state, now=now):
                    ref = "channel:%s:%s" % (state, now)
                    self.create(ref=ref, chat=ref, ttl=10)
                    if state != "offered":
                        self.store.settle_outbound_delivery(ref, state)
                    self.assertEqual(ref if matches else "", self.store.consume_external_echo(
                        ME, ref, echo_fingerprints("answer"), "m:" + ref, now=now))
                    self.assertEqual(self.store.outbound_delivery(ref)["state"], "succeeded" if matches else state)

    def test_an_ended_delivery_keeps_its_state_and_reported_id(self):
        self.create()
        self.store.settle_outbound_delivery("channel:r1", "succeeded", message_id="om_1")
        self.store.settle_outbound_delivery("channel:r1", "closed")
        self.store.consume_external_echo(ME, "c1", echo_fingerprints("answer"), "m1", now=self.now)
        row = self.store.outbound_delivery("channel:r1")
        self.assertEqual((row["state"], row["message_id"]), ("succeeded", "om_1"))
        self.assertTrue(self.store.sent_message("m1", ME))

    def test_identical_text_second_message_uses_the_next_delivery(self):
        self.create(ref="channel:r1")
        self.create(ref="channel:r2")
        self.assertEqual("channel:r1", self.store.consume_external_echo(
            ME, "c1", echo_fingerprints("answer"), "m1", now=self.now))
        self.assertEqual("channel:r2", self.store.consume_external_echo(
            ME, "c1", echo_fingerprints("answer"), "m2", now=self.now))
        self.assertEqual("", self.store.consume_external_echo(
            ME, "c1", echo_fingerprints("answer"), "m3", now=self.now))
        self.assertTrue(self.store.sent_message("m1", ME))
        self.assertTrue(self.store.sent_message("m2", ME))

    def test_actual_sent_text_updates_the_fingerprint(self):
        self.create(text="planned text")
        self.store.settle_outbound_delivery(
            "channel:r1", "succeeded", fingerprint=echo_fingerprints("actual").pop())
        self.assertEqual("", self.store.consume_external_echo(
            ME, "c1", echo_fingerprints("planned text"), "m1", now=self.now))
        self.assertEqual("channel:r1", self.store.consume_external_echo(
            ME, "c1", echo_fingerprints("actual"), "m2", now=self.now))

    def test_delivery_survives_restart(self):
        self.create()
        self.store.close()
        reopened = Store(self.path)
        try:
            self.assertEqual("channel:r1", reopened.consume_external_echo(
                ME, "c1", echo_fingerprints("answer"), "m1", now=self.now + 1))
            self.assertTrue(reopened.sent_message("m1", ME))
        finally:
            reopened.close()

    def test_every_state_is_kept_for_a_day_after_the_deadline(self):
        real_now = time.time()
        for state in ("offered", "succeeded", "closed", "matched"):
            for age, kept in ((100, True), (2 * 86400, False)):
                with self.subTest(state=state, age=age):
                    ref = "channel:%s:%d" % (state, age)
                    self.create(ref=ref, chat=ref, now=real_now - age, ttl=1)
                    if state == "matched":
                        self.assertEqual(ref, self.store.consume_external_echo(
                            ME, ref, echo_fingerprints("answer"), "m:" + ref, now=real_now - age))
                    elif state != "offered":
                        self.store.settle_outbound_delivery(ref, state)
                    self.store.prune(0)
                    self.assertEqual(self.store.outbound_delivery(ref) is not None, kept)

    def test_reclaim_takes_over_only_an_unfinished_claim(self):
        key = "channel:r1"
        self.store.claim_send(key, account=ME, owner="old")
        self.store.reclaim_send(key, ME, "new")
        self.store.finish_send(key, "om_old", owner="old")
        self.assertEqual(self.store.send_result(key), "")
        self.store.finish_send(key, "om_new", owner="new")
        self.store.reclaim_send(key, ME, "later")
        self.assertEqual(self.store.send_result(key), "om_new")


class DeliveryRandomTest(unittest.TestCase):
    """Seeded model of offer/report/close/echo/expiry across restarts."""

    def test_random_lifecycle(self):
        rng = random.Random(31337)
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        path = os.path.join(directory.name, "larkx.db")
        store = Store(path)
        now, ttl = 2_000_000.0, 100.0
        accounts, chats = ("u_me", "u_other"), ("c1", "c2")
        texts = ("hello", "report", "same text", "/agent x")
        rows = []  # Oldest first, which is the order echoes are matched in.
        hits = 0
        for step in range(1500):
            action = rng.randrange(6)
            account, chat, text = rng.choice(accounts), rng.choice(chats), rng.choice(texts)
            if action == 0:
                ref = "channel:r%d" % step
                store.create_outbound_delivery(delivery(ref, account=account, chat=chat, text=text, now=now, ttl=ttl))
                rows.append({"ref": ref, "key": (account, chat, text), "state": "offered",
                             "deadline": now + ttl, "matched": False})
            elif action == 1:
                want = next((r for r in rows if r["key"] == (account, chat, text) and not r["matched"] and (
                    r["state"] == "succeeded" or r["state"] == "offered" and r["deadline"] > now)), None)
                got = store.consume_external_echo(account, chat, echo_fingerprints(text), "m%d" % step, now=now)
                self.assertEqual(got, want["ref"] if want else "")
                self.assertEqual(store.sent_message("m%d" % step, account), bool(want))
                if want:
                    want.update(state="succeeded", matched=True)
                    hits += 1
            elif action == 2:
                now += rng.choice((1, 50, 150))
            elif action == 3:
                store.close()
                store = Store(path)
            elif rows:
                row, state = rng.choice(rows), "succeeded" if action == 4 else "closed"
                store.settle_outbound_delivery(row["ref"], state, fingerprint=text if action == 4 else "")
                if row["state"] == "offered":
                    row["state"] = state
                    if action == 4:
                        row["key"] = row["key"][:2] + (text,)
        for row in rows:
            self.assertEqual(store.outbound_delivery(row["ref"])["state"], row["state"])
        self.assertGreater(hits, 50)
        store.close()


class ExternalEchoEntryTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.store = Store(os.path.join(self.directory.name, "x.db"))
        self.backend = tc.Backend()
        self.hub = tc.Hub()
        self.c = Connector(self.backend, self.store, self.hub)
        self.c._account_id = ME
        self.c._signed_in = True
        self.now = time.time()

    def tearDown(self):
        self.c.close()

    def register(self, text="answer body"):
        self.store.create_outbound_delivery(delivery(
            ref="channel:ref", text=text, now=self.now, ttl=3600))

    def test_agent_match_and_command_hook_entries_ignore_the_echo(self):
        report_body = "## Report\n- **done**"
        self.register(text=report_body)
        echo = echo_message("e1", "c1", report_body)
        self.assertTrue(self.c._is_outgoing(echo))
        self.assertIsNone(self.c._agent_request(echo, ME))
        command_body = "/todo not a new command"
        self.store.create_outbound_delivery(delivery(
            ref="channel:ref2", text=command_body, now=self.now, ttl=3600))
        self.assertTrue(self.c._is_outgoing(
            echo_message("e2", "c1", command_body)))

    def read_back(self, ident, *elements, title="", chat="c1"):
        """A rich-text message as larkx itself decodes it, with the marker and title line it adds."""
        fixture = tc.NormalizeTest()
        data = dict(fixture.rich(*((tag, fixture.prop(*fields)) for tag, fields in elements)), title=title)
        m = normalize({"msg_id": ident, "chat_id": chat, "msg_type": 2, "msg_type_name": "POST",
                       "content": "[富文本] " + title, "content_data": data}, fixture.key)
        self.assertEqual(m["text"].partition("\n")[0], "[富文本] " + title)
        return dict(m, sender=ME)

    def test_decoded_rich_text_matches_the_markdown_that_was_sent(self):
        native, paragraph, text, link = 49, 3, 1, 6
        cases = {
            "native markdown": ("## Status\n- **done** `run.sh`", "", [(native, [(1, "## Status\n- **done** `run.sh`")])]),
            "paragraphs": ("First line.\n\nSecond (line)!", "",
                           [(paragraph, [(1, "First line.")]), (paragraph, [(1, "Second (line)!")])]),
            "link and punctuation": ("See [docs](https://example.com/a), v1.2 (new).", "",
                                     [(text, [(1, "See ")]), (link, [(1, "https://example.com/a"), (2, "docs")]),
                                      (text, [(1, ", v1.2 (new).")])]),
            "heading sent as the title": ("# Weekly\nAll good.", "Weekly", [(paragraph, [(1, "All good.")])]),
        }
        for name, (body, title, elements) in cases.items():
            with self.subTest(name):
                self.store.create_outbound_delivery(delivery("channel:" + name, chat=name, text=body, now=self.now))
                echo = self.read_back("e:" + name, *elements, title=title, chat=name)
                self.assertTrue(self.c._is_outgoing(echo))
                self.assertTrue(self.store.sent_message(echo["id"], ME))

    def test_rich_text_with_other_words_is_not_taken_for_the_sent_answer(self):
        self.register(text="All good.")
        for ident, title, words in (("o1", "", "All good!"), ("o2", "Weekly", "All good."), ("o3", "", "All good. Thanks")):
            with self.subTest(ident):
                self.assertFalse(self.c._is_outgoing(self.read_back(ident, (3, [(1, words)]), title=title)))
        # The marker belongs to decoded rich text only: typed into a plain message it is the user's own words.
        self.assertFalse(self.c._is_outgoing(echo_message("o4", "c1", "[富文本] \nAll good.")))
        self.assertTrue(self.c._is_outgoing(self.read_back("yes", (3, [(1, "All good.")]))))

    def test_guest_chain_yield_does_not_count_the_external_echo_as_human_reply(self):
        self.store.touch_chat("c1", "dm", self.now)
        guest = tc.message("g1", "c1", 1, sender=VISITOR, text="/agent question")
        self.store.add_message(guest, "访客", False)
        self.store.register_guest_request("g1", "c1", VISITOR, self.now, account=ME)
        self.register()
        echo = echo_message("e1", "c1", "answer body")
        echo["parent"] = "g1"
        self.store.add_message(echo, "我", True)
        self.assertFalse(self.c._guest_human_reply_exists(guest, "", ME))

    def test_inbox_treats_the_echo_as_the_owner_reply(self):
        self.store.touch_chat("c1", "dm", self.now)
        self.store.add_message(tc.message("g1", "c1", 1, sender=VISITOR, text="question"),
                              "访客", False)
        self.register()
        self.store.add_message(echo_message("e1", "c1", "answer body"), "我", True)
        with unittest.mock.patch.object(self.c, "_refresh_mutes"):
            things = self.c.inbox_collect({})["things"]
        thread = next(t for t in things if t["thread"] == "c1")
        self.assertEqual(thread["done"], "replied")

    def test_restarted_connector_recognizes_echo_from_database(self):
        self.register()
        self.c.store.close()
        reopened_store = Store(os.path.join(self.directory.name, "x.db"))
        c2 = Connector(tc.Backend(), reopened_store, tc.Hub())
        try:
            self.assertTrue(c2._is_outgoing(echo_message("e1", "c1", "answer body")))
        finally:
            c2.close()


if __name__ == "__main__":
    unittest.main()
