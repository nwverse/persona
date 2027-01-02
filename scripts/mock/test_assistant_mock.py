"""A new Persona conversation on the mock hub behaves like the hub's (#511): the session list is pushed at once, the
transcript is empty until claude has written the first message, and then that message is pushed to the open chat."""
import base64
from datetime import datetime, timezone
import io
import json
import os
from pathlib import Path
import re
import socket
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import patch
from urllib.error import HTTPError, URLError
from urllib.request import ProxyHandler, Request, build_opener

HERE = Path(__file__).resolve().parent
if str(HERE) not in sys.path:
    sys.path.insert(0, str(HERE))
import mock_process  # noqa: E402

LOOPBACK = "127.0.0.1"
# Loopback only, never through a proxy the shell names (docs/lessons/testing.md).
OPENER = build_opener(ProxyHandler({}))
# Contended CI runners can starve the mock hub process well past 3-6 s (#52641, #53365).
STARTUP_TIMEOUT_SECONDS = 30
HEALTH_PROBE_TIMEOUT_SECONDS = 5
REQUEST_TIMEOUT_SECONDS = 30
STOP_TIMEOUT_SECONDS = 15
WS_CONNECT_TIMEOUT_SECONDS = 30
WS_HANDSHAKE_TIMEOUT_SECONDS = 30
WS_FRAME_WAIT_SECONDS = 15.0
POLL_TIMEOUT_SECONDS = 15.0
POLL_INTERVAL_SECONDS = 0.05
# Long enough to observe the initial empty transcript reliably under CI scheduling jitter,
# while bounded polling avoids any fixed sleep on the write side.
TRANSCRIPT_DELAY_SECONDS = 2.0
_LISTEN_RE = re.compile(r"^mock hub on 127\.0\.0\.1:(\d+)$", re.M)


def _read_log(log_path, tail=None):
    try:
        text = Path(log_path).read_text(encoding="utf-8", errors="replace")
    except OSError:
        return ""
    return text[-tail:] if tail is not None else text


def _parse_listen_port(output):
    found = _LISTEN_RE.search(output)
    return int(found.group(1)) if found else None


def _wait_for_ready(process, log_path, *, timeout=STARTUP_TIMEOUT_SECONDS, opener=OPENER,
                    monotonic=time.monotonic, sleep=time.sleep):
    deadline = monotonic() + timeout
    port = None
    while True:
        rc = process.poll()
        if rc is not None:
            raise RuntimeError(f"mock hub exited before startup (code {rc}): {_read_log(log_path, tail=2000)}")
        if port is None:
            port = _parse_listen_port(_read_log(log_path))
        if port is not None:
            base = f"http://{LOOPBACK}:{port}"
            probe_timeout = min(HEALTH_PROBE_TIMEOUT_SECONDS, max(0.1, deadline - monotonic()))
            try:
                with opener.open(Request(base + "/api/v1/health"), timeout=probe_timeout):
                    return base, port
            except HTTPError as err:
                err.close()
            except (URLError, TimeoutError, OSError):
                pass
        remaining = deadline - monotonic()
        if remaining <= 0:
            rc = process.poll()
            if rc is not None:
                raise RuntimeError(f"mock hub exited before startup (code {rc}): {_read_log(log_path, tail=2000)}")
            raise RuntimeError(f"mock hub startup timed out after {timeout} s: {_read_log(log_path, tail=2000)}")
        sleep(min(0.1, remaining))


def _json_request(request, *, opener=OPENER, timeout=REQUEST_TIMEOUT_SECONDS):
    try:
        with opener.open(request, timeout=timeout) as response:
            return response.status, json.load(response)
    except HTTPError as err:
        with err:
            raw = err.read()
            if not raw:
                return err.code, None
            try:
                return err.code, json.loads(raw)
            except ValueError:
                return err.code, raw.decode("utf-8", errors="replace")


