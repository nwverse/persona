"""The Apple composer mock stays isolated and preserves raw model ids (#2200)."""
from contextlib import contextmanager
import copy
import io
import json
import os
from pathlib import Path
import re
import runpy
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


ENTRY = HERE / "composer_hub.py"
LOOPBACK = "127.0.0.1"
# Loopback only, never through a proxy the shell names (docs/lessons/testing.md).
OPENER = build_opener(ProxyHandler({}))
# Contended CI runners can starve the mock hub process well past 10 s (#53386).
STARTUP_TIMEOUT_SECONDS = 30
REQUEST_TIMEOUT_SECONDS = 30
HEALTH_PROBE_TIMEOUT_SECONDS = 5
ECHO_WAIT_TIMEOUT_SECONDS = 30
STOP_TIMEOUT_SECONDS = 15
_LISTEN_RE = re.compile(r"^RESULT: isolated composer mock listening on (\d+)$", re.M)


def _read_log(log_path, tail=None):
    try:
        text = Path(log_path).read_text(encoding="utf-8", errors="replace")
    except OSError:
        return ""
    return text[-tail:] if tail is not None else text


def _parse_listen_port(output):
    found = _LISTEN_RE.search(output)
    return int(found.group(1)) if found else None


def _request_json(url, *, body=None, method=None, timeout=REQUEST_TIMEOUT_SECONDS, opener=OPENER):
    data = None if body is None else (body if isinstance(body, bytes) else json.dumps(body).encode())
    headers = {"Content-Type": "application/json"} if data is not None else {}
    request = Request(url, data=data, method=method, headers=headers)
    try:
        with opener.open(request, timeout=timeout) as response:
            return json.load(response)
    except HTTPError as err:
        err.close()
        raise


def _wait_for_ready(process, log_path, *, timeout=STARTUP_TIMEOUT_SECONDS, opener=OPENER,
                    monotonic=time.monotonic, sleep=time.sleep):
    deadline = monotonic() + timeout
    port = None
    while True:
        rc = process.poll()
        if rc is not None:
            raise RuntimeError(f"composer mock exited before startup (code {rc}): {_read_log(log_path, tail=2000)}")
        if port is None:
            port = _parse_listen_port(_read_log(log_path))
        if port is not None:
            base = f"http://{LOOPBACK}:{port}"
            probe_timeout = min(HEALTH_PROBE_TIMEOUT_SECONDS, max(0.1, deadline - monotonic()))
            try:
                with opener.open(Request(base + "/api/v1/sessions"), timeout=probe_timeout):
                    return base
            except HTTPError as err:
                err.close()
            except (URLError, TimeoutError, OSError):
                pass
        remaining = deadline - monotonic()
        if remaining <= 0:
            rc = process.poll()
            if rc is not None:
                raise RuntimeError(f"composer mock exited before startup (code {rc}): {_read_log(log_path, tail=2000)}")
            raise RuntimeError(f"composer mock startup timed out after {timeout} s: {_read_log(log_path, tail=2000)}")
        sleep(min(0.1, remaining))


