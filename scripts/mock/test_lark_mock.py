"""The mock hub's Feishu chat lists decode in the app: every chat carries the keys the app's LarkConversation requires,
which the hub always sends (server/internal/lark/feed.go, no omitempty). Settings › Translation › Lark chats failed with "The data couldn't be read
because it is missing." on the mock while they were missing."""
import gc
import http.client
import json
import os
from pathlib import Path
import re
import runpy
import subprocess
import sys
import tempfile
import threading
import time
import warnings
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from types import SimpleNamespace
import unittest
from unittest.mock import patch
from urllib.error import URLError
from urllib.parse import urlencode
from urllib.request import ProxyHandler, Request, build_opener

sys.path.insert(0, str(Path(__file__).resolve().parent))
import mock_process

# LarkConversation's non-optional properties (apple/Persona/Views/Inbox/Lark/LarkModels.swift), by their JSON keys.
REQUIRED = {"id", "name", "is_group", "unread", "at_me", "muted", "preview", "is_mine"}

# Contended CI runners can starve the hub process for well over ten seconds (#52641).
STARTUP_TIMEOUT_SECONDS = 30
# Reaping the hub after SIGTERM/SIGKILL can also be slow on a loaded runner.
STOP_TIMEOUT_SECONDS = 15
# A single probe/request must not hang past the runner's scheduling stall; the startup deadline still bounds the loop.
HEALTH_PROBE_TIMEOUT_SECONDS = 5
REQUEST_TIMEOUT_SECONDS = 15
# A steady hub can still reset a connection while the runner is stalled; retry the read-only calls a few times.
GET_ATTEMPTS = 3
GET_RETRY_DELAY_SECONDS = 0.2

# Loopback probes never go through http_proxy/HTTP_PROXY: a shell or CI egress proxy cannot reach the mock's
# ephemeral port, so the hub is listening while every health probe fails and startup times out (#53587).
OPENER = build_opener(ProxyHandler({}))
TRANSIENT_ERRORS = (URLError, TimeoutError, OSError, http.client.HTTPException)


def _close_error(exc):
    # urllib attaches an HTTPError's response as the exception itself; close it so the socket does not leak a
    # ResourceWarning when a probe is retried.
    close = getattr(exc, "close", None)
    if callable(close):
        close()


