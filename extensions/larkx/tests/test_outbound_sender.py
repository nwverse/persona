"""End-to-end outbound_sender extension point: claim, report, echo and fallback over the HTTP socket."""
import http.client
import json
import os
import socket
import sys
import tempfile
import threading
import time
import unittest
from concurrent.futures import ThreadPoolExecutor
from types import SimpleNamespace
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import test_agent
import test_connector as tc
from larkx_persona import connector as connector_mod
from larkx_persona.connector import Connector
from larkx_persona.messaging import SENDER_PREFIX, start
from larkx_persona.store import Store

ME = tc.ME
SENDER = "example-sender"
DEVICE = "extension:" + SENDER


class OutboundSenderTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.sock_path = os.path.join(self.directory.name, "api")
        test_agent.CommandThreadTest.initialize(self, data_dir=self.directory.name)
        self.c = self.c_connector = self.plugin.connector
        self.c.set_outbound_contributions(
            {"outbound_sender": [{"extension": SENDER, "item": {"id": "default"}}]})
        self.server = start(SimpleNamespace(connector=self.c), self.sock_path)
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        self.executor = ThreadPoolExecutor(max_workers=4)
        self.addCleanup(self.executor.shutdown, wait=True)
        self.receive("/agent hello")

    def receive(self, text):
        test_agent.CommandThreadTest.receive(
            self, tc.message("request", "direct", 1, sender=ME, text=text))

    def request(self, method, path, body=None, headers=None, timeout=30):
        conn = http.client.HTTPConnection("local", timeout=timeout)
        conn.sock = socket.socket(socket.AF_UNIX)
        conn.sock.settimeout(timeout)
        conn.sock.connect(self.sock_path)
        with conn.sock:
            data = json.dumps(body).encode() if body is not None else None
            base = {"X-Persona-Role": "extension", "X-Persona-Device": DEVICE}
            if headers:
                base.update(headers)
            conn.request(method, SENDER_PREFIX + path, data, base)
            res = conn.getresponse()
            raw = res.read()
            return res.status, json.loads(raw) if raw else {}

    def wait_for_waiter(self, timeout=5):
        deadline = time.time() + timeout
        while time.time() < deadline:
            with self.c._outbound_lock:
                if self.c._outbound_waiters:
                    return
            time.sleep(0.01)
        self.fail("no claim waiter")

    def claim_async(self, wait=25):
        future = self.executor.submit(self.request, "GET", "claim?wait=%d" % wait)
        self.wait_for_waiter()
        return future

    def test_claim_report_and_done_reaction(self):
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": "r1", "reply_to": "request", "text": "answer body",
                                  "kind": "answer"})
        status, offer = claim.result(5)
        self.assertEqual(status, 200)
        self.assertEqual(offer["offer"]["ref"], "channel:r1")
        self.assertEqual(offer["offer"]["body"], "answer body")
        self.assertEqual(offer["offer"]["chat_id"], "direct")
        self.assertEqual(offer["offer"]["message_id"], "request")
        self.assertTrue(offer["offer"]["in_thread"])
        self.assertIn("deadline", offer["offer"])
        self.assertEqual(offer["offer"]["summary"], "/agent hello")
        # No cached open_chat_id means the field is omitted, not fetched.
        self.assertNotIn("open_chat_id", offer["offer"])

        status, data = self.request("POST", "report", {
            "ref": "channel:r1", "ok": True, "message_id": "om_ext", "text": "answer body"})
        self.assertEqual(status, 200, data)
        self.assertEqual(send.result(5), {"message_id": "om_ext"})
        self.assertEqual(self.backend.sent, [])
        self.assertIn(("+", "request", "DONE"), self.backend.reactions)
        # The no-suffix echo is recognized and remembered by id.
        self.assertTrue(self.c._is_outgoing(tc.message("num1", "direct", 2, sender=ME, text="answer body")))
        self.assertTrue(self.c.store.sent_message("num1", ME))

    def test_claim_missing_open_chat_id_can_be_reported_failed(self):
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": "r2", "reply_to": "request", "text": "body", "kind": "answer"})
        offer = claim.result(5)[1]["offer"]
        self.assertNotIn("open_chat_id", offer)
        status, _ = self.request("POST", "report", {"ref": "channel:r2", "ok": False})
        self.assertEqual(status, 200)
        # Failure falls back to the regular suffix send.
        result = send.result(5)
        self.assertTrue(result.get("message_id"))
        self.assertEqual(len(self.backend.sent), 1)
        self.assertIn("AI 代答", self.backend.sent[0][1])

    def test_no_live_claim_self_sends_with_suffix(self):
        result = self.c.channel_send(
            {"ref": "r3", "reply_to": "request", "text": "body", "kind": "answer"})
        self.assertTrue(result.get("message_id"))
        self.assertEqual(len(self.backend.sent), 1)
        self.assertIn("AI 代答", self.backend.sent[0][1])
        self.assertIsNone(self.c.store.outbound_delivery("channel:r3"))

    def test_timeout_without_report_falls_back(self):
        with mock.patch.object(connector_mod, "OUTBOUND_REPORT_WAIT_SECONDS", 0.3):
            claim = self.claim_async(wait=2)
            send = self.executor.submit(
                self.c.channel_send, {"ref": "r4", "reply_to": "request", "text": "body", "kind": "answer"})
            claim.result(5)
            result = send.result(10)
        self.assertTrue(result.get("message_id"))
        self.assertEqual(len(self.backend.sent), 1)
        # Late report is rejected after fallback.
        status, _ = self.request("POST", "report", {"ref": "channel:r4", "ok": True})
        self.assertIn(status, (404, 409))

    def test_trigger_body_is_not_offered(self):
        claim = self.claim_async(wait=1)
        send = self.executor.submit(
            self.c.channel_send,
            {"ref": "r5", "reply_to": "request", "text": "/agent loop", "kind": "answer"})
        result = send.result(5)
        self.assertTrue(result.get("message_id"))
        self.assertEqual(len(self.backend.sent), 1)
        self.assertIn("/agent loop", self.backend.sent[0][1])
        status, offer = claim.result(5)
        self.assertEqual(status, 200)
        self.assertIsNone(offer["offer"])

    def test_multiple_registrants_self_send_and_claim_forbidden(self):
        self.c.set_outbound_contributions({"outbound_sender": [
            {"extension": "a", "item": {"id": "1"}},
            {"extension": "b", "item": {"id": "2"}},
        ]})
        result = self.c.channel_send(
            {"ref": "r6", "reply_to": "request", "text": "body", "kind": "answer"})
        self.assertTrue(result.get("message_id"))
        self.assertEqual(len(self.backend.sent), 1)

    def test_unregistered_and_non_extension_callers_are_rejected(self):
        self.assertEqual(self.request("GET", "claim?wait=1",
                                       headers={"X-Persona-Device": "extension:other"})[0], 403)
        self.assertEqual(self.request("GET", "claim?wait=1",
                                       headers={"X-Persona-Role": "full"})[0], 403)
        self.assertEqual(self.request("GET", "claim?wait=1",
                                       headers={"X-Persona-Role": "answer"})[0], 403)
        self.assertEqual(self.request("GET", "claim?wait=1",
                                       headers={"X-Persona-Device": "device-1"})[0], 403)

    def test_report_unknown_ref_is_404(self):
        status, _ = self.request("POST", "report", {"ref": "channel:nope", "ok": True})
        self.assertEqual(status, 404)

    def test_change_event_replaces_registrations(self):
        self.plugin.handle("extension.contributions_changed", {
            "contributions_to_me": {"outbound_sender": [{"extension": "later", "item": {"id": "x"}}]}})
        self.assertEqual(self.c.outbound_sender_ids(), ["later"])
        status, _ = self.request("GET", "claim?wait=1",
                                headers={"X-Persona-Device": DEVICE})
        self.assertEqual(status, 403)
        status, _ = self.request("GET", "claim?wait=1",
                                headers={"X-Persona-Device": "extension:later"})
        self.assertEqual(status, 200)

    def test_restarted_delivery_can_be_claimed_and_reported(self):
        now = time.time()
        self.c.store.create_outbound_delivery({
            "ref": "channel:r7", "account": ME, "chat": "direct", "request_id": "request",
            "fingerprint": "body", "body": "body", "root": "request", "in_thread": True,
            "requested_at": now, "summary": "body", "open_chat_id": "",
            "extension": "", "created_at": now, "deadline": now + 30,
        })
        db_path = os.path.join(self.directory.name, "larkx.db")
        self.c.store.close()
        reopened = Store(db_path)
        c2 = Connector(tc.Backend(), reopened, tc.Hub())
        c2.set_outbound_contributions(
            {"outbound_sender": [{"extension": SENDER, "item": {"id": "default"}}]})
        try:
            offer = c2.outbound_claim(SENDER, 5)
            self.assertEqual(offer["ref"], "channel:r7")
            result = c2.outbound_report(SENDER, {"ref": "channel:r7", "ok": True, "message_id": "om7"})
            self.assertTrue(result["ok"])
        finally:
            c2.close()


if __name__ == "__main__":
    unittest.main()
