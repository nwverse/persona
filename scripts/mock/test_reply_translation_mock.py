"""The mock hub's reply translation (#20662, reply_translation_mock.py): the reply's blocks give it back exactly, a
translation comes block by block through held polls and ends in done, a cancel lets it go (404 translation_gone after),
=stall stops partway, =old answers the whole translation, and with the switch off nothing streams."""
import io
import json
import os
from pathlib import Path
import re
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
import reply_translation_mock as m  # noqa: E402

# Loopback only, never through a proxy the shell names (docs/lessons/testing.md).
OPENER = build_opener(ProxyHandler({}))
# Contended CI runners can starve the mock hub process well past 5-10 s (#52641, #53323, #53346).
STARTUP_TIMEOUT_SECONDS = 30
HEALTH_PROBE_TIMEOUT_SECONDS = 5
REQUEST_TIMEOUT_SECONDS = 30
DRAIN_TIMEOUT_SECONDS = 30
STOP_TIMEOUT_SECONDS = 15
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
            base = f"http://127.0.0.1:{port}"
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


class MockHub:
    """One mock hub bound directly on PORT=0 with caller MOCK_* variables stripped."""

    def __init__(self, **env):
        # PORT=0 lets mock_hub.py bind a free loopback port directly instead of pre-binding a port and racing
        # sibling CI shard suites. delete=False lets _wait_for_ready read the log cross-platform (#32412).
        self._log = tempfile.NamedTemporaryFile(prefix="reply-translation-mock-", suffix=".log", delete=False)
        self._log_path = self._log.name
        self.process = None
        self.base = None
        self.port = None
        clean = {k: v for k, v in os.environ.items() if not k.startswith("MOCK_")}
        child_env = dict(clean, PORT="0", **env)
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
        try:
            if self.process is not None:
                mock_process.stop(self.process, timeout=STOP_TIMEOUT_SECONDS)
        finally:
            if not self._log.closed:
                self._log.close()
            mock_process.remove_log(self._log_path)

    def get(self, path, timeout=REQUEST_TIMEOUT_SECONDS):
        with OPENER.open(Request(self.base + path), timeout=timeout) as response:
            return json.load(response)


def post(hub, body, timeout=REQUEST_TIMEOUT_SECONDS):
    req = Request(hub.base + "/api/v1/translate/message", data=json.dumps(body).encode(), method="POST",
                  headers={"Content-Type": "application/json", "Authorization": "Bearer mock"})
    try:
        with OPENER.open(req, timeout=timeout) as response:
            return response.status, json.load(response)
    except HTTPError as e:
        with e:
            return e.code, json.loads(e.read() or b"null")


def start(hub):
    return post(hub, {"text": m.REPLY, "target": "zh-Hans", "stream": True})


def drain(hub, jid, after, until, seconds=DRAIN_TIMEOUT_SECONDS, *, stop_on_empty=False,
          monotonic=time.monotonic, poll=post):
    """Polls from `after` until an event of type `until` comes (or an empty held poll when `stop_on_empty` is set,
    or `seconds`); every event in order."""
    events, deadline = [], monotonic() + seconds
    while monotonic() < deadline:
        status, answer = poll(hub, {"id": jid, "after": after})
        assert status == 200, answer
        events += answer["events"]
        after = answer["next"]
        if until is not None and any(e["type"] == until for e in answer["events"]):
            break
        if stop_on_empty and not answer["events"]:
            break
    return events, after


class ReplyTranslationMockTests(unittest.TestCase):
    def hub(self, **env):
        hub = MockHub(**env)
        self.addCleanup(hub.stop)
        return hub

    def test_the_blocks_give_the_reply_back(self):
        blocks, suffix, translations = m.layout(m.REPLY)
        self.assertEqual("".join(b["prefix"] + b["source"] for b in blocks) + suffix, m.REPLY)
        self.assertEqual(set(translations), {b["id"] for b in blocks})
        other = "First paragraph.\n\n```\ncode stays\n```\n\nLast one."
        blocks, suffix, translations = m.layout(other)
        self.assertEqual("".join(b["prefix"] + b["source"] for b in blocks) + suffix, other)
        self.assertEqual([b["source"] for b in blocks], ["First paragraph.", "Last one."])

    def test_a_translation_streams_and_ends(self):
        hub = self.hub(MOCK_REPLY_TRANSLATE="1")
        status, answer = start(hub)
        self.assertEqual(status, 200)
        self.assertEqual(answer["events"][0]["type"], "start")
        self.assertEqual(len(answer["events"][0]["blocks"]), len(m.PARTS))
        events, _ = drain(hub, answer["id"], answer["next"], "done")
        ends = {e["id"]: e["text"] for e in events if e["type"] == "end"}
        self.assertEqual(ends["1"], "设置发布检查清单")
        self.assertEqual(len(ends), len(m.PARTS))
        self.assertEqual(events[-1]["type"], "done")

    def test_a_cancel_lets_it_go(self):
        hub = self.hub(MOCK_REPLY_TRANSLATE="1")
        _, answer = start(hub)
        status, _ = post(hub, {"id": answer["id"], "cancel": True})
        self.assertEqual(status, 200)
        status, gone = post(hub, {"id": answer["id"], "after": 0})
        self.assertEqual((status, gone.get("code")), (404, "translation_gone"))
        self.assertEqual(hub.get("/mock/reply_translate")["cancels"], 1)

    def test_stall_stops_partway(self):
        hub = self.hub(MOCK_REPLY_TRANSLATE="stall")
        _, answer = start(hub)
        events, after = drain(hub, answer["id"], answer["next"], "done", stop_on_empty=True)
        self.assertEqual(after, answer["next"] + len(events))
        self.assertEqual(sum(e["type"] == "end" for e in events), m.STALL_AFTER)
        self.assertTrue(any(e["type"] == "delta" and e["id"] == str(m.STALL_AFTER + 1) for e in events))
        self.assertFalse(any(e["type"] == "done" for e in events))

    def test_old_answers_the_whole_translation(self):
        hub = self.hub(MOCK_REPLY_TRANSLATE="old")
        status, answer = start(hub)
        self.assertEqual(status, 200)
        self.assertNotIn("id", answer)
        self.assertTrue(answer["text"].startswith("## 设置发布检查清单"))

    def test_off_leaves_the_route_out(self):
        hub = self.hub()
        _, answer = start(hub)
        self.assertNotIn("events", answer or {})


