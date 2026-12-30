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
from larkx_persona.fixture import FixtureBackend
from larkx_persona.main import Plugin
from larkx_persona.messaging import SENDER_PREFIX, start
from larkx_persona.store import Store
from larkx_persona.wire import Peer, RpcError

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

    def test_waiting_for_report_does_not_hold_session_lock(self):
        with mock.patch.object(connector_mod, "OUTBOUND_REPORT_WAIT_SECONDS", 2):
            claim = self.claim_async()
            send = self.executor.submit(
                self.c.channel_send, {"ref": "r10", "reply_to": "request", "text": "body",
                                      "kind": "answer"})
            claim.result(5)
            # The send thread is blocked on the report; the session lock must still be free.
            self.assertTrue(self.c._session_lock.acquire(timeout=2))
            try:
                incoming = tc.message("incoming", "direct", 2, sender="u_other", text="hello")
                self.c._on_live(incoming)
                self.assertTrue(self.c.store.message("incoming"))
            finally:
                self.c._session_lock.release()
            self.request("POST", "report",
                         {"ref": "channel:r10", "ok": True, "message_id": "om_10"})
            send.result(5)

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
        self.plugin.handle_event("extension.contributions_changed", {
            "contributions_to_me": {"outbound_sender": [{"extension": "later", "item": {"id": "x"}}]}})
        self.assertEqual(self.c.outbound_sender_ids(), ["later"])
        status, _ = self.request("GET", "claim?wait=1",
                                headers={"X-Persona-Device": DEVICE})
        self.assertEqual(status, 403)
        status, _ = self.request("GET", "claim?wait=1",
                                headers={"X-Persona-Device": "extension:later"})
        self.assertEqual(status, 200)

    def test_restart_does_not_reoffer_an_already_handed_body(self):
        now = time.time()
        db_path = os.path.join(self.directory.name, "larkx.db")
        self.c.store.create_outbound_delivery({
            "ref": "channel:r7", "account": ME, "chat": "direct", "request_id": "request",
            "fingerprint": "body", "body": "body", "root": "request", "in_thread": True,
            "requested_at": now, "summary": "body", "open_chat_id": "",
            "extension": SENDER, "created_at": now, "deadline": now + 30, "state": "claimed",
        })
        self.c.store.close()
        reopened = Store(db_path)
        c2 = Connector(tc.Backend(), reopened, tc.Hub())
        c2.set_outbound_contributions(
            {"outbound_sender": [{"extension": SENDER, "item": {"id": "default"}}]})
        try:
            # The sender gets no new offer after a restart: the original delivery is not handed out twice.
            self.assertIsNone(c2.outbound_claim(SENDER, wait=1))
        finally:
            c2.close()

    def test_restart_expired_delivery_is_handled_by_hub_retry_with_suffix(self):
        now = time.time()
        db_path = os.path.join(self.directory.name, "larkx.db")
        self.c.store.claim_send("channel:r8", account=ME, owner="old-owner")
        self.c.store.create_outbound_delivery({
            "ref": "channel:r8", "account": ME, "chat": "direct", "request_id": "request",
            "fingerprint": "body", "body": "body", "root": "request", "in_thread": True,
            "requested_at": now, "summary": "body", "open_chat_id": "",
            "extension": SENDER, "created_at": now - 100, "deadline": now - 10,
        })
        self.c.store.close()
        reopened = Store(db_path)
        backend = tc.Backend()
        c2 = Connector(backend, reopened, tc.Hub())
        c2._begin({"id": ME, "name": "Test"})
        request = tc.message("request", "direct", 1, sender=ME, text="/agent hello")
        c2.store.add_message(request, "我", True)
        try:
            result = c2.channel_send(
                {"ref": "r8", "reply_to": "request", "text": "body", "kind": "answer"})
            self.assertTrue(result.get("message_id"))
            self.assertEqual(len(backend.sent), 1)
            self.assertIn("AI 代答", backend.sent[0][1])
            self.assertIsNone(c2.store.outbound_delivery("channel:r8"))
        finally:
            c2.close()

    def test_echo_before_report_counts_as_success(self):
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": "r12", "reply_to": "request", "text": "body", "kind": "answer"})
        claim.result(5)
        # The sender never reports; the read-back arrives first and completes the wait.
        self.c._on_live(tc.message("echo1", "direct", 2, sender=ME, text="body"))
        result = send.result(5)
        self.assertTrue(result.get("message_id"))
        self.assertEqual(self.backend.sent, [])
        self.assertEqual(len([r for r in self.backend.reactions
                               if r[1] == "request" and r[2] == "DONE"]), 1)

    def test_concurrent_same_ref_offers_once_and_self_sends_nothing(self):
        claim = self.claim_async()
        first = self.executor.submit(
            self.c.channel_send, {"ref": "r13", "reply_to": "request", "text": "body", "kind": "answer"})
        # Let the first call win the send claim and dispatch its offer.
        claim.result(5)
        second = self.executor.submit(
            self.c.channel_send, {"ref": "r13", "reply_to": "request", "text": "body", "kind": "answer"})
        # The retry attaches to the same delivery, or loses the sends claim with an unknown error; in neither
        # case does it send a suffix copy or overwrite the offer.
        self.request("POST", "report", {"ref": "channel:r13", "ok": True, "message_id": "om_13"})
        self.assertEqual(first.result(5), {"message_id": "om_13"})
        try:
            second_result = second.result(5)
        except RpcError:
            second_result = None
        self.assertIn(second_result, (None, {"message_id": "om_13"}))
        self.assertEqual(self.backend.sent, [])
        self.assertEqual(len([r for r in self.backend.reactions
                               if r[1] == "request" and r[2] == "DONE"]), 1)

    def test_retry_after_external_success_does_not_send_or_react_again(self):
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": "r9", "reply_to": "request", "text": "body", "kind": "answer"})
        claim.result(5)
        self.request("POST", "report",
                     {"ref": "channel:r9", "ok": True, "message_id": "om_9"})
        self.assertEqual(send.result(5), {"message_id": "om_9"})
        self.assertEqual(len([r for r in self.backend.reactions
                               if r[1] == "request" and r[2] == "DONE"]), 1)
        # Same ref again replays the stored id without a second send or reaction.
        self.assertEqual(self.c.channel_send(
            {"ref": "r9", "reply_to": "request", "text": "body", "kind": "answer"}),
            {"message_id": "om_9"})
        self.assertEqual(self.backend.sent, [])
        self.assertEqual(len([r for r in self.backend.reactions
                              if r[1] == "request" and r[2] == "DONE"]), 1)

    def test_retry_without_reported_id_returns_success_without_message_id(self):
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": "r11", "reply_to": "request", "text": "body",
                                  "kind": "answer"})
        claim.result(5)
        self.request("POST", "report",
                     {"ref": "channel:r11", "ok": True})
        self.assertEqual(send.result(5), {"external": True})
        self.assertEqual(self.c.channel_send(
            {"ref": "r11", "reply_to": "request", "text": "body", "kind": "answer"}),
            {"external": True})
        self.assertEqual(self.backend.sent, [])