class MockHub:
    def __init__(self, **env):
        # PORT=0: the hub binds a free port itself and prints it. Choosing one here and handing it over raced with the
        # other suites of the shard, which could take it in between (the hub then failed to bind, or the health check
        # reached someone else's listener).
        # delete=False: output() reads the log by name while the hub writes it, and Windows refuses to open a
        # self-deleting NamedTemporaryFile a second time; stop() removes it (#32412).
        self.log = tempfile.NamedTemporaryFile(prefix="lark-mock-", suffix=".log", delete=False)
        # -u: with -I the PYTHONUNBUFFERED env var is ignored, and a buffered port line would only appear once the
        # process flushes (#52641). sys.executable keeps the interpreter the test itself runs under.
        self.process = subprocess.Popen([sys.executable, "-I", "-u", str(Path(__file__).with_name("mock_hub.py"))],
                                        env=dict(os.environ, **env, PORT="0"), stdout=self.log, stderr=self.log)
        self.port = None
        try:
            self.wait_ready()
        except BaseException:
            # The caller never gets this object, so nothing else would stop the hub.
            self.stop()
            raise

    def wait_ready(self):
        # CI shards run many suites on contended runners; the hub can take far longer than the old 10 s of 100 fixed
        # 0.1 s sleeps. A monotonic wall-clock budget also keeps the loop honest when a sleep is stretched by load.
        deadline = time.monotonic() + STARTUP_TIMEOUT_SECONDS
        while time.monotonic() < deadline:
            if self.process.poll() is not None:
                raise RuntimeError("mock hub exited before startup: " + self.output())
            if self.port is None:
                found = re.search(r"^mock hub on 127\.0\.0\.1:(\d+)$", self.output(), re.M)
                self.port = int(found.group(1)) if found else None
            if self.port is not None:
                try:
                    with OPENER.open(self.url("/api/v1/health"), timeout=HEALTH_PROBE_TIMEOUT_SECONDS) as response:
                        response.read()
                    return
                except TRANSIENT_ERRORS as exc:
                    _close_error(exc)
            time.sleep(0.1)
        raise RuntimeError("mock hub startup timed out after %d s: %s"
                           % (STARTUP_TIMEOUT_SECONDS, self.output()[-2000:]))

    def output(self):
        return Path(self.log.name).read_text(encoding="utf-8", errors="replace")

    def url(self, path):
        return f"http://127.0.0.1:{self.port}{path}"

    def get(self, path):
        # /api/v1/ GETs are read-only fixture reads and safe to replay. /mock/ control endpoints may mutate state
        # (e.g. /mock/lark_churn starts another churn run), so a response lost after server-side processing must not
        # trigger a second call (#53587 review).
        url = self.url(path)
        attempts = GET_ATTEMPTS if path.startswith("/api/v1/") else 1
        last_error = None
        for attempt in range(attempts):
            try:
                with OPENER.open(url, timeout=REQUEST_TIMEOUT_SECONDS) as response:
                    return json.load(response)
            except TRANSIENT_ERRORS as exc:
                last_error = exc
                _close_error(exc)
                if attempt + 1 < attempts:
                    time.sleep(GET_RETRY_DELAY_SECONDS)
        raise RuntimeError("mock hub request failed after %d attempt(s): %s: %s"
                           % (attempts, path, last_error)) from last_error

    def stop(self):
        # A loaded runner can take longer than the default five seconds to reap the hub after SIGTERM/SIGKILL;
        # raising here would hide the startup diagnostic from __init__ (#52641).
        mock_process.stop(self.process, timeout=STOP_TIMEOUT_SECONDS)
        self.log.close()
        mock_process.remove_log(self.log.name)


class LarkDocsOnlyTests(unittest.TestCase):
    def test_announces_and_serves_only_the_document_read(self):
        with patch.dict(os.environ, {"MOCK_LARK_DOCS_ONLY": "1"}):
            hub = runpy.run_path(str(Path(__file__).with_name("mock_hub.py")))

        def get(path):
            replies = []
            handler = SimpleNamespace(path=path, headers={}, token_refused=lambda: False, bad_network=lambda: False,
                                      send_json=lambda obj, status=200: replies.append((status, obj)))
            hub["H"].do_GET(handler)
            self.assertEqual(len(replies), 1, path)
            return replies[0]

        status, health = get("/api/v1/health")
        self.assertEqual(status, 200)
        features = set(health["features"])
        self.assertIn("lark_docs", features)
        self.assertFalse({"lark", "lark_moments", "lark_attachments", "lark_doc_comments"} & features)

        docx = "https://example.feishu.cn/docx/AbC123"
        read = "/api/v1/lark/raw/documents/read"

        def request(url, fmt):
            return read + "?" + urlencode({"url": url, "format": fmt})

        for kind, url, token in (("docx", docx, "AbC123"), ("wiki", "https://larksuite.com/wiki/Wiki123/?from=share", "Wiki123")):
            with self.subTest(kind=kind):
                status, doc = get(request(url, "json"))
                self.assertEqual(status, 200)
                self.assertEqual(
                    (doc["type"], doc["token"], doc["title"], doc["outline"], doc["partial"], doc["isBase"]),
                    (kind, token, "新版图标评审", [], False, False),
                )
                self.assertEqual(doc["content"]["type"], "doc")
                self.assertEqual(doc["url"], url.split("?")[0].rstrip("/"))
                paragraph, image = doc["content"]["content"]
                self.assertEqual(paragraph["content"][0]["text"], "这一版统一了圆角和描边，深色模式单独调了对比度。")
                self.assertEqual(image, {"type": "image", "attrs": {"caption": "新版图标预览", "alt": ""}})

        status, body = get(request(docx, "markdown"))
        self.assertEqual(status, 422)
        self.assertEqual(body, {"error": "only format=json is read here", "code": "DOCUMENT_FORMAT_UNSUPPORTED"})

        status, body = get(request("https://example.feishu.cn/sheets/AbC123", "json"))
        self.assertEqual((status, body["code"]), (422, "DOCUMENT_FORMAT_UNSUPPORTED"))
        status, _ = get(request("https://example.com/docx/AbC123", "json"))
        self.assertEqual(status, 400)

        for path in ("header", "reader/info", "ai-summary", "comments", "drive/files/sample/download"):
            with self.subTest(path=path):
                status, _ = get("/api/v1/lark/raw/documents/" + path)
                self.assertEqual(status, 404)

        status, history = get("/api/v1/sessions/server/" + hub["ASK1"] + "/items")
        self.assertEqual(status, 200)
        self.assertTrue(any(docx in (item.get("text") or "") for item in history["items"]))


