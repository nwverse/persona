"""The mock hub's frame faults and the chat truth for the sync tests (#1073): /mock/wire drops, doubles, delays and holds
frames on their way to the apps; /mock/sync/card raises a card in any session and its answer reaches every app;
/mock/sync/truth is what the chat should show."""
import base64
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

ASSISTANT_CHAT = "b2e4d6f8-0000-4000-8000-000000000001"
LOOPBACK = "127.0.0.1"
# Loopback only, never through a proxy the shell names (docs/lessons/testing.md).
OPENER = build_opener(ProxyHandler({}))
# Contended CI runners can starve the mock hub process well past 10 s (#52641, #53347).
STARTUP_TIMEOUT_SECONDS = 30
REQUEST_TIMEOUT_SECONDS = 30
HEALTH_PROBE_TIMEOUT_SECONDS = 5
STOP_TIMEOUT_SECONDS = 15
WS_CONNECT_TIMEOUT_SECONDS = 30
WS_HANDSHAKE_TIMEOUT_SECONDS = 30
WS_FRAME_WAIT_SECONDS = 10.0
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
                    return port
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


class SyncMockHub:
    """Isolated loopback mock hub started with PORT=0 and proxy-free HTTP helpers."""

    def __init__(self, port, stop_fn):
        self.port = port
        self.base = f"http://{LOOPBACK}:{port}"
        self._stop = stop_fn

    def stop(self):
        self._stop()

    def get(self, path, timeout=REQUEST_TIMEOUT_SECONDS):
        with OPENER.open(Request(self.base + path), timeout=timeout) as response:
            return json.load(response)

    def post(self, path, body, timeout=REQUEST_TIMEOUT_SECONDS):
        req = Request(
            self.base + path,
            data=json.dumps(body).encode(),
            method="POST",
            headers={"Content-Type": "application/json"},
        )
        try:
            with OPENER.open(req, timeout=timeout) as response:
                return response.status, json.load(response)
        except HTTPError as err:
            with err:
                return err.code, json.loads(err.read() or b"null")


def start_hub(**env):
    # PORT=0 lets mock_hub.py bind a free loopback port itself instead of pre-binding here and racing other shard
    # suites. delete=False lets _wait_for_ready read the log by path while the child writes it cross-platform (#32412).
    log = tempfile.NamedTemporaryFile(prefix="sync-wire-mock-", suffix=".log", delete=False)
    log_path = log.name
    process = None
    stopped = False

    def stop():
        nonlocal stopped
        if stopped:
            return
        stopped = True
        try:
            if process is not None:
                mock_process.stop(process, timeout=STOP_TIMEOUT_SECONDS)
        finally:
            log.close()
            mock_process.remove_log(log_path)

    clean = {k: v for k, v in os.environ.items() if not k.startswith("MOCK_")}
    child_env = dict(clean, **env, PORT="0")
    try:
        # -u: -I implies -E (ignoring PYTHONUNBUFFERED), so unbuffered stdio ensures the listen line flushes promptly.
        process = subprocess.Popen(
            [sys.executable, "-I", "-u", str(HERE / "mock_hub.py")],
            env=child_env,
            stdout=log,
            stderr=log,
        )
        port = _wait_for_ready(process, log_path)
    except BaseException:
        stop()
        raise
    return SyncMockHub(port, stop)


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


