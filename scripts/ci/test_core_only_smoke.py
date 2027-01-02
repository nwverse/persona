import importlib.util
import io
import json
from pathlib import Path
import tempfile
import unittest
import urllib.error
import urllib.request
from unittest.mock import MagicMock, patch

ROOT = Path(__file__).resolve().parents[2]
CI_DIR = ROOT / "scripts" / "ci"


def _load(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


smoke = _load("core_only_smoke_for_test", CI_DIR / "core-only-smoke.py")
module_e2e = _load("module_e2e_for_test", CI_DIR / "module-e2e.py")


class CoreOnlySmokeDiscoveryTests(unittest.TestCase):
    def test_module_extensions_finds_standard_programs(self):
        extensions = smoke.module_extensions()
        self.assertNotIn("imessage", extensions)
        self.assertNotIn("mail", extensions)
        self.assertNotIn("volc", extensions)

    def test_module_connectors_is_empty_after_standard_retirements(self):
        self.assertEqual(smoke.module_connectors(), {})

    def test_retired_mail_metadata_announces_feature_without_builtin_program(self):
        for present in (True, False):
            ids = ["mail"] if present else []
            features = {"modules", "module.mail"} if present else {"modules"}
            with self.subTest(present=present), patch.object(smoke, "observe", return_value=(features, [], [])), \
                    patch.object(smoke, "http") as http:
                smoke.expect("", "token", ids, ids, [] if present else ["mail"], {},
                             smoke.module_connectors(), smoke.module_extensions())
                http.assert_not_called()

    def test_unclaimed_health_must_not_announce_its_flag(self):
        def expect(features, loaded, present, absent):
            with patch.object(smoke, "observe", return_value=(features, [], [])):
                smoke.expect("", "token", loaded, present, absent, {}, {}, {})

        ids = ["captures", "health"]
        expect({"modules", "module.captures"}, ids, ids, [])
        expect({"modules", "module.captures"}, ["captures"], ["captures"], ["health"])
        with self.assertRaisesRegex(smoke.Failed, "module.health present"):
            expect({"modules", "module.captures", "module.health"}, ids, ids, [])
        with self.assertRaisesRegex(smoke.Failed, "module.captures missing"):
            expect({"modules"}, ids, ids, [])

    def test_module_ids_match_all_builtin_kernel_modules(self):
        ids = set(smoke.module_ids())
        self.assertIn("imessage", ids)
        self.assertIn("github", ids)
        self.assertIn("volc", ids)
        default_on = ids - set(smoke.opt_in_ids())
        self.assertEqual(
            default_on,
            {
                "captures",
                "computer-use",
                "engines-extra",
                "front-lane",
                "github",
                "imessage",
                "lark",
                "mail",
                "message-reactions",
                "phone-extra",
                "screen-share",
                "voice",
                "volc",
            },
        )
        self.assertEqual(
            set(smoke.opt_in_ids()),
            {
                "execution-pools",
                "external-review",
                "health",
                "personal-todos",
                "recording",
                "task-workspace",
            },
        )

    def test_module_e2e_server_checks_assert_manager_loaded_for_imessage(self):
        class FakeHub:
            checkout = ROOT

            def features(self):
                return {"modules", "module.imessage"}

            def request(self, method, path, body=None):
                if path == "/api/v1/managers":
                    return 200, "{}"
                if path == "/api/v1/extensions":
                    return 200, json.dumps({"extensions": []})
                if path == "/api/v1/connectors?all=1":
                    return 200, json.dumps({"connectors": []})
                return 404, ""

        rep = module_e2e.Report()
        module_e2e.server_checks(rep, "on", FakeHub(), ["imessage"], {"imessage": True}, "github, imessage, voice")
        checks = [row["check"] for row in rep.lines if row["module"] == "imessage"]
        self.assertTrue(
            any("the manager loads the module" in label for label in checks),
            f"expected manager loaded assertion for imessage, got: {checks}",
        )
        self.assertTrue(all(row["ok"] for row in rep.lines), f"unexpected failure rows: {rep.lines}")

    def test_module_e2e_core_only_default_list_includes_imessage(self):
        compiled = [*smoke.module_ids(), *(name for name, row in module_e2e.SERVER.items() if row.get("hot_alias"))]
        self.assertIn("imessage", compiled)
        self.assertIn("volc", compiled)

    def test_module_e2e_health_reflects_retired_builtin_module(self):
        self.assertEqual(module_e2e.SERVER["health"], {})
        self.assertNotIn("health", module_e2e.WEB)

    def test_standard_modules_rejects_unparsed_register_standard_call(self):
        with tempfile.TemporaryDirectory() as work:
            server = Path(work)
            all_dir = server / "internal/modules/all"
            all_dir.mkdir(parents=True)
            (all_dir / "broken.go").write_text(
                "//go:build !persona_without_broken && !persona_core_only\n"
                "package all\n"
                "func init() { builtinext.RegisterStandard(otherDescriptor()) }\n"
            )
            with self.assertRaises(smoke.Failed):
                smoke.module_extensions(server)

    def test_opt_in_ids_combines_modapi_and_settings_and_rejects_unresolvable_entries(self):
        with tempfile.TemporaryDirectory() as work:
            server = Path(work)
            (server / "internal/modapi").mkdir(parents=True)
            (server / "internal/assistant/settings").mkdir(parents=True)
            (server / "internal/modules/all").mkdir(parents=True)
            (server / "internal/modapi/modapi.go").write_text(
                'package modapi\nfunc OptInModules() []string { return []string{"health"} }\n',
                encoding="utf-8",
            )
            (server / "internal/modules/all/externalreview.go").write_text(
                "//go:build !persona_without_external_review && !persona_core_only\n"
                "package all\nfunc init() { modules = append(modules, externalReviewMetadata{}) }\n",
                encoding="utf-8",
            )
            (server / "internal/assistant/settings/module_switch.go").write_text(
                'package settings\nconst (\n\tweeklyAlias = "weekly-review"\n\texternalReviewID = "external-review"\n)\n'
                "func ModuleOptIns(extra []string) []string {\n"
                "\tout := append([]string{weeklyAlias, externalReviewID}, modapi.OptInModules()...)\n"
                "\treturn out\n}\n",
                encoding="utf-8",
            )
            self.assertEqual(smoke.opt_in_ids(server), ["external-review", "health"])

            (server / "internal/assistant/settings/module_switch.go").write_text(
                "package settings\n"
                "func ModuleOptIns(extra []string) []string {\n"
                "\tout := append([]string{unknownHelper()}, modapi.OptInModules()...)\n"
                "\treturn out\n}\n",
                encoding="utf-8",
            )
            with self.assertRaises(smoke.Failed):
                smoke.opt_in_ids(server)

    def test_opt_in_ids_parses_legacy_alias_loop_and_rejects_unresolvable_append(self):
        # Verify against real repo modapi.ExtensionAliases() which carries nested []string{...} literals.
        self.assertEqual(smoke._legacy_opt_in_alias_ids(), {"weekly-review", "cache-monitor"})
        self.assertEqual(smoke._settings_opt_in_ids(), {"weekly-review", "cache-monitor", "external-review"})

        with tempfile.TemporaryDirectory() as work:
            server = Path(work)
            (server / "internal/modapi").mkdir(parents=True)
            (server / "internal/assistant/settings").mkdir(parents=True)
            (server / "internal/modules/all").mkdir(parents=True)
            (server / "internal/modapi/modapi.go").write_text(
                'package modapi\n'
                'func OptInModules() []string { return []string{"health"} }\n'
                'func ExtensionAliases() []ExtensionModule {\n'
                '\treturn []ExtensionModule{\n'
                '\t\t{ID: "weekly-review", Contributions: []string{"ui/reviews"}, RequiresHTTP: true, LegacyOptIn: true},\n'
                '\t\t{ID: "briefing", Contributions: []string{"api/briefing"}, RequiresHTTP: true},\n'
                '\t}\n'
                '}\n',
                encoding="utf-8",
            )
            (server / "internal/modules/all/externalreview.go").write_text(
                "//go:build !persona_without_external_review && !persona_core_only\n"
                "package all\nfunc init() { modules = append(modules, externalReviewMetadata{}) }\n",
                encoding="utf-8",
            )
            (server / "internal/modules/all/weeklyreview.go").write_text(
                "//go:build !persona_without_weekly_review && !persona_core_only\n"
                "package all\nfunc init() { modules = append(modules, weeklyReviewMetadata{}) }\n",
                encoding="utf-8",
            )
            (server / "internal/assistant/settings/module_switch.go").write_text(
                'package settings\nconst externalReviewID = "external-review"\n'
                "func ModuleOptIns(extra []string) []string {\n"
                "\tvar legacy []string\n"
                "\tfor _, alias := range modapi.ExtensionAliases() {\n"
                "\t\tif alias.LegacyOptIn {\n"
                "\t\t\tlegacy = append(legacy, string(alias.ID))\n"
                "\t\t}\n"
                "\t}\n"
                "\tlegacy = append(legacy, externalReviewID)\n"
                "\tout := append(legacy, modapi.OptInModules()...)\n"
                "\treturn out\n}\n",
                encoding="utf-8",
            )
            self.assertEqual(smoke.opt_in_ids(server), ["external-review", "health", "weekly-review"])

            (server / "internal/assistant/settings/module_switch.go").write_text(
                "package settings\n"
                "func ModuleOptIns(extra []string) []string {\n"
                "\tvar legacy []string\n"
                "\tlegacy = append(legacy, unknownHelper())\n"
                "\tout := append(legacy, modapi.OptInModules()...)\n"
                "\treturn out\n}\n",
                encoding="utf-8",
            )
            with self.assertRaises(smoke.Failed):
                smoke.opt_in_ids(server)

    def test_postgres_readiness_retries_transient_docker_exec_timeout(self):
        calls = []

        def fake_run(args, timeout, **kw):
            calls.append((list(args), timeout))
            if args[1] == "run":
                return MagicMock(returncode=0, stdout="cid\n", stderr="")
            if args[1] == "port":
                return MagicMock(returncode=0, stdout="127.0.0.1:54321\n", stderr="")
            if "pg_isready" in args and sum("pg_isready" in c[0] for c in calls) == 1:
                raise smoke.TimedOut("docker exec test-pg")
            return MagicMock(returncode=0, stdout="1\n", stderr="")

        with patch.object(smoke, "run", side_effect=fake_run), patch.object(smoke.time, "sleep"):
            url = smoke.postgres("test-pg")

        self.assertEqual(url, "postgres://persona:smoke-only@127.0.0.1:54321/persona?sslmode=disable")
        self.assertEqual(sum("pg_isready" in c[0] for c in calls), 2)
        self.assertEqual(sum("psql" in c[0] for c in calls), 1)

    def test_postgres_readiness_caps_probe_timeout_and_retries_until_ready(self):
        self.assertGreaterEqual(smoke.POSTGRES_READY_TIMEOUT, 150)
        self.assertEqual(smoke.POSTGRES_PROBE_TIMEOUT, 20)
        now = [100.0]
        sleeps = []
        calls = []

        def fake_monotonic():
            return now[0]

        def fake_sleep(seconds):
            sleeps.append(seconds)
            now[0] += seconds

        def fake_run(args, timeout, **kw):
            calls.append((list(args), timeout))
            if args[1] == "run":
                return MagicMock(returncode=0, stdout="cid\n", stderr="")
            if "pg_isready" in args:
                attempt = sum("pg_isready" in c[0] for c in calls)
                if attempt == 1:
                    now[0] += 18.0
                    raise smoke.TimedOut("docker exec test-pg")
                now[0] += 128.5
                return MagicMock(returncode=0, stdout="", stderr="")
            if args[1] == "port":
                return MagicMock(returncode=0, stdout="127.0.0.1:54321\n", stderr="")
            if "psql" in args:
                attempt = sum("psql" in c[0] for c in calls)
                if attempt == 1:
                    now[0] += 1.45
                    return MagicMock(returncode=2, stdout="", stderr="psql: starting up")
                return MagicMock(returncode=0, stdout="1\n", stderr="")
            raise AssertionError(f"unexpected command: {args}")

        with patch.object(smoke, "run", side_effect=fake_run), \
                patch.object(smoke.time, "monotonic", side_effect=fake_monotonic), \
                patch.object(smoke.time, "sleep", side_effect=fake_sleep):
            url = smoke.postgres("test-pg")

        self.assertEqual(url, "postgres://persona:smoke-only@127.0.0.1:54321/persona?sslmode=disable")
        pg_isready_timeouts = [t for a, t in calls if "pg_isready" in a]
        psql_timeouts = [t for a, t in calls if "psql" in a]
        self.assertEqual(pg_isready_timeouts, [20, 20])
        self.assertEqual(psql_timeouts, [2.5, 0.1])
        self.assertEqual(sleeps, [1, 1])

    def test_postgres_and_wait_for_propagate_overall_timeout_immediately(self):
        with self.subTest("overall timeout during pg_isready probe"):
            calls = []

            def fake_run(args, timeout, **kw):
                calls.append(list(args))
                if args[1] == "run":
                    return MagicMock(returncode=0, stdout="cid\n", stderr="")
                if "pg_isready" in args:
                    raise smoke.OverallTimedOut("overall alarm")
                raise AssertionError(f"unexpected command after OverallTimedOut: {args}")

            with patch.object(smoke, "run", side_effect=fake_run), patch.object(smoke.time, "sleep") as sleep:
                with self.assertRaises(smoke.OverallTimedOut):
                    smoke.postgres("test-pg")
            sleep.assert_not_called()
            self.assertEqual(sum("logs" in c for c in calls), 0)

        with self.subTest("overall timeout during docker logs diagnostics"):
            now = [0.0]

            def fake_monotonic():
                return now[0]

            def fake_run(args, timeout, **kw):
                if args[1] == "run":
                    return MagicMock(returncode=0, stdout="cid\n", stderr="")
                if "pg_isready" in args:
                    now[0] += 15.0
                    raise smoke.TimedOut("docker exec test-pg")
                if args[1] == "logs":
                    raise smoke.OverallTimedOut("overall alarm during logs")
                raise AssertionError(f"unexpected command: {args}")

            with patch.object(smoke, "run", side_effect=fake_run), \
                    patch.object(smoke.time, "monotonic", side_effect=fake_monotonic), \
                    patch.object(smoke.time, "sleep"):
                with self.assertRaises(smoke.OverallTimedOut):
                    smoke.postgres("test-pg", ready_timeout=10, probe_timeout=5)

        with self.subTest("wait_for propagates OverallTimedOut and retries transient TimedOut"):
            now = [0.0]
            attempts = [0]

            def probe_transient():
                attempts[0] += 1
                if attempts[0] == 1:
                    raise smoke.TimedOut("transient probe")
                return True

            with patch.object(smoke.time, "monotonic", side_effect=lambda: now[0]), \
                    patch.object(smoke.time, "sleep", side_effect=lambda s: now.__setitem__(0, now[0] + s)):
                smoke.wait_for("transient", 10, probe_transient)
            self.assertEqual(attempts[0], 2)

            def probe_overall():
                raise smoke.OverallTimedOut("overall alarm in wait_for")

            with patch.object(smoke.time, "sleep") as sleep:
                with self.assertRaises(smoke.OverallTimedOut):
                    smoke.wait_for("overall", 10, probe_overall)
            sleep.assert_not_called()

        with self.subTest("schedule-sample wait raises OverallTimedOut once overall budget expires"):
            schedule_sample = _load("schedule_sample_for_test", CI_DIR / "schedule-sample.py")
            runner = object.__new__(schedule_sample.ScheduleE2E)
            runner.deadline = 100.0
            with patch.object(schedule_sample.time, "monotonic", return_value=100.0), \
                    patch.object(schedule_sample.time, "sleep") as sleep:
                with self.assertRaises(schedule_sample.OverallTimedOut):
                    runner.wait("hub health", 30, lambda: False)
            sleep.assert_not_called()

    def test_postgres_expiry_diagnostics_and_loopback_http(self):
        for logs_timeout in (False, True):
            with self.subTest(logs_timeout=logs_timeout):
                now = [50.0]
                calls = []

                def fake_monotonic():
                    return now[0]

                def fake_sleep(seconds):
                    now[0] += seconds

                def fake_run(args, timeout, **kw):
                    calls.append((list(args), timeout))
                    if args[1] == "run":
                        return MagicMock(returncode=0, stdout="cid\n", stderr="")
                    if "pg_isready" in args:
                        return MagicMock(returncode=0, stdout="", stderr="")
                    if args[1] == "port":
                        return MagicMock(returncode=0, stdout="127.0.0.1:54321\n", stderr="")
                    if "psql" in args:
                        attempt = sum("psql" in c[0] for c in calls)
                        if attempt == 1:
                            now[0] += 6.0
                            raise smoke.TimedOut("docker exec test-pg")
                        now[0] += 3.0
                        return MagicMock(returncode=2, stdout="", stderr="FATAL: database system is starting up")
                    if args[1] == "logs":
                        if logs_timeout:
                            raise smoke.TimedOut("docker logs test-pg")
                        return MagicMock(returncode=0, stdout="", stderr="LOG: database system is starting up\n")
                    raise AssertionError(f"unexpected command: {args}")

                with patch.object(smoke, "run", side_effect=fake_run), \
                        patch.object(smoke.time, "monotonic", side_effect=fake_monotonic), \
                        patch.object(smoke.time, "sleep", side_effect=fake_sleep):
                    with self.assertRaises(smoke.TimedOut) as ctx:
                        smoke.postgres("test-pg", ready_timeout=10, probe_timeout=8)

                msg = str(ctx.exception)
                self.assertIn("Postgres readiness (psql timed out after 10s", msg)
                self.assertIn("probe_timeouts=1", msg)
                self.assertIn("last_exit=2", msg)
                self.assertIn("FATAL: database system is starting up", msg)
                self.assertIn("docker logs --tail 50 test-pg:", msg)
                if logs_timeout:
                    self.assertIn("<docker logs unavailable: docker logs test-pg>", msg)
                else:
                    self.assertIn("LOG: database system is starting up", msg)
                psql_timeouts = [t for a, t in calls if "psql" in a]
                self.assertEqual(psql_timeouts, [8, 3.0])
                log_calls = [a for a, _ in calls if a[1] == "logs"]
                self.assertEqual(log_calls, [[smoke.DOCKER, "logs", "--tail", "50", "test-pg"]])

        with self.subTest("loopback opener bypasses env proxies and closes HTTPError"):
            proxy_handlers = [h for h in smoke._LOOPBACK_OPENER.handlers if isinstance(h, urllib.request.ProxyHandler)]
            self.assertTrue(all(not h.proxies for h in proxy_handlers))
            with patch.dict("os.environ", {"http_proxy": "http://127.0.0.1:9", "HTTP_PROXY": "http://127.0.0.1:9"}):
                fresh_opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
                fresh_proxy_handlers = [h for h in fresh_opener.handlers if isinstance(h, urllib.request.ProxyHandler)]
                self.assertTrue(all(not h.proxies for h in fresh_proxy_handlers))
            self.assertTrue(smoke._is_loopback_url("http://127.0.0.1:18660/api/v1/health"))
            self.assertTrue(smoke._is_loopback_url("http://localhost:18660/api/v1/health"))
            self.assertFalse(smoke._is_loopback_url("http://example.com/api/v1/health"))

            err_fp = io.BytesIO(b"not found")
            err = urllib.error.HTTPError("http://127.0.0.1:18660/missing", 404, "Not Found", {}, err_fp)
            with patch.object(smoke._LOOPBACK_OPENER, "open", side_effect=err):
                status, body = smoke.http("http://127.0.0.1:18660/missing")
            self.assertEqual((status, body), (404, "not found"))
            self.assertTrue(err_fp.closed)


class ScheduleSampleTimeoutTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.schedule_sample = _load("schedule_sample_timeout_test", CI_DIR / "schedule-sample.py")

    def _new_runner(self, deadline):
        runner = object.__new__(self.schedule_sample.ScheduleE2E)
        runner.deadline = deadline
        runner.container = "test-pg"
        runner.env = {"HOME": "/tmp/fake-home"}
        runner.bindir = Path("/tmp/fake-bin")
        runner.work = Path("/tmp/fake-work")
        return runner

    def test_wait_retries_transient_timeout_and_propagates_overall_and_failed(self):
        mod = self.schedule_sample

        with self.subTest("retries transient probe TimedOut until success"):
            runner = self._new_runner(deadline=200.0)
            now = [100.0]
            sleeps = []
            attempts = [0]

            def probe():
                attempts[0] += 1
                if attempts[0] < 3:
                    now[0] += 1.0
                    raise mod.TimedOut(f"psql attempt {attempts[0]} timed out")
                return True

            with patch.object(mod.time, "monotonic", side_effect=lambda: now[0]), \
                    patch.object(mod.time, "sleep", side_effect=lambda s: (sleeps.append(s), now.__setitem__(0, now[0] + s))):
                runner.wait("rows deleted", 10.0, probe, interval=0.25)
            self.assertEqual(attempts[0], 3)
            self.assertEqual(sleeps, [0.25, 0.25])

        with self.subTest("records probe timeout count and last error on wait deadline expiry"):
            runner = self._new_runner(deadline=200.0)
            now = [100.0]
            sleeps = []
            attempts = [0]

            def probe():
                attempts[0] += 1
                now[0] += 4.5
                raise mod.TimedOut(f"psql timed out #{attempts[0]}")

            with patch.object(mod.time, "monotonic", side_effect=lambda: now[0]), \
                    patch.object(mod.time, "sleep", side_effect=lambda s: (sleeps.append(s), now.__setitem__(0, now[0] + s))):
                with self.assertRaises(mod.TimedOut) as ctx:
                    runner.wait("rows deleted", 10.0, probe, interval=0.25)
            self.assertNotIsInstance(ctx.exception, mod.OverallTimedOut)
            self.assertEqual(attempts[0], 3)
            self.assertEqual(sleeps, [0.25, 0.25])
            msg = str(ctx.exception)
            self.assertIn("rows deleted", msg)
            self.assertIn("3 probe timeouts", msg)
            self.assertIn("last error: psql timed out #3", msg)

        with self.subTest("propagates OverallTimedOut and Failed immediately without sleeping"):
            for exc_cls, label in ((mod.OverallTimedOut, "overall"), (mod.Failed, "failed")):
                runner = self._new_runner(deadline=200.0)
                with patch.object(mod.time, "monotonic", return_value=100.0), \
                        patch.object(mod.time, "sleep") as sleep:
                    with self.assertRaises(exc_cls):
                        runner.wait(label, 10.0, lambda: (_ for _ in ()).throw(exc_cls(label)))
                sleep.assert_not_called()

        with self.subTest("raises OverallTimedOut when overall deadline expires during wait"):
            runner = self._new_runner(deadline=105.0)
            now = [100.0]

            def probe():
                now[0] += 5.0
                raise mod.TimedOut("slow probe")

            with patch.object(mod.time, "monotonic", side_effect=lambda: now[0]), \
                    patch.object(mod.time, "sleep") as sleep:
                with self.assertRaises(mod.OverallTimedOut) as ctx:
                    runner.wait("rows deleted", 30.0, probe, interval=0.25)
            sleep.assert_not_called()
            self.assertIn("1 probe timeouts", str(ctx.exception))
            self.assertIn("slow probe", str(ctx.exception))

    def test_psql_caps_timeout_to_remaining_budget_and_enriches_timeout_error(self):
        mod = self.schedule_sample
        self.assertGreaterEqual(mod.PSQL_TIMEOUT, 60)
        stmt = "SELECT   count(*)\nFROM extension_schedules WHERE extension='reminders'"

        for logs_timeout in (False, True):
            with self.subTest(logs_timeout=logs_timeout):
                runner = self._new_runner(deadline=125.0)
                now = [100.0]
                calls = []

                def fake_run(args, timeout, **kw):
                    calls.append((list(args), timeout))
                    if args[1] == "exec":
                        now[0] += 20.0
                        raise mod.TimedOut("docker exec test-pg")
                    if args[1] == "logs":
                        if logs_timeout:
                            raise mod.TimedOut("docker logs test-pg")
                        return MagicMock(returncode=0, stdout="", stderr="LOG: checkpoint starting: time\n")
                    raise AssertionError(f"unexpected command: {args}")

                with patch.object(mod.smoke, "run", side_effect=fake_run), \
                        patch.object(mod.time, "monotonic", side_effect=lambda: now[0]):
                    with self.assertRaises(mod.TimedOut) as ctx:
                        runner.psql(stmt, "persona_manager", scalar=True)

                self.assertNotIsInstance(ctx.exception, mod.OverallTimedOut)
                self.assertEqual(len(calls), 2)
                self.assertEqual(calls[0][1], 25.0)
                self.assertEqual(calls[1], ([mod.DOCKER, "logs", "--tail", "50", "test-pg"], 5.0))
                msg = str(ctx.exception)
                self.assertIn("psql on persona_manager timed out after 25.0s:", msg)
                self.assertIn("SELECT count(*) FROM extension_schedules WHERE extension='reminders'", msg)
                self.assertIn("docker logs --tail 50 test-pg:", msg)
                if logs_timeout:
                    self.assertIn("<docker logs unavailable: docker logs test-pg>", msg)
                else:
                    self.assertIn("LOG: checkpoint starting: time", msg)

    def test_docker_and_psql_raise_overall_timeout_when_budget_exhausted(self):
        mod = self.schedule_sample

        with self.subTest("docker raises OverallTimedOut before invoking smoke.run when deadline expired"):
            runner = self._new_runner(deadline=100.0)
            with patch.object(mod.time, "monotonic", return_value=100.0), \
                    patch.object(mod.smoke, "run") as run_mock:
                with self.assertRaises(mod.OverallTimedOut) as ctx:
                    runner.docker("exec", "test-pg", "true")
            run_mock.assert_not_called()
            self.assertIn("docker exec test-pg", str(ctx.exception))

        with self.subTest("psql raises OverallTimedOut before invoking smoke.run when deadline expired"):
            runner = self._new_runner(deadline=100.0)
            with patch.object(mod.time, "monotonic", return_value=100.5), \
                    patch.object(mod.smoke, "run") as run_mock:
                with self.assertRaises(mod.OverallTimedOut) as ctx:
                    runner.psql("SELECT 1", "persona_manager", scalar=True)
            run_mock.assert_not_called()
            self.assertIn("persona_manager", str(ctx.exception))
            self.assertIn("SELECT 1", str(ctx.exception))

        with self.subTest("psql escalates to OverallTimedOut without docker logs if deadline expires mid-call"):
            runner = self._new_runner(deadline=112.0)
            now = [100.0]
            calls = []

            def fake_run(args, timeout, **kw):
                calls.append((list(args), timeout))
                now[0] += timeout
                raise mod.TimedOut("docker exec test-pg")

            with patch.object(mod.smoke, "run", side_effect=fake_run), \
                    patch.object(mod.time, "monotonic", side_effect=lambda: now[0]):
                with self.assertRaises(mod.OverallTimedOut) as ctx:
                    runner.psql("UPDATE extension_schedules SET next_due = now()", "persona_manager")
            self.assertEqual(len(calls), 1)
            self.assertEqual(calls[0][1], 12.0)
            self.assertIn("persona_manager", str(ctx.exception))
            self.assertIn("UPDATE extension_schedules SET next_due = now()", str(ctx.exception))

        with self.subTest("run_hub_cli caps timeout to remaining budget and raises OverallTimedOut when expired"):
            runner = self._new_runner(deadline=140.0)
            seen = []

            def fake_run(args, timeout, **kw):
                seen.append(timeout)
                return MagicMock(returncode=0, stdout="done\n", stderr="")

            with patch.object(mod.smoke, "run", side_effect=fake_run), \
                    patch.object(mod.time, "monotonic", return_value=100.0):
                code, out = runner.run_hub_cli(["hub", "switch", "--hub-only"], timeout=300)
            self.assertEqual((code, out), (0, "done"))
            self.assertEqual(seen, [40.0])

            with patch.object(mod.smoke, "run") as run_mock, \
                    patch.object(mod.time, "monotonic", return_value=140.0):
                with self.assertRaises(mod.OverallTimedOut):
                    runner.run_hub_cli(["hub", "switch", "--hub-only"], timeout=300)
            run_mock.assert_not_called()


if __name__ == "__main__":
    unittest.main()