class LarkChatListTests(unittest.TestCase):
    def test_list_performance_fixture_has_real_pagination(self):
        hub = MockHub(MOCK_LARK="1", MOCK_LARK_LIST="180")
        self.addCleanup(hub.stop)
        first = hub.get("/api/v1/lark/conversations?scope=chats&limit=60")
        second = hub.get("/api/v1/lark/conversations?scope=chats&limit=60&cursor=" + first["next_cursor"])
        self.assertEqual(len(first["conversations"]), 60)
        self.assertEqual(len(second["conversations"]), 60)
        self.assertTrue(second["next_cursor"])
        self.assertFalse({c["id"] for c in first["conversations"]} & {c["id"] for c in second["conversations"]})

    def test_unread_fixture_has_matches_beyond_a_read_only_page(self):
        hub = MockHub(MOCK_LARK="1", MOCK_LARK_UNREAD="1")
        self.addCleanup(hub.stop)
        first = hub.get("/api/v1/lark/conversations?scope=chats&limit=60")
        self.assertEqual(len(first["conversations"]), 60)
        self.assertFalse(any(c["unread"] or c.get("marked_unread") for c in first["conversations"]))
        second = hub.get("/api/v1/lark/conversations?scope=chats&limit=60&cursor=" + first["next_cursor"])
        unread = hub.get("/api/v1/lark/conversations?scope=unread&limit=60")
        self.assertEqual(unread["conversations"], second["conversations"])
        self.assertTrue(any(c["unread"] == 0 and c.get("marked_unread") for c in unread["conversations"]))
        self.assertTrue(any(c.get("pinned") for c in unread["conversations"]))
        self.assertEqual(unread["next_cursor"], "")
        self.assertEqual(unread["account_id"], first["account_id"])

    def check(self, **env):
        hub = MockHub(**env)
        self.addCleanup(hub.stop)
        chats = hub.get("/api/v1/lark/conversations?scope=chats&limit=60")["conversations"]
        chats += hub.get("/api/v1/lark/pinned")["conversations"]
        self.assertTrue(chats)
        for chat in chats:
            self.assertEqual(REQUIRED - chat.keys(), set(), chat.get("name"))

    def test_the_default_chats_decode(self):
        self.check()

    def test_the_feishu_page_chats_decode(self):
        self.check(MOCK_LARK="1")

    def test_the_topic_group_chats_decode(self):
        self.check(MOCK_LARK_TOPIC="1")

    def test_the_rich_page_and_the_topic_group_decode_together(self):
        """PerfInbox's mock: MOCK_LARK answers /api/v1/lark/… first and must still serve f4 (#8561)."""
        self.check(MOCK_LARK="1", MOCK_LARK_TOPIC="1", MOCK_LARK_RICH="1")


