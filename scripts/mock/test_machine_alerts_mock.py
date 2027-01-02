"""The fake hub's Machines alert fleet and diagnosis routes (#8037, scripts/mock/machine_alerts.py)."""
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

GB = 1 << 30
HUB = HERE / "mock_hub.py"
LOOPBACK = "127.0.0.1"
# Loopback only, never through a proxy the shell names (docs/lessons/testing.md).
OPENER = build_opener(ProxyHandler({}))
# Contended CI runners can starve the mock hub process well past 10 s (#53467).
STARTUP_TIMEOUT_SECONDS = 30
REQUEST_TIMEOUT_SECONDS = 30
HEALTH_PROBE_TIMEOUT_SECONDS = 5
STOP_TIMEOUT_SECONDS = 15
DEPLOY_TIMEOUT_SECONDS = 30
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


def start(env=None, *, timeout=STARTUP_TIMEOUT_SECONDS, opener=OPENER):
    # PORT=0 lets mock_hub.py bind a free loopback port itself instead of pre-binding here and racing other shard
    # suites. delete=False lets _wait_for_ready read the log by path while the child writes it cross-platform (#32412).
    log = tempfile.NamedTemporaryFile(prefix="machine-alerts-mock-", suffix=".log", delete=False)
    log_path = log.name
    process = None
    clean = {k: v for k, v in os.environ.items() if not k.startswith("MOCK_")}
    child_env = dict(clean, **(env or {}))
    child_env["PORT"] = "0"
    try:
        # -u: -I implies -E (ignoring PYTHONUNBUFFERED), so unbuffered stdio ensures the listen line flushes promptly.
        process = subprocess.Popen(
            [sys.executable, "-I", "-u", str(HUB)],
            env=child_env,
            stdout=log,
            stderr=log,
        )
        port = _wait_for_ready(process, log_path, timeout=timeout, opener=opener)
    except BaseException:
        stop(process, log)
        raise
    return process, log, f"http://{LOOPBACK}:{port}"


def stop(process, log):
    log_path = getattr(log, "name", None)
    try:
        if process is not None:
            mock_process.stop(process, timeout=STOP_TIMEOUT_SECONDS)
    finally:
        if log is not None:
            log.close()
        if isinstance(log_path, (str, os.PathLike)):
            mock_process.remove_log(log_path)


def call(base, path, method="GET", body=None, *, timeout=REQUEST_TIMEOUT_SECONDS, opener=OPENER):
    data = json.dumps(body).encode() if body is not None else (b"{}" if method == "POST" else None)
    req = Request(
        base + path,
        method=method,
        data=data,
        headers={"Content-Type": "application/json", "Authorization": "Bearer mock"},
    )
    try:
        with opener.open(req, timeout=timeout) as response:
            return response.status, json.load(response)
    except HTTPError as err:
        with err:
            return err.code, json.loads(err.read() or b"{}")


class MachineAlertsMockTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.process, cls.log, cls.base = start({"MOCK_MACHINE_ALERTS": "1", "MOCK_MANAGERS": "1"})
        cls.addClassCleanup(stop, cls.process, cls.log)

    def machines(self):
        return {m["id"]: m for m in call(self.base, "/api/v1/machines")[1]["machines"]}

    def latest(self, mid):
        return next(m for m in call(self.base, "/api/v1/metrics")[1]["machines"] if m["machine_id"] == mid)["latest"]

    def test_fleet_has_one_of_each_alert_under_made_up_names(self):
        ms = self.machines()
        self.assertEqual({m["name"] for m in ms.values()},
                         {"Travel Laptop", "Build Box", "Studio Mac", "Garage NAS", "Cloud Runner", "Office Mini"})
        self.assertFalse(ms["nas"]["online"])
        self.assertIn("timed out", ms["nas"]["error"])
        self.assertTrue(ms["studio"]["node_mismatch"])
        self.assertNotEqual(ms["studio"]["node_version"], call(self.base, "/api/v1/health")[1]["version"])
        laptop = self.latest("macbook")
        self.assertGreaterEqual(laptop["mem_used"] / laptop["mem_total"], 0.9)
        box = self.latest("server")
        self.assertTrue(0.8 <= box["disk_used"] / box["disk_total"] < 0.9)
        health = call(self.base, "/api/v1/launchers/health?machine=cloud-runner")[1]["records"]
        self.assertEqual(sorted(r["state"] for r in health), ["blocked", "failing", "ok"])

    def test_diagnosis_answers_the_sections_asked_for(self):
        status, d = call(self.base, "/api/v1/machines/macbook/diagnosis?sections=processes")
        self.assertEqual(status, 200)
        self.assertEqual(set(d) - {"machine_id", "at"}, {"processes"})
        self.assertTrue(all(g["kind"] in ("agent", "engine", "persona", "other") for g in d["processes"]["groups"]))
        self.assertLessEqual(len(d["processes"]["groups"]), 15)
        status, d = call(self.base, "/api/v1/machines/server/diagnosis?sections=disk,tools")
        self.assertEqual(status, 200)
        self.assertTrue(any(c["in_use"] for c in d["disk"]["caches"]))
        self.assertTrue(all(c["path"].startswith("~/") for c in d["disk"]["caches"]))
        self.assertTrue(d["tools"])
        self.assertEqual(call(self.base, "/api/v1/machines/server/diagnosis?sections=argv")[0], 400)
        status, d = call(self.base, "/api/v1/machines/nas/diagnosis")
        self.assertEqual((status, d["code"]), (503, "machine_offline"))

    def test_cleanup_frees_what_it_cleaned_and_skips_what_is_in_use(self):
        call(self.base, "/mock/reset")
        before = self.latest("server")["disk_used"]
        caches = {c["id"]: c for c in call(self.base, "/api/v1/machines/server/diagnosis?sections=disk")[1]["disk"]["caches"]}
        status, r = call(self.base, "/api/v1/machines/server/cleanup", "POST", {"ids": ["npm-cache", "go-build"]})
        self.assertEqual(status, 200)
        self.assertEqual({i["id"]: i["status"] for i in r["items"]}, {"npm-cache": "cleaned", "go-build": "in_use"})
        self.assertTrue(0 < r["freed_bytes"] <= caches["npm-cache"]["bytes"])
        self.assertLess(self.latest("server")["disk_used"], before)
        left = {c["id"] for c in call(self.base, "/api/v1/machines/server/diagnosis?sections=disk")[1]["disk"]["caches"]}
        self.assertNotIn("npm-cache", left)
        self.assertEqual(call(self.base, "/api/v1/machines/server/cleanup", "POST", {"ids": ["../etc"]})[0], 400)
        self.assertEqual(call(self.base, "/api/v1/machines/server/cleanup", "POST", {"ids": []})[0], 400)

    def test_test_again_returns_the_new_record(self):
        call(self.base, "/mock/reset")
        status, r = call(self.base, "/api/v1/launchers/health/check?machine=cloud-runner&launcher=team_gw", "POST")
        self.assertEqual(status, 200)
        self.assertEqual([(x["launcher"], x["state"]) for x in r["records"]], [("team_gw", "ok")])

    def test_redeploy_walks_the_phases(self):
        status, _ = call(self.base, "/api/v1/machines/studio/deploy", "POST")
        self.assertEqual(status, 200)
        seen = set()
        deadline = time.monotonic() + DEPLOY_TIMEOUT_SECONDS
        while time.monotonic() < deadline:
            studio = self.machines()["studio"]
            if studio.get("deploy_phase"):
                seen.add(studio["deploy_phase"])
            if not studio.get("deploying") and not studio.get("node_mismatch"):
                break
            time.sleep(0.2)
        self.assertFalse(self.machines()["studio"].get("node_mismatch"))
        self.assertTrue({"waiting_idle", "transferring"} <= seen, seen)


class DiagnosisFallbackMockTests(unittest.TestCase):
    def test_an_older_node_and_an_older_hub(self):
        for mode, want in (("outdated", (409, "node_outdated")), ("hub_outdated", (404, None))):
            process, log, base = start({"MOCK_DIAGNOSIS": mode})
            try:
                status, body = call(base, "/api/v1/machines/server/diagnosis?sections=processes")
                self.assertEqual((status, body.get("code")), want)
            finally:
                stop(process, log)