def _poll_until(check, *, timeout=POLL_TIMEOUT_SECONDS, interval=POLL_INTERVAL_SECONDS,
                monotonic=time.monotonic, sleep=time.sleep):
    deadline = monotonic() + timeout
    value = check()
    while not value:
        remaining = deadline - monotonic()
        if remaining <= 0:
            return value
        sleep(min(interval, remaining))
        value = check()
    return value


def _ws_client_text_frame(obj):
    payload = json.dumps(obj).encode()
    n = len(payload)
    mask = os.urandom(4)
    if n < 126:
        header = bytes([0x81, 0x80 | n])
    elif n < 65536:
        header = bytes([0x81, 0x80 | 126]) + n.to_bytes(2, "big")
    else:
        header = bytes([0x81, 0x80 | 127]) + n.to_bytes(8, "big")
    masked = bytes(b ^ mask[i % 4] for i, b in enumerate(payload))
    return header + mask + masked


class MockHub:
    """Isolated loopback mock hub bound directly on PORT=0 with caller MOCK_* variables stripped."""

    def __init__(self, **env):
        # PORT=0 lets mock_hub.py bind a free loopback port directly instead of pre-binding here and racing
        # sibling CI shard suites. delete=False lets _wait_for_ready read the log cross-platform (#32412).
        self._log = tempfile.NamedTemporaryFile(prefix="assistant-mock-", suffix=".log", delete=False)
        self._log_path = self._log.name
        self.process = None
        self.base = None
        self.port = None
        self._stopped = False
        clean = {k: v for k, v in os.environ.items() if not k.startswith("MOCK_")}
        child_env = dict(clean, **env, PORT="0")
        try:
            # -u: -I implies -E (ignoring PYTHONUNBUFFERED), so unbuffered stdio ensures the listen line flushes.
            self.process = subprocess.Popen(
                [sys.executable, "-I", "-u", str(HERE / "mock_hub.py")],
                env=child_env,
                stdout=self._log,
                stderr=self._log,
            )
            self.base, self.port = _wait_for_ready(self.process, self._log_path)
        except BaseException:
            self.stop()
            raise

    def stop(self):
        if self._stopped:
            return
        self._stopped = True
        try:
            if self.process is not None:
                mock_process.stop(self.process, timeout=STOP_TIMEOUT_SECONDS)
        finally:
            if not self._log.closed:
                self._log.close()
            mock_process.remove_log(self._log_path)

    def request_json(self, method, path, body=None, timeout=REQUEST_TIMEOUT_SECONDS):
        data = None if body is None else json.dumps(body).encode()
        headers = {"Content-Type": "application/json"} if data is not None else {}
        request = Request(self.base + path, data=data, method=method, headers=headers)
        return _json_request(request, timeout=timeout)


class NewConversationMockTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.hub = MockHub(MOCK_ASSISTANT_TRANSCRIPT_SECONDS=str(TRANSCRIPT_DELAY_SECONDS))
        cls.port = cls.hub.port
        cls.base = cls.hub.base
        cls.addClassCleanup(cls.hub.stop)

    def get(self, path, timeout=REQUEST_TIMEOUT_SECONDS):
        status, payload = self.hub.request_json("GET", path, timeout=timeout)
        self.assertEqual(status, 200, payload)
        return payload

    def start_raw(self, prompt, timeout=REQUEST_TIMEOUT_SECONDS):
        return self.hub.request_json("POST", "/api/v1/assistant/conversations", {"prompt": prompt}, timeout=timeout)

    def start(self, prompt, timeout=REQUEST_TIMEOUT_SECONDS):
        status, payload = self.start_raw(prompt, timeout=timeout)
        self.assertEqual(status, 200, payload)
        return payload["session"]

    def put_folder_raw(self, item_id, folder, timeout=REQUEST_TIMEOUT_SECONDS):
        return self.hub.request_json("PUT", f"/api/v1/inbox/{item_id}/folder", {"folder": folder}, timeout=timeout)

    def put_folder(self, item_id, folder, timeout=REQUEST_TIMEOUT_SECONDS):
        status, payload = self.put_folder_raw(item_id, folder, timeout=timeout)
        self.assertEqual(status, 200, payload)
        return payload

    def _wait_for_items(self, session, timeout=POLL_TIMEOUT_SECONDS):
        path = f"/api/v1/sessions/{session['machine_id']}/{session['session_id']}/items"
        return _poll_until(lambda: self.get(path)["items"], timeout=timeout)

    def live(self, *, drain_initial=False):
        """The app's live connection (whole session lists, no sessions_delta): a deadline-bounded reader of its JSON
        frames and a writer of masked client frames."""
        conn = socket.create_connection((LOOPBACK, self.port), timeout=WS_CONNECT_TIMEOUT_SECONDS)
        self.addCleanup(conn.close)
        key = base64.b64encode(os.urandom(16)).decode()
        conn.sendall((f"GET /api/v1/ws HTTP/1.1\r\nHost: {LOOPBACK}:{self.port}\r\nUpgrade: websocket\r\n"
                      f"Connection: Upgrade\r\nSec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n").encode())
        buf = bytearray()

        def fill(n, end):
            while len(buf) < n:
                left = end - time.monotonic()
                if left <= 0:
                    return False
                conn.settimeout(left)
                try:
                    chunk = conn.recv(65536)
                except (socket.timeout, TimeoutError):
                    return False
                if not chunk:
                    return False
                buf.extend(chunk)
            return True

        end = time.monotonic() + WS_HANDSHAKE_TIMEOUT_SECONDS
        while b"\r\n\r\n" not in buf:
            self.assertTrue(fill(len(buf) + 1, end), "no websocket upgrade response")
        head, _, rest = bytes(buf).partition(b"\r\n\r\n")
        self.assertIn(b" 101 ", head)
        buf[:] = rest

        def send(obj):
            conn.settimeout(WS_HANDSHAKE_TIMEOUT_SECONDS)
            conn.sendall(_ws_client_text_frame(obj))

        def read(timeout=WS_FRAME_WAIT_SECONDS):
            frame_end = time.monotonic() + timeout
            if not fill(2, frame_end):
                return None
            n, off = buf[1] & 0x7F, 2
            if n == 126:
                if not fill(4, frame_end):
                    return None
                n, off = int.from_bytes(buf[2:4], "big"), 4
            elif n == 127:
                if not fill(10, frame_end):
                    return None
                n, off = int.from_bytes(buf[2:10], "big"), 10
            if not fill(off + n, frame_end):
                return None
            payload = bytes(buf[off:off + n])
            del buf[:off + n]
            return json.loads(payload)

        if drain_initial:
            # mock_hub.py sends the full initial snapshot before entering its client-frame read loop, so a
            # ping/pong barrier guarantees the handler is ready to process subscribe immediately under CI load.
            send({"type": "ping", "id": "assistant-live-ready"})
            deadline = time.monotonic() + WS_FRAME_WAIT_SECONDS
            pong = None
            while (remaining := deadline - time.monotonic()) > 0:
                frame = read(timeout=remaining)
                if frame is None:
                    break
                if frame.get("type") == "pong" and frame.get("id") == "assistant-live-ready":
                    pong = frame
                    break
            self.assertIsNotNone(pong, "no pong barrier after initial websocket snapshot")

        return read, send

    def test_the_transcript_starts_empty_then_with_the_first_message(self):
        s = self.start("第一句")
        path = f"/api/v1/sessions/{s['machine_id']}/{s['session_id']}/items"
        self.assertEqual(self.get(path)["items"], [])  # the node's answer for a session claude has not written to yet
        items = self._wait_for_items(s)
        self.assertEqual([(x["role"], x["kind"], x.get("text")) for x in items], [("user", "text", "第一句")])

    def test_the_first_message_is_pushed_to_the_open_chat(self):
        read, send = self.live(drain_initial=True)
        s = self.start("打开着")
        send({"type": "subscribe", "machine_id": s["machine_id"], "session_id": s["session_id"]})
        backlog = None
        deadline = time.monotonic() + WS_FRAME_WAIT_SECONDS
        while (remaining := deadline - time.monotonic()) > 0:
            msg = read(timeout=remaining)
            if msg is None:
                break
            if msg.get("type") != "items" or msg.get("session_id") != s["session_id"]:
                continue
            if backlog is None:  # the answer to subscribe: nothing written yet
                backlog = msg["items"]
                self.assertEqual(backlog, [])
                continue
            self.assertEqual([x.get("text") for x in msg["items"]], ["打开着"])
            return
        self.fail("no items push with the first message")

    def test_the_conversation_is_new_and_working(self):
        s = self.start("另一句")
        self.assertEqual(s["state"], "working")
        updated = datetime.fromisoformat(s["updated_at"].replace("Z", "+00:00"))
        self.assertLess((datetime.now(timezone.utc) - updated).total_seconds(), 60)
        listed = self.get("/api/v1/assistant")["conversations"]
        self.assertIn(s["session_id"], [c["session_id"] for c in listed])

    def test_an_empty_start_opens_it_idle_with_no_first_line(self):
        # a call from the new-conversation page (docs/assistant/voice.md 6.14), as the hub does
        s = self.start("")
        self.assertEqual((s["status"], s["state"]), ("idle", "idle"))
        listed = self.get("/api/v1/assistant")["conversations"]
        self.assertIn(s["session_id"], [c["session_id"] for c in listed])
        # Start a later non-empty conversation and wait for its delayed transcript to land, proving the hub's
        # transcript-delay window has elapsed without relying on a fixed sleep.
        sentinel = self.start("sentinel")
        self.assertTrue(self._wait_for_items(sentinel))
        self.assertEqual(self.get(f"/api/v1/sessions/{s['machine_id']}/{s['session_id']}/items")["items"], [])

    def test_the_session_list_is_pushed(self):
        read, _ = self.live()
        deadline = time.monotonic() + WS_FRAME_WAIT_SECONDS
        initial = None
        while (remaining := deadline - time.monotonic()) > 0:
            msg = read(timeout=remaining)
            if msg is None:
                break
            if msg.get("type") == "sessions" and msg.get("machine_id") == "server":
                initial = msg
                break  # hello, machines, then each machine's list on connect: wait for the assistant's
        self.assertIsNotNone(initial, "no session list on connect")
        s = self.start("推送")
        deadline = time.monotonic() + WS_FRAME_WAIT_SECONDS
        while (remaining := deadline - time.monotonic()) > 0:
            msg = read(timeout=remaining)
            if msg is None:
                break
            if msg.get("type") == "sessions" and s["session_id"] in [x["session_id"] for x in msg["sessions"]]:
                self.assertEqual(msg["machine_id"], s["machine_id"])
                return
        self.fail("no sessions push with the new conversation")

    def test_inbox_folder_updates_keep_their_response_contract(self):
        item_id = "lark:f1:100"
        self.addCleanup(self.put_folder, item_id, None)
        placed = self.put_folder(item_id, "Projects/Release")
        self.assertEqual((placed["folder"], placed["folder_by"]), ("Projects/Release", "user"))
        self.assertIn("version", placed)
        self.assertNotIn("context", placed)
        cleared = self.put_folder(item_id, None)
        self.assertNotIn("folder", cleared)
        self.assertNotIn("folder_by", cleared)
        status, _ = self.put_folder_raw(item_id, "///")
        self.assertEqual(status, 400)
        status, _ = self.put_folder_raw("missing", "Projects")
        self.assertEqual(status, 404)

    def test_start_fail_cuts_the_next_starts_off(self):
        # #1368: GET /mock/start-fail?n=1 cuts the next start off as the hub does when the link to the assistant drops.
        self.get("/mock/start-fail?n=1")
        self.addCleanup(self.get, "/mock/start-fail?n=0&delay=0")
        status, body = self.start_raw("断了")
        self.assertEqual(status, 502)
        self.assertEqual((body["code"], body["delivered"]), ("assistant_in_doubt", "unknown"))
        self.assertEqual(self.start("好了")["state"], "working")  # only the next one