class LarkTopicGroupTests(unittest.TestCase):
    """MOCK_LARK_TOPIC=1 (#1087): the topic group the topic cards are drawn from."""

    @classmethod
    def setUpClass(cls):
        # The first three tests only read the same MOCK_LARK_TOPIC=1 hub; share one process instead of spawning a fresh
        # interpreter per test, which starves startup on contended CI runners (#53587). Tests that need other switches
        # start their own hubs below.
        cls.hub = MockHub(MOCK_LARK_TOPIC="1")

    @classmethod
    def tearDownClass(cls):
        cls.hub.stop()

    def test_the_topic_group_lists_its_topics(self):
        chat = next(c for c in self.hub.get("/api/v1/lark/conversations")["conversations"] if c["id"] == "f4")
        self.assertTrue(chat["is_topic"])
        self.assertEqual(REQUIRED - chat.keys(), set())
        item = next(i for i in self.hub.get("/api/v1/inbox")["items"] if i["id"] == "lark:f4:405")
        self.assertTrue(item["lark"]["is_topic"])
        page = self.hub.get("/api/v1/lark/conversations/f4/messages?topic=1")
        self.assertTrue(page["topic"])
        # Three in a row from the bot, minutes apart: the chat's rules would run them together.
        self.assertEqual([m["position"] for m in page["messages"] if m.get("sender_type") == "bot"], ["401", "402", "403"])

    def test_the_topic_group_has_recalled_and_edited_topics(self):
        # The gateway's message display on topic cards: an edited topic with an old version, recalled topics kept and not kept by the Lark gateway, and
        # a recalled reply (kept) as the edited topic's newest.
        page = self.hub.get("/api/v1/lark/conversations/f4/messages?topic=1")
        by = {m["position"]: m for m in page["messages"]}
        self.assertTrue(by["397"]["edited"])
        self.assertEqual([v["text"] for v in by["397"]["edit_history"]], ["周三上架"])
        self.assertEqual((by["398"]["recalled"], by["398"]["retained"]), (True, True))
        self.assertEqual((by["399"]["recalled"], by["399"]["retained"]), (True, False))
        newest = self.hub.get("/api/v1/lark/messages/m397/thread?limit=3")["messages"][-1]
        self.assertEqual((newest["id"], newest["recalled"], newest["retained"]), ("m397-r2", True, True))

    def test_a_thread_answers_with_the_topic_then_the_newest_replies(self):
        page = self.hub.get("/api/v1/lark/messages/m402/thread?limit=3")
        self.assertEqual([m["id"] for m in page["messages"]], ["m402", "m402-r4", "m402-r5", "m402-r6"])
        self.assertTrue(page["has_older"])
        older = self.hub.get("/api/v1/lark/messages/m402/thread?limit=3&before=" + page["older_cursor"])
        self.assertEqual([m["id"] for m in older["messages"]], ["m402", "m402-r1", "m402-r2", "m402-r3"])
        self.assertEqual([m["id"] for m in self.hub.get("/api/v1/lark/messages/m403/thread?limit=3")["messages"]], ["m403", "m403-r1"])
        self.assertEqual([m["id"] for m in self.hub.get("/api/v1/lark/messages/m401/thread?limit=3")["messages"]], ["m401"])

    def test_without_the_switch_there_is_no_topic_group(self):
        hub = MockHub()
        self.addCleanup(hub.stop)
        self.assertNotIn("f4", [c["id"] for c in hub.get("/api/v1/lark/conversations")["conversations"]])

    def test_the_rich_feishu_page_still_serves_the_topic_group(self):
        """MOCK_LARK=1 used to swallow /api/v1/lark/conversations and f4's topics (#8561)."""
        hub = MockHub(MOCK_LARK="1", MOCK_LARK_TOPIC="1", MOCK_LARK_RICH="1")
        self.addCleanup(hub.stop)
        listed = hub.get("/api/v1/lark/conversations")
        self.assertEqual(listed.get("account_id"), "mock-lark-account")
        chats = listed["conversations"]
        self.assertIn("f3", [c["id"] for c in chats])
        chat = next(c for c in chats if c["id"] == "f4")
        self.assertTrue(chat["is_topic"])
        page = hub.get("/api/v1/lark/conversations/f4/messages?topic=1")
        self.assertTrue(page["topic"])
        self.assertEqual([m["position"] for m in page["messages"] if m.get("sender_type") == "bot"], ["401", "402", "403"])
        hiking = hub.get("/api/v1/lark/conversations/f3/messages")
        self.assertTrue(hiking["has_older"])
        self.assertEqual(len(hiking["messages"]), 40)

    def test_plain_mock_lark_keeps_the_rich_page_body(self):
        """Without TOPIC/RICH, MOCK_LARK's conversations, f3 page and threads stay as they were on main."""
        hub = MockHub(MOCK_LARK="1")
        self.addCleanup(hub.stop)
        listed = hub.get("/api/v1/lark/conversations")
        self.assertEqual(set(listed), {"conversations", "next_cursor"})
        self.assertEqual([c["id"] for c in listed["conversations"]], ["f1", "f2", "f3"])
        hiking = hub.get("/api/v1/lark/conversations/f3/messages")
        self.assertFalse(hiking["has_older"])
        self.assertLessEqual(len(hiking["messages"]), 40)
        thread = hub.get("/api/v1/lark/messages/lm_f2_187/thread")
        self.assertEqual([m["id"] for m in thread["messages"] if m], ["lm_f2_187", "lm_f2_1871", "lm_f2_1872"])
        self.assertFalse(thread["has_older"])