class MachineAlertsHarnessTests(unittest.TestCase):
    """Deterministic unit tests for the loopback startup harness (never races cold startup against tiny timeouts)."""

    def test_wait_for_ready_reports_early_exit_timeout_and_probes_loopback(self):
        self.assertEqual(_parse_listen_port("boot\nmock hub on 127.0.0.1:24680\n"), 24680)
        self.assertIsNone(_parse_listen_port("mock hub on 127.0.0.1:abc\n"))
        self.assertIsNone(_parse_listen_port("starting...\n"))

        with tempfile.TemporaryDirectory() as tmp:
            missing = Path(tmp) / "missing.log"
            self.assertEqual(_read_log(missing, tail=2000), "")
            log_path = Path(tmp) / "hub.log"
            log_path.write_text("0123456789", encoding="utf-8")
            self.assertEqual(_read_log(log_path, tail=4), "6789")

            # Early exit includes exit code and log tail.
            log_path.write_text("mock hub failed to bind\n", encoding="utf-8")

            class ExitedProcess:
                def poll(self):
                    return 2

            with self.assertRaises(RuntimeError) as err:
                _wait_for_ready(ExitedProcess(), log_path, timeout=5, sleep=lambda _: None)
            self.assertIn("code 2", str(err.exception))
            self.assertIn("mock hub failed to bind", str(err.exception))

            # Timeout reports diagnostic log tail using fake clock.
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

            # Ready probe retries URLError and HTTPError (closing error response) before returning port on 200.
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
                        raise URLError("not ready yet")
                    if len(seen) == 2:
                        raise HTTPError(request.full_url, 503, "Service Unavailable", {}, err_body)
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
            self.assertTrue(err_body.closed)
            self.assertEqual([url for url, _ in seen], [f"http://{LOOPBACK}:24681/api/v1/health"] * 3)

    def test_start_cleanup_and_proxy_free_call_close_http_error(self):
        captured = {}
        fake_process = object()
        stopped = []

        def fake_popen(cmd, env=None, stdout=None, stderr=None):
            captured["cmd"] = cmd
            captured["env"] = dict(env)
            captured["log"] = stdout
            captured["log_path"] = stdout.name
            return fake_process

        with patch.dict(os.environ, {"MOCK_LEAKED_VAR": "1"}, clear=False), \
             patch.object(subprocess, "Popen", side_effect=fake_popen), \
             patch.object(sys.modules[__name__], "_wait_for_ready", side_effect=RuntimeError("boom")), \
             patch.object(mock_process, "stop", side_effect=lambda proc, timeout=5: stopped.append((proc, timeout))):
            with self.assertRaisesRegex(RuntimeError, "boom"):
                start({"MOCK_MACHINE_ALERTS": "1", "PORT": "18760"})

        self.assertEqual(captured["cmd"][:3], [sys.executable, "-I", "-u"])
        self.assertEqual(captured["env"].get("PORT"), "0")
        self.assertEqual(captured["env"].get("MOCK_MACHINE_ALERTS"), "1")
        self.assertNotIn("MOCK_LEAKED_VAR", captured["env"])
        self.assertEqual(stopped, [(fake_process, STOP_TIMEOUT_SECONDS)])
        self.assertTrue(captured["log"].closed)
        self.assertFalse(Path(captured["log_path"]).exists())

        # Popen failure still closes and deletes the temporary log without calling mock_process.stop.
        created_logs = []
        stopped.clear()
        real_named_temp = tempfile.NamedTemporaryFile

        def record_temp(*args, **kwargs):
            handle = real_named_temp(*args, **kwargs)
            created_logs.append(handle)
            return handle

        with patch.object(tempfile, "NamedTemporaryFile", side_effect=record_temp), \
             patch.object(subprocess, "Popen", side_effect=OSError("spawn failed")), \
             patch.object(mock_process, "stop", side_effect=lambda proc, timeout=5: stopped.append(proc)):
            with self.assertRaisesRegex(OSError, "spawn failed"):
                start({"MOCK_MACHINE_ALERTS": "1"})

        self.assertEqual(len(created_logs), 1)
        self.assertTrue(created_logs[0].closed)
        self.assertFalse(Path(created_logs[0].name).exists())
        self.assertEqual(stopped, [])

        # Loopback opener ignores ambient shell proxy vars, and call() uses the 30 s timeout and closes HTTPError.
        with patch.dict(
            os.environ,
            {"HTTP_PROXY": "http://127.0.0.1:9", "HTTPS_PROXY": "http://127.0.0.1:9"},
            clear=False,
        ):
            fresh_opener = build_opener(ProxyHandler({}))

        for candidate in (OPENER, fresh_opener):
            for handler in candidate.handlers:
                if isinstance(handler, ProxyHandler):
                    self.assertFalse(handler.proxies)
            self.assertFalse(any(getattr(h, "proxies", None) for h in candidate.handlers))

        requests = []
        body = io.BytesIO(b'{"code": "bad_request"}')
        err = HTTPError(f"http://{LOOPBACK}:1/api/v1/machines/server/cleanup", 400, "Bad Request", {}, body)

        def fake_open(request, timeout=None):
            requests.append((request.get_method(), request.full_url, timeout))
            raise err

        with patch.object(OPENER, "open", side_effect=fake_open):
            status, payload = call(f"http://{LOOPBACK}:1", "/api/v1/machines/server/cleanup", "POST", {"ids": []})
        self.assertEqual((status, payload), (400, {"code": "bad_request"}))
        self.assertTrue(body.closed)
        self.assertEqual(requests, [("POST", f"http://{LOOPBACK}:1/api/v1/machines/server/cleanup", REQUEST_TIMEOUT_SECONDS)])


if __name__ == "__main__":
    unittest.main()