class PeerFlowTest(unittest.TestCase):
    """The real stdio Peer delivers initialize and the contributions event, not direct handle calls."""

    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.sock_path = os.path.join(self.directory.name, "api")
        self.backend = FixtureBackend()
        self.plugin = Plugin(
            {"id": "larkx", "version": "0", "contributes": {}}, lambda *_: self.backend)
        host, plugin_sock = socket.socketpair()
        self.host = host
        host.settimeout(10)
        self.peer = Peer(plugin_sock.makefile("r"), plugin_sock.makefile("w"),
                         self.plugin.handle, self.plugin.handle_event)
        self.peer_thread = threading.Thread(target=self.peer.serve, daemon=True)
        self.peer_thread.start()
        self.server = None

    def tearDown(self):
        try:
            if self.server:
                self.server.shutdown()
                self.server.server_close()
        finally:
            self.host.close()

    def write(self, payload):
        self.host.sendall((json.dumps(payload) + "\n").encode())

    def read(self):
        line = b""
        while not line.endswith(b"\n"):
            chunk = self.host.recv(4096)
            if not chunk:
                raise AssertionError("peer closed")
            line += chunk
        return json.loads(line.decode())

    def initialize(self, contributions):
        self.write({"id": 1, "method": "initialize", "params": {
            "protocol": 1, "extension": {"data_dir": self.directory.name}, "config": {},
            "contributions_to_me": contributions}})
        response = self.read()
        self.assertEqual(response["id"], 1)
        self.assertIn("result", response)
        return self.plugin.connector

    def test_event_and_full_claim_report_echo_flow(self):
        c = self.initialize({"outbound_sender": [{"extension": "first-sender", "item": {"id": "1"}}]})
        self.assertEqual(c.outbound_sender_ids(), ["first-sender"])
        # The hub Notify frame has event/params and no method or id: the Peer must dispatch it.
        self.write({"event": "extension.contributions_changed", "params": {
            "contributions_to_me": {"outbound_sender": [
                {"extension": SENDER, "item": {"id": "default"}}]}}})
        deadline = time.time() + 5
        while time.time() < deadline and c.outbound_sender_ids() != [SENDER]:
            time.sleep(0.01)
        self.assertEqual(c.outbound_sender_ids(), [SENDER])

        c._begin({"id": ME, "name": "Test"})
        request = tc.message("request", "direct", 1, sender=ME, text="/agent hello")
        c.store.add_message(request, "我", True)

        self.server = start(SimpleNamespace(connector=c), self.sock_path)
        claim_holder = {}

        def claim():
            conn = http.client.HTTPConnection("local", timeout=30)
            conn.sock = socket.socket(socket.AF_UNIX)
            conn.sock.connect(self.sock_path)
            conn.request("GET", SENDER_PREFIX + "claim?wait=25",
                         headers={"X-Persona-Role": "extension", "X-Persona-Device": DEVICE})
            res = conn.getresponse()
            claim_holder["offer"] = json.loads(res.read())["offer"]

        claim_thread = threading.Thread(target=claim, daemon=True)
        claim_thread.start()
        deadline = time.time() + 5
        while time.time() < deadline and not claim_holder:
            time.sleep(0.01)

        self.write({"id": 2, "method": "channel.send", "params": {
            "ref": "r1", "reply_to": "request", "text": "answer body", "kind": "answer"}})
        deadline = time.time() + 5
        while time.time() < deadline and "offer" not in claim_holder:
            time.sleep(0.01)
        self.assertIsNotNone(claim_holder.get("offer"))
        self.assertEqual(claim_holder["offer"]["body"], "answer body")

        conn = http.client.HTTPConnection("local", timeout=10)
        conn.sock = socket.socket(socket.AF_UNIX)
        conn.sock.connect(self.sock_path)
        conn.request("POST", SENDER_PREFIX + "report",
                     json.dumps({"ref": "channel:r1", "ok": True, "message_id": "om_1"}).encode(),
                     {"X-Persona-Role": "extension", "X-Persona-Device": DEVICE,
                      "Content-Type": "application/json"})
        res = conn.getresponse()
        self.assertEqual(res.status, 200, res.read())
        response = self.read()
        self.assertEqual(response["id"], 2)
        self.assertEqual(response["result"], {"message_id": "om_1"})

        # The unsuffixed echo must not start another agent turn and the done reaction is sent once.
        echo = tc.message("echo1", "direct", 2, sender=ME, text="answer body")
        c._on_live(echo)
        self.assertTrue(c.store.sent_message("echo1", ME))
        self.assertIsNone(c._agent_request(echo, ME))
        done = [r for r in self.backend.reactions if r[1] == "request" and r[2] == "DONE"]
        self.assertEqual(len(done), 1)


if __name__ == "__main__":
    unittest.main()