class LarkDeliveryProofTests(unittest.TestCase):
    def test_exact_message_read_preserves_identity_and_ownership(self):
        hub = MockHub()
        self.addCleanup(hub.stop)
        messages = hub.get("/api/v1/lark/conversations/f2/messages")["messages"]
        for mine in (False, True):
            message = next(m for m in messages if m["is_mine"] == mine)
            proof = hub.get("/api/v1/lark/raw/messages/" + message["id"])["item"]
            self.assertEqual(proof, {"id": message["id"], "feedId": "f2", "isMine": mine, "localState": "synced"})


class LarkMeasuringTests(unittest.TestCase):
    """The switches docs/operations/testing.md "Jank measurement" measures the Feishu pages with (#674)."""

    def test_rich_history_has_cards_pictures_and_posts(self):
        hub = MockHub(MOCK_LARK_RICH="1")
        self.addCleanup(hub.stop)
        kinds = {m["type"] for m in hub.get("/api/v1/lark/conversations/f3/messages?around=300")["messages"]}
        self.assertTrue({"CARD", "IMAGE", "POST", "TEXT"} <= kinds, kinds)

    def test_lark_churn_adds_messages_round_by_round(self):
        hub = MockHub()
        self.addCleanup(hub.stop)
        before = hub.get("/api/v1/lark/conversations/f3/messages")["messages"][-1]["position"]
        hub.get("/mock/lark_churn?feed=f3&n=3&ms=50&new=1")
        for _ in range(50):
            if hub.get("/mock/lark_churned")["rounds"] == 3:
                break
            time.sleep(0.05)
        self.assertEqual(hub.get("/mock/lark_churned")["rounds"], 3)
        after = hub.get("/api/v1/lark/conversations/f3/messages")["messages"][-1]["position"]
        self.assertEqual(int(after), int(before) + 3)

    def test_a_test_can_change_how_long_a_send_takes(self):
        hub = MockHub(MOCK_LARK_SEND_SECONDS="3")
        self.addCleanup(hub.stop)
        self.assertEqual(hub.get("/mock/lark_send_delay?s=0.1"), {"seconds": 0.1})
        start = time.monotonic()
        request = Request(hub.url("/api/v1/lark/conversations/f3/messages"), data=json.dumps({"text": "快"}).encode(),
                          headers={"Content-Type": "application/json", "Authorization": "Bearer mock"})
        with OPENER.open(request, timeout=REQUEST_TIMEOUT_SECONDS) as response:
            self.assertTrue(json.load(response)["message_id"])
        self.assertLess(time.monotonic() - start, 2)
        self.assertEqual(hub.get("/mock/lark_send_delay"), {"seconds": 3.0}, "no s puts the start value back")


