"""mock_hub.py's MOCK_READINESS scenarios answer what the hub answers (docs/operations/testing.md "Readiness scenarios").

Each scenario's readiness (three languages) and its coded start refusal are compared with the hub's own answers, which
server/internal/assistant/readiness_scenarios_test.go keeps in testdata/readiness_scenarios/; the built-in providers
with presets_builtin.json; the rest (dismiss, warm, probe, adding and confirming a computer, the refusals the fake hub
cannot make) with docs/protocol/protocol.md. Each case runs its own mock hub on a free port.
"""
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
from unittest import mock
from urllib.error import HTTPError, URLError
from urllib.request import HTTPHandler, ProxyHandler, Request, build_opener
from urllib.response import addinfourl

HERE = Path(__file__).resolve().parent
if str(HERE) not in sys.path:
    sys.path.insert(0, str(HERE))
import mock_process  # noqa: E402

ROOT = HERE.parent.parent
GOLDEN = ROOT / "server" / "internal" / "assistant" / "testdata" / "readiness_scenarios"
PRESETS = ROOT / "server" / "internal" / "assistant" / "models" / "presets_builtin.json"
# Scenarios with no golden: demo is full on the mock's usual data, assistant_offline is the hub's own 503.
NO_GOLDEN = {"demo", "assistant_offline"}
# The fake hub of the Go test cannot refuse a start for an offline computer (test_offline_start_is_the_offline_machines).
START_ELSEWHERE = {"offline"}
# Loopback only, never through a proxy the shell names (docs/lessons/testing.md).
OPENER = build_opener(ProxyHandler({}))
# Contended CI runners can starve the mock hub process well past 10 s (#52641, #53364).
STARTUP_TIMEOUT_SECONDS = 30
REQUEST_TIMEOUT_SECONDS = 30
HEALTH_PROBE_TIMEOUT_SECONDS = 5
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
                    return base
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


class Hub:
    def __init__(self, **env):
        # PORT=0: the hub binds a free port itself and prints it. A port chosen here and handed over could be taken by
        # another suite of the shard in between, and the calls then reached that suite's hub with its own scenario.
        self.base = None
        self.process = None
        self._stopped = False
        # delete=False: output() reads the log by name while the hub writes it, and Windows refuses to open a
        # self-deleting NamedTemporaryFile a second time; stop() removes it (#32412).
        self.log = tempfile.NamedTemporaryFile(prefix="readiness-mock-", suffix=".log", delete=False)
        clean = {k: v for k, v in os.environ.items() if not k.startswith("MOCK_")}
        try:
            # -u: -I implies -E (ignoring PYTHONUNBUFFERED), so unbuffered stdio ensures the listen line flushes promptly.
            self.process = subprocess.Popen(
                [sys.executable, "-I", "-u", str(HERE / "mock_hub.py")],
                env=dict(clean, **env, PORT="0"),
                stdout=self.log,
                stderr=self.log,
            )
            self.wait_ready()
        except BaseException:
            # The caller never gets this object, so nothing else would stop the hub.
            self.stop()
            raise

    def wait_ready(self, timeout=STARTUP_TIMEOUT_SECONDS):
        self.base = _wait_for_ready(self.process, self.log.name, timeout=timeout)

    def output(self):
        return _read_log(self.log.name)

    def stop(self):
        if self._stopped:
            return
        self._stopped = True
        try:
            if self.process is not None:
                mock_process.stop(self.process, timeout=STOP_TIMEOUT_SECONDS)
        finally:
            self.log.close()
            mock_process.remove_log(self.log.name)

    def call(self, method, path, body=None, lang=None, timeout=REQUEST_TIMEOUT_SECONDS):
        headers = {"Content-Type": "application/json"}
        if lang:
            headers["Accept-Language"] = lang
        data = None if body is None else (body if isinstance(body, bytes) else json.dumps(body).encode())
        req = Request(self.base + path, data=data, method=method, headers=headers)
        try:
            with OPENER.open(req, timeout=timeout) as res:
                return res.status, json.load(res)
        except HTTPError as e:
            with e:
                return e.code, json.load(e)