class ComposerFixtureTests(unittest.TestCase):
    def test_only_targeted_fixture_fields_change(self):
        entry = runpy.run_path(str(ENTRY))
        mock = {
            "SESSIONS": [{"session_id": entry["AGENT"], "model": "opus", "agent": "claude", "state": "working"},
                         {"session_id": "unrelated", "model": "other-model", "agent": "other"}],
            "ASSISTANT": [{"session_id": entry["ASSISTANT"], "model": "opus", "assistant": True, "title": "示例对话"}],
            "LAUNCHERS": [{"name": "example-primary", "model": "old"}, {"name": "example-next", "model": "old"},
                          {"name": "example-unchanged", "model": "glm-5.3"}],
        }
        before = copy.deepcopy(mock)
        entry["configure"](mock)
        self.assertEqual(mock["SESSIONS"][0]["model"], entry["LONG_MODEL"])
        self.assertEqual(mock["ASSISTANT"][0]["model"], entry["SHORT_MODEL"])
        self.assertTrue(mock["ASSISTANT"][0]["assistant"])
        self.assertEqual(mock["SESSIONS"][0]["state"], before["SESSIONS"][0]["state"])
        self.assertEqual(mock["SESSIONS"][1], before["SESSIONS"][1])
        self.assertEqual(mock["LAUNCHERS"][2], before["LAUNCHERS"][2])
        self.assertEqual([x["name"] for x in mock["LAUNCHERS"]], [x["name"] for x in before["LAUNCHERS"]])
        configured = copy.deepcopy(mock)
        entry["configure"](mock)
        self.assertEqual(mock, configured)

    def test_real_mock_endpoint_returns_raw_ids(self):
        with serving() as base:
            sessions = _request_json(base + "/api/v1/sessions")["sessions"]
            by_id = {x["session_id"]: x for x in sessions}
            agent = by_id["a1f3c2d4-0000-4000-8000-000000000001"]
            self.assertEqual(agent["model"], "gpt-6.1-sol-codex-mini-preview-2026-11-05")
            self.assertEqual(by_id["b2e4d6f8-0000-4000-8000-000000000001"]["model"], "gpt-6.1-sol")
            # One manager (#8640): the Agent on MacBook is this assistant's, so the app's session index keeps it and
            # enables the composer. A multi-manager roster would stamp it for another assistant and leave the field
            # disabled after openSession.
            self.assertEqual(agent.get("manager"), "assistant")
            self.assertNotIn("capabilities", agent)
            launchers = _request_json(base + "/api/v1/launchers")["launchers"]
            self.assertEqual([x["model"] for x in launchers[:2]], ["gpt-6.1-sol", "gpt-6.1"])
            roster = _request_json(base + "/api/v1/managers")
            self.assertEqual(len([m for m in roster["managers"] if m.get("installing") is None]), 1)

    def test_a_send_to_the_working_agent_lands_in_its_transcript(self):
        """Without that copy the app keeps the message queued for minutes, across launches, and in the next test its
        queue strip covered the chat on an iPhone (#7683)."""
        path = "/api/v1/sessions/macbook/a1f3c2d4-0000-4000-8000-000000000001"
        with serving() as base:
            payload = _request_json(
                base + path + "/messages",
                body={"text": "sent from the composer", "client_msg_id": "composer-echo-1"},
                method="POST",
            )
            self.assertTrue(payload["ok"])
            echoed = []
            deadline = time.monotonic() + ECHO_WAIT_TIMEOUT_SECONDS
            while not echoed:
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    break
                time.sleep(min(0.2, remaining))
                items = _request_json(base + path + "/items")["items"]
                echoed = [x for x in items if x.get("client_msg_id") == "composer-echo-1"]
            self.assertEqual([(x["role"], x["text"]) for x in echoed], [("user", "sent from the composer")])


@contextmanager
def serving():
    """The real entry on a free port, with no environment of the caller's: yields its base URL once it answers, and
    checks that it stops cleanly."""
    # PORT=0 lets composer_hub.py bind a free loopback port itself instead of pre-binding here and racing other shard
    # suites. delete=False lets _wait_for_ready read the log by path while the child writes it cross-platform (#32412).
    log = tempfile.NamedTemporaryFile(prefix="composer-hub-mock-", suffix=".log", delete=False)
    log_path = log.name
    process = None
    stopped = False
    exit_log = [""]

    def cleanup():
        nonlocal stopped
        if stopped:
            return
        stopped = True
        try:
            if process is not None:
                mock_process.stop(process, timeout=STOP_TIMEOUT_SECONDS)
                if process.returncode != 0:
                    exit_log[0] = _read_log(log_path, tail=2000)
        finally:
            log.close()
            mock_process.remove_log(log_path)

    try:
        # -u: -I implies -E (ignoring PYTHONUNBUFFERED), so unbuffered stdio ensures the listen line flushes promptly.
        process = subprocess.Popen(
            [sys.executable, "-I", "-u", str(ENTRY)],
            env={"PATH": os.environ.get("PATH", ""), "PORT": "0"},
            stdout=log,
            stderr=log,
        )
        base = _wait_for_ready(process, log_path)
    except BaseException:
        cleanup()
        raise
    try:
        yield base
    finally:
        cleanup()
    if process.returncode != 0:
        raise AssertionError(f"composer mock exited with {process.returncode}: {exit_log[0]}")