class SyncWireMockTests(unittest.TestCase):
    def setUp(self):
        self.hub = start_hub()
        self.addCleanup(self.hub.stop)

    def post(self, path, body):
        return self.hub.post(path, body)

    def websocket(self):
        """An app's socket: a function giving its next frame of `type` (None when none comes within `wait` seconds)."""
        sock = socket.create_connection((LOOPBACK, self.hub.port), timeout=WS_CONNECT_TIMEOUT_SECONDS)
        self.addCleanup(sock.close)
        key = base64.b64encode(os.urandom(16)).decode()
        sock.sendall((f"GET /api/v1/ws HTTP/1.1\r\nHost: {LOOPBACK}:{self.hub.port}\r\nUpgrade: websocket\r\n"
                      f"Connection: Upgrade\r\nSec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n").encode())
        buf = bytearray()

        def fill(n, end):  # at least n bytes buffered by `end` (time.monotonic); what came stays buffered
            while len(buf) < n:
                left = end - time.monotonic()
                if left <= 0:
                    return False
                sock.settimeout(left)
                try:
                    chunk = sock.recv(65536)
                except (socket.timeout, TimeoutError):
                    return False
                if not chunk:
                    return False
                buf.extend(chunk)
            return True

        end = time.monotonic() + WS_HANDSHAKE_TIMEOUT_SECONDS
        while b"\r\n\r\n" not in buf:
            self.assertTrue(fill(len(buf) + 1, end), "no upgrade")
        head, _, rest = bytes(buf).partition(b"\r\n\r\n")
        self.assertIn(b" 101 ", head)
        buf[:] = rest

        def read_frame(end):
            if not fill(2, end):
                return None
            n, off = buf[1] & 0x7F, 2
            if n == 126:
                if not fill(4, end):
                    return None
                n, off = int.from_bytes(buf[2:4], "big"), 4
            elif n == 127:
                if not fill(10, end):
                    return None
                n, off = int.from_bytes(buf[2:10], "big"), 10
            if not fill(off + n, end):
                return None
            payload = bytes(buf[off:off + n])
            del buf[:off + n]
            return json.loads(payload)

        def next_of(kind, wait=WS_FRAME_WAIT_SECONDS):
            end = time.monotonic() + wait
            while True:
                f = read_frame(end)
                if f is None:
                    return None
                if f.get("type") == kind:
                    return f

        self.assertIsNotNone(next_of("hello"))
        # mock_hub.py sends the full initial snapshot (machines, sessions, pending interactions) before entering its
        # client-frame read loop, so a ping/pong barrier deterministically drains the snapshot under CI load.
        sock.settimeout(WS_HANDSHAKE_TIMEOUT_SECONDS)
        sock.sendall(_ws_client_text_frame({"type": "ping", "id": "sync-wire-ready"}))
        pong = next_of("pong")
        self.assertEqual((pong or {}).get("id"), "sync-wire-ready")
        return next_of

    def card(self):
        status, out = self.post("/mock/sync/card", {"session": ASSISTANT_CHAT})
        self.assertEqual(status, 200, out)
        return out["id"]

    def test_each_rule_takes_the_frames_it_names(self):
        next_of = self.websocket()
        self.post("/mock/wire", {"rules": [{"type": "interaction", "action": "drop"}]})
        self.card()
        self.assertIsNone(next_of("interaction", 1.0), "a dropped frame never arrives")
        self.post("/mock/wire", {"rules": [{"type": "interaction", "action": "dup"}]})
        doubled = self.card()
        self.assertEqual([next_of("interaction")["interaction"]["id"], next_of("interaction")["interaction"]["id"]], [doubled, doubled])
        self.post("/mock/wire", {"rules": [{"type": "interaction", "action": "delay", "ms": 1200}]})
        late = self.card()
        self.assertIsNone(next_of("interaction", 0.6), "not before its delay")
        self.assertEqual(next_of("interaction", WS_FRAME_WAIT_SECONDS)["interaction"]["id"], late)
        self.post("/mock/wire", {"rules": [{"type": "interaction", "action": "hold", "count": 2}]})
        first, second = self.card(), self.card()
        self.assertIsNone(next_of("interaction", 0.6), "held until released")
        self.assertEqual(self.hub.get("/mock/wire")["held"], ["interaction", "interaction"])
        self.assertEqual(self.post("/mock/wire/release", {"order": "reverse"}), (200, {"released": 2}))
        self.assertEqual([next_of("interaction")["interaction"]["id"], next_of("interaction")["interaction"]["id"]], [second, first])
        after = self.card()
        self.assertEqual(next_of("interaction")["interaction"]["id"], after, "a rule ends with its count")
        self.assertEqual([x["action"] for x in self.hub.get("/mock/wire")["log"]], ["drop", "dup", "delay", "hold", "hold"])

    def test_a_card_from_sync_is_in_the_truth_until_answered_and_every_app_hears_it_ended(self):
        a, b = self.websocket(), self.websocket()
        ix = self.card()
        self.assertEqual(a("interaction")["interaction"]["id"], ix)
        self.assertEqual(b("interaction")["interaction"]["id"], ix)
        truth = self.hub.get("/mock/sync/truth?session=" + ASSISTANT_CHAT)
        self.assertIn(ix, truth["cards"])
        self.assertTrue(truth["messages"], "the conversation's turns")
        self.assertTrue(all(m["from"] in ("user", "agent") for m in truth["messages"]))
        self.assertEqual(self.post(f"/api/v1/interactions/{ix}/resolve", {"allow": True})[0], 200)
        self.assertEqual(a("interaction_resolved")["id"], ix)
        self.assertEqual(b("interaction_resolved")["id"], ix)
        self.assertNotIn(ix, self.hub.get("/mock/sync/truth?session=" + ASSISTANT_CHAT)["cards"])

    def test_bad_rules_are_refused_and_reset_clears_them(self):
        for body in ({}, {"rules": []}, {"rules": [{"type": "items"}]}, {"rules": [{"type": "items", "action": "lose"}]}):
            self.assertEqual(self.post("/mock/wire", body)[0], 400, body)
        self.assertEqual(self.post("/mock/sync/card", {"session": "nope"})[0], 400)
        self.post("/mock/wire", {"rules": [{"type": "items", "action": "hold", "count": 5}]})
        self.hub.get("/mock/reset")
        self.assertEqual(self.hub.get("/mock/wire"), {"rules": [], "held": [], "log": []})