def hub(test, **env):
    h = Hub(**env)
    test.addCleanup(h.stop)
    return h


def blank(r):
    out = dict(r, checked_at="")
    out["steps"] = [dict(s, occurrence="") if "occurrence" in s else s for s in r["steps"]]
    return out


class HubStartTests(unittest.TestCase):
    def test_a_start_that_fails_stops_the_hub_and_removes_its_log(self):
        # #32412: a start that raised after Popen left the hub running, since the caller never got the object.
        started, logs = [], []
        popen, named = subprocess.Popen, tempfile.NamedTemporaryFile

        def record_popen(*args, **kwargs):
            process = popen(*args, **kwargs)
            if "mock_hub.py" in str(process.args):  # not stop()'s taskkill on Windows
                started.append(process)
            return process

        def record_log(*args, **kwargs):
            logs.append(named(*args, **kwargs))
            return logs[-1]

        with mock.patch.object(subprocess, "Popen", record_popen), \
                mock.patch.object(tempfile, "NamedTemporaryFile", record_log), \
                mock.patch.object(Hub, "wait_ready", side_effect=RuntimeError("no port line")):
            with self.assertRaisesRegex(RuntimeError, "no port line"):
                Hub()
        self.assertEqual(len(started), 1)
        self.assertIsNotNone(started[0].returncode, "the hub outlived its failed start")
        self.assertFalse(os.path.exists(logs[0].name), "the failed start left its log behind")

    def test_parse_listen_port(self):
        self.assertEqual(_parse_listen_port("booting\nmock hub on 127.0.0.1:43210\nready\n"), 43210)
        self.assertIsNone(_parse_listen_port("mock hub on 0.0.0.0:43210\n"))
        self.assertIsNone(_parse_listen_port(""))

    def test_wait_for_ready_reports_log_on_early_exit_and_timeout(self):
        with tempfile.TemporaryDirectory() as tmp:
            log_path = Path(tmp) / "hub.log"
            log_path.write_text("fatal: bad mock config\n", encoding="utf-8")

            class ExitedProcess:
                def poll(self):
                    return 2

            with self.assertRaises(RuntimeError) as err:
                _wait_for_ready(ExitedProcess(), log_path, timeout=5, sleep=lambda _: None)
            self.assertIn("code 2", str(err.exception))
            self.assertIn("fatal: bad mock config", str(err.exception))

            log_path.write_text("still initializing\n", encoding="utf-8")
            now = [100.0]

            class RunningProcess:
                def poll(self):
                    return None

            def fake_sleep(seconds):
                now[0] += max(seconds, 1.0)

            with self.assertRaises(RuntimeError) as err:
                _wait_for_ready(RunningProcess(), log_path, timeout=2, monotonic=lambda: now[0], sleep=fake_sleep)
            self.assertIn("timed out after 2 s", str(err.exception))
            self.assertIn("still initializing", str(err.exception))

    def test_wait_for_ready_probes_loopback_and_closes_http_errors(self):
        with tempfile.TemporaryDirectory() as tmp:
            log_path = Path(tmp) / "hub.log"
            log_path.write_text("", encoding="utf-8")
            now = [0.0]
            seen = []
            http_err_body = io.BytesIO(b'{"error": "warming"}')

            class RunningProcess:
                def poll(self):
                    return None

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
                        raise HTTPError(request.full_url, 503, "Service Unavailable", {}, http_err_body)
                    return FakeResponse()

            def fake_sleep(seconds):
                now[0] += seconds
                if not log_path.read_text(encoding="utf-8"):
                    log_path.write_text("mock hub on 127.0.0.1:24680\n", encoding="utf-8")

            base = _wait_for_ready(
                RunningProcess(),
                log_path,
                timeout=30,
                opener=FakeOpener(),
                monotonic=lambda: now[0],
                sleep=fake_sleep,
            )
            self.assertEqual(base, "http://127.0.0.1:24680")
            self.assertEqual(
                seen,
                [("http://127.0.0.1:24680/api/v1/health", HEALTH_PROBE_TIMEOUT_SECONDS)] * 3,
            )
            self.assertTrue(http_err_body.closed)

    def test_hub_init_uses_unbuffered_ephemeral_port_strips_mock_env_and_cleans_up(self):
        captured = {}
        fake_process = object()
        stopped = []

        def fake_popen(cmd, env=None, stdout=None, stderr=None):
            captured["cmd"] = cmd
            captured["env"] = dict(env)
            captured["log_path"] = stdout.name
            return fake_process

        with mock.patch.dict(os.environ, {"MOCK_LEAKED_VAR": "1"}, clear=False), \
                mock.patch.object(subprocess, "Popen", side_effect=fake_popen), \
                mock.patch.object(sys.modules[__name__], "_wait_for_ready", side_effect=RuntimeError("boom")), \
                mock.patch.object(mock_process, "stop", side_effect=lambda proc, timeout=5: stopped.append((proc, timeout))):
            with self.assertRaisesRegex(RuntimeError, "boom"):
                Hub(MOCK_TASKS="1")

        self.assertEqual(captured["cmd"][:3], [sys.executable, "-I", "-u"])
        self.assertEqual(captured["env"].get("PORT"), "0")
        self.assertNotIn("MOCK_LEAKED_VAR", captured["env"])
        self.assertEqual(captured["env"].get("MOCK_TASKS"), "1")
        self.assertEqual(stopped, [(fake_process, STOP_TIMEOUT_SECONDS)])
        self.assertFalse(Path(captured["log_path"]).exists())

    def test_hub_call_bypasses_proxy_uses_resilient_timeout_and_closes_http_error(self):
        # No active proxy mappings are registered on OPENER (ProxyHandler({}) adds no *_open handlers).
        self.assertEqual([h for h in OPENER.handlers if isinstance(h, ProxyHandler) and h.proxies], [])

        h = object.__new__(Hub)
        h.base = "http://127.0.0.1:1"
        routed = []

        def fake_http_open(_handler, req):
            routed.append((req.host, req.selector))
            resp = addinfourl(io.BytesIO(b'{"ok": true}'), {}, req.full_url, code=200)
            resp.msg = "OK"
            return resp

        with mock.patch.dict(
            os.environ,
            {"HTTP_PROXY": "http://127.0.0.1:9", "http_proxy": "http://127.0.0.1:9", "NO_PROXY": "", "no_proxy": ""},
            clear=False,
        ), mock.patch.object(HTTPHandler, "http_open", fake_http_open):
            self.assertEqual(h.call("GET", "/api/v1/health"), (200, {"ok": True}))
        self.assertEqual(routed, [("127.0.0.1:1", "/api/v1/health")])

        seen = []
        body = io.BytesIO(b'{"code": "invalid"}')
        err = HTTPError(h.base + "/api/v1/test", 400, "Bad Request", {}, body)

        def fake_open(req, timeout=None):
            seen.append((req.get_method(), req.full_url, req.get_header("Accept-language"), timeout))
            raise err

        with mock.patch.object(OPENER, "open", side_effect=fake_open):
            status, payload = h.call("POST", "/api/v1/test", {"a": 1}, lang="en")
        self.assertEqual((status, payload), (400, {"code": "invalid"}))
        self.assertTrue(body.closed)
        self.assertEqual(seen, [("POST", "http://127.0.0.1:1/api/v1/test", "en", REQUEST_TIMEOUT_SECONDS)])