class ComposerHarnessTests(unittest.TestCase):
    """Deterministic unit tests for the loopback startup harness (never races cold startup against tiny timeouts)."""

    def test_parse_listen_port_and_read_log_guard(self):
        self.assertEqual(
            _parse_listen_port("booting\nRESULT: isolated composer mock listening on 43210\nready\n"),
            43210,
        )
        self.assertIsNone(_parse_listen_port("RESULT: isolated composer mock listening on abc\n"))
        self.assertIsNone(_parse_listen_port(""))

        with tempfile.TemporaryDirectory() as tmp:
            missing = Path(tmp) / "missing.log"
            self.assertEqual(_read_log(missing, tail=2000), "")
            log_path = Path(tmp) / "hub.log"
            log_path.write_text("0123456789", encoding="utf-8")
            self.assertEqual(_read_log(log_path, tail=4), "6789")

    def test_wait_for_ready_reports_early_exit_timeout_and_probes_loopback(self):
        with tempfile.TemporaryDirectory() as tmp:
            log_path = Path(tmp) / "hub.log"

            # Early exit includes exit code and log tail.
            log_path.write_text("RESULT: isolated composer mock failed: bind error\n", encoding="utf-8")

            class ExitedProcess:
                def poll(self):
                    return 2

            with self.assertRaises(RuntimeError) as err:
                _wait_for_ready(ExitedProcess(), log_path, timeout=5, sleep=lambda _: None)
            self.assertIn("code 2", str(err.exception))
            self.assertIn("bind error", str(err.exception))

            # Timeout reports diagnostic log tail using fake clock.
            log_path.write_text("still initializing\n", encoding="utf-8")
            now = [100.0]

            class RunningProcess:
                def poll(self):
                    return None

            def advance(seconds):
                now[0] += seconds

            with self.assertRaises(RuntimeError) as err:
                _wait_for_ready(RunningProcess(), log_path, timeout=2, monotonic=lambda: now[0], sleep=advance)
            self.assertIn("timed out after 2 s", str(err.exception))
            self.assertIn("still initializing", str(err.exception))

            # Ready probe retries URLError and HTTPError (closing error response) before returning base URL.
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

            def write_listen_and_advance(seconds):
                now[0] += seconds
                if not log_path.read_text(encoding="utf-8"):
                    log_path.write_text("RESULT: isolated composer mock listening on 24681\n", encoding="utf-8")

            base = _wait_for_ready(
                RunningProcess(),
                log_path,
                timeout=30,
                opener=FakeOpener(),
                monotonic=lambda: now[0],
                sleep=write_listen_and_advance,
            )
            self.assertEqual(base, f"http://{LOOPBACK}:24681")
            self.assertTrue(err_body.closed)
            self.assertEqual([url for url, _ in seen], [f"http://{LOOPBACK}:24681/api/v1/sessions"] * 3)

    def test_serving_uses_ephemeral_port_unbuffered_stdio_and_cleans_up_on_startup_failure(self):
        captured = {}
        stopped = []

        class FakeProcess:
            returncode = 0

        fake_process = FakeProcess()

        def fake_popen(cmd, env=None, stdout=None, stderr=None):
            captured["cmd"] = cmd
            captured["env"] = dict(env)
            captured["log_path"] = stdout.name
            return fake_process

        with patch.object(subprocess, "Popen", side_effect=fake_popen), \
             patch.object(sys.modules[__name__], "_wait_for_ready", side_effect=RuntimeError("boom")), \
             patch.object(mock_process, "stop", side_effect=lambda proc, timeout=5: stopped.append((proc, timeout))):
            with self.assertRaisesRegex(RuntimeError, "boom"):
                with serving():
                    pass

        self.assertEqual(captured["cmd"][:3], [sys.executable, "-I", "-u"])
        self.assertEqual(captured["env"].get("PORT"), "0")
        self.assertEqual(stopped, [(fake_process, STOP_TIMEOUT_SECONDS)])
        self.assertFalse(Path(captured["log_path"]).exists())

    def test_serving_cleans_up_log_when_popen_raises(self):
        created_logs = []
        stopped = []
        real_named_temp = tempfile.NamedTemporaryFile

        def record_temp(*args, **kwargs):
            handle = real_named_temp(*args, **kwargs)
            created_logs.append(handle)
            return handle

        with patch.object(tempfile, "NamedTemporaryFile", side_effect=record_temp), \
             patch.object(subprocess, "Popen", side_effect=OSError("spawn failed")), \
             patch.object(mock_process, "stop", side_effect=lambda proc, timeout=5: stopped.append(proc)):
            with self.assertRaisesRegex(OSError, "spawn failed"):
                with serving():
                    pass

        self.assertEqual(len(created_logs), 1)
        self.assertTrue(created_logs[0].closed)
        self.assertFalse(Path(created_logs[0].name).exists())
        self.assertEqual(stopped, [])

    def test_serving_propagates_body_exception_and_checks_clean_exit(self):
        class FakeProcess:
            def __init__(self, rc):
                self.returncode = rc

        for raise_in_body, expected_exc, expected_msg in (
            (True, ValueError, "body failed"),
            (False, AssertionError, "composer mock exited with 1"),
        ):
            proc = FakeProcess(1)
            stopped = []
            log_paths = []

            def fake_popen(cmd, env=None, stdout=None, stderr=None):
                log_paths.append(stdout.name)
                return proc

            with patch.object(subprocess, "Popen", side_effect=fake_popen), \
                 patch.object(sys.modules[__name__], "_wait_for_ready", return_value="http://127.0.0.1:24682"), \
                 patch.object(mock_process, "stop", side_effect=lambda p, timeout=5: stopped.append((p, timeout))):
                with self.assertRaisesRegex(expected_exc, expected_msg):
                    with serving():
                        if raise_in_body:
                            raise ValueError("body failed")

            self.assertEqual(stopped, [(proc, STOP_TIMEOUT_SECONDS)])
            self.assertEqual(len(log_paths), 1)
            self.assertFalse(Path(log_paths[0]).exists())

    def test_opener_bypasses_proxy_and_request_json_closes_http_error(self):
        with patch.dict(
            os.environ,
            {"HTTP_PROXY": "http://127.0.0.1:9", "http_proxy": "http://127.0.0.1:9"},
            clear=False,
        ):
            fresh_opener = build_opener(ProxyHandler({}))

        for candidate in (OPENER, fresh_opener):
            for handler in candidate.handlers:
                if isinstance(handler, ProxyHandler):
                    self.assertFalse(handler.proxies)
            self.assertFalse(any(getattr(h, "proxies", None) for h in candidate.handlers))

        calls = []
        body = io.BytesIO(b'{"error": "bad request"}')
        err = HTTPError(f"http://{LOOPBACK}:1/api/v1/sessions", 400, "Bad Request", {}, body)

        def fake_open(request, timeout=None):
            calls.append((request.get_method(), request.full_url, timeout))
            raise err

        with patch.object(OPENER, "open", side_effect=fake_open):
            with self.assertRaises(HTTPError):
                _request_json(f"http://{LOOPBACK}:1/api/v1/sessions")

        self.assertTrue(body.closed)
        self.assertEqual(calls, [("GET", f"http://{LOOPBACK}:1/api/v1/sessions", REQUEST_TIMEOUT_SECONDS)])


if __name__ == "__main__":
    unittest.main()