class AssistantMockHarnessTests(unittest.TestCase):
    """Deterministic unit tests for the loopback startup and polling harness (no sub-second cold-start races)."""

    def test_parse_listen_port(self):
        self.assertEqual(_parse_listen_port("booting\nmock hub on 127.0.0.1:43210\nready\n"), 43210)
        self.assertIsNone(_parse_listen_port("mock hub on 0.0.0.0:43210\n"))
        self.assertIsNone(_parse_listen_port(""))

    def test_wait_for_ready_reports_log_and_retries_health(self):
        with tempfile.TemporaryDirectory() as tmp:
            log_path = Path(tmp) / "hub.log"
            log_path.write_text("fatal: startup failed\n", encoding="utf-8")

            class ExitedProcess:
                def poll(self):
                    return 2

            with self.assertRaises(RuntimeError) as err:
                _wait_for_ready(ExitedProcess(), log_path, timeout=5, sleep=lambda _: None)
            self.assertIn("code 2", str(err.exception))
            self.assertIn("fatal: startup failed", str(err.exception))

            log_path.write_text("still warming up\n", encoding="utf-8")
            now = [100.0]

            class RunningProcess:
                def poll(self):
                    return None

            def advance_sleep(seconds):
                now[0] += max(seconds, 1.0)

            with self.assertRaises(RuntimeError) as err:
                _wait_for_ready(RunningProcess(), log_path, timeout=2, monotonic=lambda: now[0], sleep=advance_sleep)
            self.assertIn("timed out after 2 s", str(err.exception))
            self.assertIn("still warming up", str(err.exception))

            log_path.write_text("", encoding="utf-8")
            now[0] = 0.0
            seen = []
            err_body = io.BytesIO(b"starting")

            class FakeResponse:
                def __enter__(self):
                    return self

                def __exit__(self, *exc):
                    return False

            class FakeOpener:
                def open(self, request, timeout=None):
                    seen.append((request.full_url, timeout))
                    if len(seen) == 1:
                        raise URLError("not listening yet")
                    if len(seen) == 2:
                        raise HTTPError(request.full_url, 503, "Service Unavailable", {}, err_body)
                    return FakeResponse()

            def write_port_sleep(seconds):
                now[0] += seconds
                if not log_path.read_text(encoding="utf-8"):
                    log_path.write_text("mock hub on 127.0.0.1:24680\n", encoding="utf-8")

            base, port = _wait_for_ready(
                RunningProcess(),
                log_path,
                timeout=30,
                opener=FakeOpener(),
                monotonic=lambda: now[0],
                sleep=write_port_sleep,
            )
            self.assertEqual((base, port), ("http://127.0.0.1:24680", 24680))
            self.assertEqual([url for url, _ in seen], ["http://127.0.0.1:24680/api/v1/health"] * 3)
            self.assertTrue(err_body.closed)

    def test_mock_hub_uses_ephemeral_port_strips_mock_env_and_cleans_up_on_failure(self):
        captured = {}
        fake_process = object()
        stopped = []

        def fake_popen(cmd, env=None, stdout=None, stderr=None):
            captured["cmd"] = cmd
            captured["env"] = dict(env)
            captured["log_path"] = stdout.name
            return fake_process

        with patch.dict(os.environ, {"MOCK_STALE": "1"}, clear=False), \
             patch.object(subprocess, "Popen", side_effect=fake_popen), \
             patch.object(sys.modules[__name__], "_wait_for_ready", side_effect=RuntimeError("boom")), \
             patch.object(mock_process, "stop", side_effect=lambda proc, timeout=5: stopped.append((proc, timeout))):
            with self.assertRaisesRegex(RuntimeError, "boom"):
                MockHub(MOCK_ASSISTANT_TRANSCRIPT_SECONDS="2.0")

        self.assertEqual(captured["cmd"][:3], [sys.executable, "-I", "-u"])
        self.assertEqual(captured["env"]["PORT"], "0")
        self.assertNotIn("MOCK_STALE", captured["env"])
        self.assertEqual(captured["env"]["MOCK_ASSISTANT_TRANSCRIPT_SECONDS"], "2.0")
        self.assertEqual(stopped, [(fake_process, STOP_TIMEOUT_SECONDS)])
        self.assertFalse(Path(captured["log_path"]).exists())

    def test_http_helpers_bypass_proxy_use_resilient_timeout_and_close_http_error(self):
        # build_opener(ProxyHandler({})) suppresses the default env-reading ProxyHandler and registers none.
        self.assertFalse(any(isinstance(h, ProxyHandler) for h in OPENER.handlers))

        hub = object.__new__(MockHub)
        hub.base = f"http://{LOOPBACK}:1"
        calls = []
        err_body = io.BytesIO(b'{"code": "assistant_in_doubt", "delivered": "unknown"}')
        http_err = HTTPError(hub.base + "/api/v1/assistant/conversations", 502, "Bad Gateway", {}, err_body)

        class FakeResponse:
            status = 200

            def __init__(self, payload):
                self._buf = io.BytesIO(payload)

            def read(self, *args):
                return self._buf.read(*args)

            def __enter__(self):
                return self

            def __exit__(self, *exc):
                self._buf.close()
                return False

        def fake_open(req, timeout=None):
            calls.append((req.get_method(), req.full_url, timeout))
            if req.get_method() == "POST":
                raise http_err
            return FakeResponse(b'{"ok": true}')

        with patch.object(OPENER, "open", side_effect=fake_open):
            self.assertEqual(hub.request_json("GET", "/api/v1/assistant"), (200, {"ok": True}))
            self.assertEqual(
                hub.request_json("POST", "/api/v1/assistant/conversations", {"prompt": "hi"}),
                (502, {"code": "assistant_in_doubt", "delivered": "unknown"}),
            )
            self.assertEqual(hub.request_json("PUT", "/api/v1/inbox/lark:f1:100/folder", {"folder": None}), (200, {"ok": True}))

        self.assertTrue(err_body.closed)
        self.assertEqual(calls, [
            ("GET", f"http://{LOOPBACK}:1/api/v1/assistant", REQUEST_TIMEOUT_SECONDS),
            ("POST", f"http://{LOOPBACK}:1/api/v1/assistant/conversations", REQUEST_TIMEOUT_SECONDS),
            ("PUT", f"http://{LOOPBACK}:1/api/v1/inbox/lark:f1:100/folder", REQUEST_TIMEOUT_SECONDS),
        ])

    def test_poll_until_retries_until_ready_or_deadline(self):
        now = [0.0]
        sleeps = []
        values = iter([[], [], [{"text": "ready"}]])

        def advance(seconds):
            sleeps.append(seconds)
            now[0] += seconds

        result = _poll_until(lambda: next(values), timeout=5.0, interval=0.2, monotonic=lambda: now[0], sleep=advance)
        self.assertEqual(result, [{"text": "ready"}])
        self.assertEqual(sleeps, [0.2, 0.2])

        now[0] = 0.0
        sleeps.clear()
        missed = _poll_until(lambda: [], timeout=0.5, interval=0.2, monotonic=lambda: now[0], sleep=advance)
        self.assertEqual(missed, [])
        self.assertAlmostEqual(sum(sleeps), 0.5)

    def test_ws_client_text_frame_masks_short_and_extended_payloads(self):
        for payload in ({"type": "ping", "id": "1"}, {"type": "subscribe", "padding": "x" * 200}):
            frame = _ws_client_text_frame(payload)
            self.assertEqual(frame[0], 0x81)
            self.assertTrue(frame[1] & 0x80)
            length = frame[1] & 0x7F
            if length == 126:
                length = int.from_bytes(frame[2:4], "big")
                mask, body = frame[4:8], frame[8:]
            else:
                mask, body = frame[2:6], frame[6:]
            self.assertEqual(len(body), length)
            unmasked = bytes(b ^ mask[i % 4] for i, b in enumerate(body))
            self.assertEqual(json.loads(unmasked), payload)


if __name__ == "__main__":
    unittest.main()