class ScenarioGoldenTests(unittest.TestCase):
    def test_every_scenario_has_its_golden(self):
        import sys
        sys.path.insert(0, str(HERE))
        import readiness_mock
        names = set(readiness_mock.SCENARIOS) - NO_GOLDEN
        self.assertEqual(names, {p.stem for p in GOLDEN.glob("*.json")})

    def test_scenarios_match_the_hub(self):
        for path in sorted(GOLDEN.glob("*.json")):
            want = json.loads(path.read_text(encoding="utf-8"))
            with self.subTest(scenario=path.stem):
                h = Hub(MOCK_READINESS=path.stem)
                try:
                    for lang in ("zh-Hans", "en", "ja"):
                        status, got = h.call("GET", "/api/v1/assistant/readiness", lang=lang)
                        self.assertEqual(status, 200)
                        self.assertTrue(got.pop("checked_at").endswith("Z"))
                        self.assertEqual(blank(got), want[lang], lang)
                    for key, lang in (("start", None), ("start.en", "en")):
                        status, body = h.call("POST", "/api/v1/assistant/conversations", {"prompt": "你好", "main": True}, lang)
                        if key in want:
                            self.assertEqual({"status": status, "body": body}, want[key], key)
                        elif path.stem not in START_ELSEWHERE:
                            self.assertEqual(status, 200, body)  # it starts (the turn fails afterwards)
                    status, warm = h.call("POST", "/api/v1/assistant/warm", {})
                    self.assertEqual((status, warm["ok"], blank(warm["readiness"])), (200, True, want["zh-Hans"]))
                finally:
                    h.stop()