class HarnessTests(unittest.TestCase):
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
            self.assertEqual(len(seen), 2)
            self.assertEqual(seen[0][0], "http://127.0.0.1:24680/api/v1/health")

    def test_mock_hub_cleans_up_process_and_log_on_startup_failure(self):
        captured = {}
        fake_process = object()
        stopped = []

        def fake_popen(cmd, env=None, stdout=None, stderr=None):
            captured["cmd"] = cmd
            captured["env"] = env
            captured["log_path"] = stdout.name
            return fake_process

        with patch.dict(os.environ, {"MOCK_STALE": "1"}, clear=False), \
             patch.object(subprocess, "Popen", side_effect=fake_popen), \
             patch.object(sys.modules[__name__], "_wait_for_ready", side_effect=RuntimeError("boom")), \
             patch.object(mock_process, "stop", side_effect=lambda proc, timeout=5: stopped.append((proc, timeout))):
            with self.assertRaisesRegex(RuntimeError, "boom"):
                MockHub(MOCK_REPLY_TRANSLATE="1")

        self.assertIn("-u", captured["cmd"])
        self.assertEqual(captured["env"]["PORT"], "0")
        self.assertNotIn("MOCK_STALE", captured["env"])
        self.assertEqual(captured["env"]["MOCK_REPLY_TRANSLATE"], "1")
        self.assertEqual(stopped, [(fake_process, STOP_TIMEOUT_SECONDS)])
        self.assertFalse(Path(captured["log_path"]).exists())

    def test_post_and_get_bypass_proxy_and_close_http_error(self):
        # build_opener(ProxyHandler({})) suppresses the default env-reading ProxyHandler and registers none.
        self.assertFalse(any(isinstance(h, ProxyHandler) for h in OPENER.handlers))

        class StubHub:
            base = "http://127.0.0.1:1"

        seen = []
        body = io.BytesIO(b'{"code": "translation_gone"}')
        err = HTTPError(StubHub.base + "/api/v1/translate/message", 404, "Not Found", {}, body)

        def fake_open(req, timeout=None):
            seen.append((req.full_url, timeout))
            raise err

        with patch.object(OPENER, "open", side_effect=fake_open):
            status, payload = post(StubHub(), {"id": "abc", "after": 0})
        self.assertEqual((status, payload), (404, {"code": "translation_gone"}))
        self.assertEqual(seen, [("http://127.0.0.1:1/api/v1/translate/message", REQUEST_TIMEOUT_SECONDS)])
        self.assertTrue(body.closed)

        hub = object.__new__(MockHub)
        hub.base = "http://127.0.0.1:1"
        get_seen = []

        class FakeGetResponse:
            def __enter__(self):
                return io.BytesIO(b'{"cancels": 1}')

            def __exit__(self, *exc):
                return False

        def fake_get_open(req, timeout=None):
            get_seen.append((req.full_url, timeout))
            return FakeGetResponse()

        with patch.object(OPENER, "open", side_effect=fake_get_open):
            self.assertEqual(hub.get("/mock/reply_translate"), {"cancels": 1})
        self.assertEqual(get_seen, [("http://127.0.0.1:1/mock/reply_translate", REQUEST_TIMEOUT_SECONDS)])

    def test_drain_orders_events_and_respects_stop_on_empty(self):
        replies = iter([
            (200, {"events": [{"type": "delta", "id": "1", "text": "a"}], "next": 2}),
            (200, {"events": [], "next": 2}),
            (200, {"events": [{"type": "end", "id": "1", "text": "a"}, {"type": "done"}], "next": 4}),
        ])
        calls = []

        def fake_poll(_hub, payload):
            calls.append(payload)
            return next(replies)

        events, after = drain(object(), "job-1", 1, "done", seconds=30, monotonic=lambda: 0.0, poll=fake_poll)
        self.assertEqual(after, 4)
        self.assertEqual([e["type"] for e in events], ["delta", "end", "done"])
        self.assertEqual([c["after"] for c in calls], [1, 2, 2])

        stall_replies = iter([
            (200, {"events": [{"type": "end", "id": "1", "text": "a"}], "next": 2}),
            (200, {"events": [], "next": 2}),
            (200, {"events": [{"type": "done"}], "next": 3}),
        ])
        stall_calls = []

        def fake_stall_poll(_hub, payload):
            stall_calls.append(payload)
            return next(stall_replies)

        events, after = drain(object(), "job-2", 1, "done", seconds=30, stop_on_empty=True,
                              monotonic=lambda: 0.0, poll=fake_stall_poll)
        self.assertEqual(after, 2)
        self.assertEqual([e["type"] for e in events], ["end"])
        self.assertEqual(len(stall_calls), 2)


if __name__ == "__main__":
    unittest.main()