class SyncWireHarnessTests(unittest.TestCase):
    """Deterministic unit tests for the loopback startup harness (never races cold startup against tiny timeouts)."""

    def test_wait_for_ready_reports_early_exit_timeout_and_probes_loopback(self):
        self.assertEqual(_parse_listen_port("boot\nmock hub on 127.0.0.1:24680\n"), 24680)
        self.assertIsNone(_parse_listen_port("starting...\n"))

        with tempfile.TemporaryDirectory() as tmp:
            log_path = Path(tmp) / "hub.log"

            # Early exit includes exit code and log tail.
            log_path.write_text("mock hub failed to bind\n", encoding="utf-8")

            class ExitedProcess:
                def poll(self):
                    return 2

            with self.assertRaises(RuntimeError) as err:
                _wait_for_ready(ExitedProcess(), log_path, timeout=5)
            self.assertIn("code 2", str(err.exception))
            self.assertIn("mock hub failed to bind", str(err.exception))

            # Timeout reports remaining diagnostic log tail using fake clock.
            log_path.write_text("still booting\n", encoding="utf-8")
            now = [0.0]

            class RunningProcess:
                def poll(self):
                    return None

            def advance(seconds):
                now[0] += seconds

            with self.assertRaises(RuntimeError) as err:
                _wait_for_ready(RunningProcess(), log_path, timeout=2, monotonic=lambda: now[0], sleep=advance)
            self.assertIn("timed out after 2 s", str(err.exception))
            self.assertIn("still booting", str(err.exception))

            # Ready probe retries URLError and returns parsed port on 200.
            log_path.write_text("", encoding="utf-8")
            now[0] = 0.0
            seen = []

            class FakeResponse:
                def __enter__(self):
                    return self

                def __exit__(self, *exc):
                    return False

            class FakeOpener:
                def open(self, request, timeout=None):
                    seen.append((request.full_url, timeout))
                    if len(seen) == 1:
                        raise URLError("not ready yet")
                    return FakeResponse()

            def write_listen_and_advance(seconds):
                now[0] += seconds
                if not log_path.read_text(encoding="utf-8"):
                    log_path.write_text("mock hub on 127.0.0.1:24681\n", encoding="utf-8")

            port = _wait_for_ready(
                RunningProcess(),
                log_path,
                timeout=30,
                opener=FakeOpener(),
                monotonic=lambda: now[0],
                sleep=write_listen_and_advance,
            )
            self.assertEqual(port, 24681)
            self.assertEqual([url for url, _ in seen], [f"http://{LOOPBACK}:24681/api/v1/health"] * 2)

    def test_start_hub_uses_ephemeral_port_strips_mock_env_and_cleans_up_on_failure(self):
        captured = {}
        fake_process = object()
        stopped = []

        def fake_popen(cmd, env=None, stdout=None, stderr=None):
            captured["cmd"] = cmd
            captured["env"] = dict(env)
            captured["log_path"] = stdout.name
            return fake_process

        with patch.dict(os.environ, {"MOCK_LEAKED_VAR": "1"}, clear=False), \
             patch.object(subprocess, "Popen", side_effect=fake_popen), \
             patch.object(sys.modules[__name__], "_wait_for_ready", side_effect=RuntimeError("boom")), \
             patch.object(mock_process, "stop", side_effect=lambda proc, timeout=5: stopped.append((proc, timeout))):
            with self.assertRaisesRegex(RuntimeError, "boom"):
                start_hub()

        self.assertIn("-u", captured["cmd"])
        self.assertEqual(captured["env"].get("PORT"), "0")
        self.assertNotIn("MOCK_LEAKED_VAR", captured["env"])
        self.assertEqual(stopped, [(fake_process, STOP_TIMEOUT_SECONDS)])
        self.assertFalse(Path(captured["log_path"]).exists())

    def test_http_helpers_bypass_proxy_use_resilient_timeout_and_close_http_error(self):
        # build_opener(ProxyHandler({})) suppresses the default env-reading ProxyHandler and registers none.
        self.assertFalse(any(isinstance(h, ProxyHandler) for h in OPENER.handlers))

        hub = SyncMockHub(1, lambda: None)
        timeouts = []
        body = io.BytesIO(b'{"error": "bad rule"}')
        err = HTTPError(hub.base + "/mock/wire", 400, "Bad Request", {}, body)

        def fake_open(request, timeout=None):
            timeouts.append((request.get_method(), request.full_url, timeout))
            raise err

        with patch.object(OPENER, "open", side_effect=fake_open):
            status, payload = hub.post("/mock/wire", {})
        self.assertEqual((status, payload), (400, {"error": "bad rule"}))
        self.assertTrue(body.closed)
        self.assertEqual(timeouts, [("POST", f"http://{LOOPBACK}:1/mock/wire", REQUEST_TIMEOUT_SECONDS)])


if __name__ == "__main__":
    unittest.main()