class ReadinessMockTests(unittest.TestCase):
    def test_features(self):
        h = hub(self, MOCK_READINESS="zero")
        _, health = h.call("GET", "/api/v1/health")
        for f in ("assistant_readiness", "machines_add", "machine_trust", "builtin_presets"):
            self.assertIn(f, health["features"])
        _, plain = hub(self).call("GET", "/api/v1/health")
        self.assertNotIn("assistant_readiness", plain["features"])
        self.assertNotIn("builtin_presets", plain["features"])

    def test_presets_are_the_servers(self):
        raw = json.loads(PRESETS.read_text(encoding="utf-8"))
        h = hub(self, MOCK_BUILTIN_PRESETS="1")
        _, health = h.call("GET", "/api/v1/health")
        self.assertIn("builtin_presets", health["features"])
        self.assertNotIn("assistant_readiness", health["features"])
        _, zh = h.call("GET", "/api/v1/launchers/presets")
        _, en = h.call("GET", "/api/v1/launchers/presets", lang="en-US")
        builtin = [p for p in zh["presets"] if p["plugin"] == "builtin"]
        self.assertEqual(sorted(p["id"] for p in builtin), sorted(p["id"] for p in raw))
        # Chinese first lists the vendors one opens from China; others list the international ones first.
        self.assertEqual([p["id"] for p in builtin][:2], ["builtin/deepseek", "builtin/kimi"])
        self.assertEqual(en["presets"][0]["id"], "builtin/anthropic")
        glm = next(p for p in builtin if p["id"] == "builtin/glm")
        src = next(p for p in raw if p["id"] == "builtin/glm")
        self.assertEqual(glm["display_name"], "智谱 GLM")
        self.assertNotIn("region", glm)
        for k in ("name", "kind", "api", "base_url", "auth", "model", "small_model", "models", "signup_url"):
            self.assertEqual(glm[k], src[k], k)
        self.assertTrue(glm["description"])
        # The plugins' come after the built-in ones.
        self.assertEqual([p["plugin"] for p in zh["presets"]][len(builtin):], ["example-gateway", "example-gateway"])

    def test_region_blocked_key_test(self):
        # A key with "region" in it is Anthropic refusing the network's region (#4482), in the hub's words.
        h = hub(self, MOCK_BUILTIN_PRESETS="1", MOCK_PROVIDERS="1")
        _, zh = h.call("POST", "/api/v1/launchers/test", {"preset": "builtin/anthropic", "api_key": "sk-region-1"})
        self.assertEqual((zh["ok"], zh["code"]), (False, "region_blocked"))
        self.assertIn("DeepSeek、", zh["error"])
        self.assertNotIn("国际版", zh["error"])
        _, en = h.call("POST", "/api/v1/launchers/test", {"preset": "builtin/anthropic", "api_key": "sk-region-1"}, lang="en")
        self.assertIn("region", en["error"])
        _, plain = h.call("POST", "/api/v1/launchers/test", {"preset": "builtin/anthropic", "api_key": "sk-good-1"})
        self.assertNotIn("code", plain)

    def test_offline_start_is_the_offline_machines(self):
        h = hub(self, MOCK_READINESS="offline")
        status, body = h.call("POST", "/api/v1/assistant/conversations", {"prompt": "你好", "main": True})
        self.assertEqual((status, body["code"], body["retryable"], body["delivered"]), (503, "node_unreachable", True, "none"))
        _, machines = h.call("GET", "/api/v1/machines")
        self.assertEqual([(m["id"], m["online"], m["error_code"]) for m in machines["machines"]], [("mbp", False, "link_offline")])

    def test_pending_computer(self):
        h = hub(self, MOCK_READINESS="pending", MOCK_ADD_COMPUTER_JOIN="0")
        _, machines = h.call("GET", "/api/v1/machines")
        self.assertEqual([(m["id"], m["trust"]) for m in machines["machines"]], [("mbp", "pending")])
        status, body = h.call("POST", "/api/v1/sessions", {"machine_id": "mbp", "cwd": "/Users/me"})
        self.assertEqual((status, body["code"], body["error"]), (409, "machine_pending", "这台电脑还没确认是你的，确认后才能在上面开 Agent"))
        _, r = h.call("GET", "/api/v1/assistant/readiness?probe=1")
        self.assertEqual(r["machine"], {"id": "mbp", "name": machines["machines"][0]["name"]})
        self.assertEqual((r["steps"][0]["state"], r["steps"][0]["code"], r["steps"][0]["machine"],
                          r["steps"][0]["action"]["id"], r["ready"]),
                         ("todo", "machine_pending", "mbp", "confirm_computer", False))
        self.assertNotIn("probe", r)
        self.assertEqual([s["state"] for s in r["steps"][1:]], ["unknown"] * 3)
        status, body = h.call("POST", "/api/v1/assistant/conversations", {"prompt": "Hello", "main": True})
        self.assertEqual((status, body["code"], body["action"], body["delivered"], body["machine_name"]),
                         (409, "machine_pending", "confirm_computer", "none", r["machine"]["name"]))
        # Confirmed: it is the main conversation's computer, and the readiness says so.
        self.assertEqual(h.call("POST", "/api/v1/machines/mbp/confirm", {}), (200, {"ok": True}))
        _, r = h.call("GET", "/api/v1/assistant/readiness")
        self.assertEqual((r["machine"]["id"], r["steps"][0]["state"], r["mode"], r["next"]), ("mbp", "ok", "full", "model"))
        status, _ = h.call("POST", "/api/v1/assistant/conversations", {"prompt": "你好", "main": True})
        self.assertEqual(status, 200)

    def test_zero_then_add_a_computer(self):
        h = hub(self, MOCK_READINESS="zero", MOCK_ADD_COMPUTER_JOIN="0.3")
        status, code = h.call("POST", "/api/v1/auth/pair-codes", {"add": {"name": "办公室的电脑", "os": "linux"}})
        self.assertEqual((status, code["trust"]), (200, "pending"))
        deadline = time.monotonic() + 15
        while True:
            _, listed = h.call("GET", "/api/v1/machines")
            joined = next((m for m in listed["machines"] if m["id"] == code["machine"]), None)
            if joined and joined.get("online"):
                break
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                self.fail(f"added computer {code['machine']} did not join within 15 s: {joined}")
            time.sleep(min(0.1, remaining))
        _, r = h.call("GET", "/api/v1/assistant/readiness")
        self.assertEqual((r["steps"][0]["code"], r["steps"][0]["machine"]), ("machine_pending", code["machine"]))
        h.call("POST", "/api/v1/machines/%s/confirm" % code["machine"], {})
        _, r = h.call("GET", "/api/v1/assistant/readiness")
        self.assertEqual((r["machine"]["name"], r["steps"][0]["state"]), ("办公室的电脑", "ok"))

    def test_dismiss(self):
        h = hub(self, MOCK_READINESS="zero")
        self.assertEqual(h.call("POST", "/api/v1/assistant/readiness/dismiss", b""), (200, {"ok": True}))
        self.assertTrue(h.call("GET", "/api/v1/assistant/readiness")[1]["dismissed"])
        h.call("POST", "/api/v1/assistant/readiness/dismiss", {"dismissed": False})
        self.assertFalse(h.call("GET", "/api/v1/assistant/readiness")[1]["dismissed"])
        self.assertEqual(h.call("POST", "/api/v1/assistant/readiness/dismiss", b"{")[0], 400)

    def test_probe(self):
        h = hub(self, MOCK_READINESS="unverified")
        _, r = h.call("GET", "/api/v1/assistant/readiness?probe=1")
        self.assertEqual((r["probe"]["ok"], r["steps"][2]["state"]), (True, "ok"))
        _, r = h.call("GET", "/api/v1/assistant/readiness")
        self.assertNotIn("probe", r)
        self.assertEqual(r["steps"][2]["state"], "ok")  # what the probe found is kept
        _, r = hub(self, MOCK_READINESS="bad_key").call("GET", "/api/v1/assistant/readiness?probe=1")
        self.assertEqual((r["probe"]["ok"], r["steps"][2]["code"]), (False, "auth_failed"))
        _, r = hub(self, MOCK_READINESS="offline").call("GET", "/api/v1/assistant/readiness?probe=1")
        self.assertNotIn("probe", r)  # no computer to run it on

    def test_main_conversation_turn_error(self):
        h = hub(self, MOCK_READINESS="not_logged_in")
        _, a = h.call("GET", "/api/v1/assistant")
        main = next(c for c in a["conversations"] if c["session_id"] == a["main"])
        self.assertEqual((main["machine_id"], main["turn_error_code"], main["turn_error_kind"]), ("mbp", "not_logged_in", "user"))

    def test_start_error_override(self):
        for code, status in (("machine_pending", 409), ("no_machine", 409), ("node_outdated", 409), ("assistant_offline", 503)):
            with self.subTest(code=code):
                h = Hub(MOCK_READINESS="full", MOCK_START_ERROR=code)
                try:
                    got, body = h.call("POST", "/api/v1/assistant/conversations", {"prompt": "你好", "main": True})
                    self.assertEqual((got, body["code"]), (status, code))
                    if code == "machine_pending":
                        self.assertEqual((body["action"], body["machine_name"], body["error"]),
                                         ("confirm_computer", "小林的 MacBook", "这台电脑还没确认是你的。"))
                    if code == "node_outdated":
                        self.assertNotIn("action", body)
                finally:
                    h.stop()

    def test_assistant_offline(self):
        h = hub(self, MOCK_READINESS="assistant_offline")
        for method, path in (("GET", "/api/v1/assistant/readiness"), ("POST", "/api/v1/assistant/warm"),
                             ("POST", "/api/v1/assistant/conversations")):
            status, body = h.call(method, path, None if method == "GET" else {}, lang="en")
            self.assertEqual((status, body["code"]), (503, "assistant_offline"), path)
            self.assertEqual(body["error"], "Can’t reach the assistant right now. Try again later")

    def test_bad_scenario_names(self):
        for env in ({"MOCK_READINESS": "nope"}, {"MOCK_READINESS": "zero", "MOCK_START_ERROR": "nope"}):
            with self.assertRaises(RuntimeError):
                Hub(**env)


if __name__ == "__main__":
    unittest.main()
