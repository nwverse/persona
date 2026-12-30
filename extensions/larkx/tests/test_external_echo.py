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
from larkx_persona.store import Store

ME = tc.ME
VISITOR = "u_visitor"


def echo_message(msg_id, chat, text, *, sender=ME, **extra):
    m = tc.message(msg_id, chat, 2, sender=sender, text=text)
    m.update(extra)
    return m


def delivery(ref="channel:r1", *, account=ME, chat="c1", text="answer", now=1_000_000.0,
             ttl=3600, extension="example-sender", state="offered"):
    return {
        "ref": ref, "account": account, "chat": chat, "request_id": "request",
        "fingerprint": echo_fingerprints(text).pop(), "body": text, "root": "request",
        "in_thread": True, "requested_at": now, "summary": text, "open_chat_id": "",
        "extension": extension, "created_at": now, "deadline": now + ttl,
        "state": state,
    }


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

    def test_deadline_blocks_matching_and_expiry_deletes(self):
        self.create(ttl=10)
        later = self.now + 11
        self.assertEqual("", self.store.consume_external_echo(
            ME, "c1", echo_fingerprints("answer"), "m1", now=later))
        self.store.expire_outbound_deliveries(later)
        self.assertIsNone(self.store.outbound_delivery("channel:r1"))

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
        self.store.update_delivery_fingerprint("channel:r1", echo_fingerprints("actual").pop())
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

    def test_expired_unmatched_rows_survive_prune_until_retry(self):
        real_now = time.time()
        # Expired but recent: the hub retry must still find the row and the sends claim.
        self.store.create_outbound_delivery(delivery(
            ref="channel:recent", now=real_now - 100, ttl=1))
        self.store.prune(real_now + 10_000)
        self.assertIsNotNone(self.store.outbound_delivery("channel:recent"))
        # Older than a day past deadline: cleanup may remove it.
        self.store.create_outbound_delivery(delivery(
            ref="channel:old", now=real_now - 2 * 86400, ttl=1))
        self.store.prune(real_now + 10_000)
        self.assertIsNone(self.store.outbound_delivery("channel:old"))

    def test_matched_rows_are_pruned(self):
        self.create()
        self.store.consume_external_echo(
            ME, "c1", echo_fingerprints("answer"), "m1", now=self.now)
        self.store.prune(time.time() + 10_000)
        self.assertIsNone(self.store.outbound_delivery("channel:r1"))

    def test_reclaim_and_settle_send_after_restart(self):
        key = "channel:r1"
        self.store.claim_send(key, account=ME, owner="old-owner")
        self.store.create_outbound_delivery(delivery(ref=key))
        self.assertTrue(self.store.reclaim_send(key, ME, "new-owner"))
        self.store.settle_send_result(key, "om_1", ME)
        self.assertEqual(self.store.send_result(key), "om_1")


class DeliveryRandomTest(unittest.TestCase):
    """Seeded model of create/claim/consume/expire/report across restarts."""

    def test_random_lifecycle(self):
        rng = random.Random(31337)
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        path = os.path.join(directory.name, "larkx.db")
        store = Store(path)
        now = 2_000_000.0
        active = {}
        order = []
        accounts = ("u_me", "u_other")
        chats = ("c1", "c2")
        texts = ("hello", "report", "hello", "same text", "/agent x")
        ttl = 100.0

        def reopen():
            nonlocal store
            store.close()
            store = Store(path)

        for step in range(500):
            action = rng.randrange(6)
            if action == 0 or not active:
                ref = "r%d" % step
                account, chat, text = rng.choice(accounts), rng.choice(chats), rng.choice(texts)
                row = delivery(ref="channel:" + ref, account=account, chat=chat, text=text,
                               now=now, ttl=ttl, extension="")
                store.create_outbound_delivery(row)
                active[ref] = [account, chat, echo_fingerprints(text).pop(), now + ttl]
                order.append(ref)
            elif action == 1:
                account, chat, text = rng.choice(accounts), rng.choice(chats), rng.choice(texts)
                msg_id = "m%d" % step
                candidates = {
                    "channel:" + ref for ref in order
                    if active.get(ref) and active[ref][0] == account and active[ref][1] == chat
                    and active[ref][2] in echo_fingerprints(text) and active[ref][3] > now
                }
                got = store.consume_external_echo(
                    account, chat, echo_fingerprints(text), msg_id, now=now)
                if candidates:
                    self.assertIn(got, candidates)
                    ref = got.removeprefix("channel:")
                    active.pop(ref, None)
                    self.assertTrue(store.sent_message(msg_id, account))
                else:
                    self.assertEqual("", got)
            elif action == 2:
                now += rng.choice((1, 50, 150))
                store.expire_outbound_deliveries(now)
                for ref in [r for r, row in active.items() if row[3] <= now]:
                    active.pop(ref, None)
            elif action == 3:
                reopen()
                for ref in [r for r, row in active.items() if row[3] <= now]:
                    active.pop(ref, None)
            elif action == 4:
                ref = rng.choice([r for r in order if r in active])
                fp = echo_fingerprints(rng.choice(texts)).pop()
                store.update_delivery_fingerprint("channel:" + ref, fp)
                active[ref][2] = fp
            else:
                ref = rng.choice([r for r in order if r in active])
                store.delete_outbound_delivery("channel:" + ref)
                active.pop(ref, None)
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