class MockHubLoopbackTests(unittest.TestCase):
    """The startup helper probes loopback directly and retries transient errors without leaking sockets (#53587)."""

    def _start_server(self, fail_times, payload=None):
        self.requests = 0
        self.statuses = []
        test = self

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                test.requests += 1
                if test.requests <= fail_times:
                    test.statuses.append(500)
                    self.send_error(500)
                    return
                test.statuses.append(200)
                body = json.dumps(payload or {"ok": True}).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *args):
                pass

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 5)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        return server

    def _hub_with_port(self, port, parse_from_log=False):
        log = tempfile.NamedTemporaryFile(prefix="lark-mock-unit-", suffix=".log", delete=False)
        log.write(("mock hub on 127.0.0.1:%d\n" % port).encode())
        log.close()
        self.addCleanup(lambda: Path(log.name).unlink(missing_ok=True))
        hub = MockHub.__new__(MockHub)
        hub.log = log
        # wait_ready parses the port line itself; get() expects the port it already has.
        hub.port = None if parse_from_log else port
        hub.process = SimpleNamespace(poll=lambda: None)
        return hub

    def test_wait_ready_bypasses_proxy_and_retries_error_responses(self):
        server = self._start_server(fail_times=2)
        hub = self._hub_with_port(server.server_address[1], parse_from_log=True)
        proxy_env = {"http_proxy": "http://127.0.0.1:9", "HTTP_PROXY": "http://127.0.0.1:9",
                     "https_proxy": "http://127.0.0.1:9", "HTTPS_PROXY": "http://127.0.0.1:9",
                     "no_proxy": "", "NO_PROXY": ""}
        with patch.dict(os.environ, proxy_env):
            with warnings.catch_warnings(record=True) as caught:
                warnings.simplefilter("always")
                hub.wait_ready()
                gc.collect()
        # Two 500 probes are retried; a stalled runner can also drop a loopback attempt, so do not pin the total count.
        self.assertEqual(self.statuses[:2], [500, 500])
        self.assertEqual(self.statuses[-1], 200)
        self.assertFalse([w for w in caught if issubclass(w.category, ResourceWarning)],
                         [str(w.message) for w in caught])

    def test_get_retries_transient_errors_and_parses_json(self):
        server = self._start_server(fail_times=1, payload={"ok": True})
        hub = self._hub_with_port(server.server_address[1])
        with patch.dict(os.environ, {"http_proxy": "http://127.0.0.1:9", "no_proxy": ""}):
            self.assertEqual(hub.get("/api/v1/health"), {"ok": True})
        self.assertEqual(self.statuses[0], 500)
        self.assertEqual(self.statuses[-1], 200)
        self.assertLessEqual(self.requests, GET_ATTEMPTS)

    def test_mock_control_endpoints_are_not_retried(self):
        # /mock/lark_churn mutates the fixture; replaying it after a lost response would add a second run.
        server = self._start_server(fail_times=1)
        hub = self._hub_with_port(server.server_address[1])
        with patch.dict(os.environ, {"http_proxy": "http://127.0.0.1:9", "no_proxy": ""}):
            with self.assertRaises(RuntimeError):
                hub.get("/mock/lark_churn?feed=f3&n=3&ms=50&new=1")
        self.assertEqual(self.requests, 1)


if __name__ == "__main__":
    unittest.main()
