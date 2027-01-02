import importlib.util
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]


def load_core_sample():
    spec = importlib.util.spec_from_file_location("core_sample_under_test", ROOT / "scripts/ci" / "core-sample.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


core_sample = load_core_sample()


class CoreSamplePackageNameTests(unittest.TestCase):
    def test_packed_package_uses_the_manifest_version_of_the_real_quicknotes_sample(self):
        sample = ROOT / "sdk" / "examples" / "quicknotes"
        manifest = json.loads((sample / "persona-extension.json").read_text())
        package = core_sample.packed_package(sample)
        self.assertEqual(manifest["id"], "quicknotes")
        self.assertEqual(manifest["version"], "0.2.0")
        self.assertEqual(package.name, f"{manifest['id']}-{manifest['version']}.tar.gz")
        self.assertEqual(package, sample / "dist" / "quicknotes-0.2.0.tar.gz")

    def test_packed_package_follows_a_bumped_manifest_in_a_copy(self):
        with tempfile.TemporaryDirectory(prefix="core-sample-manifest-") as directory:
            sample = Path(directory) / "quicknotes"
            sample.mkdir()
            (sample / "persona-extension.json").write_text(
                json.dumps({"manifest_version": 1, "id": "quicknotes", "version": "1.2.3"}))
            self.assertEqual(core_sample.packed_package(sample).name, "quicknotes-1.2.3.tar.gz")

    def test_packed_package_reads_a_renamed_extension_id(self):
        with tempfile.TemporaryDirectory(prefix="core-sample-manifest-") as directory:
            sample = Path(directory) / "renamed"
            sample.mkdir()
            (sample / "persona-extension.json").write_text(
                json.dumps({"id": "my-sample", "version": "0.0.9"}))
            package = core_sample.packed_package(sample)
            self.assertEqual(package, sample / "dist" / "my-sample-0.0.9.tar.gz")

    def test_packed_package_rejects_a_manifest_without_a_version(self):
        with tempfile.TemporaryDirectory(prefix="core-sample-manifest-") as directory:
            sample = Path(directory)
            (sample / "persona-extension.json").write_text(json.dumps({"id": "quicknotes"}))
            with self.assertRaises(core_sample.Failed):
                core_sample.packed_package(sample)

    def test_packed_package_rejects_unsafe_id_or_version(self):
        with tempfile.TemporaryDirectory(prefix="core-sample-manifest-") as directory:
            sample = Path(directory)
            (sample / "persona-extension.json").write_text(
                json.dumps({"id": "../escape", "version": "0.2.0"}))
            with self.assertRaises(core_sample.Failed):
                core_sample.packed_package(sample)

    def test_call_sends_client_protocol_headers(self):
        seen = []

        class FakeResp(io.BytesIO):
            status = 200

            def __enter__(self):
                return self

            def __exit__(self, *args):
                return False

        def fake_urlopen(req, timeout=None):
            seen.append(req)
            return FakeResp(b'{"ok":true}')

        with mock.patch.object(core_sample.urllib.request, "urlopen", side_effect=fake_urlopen):
            status, body = core_sample.call("http://127.0.0.1:18660", "tok", "GET", "/api/v1/managers", lang="ja")
        self.assertEqual(status, 200)
        self.assertEqual(body, {"ok": True})
        self.assertEqual(len(seen), 1)
        headers = {k.lower(): v for k, v in seen[0].header_items()}
        self.assertEqual(headers["authorization"], "Bearer tok")
        self.assertEqual(headers["accept-language"], "ja")
        self.assertEqual(headers["x-persona-client-protocol"], "3")
        self.assertEqual(headers["x-persona-min-hub-protocol"], "1")


class CoreSampleFailureDiagnosticsTests(unittest.TestCase):
    def test_format_hub_log_collapses_repeated_404_polls_and_preserves_startup(self):
        startup = [
            "[slot a] 2027/01/02 12:42:40 modules: loaded none",
            "[slot a] 2027/01/02 12:42:55 plugin quicknotes: sandbox check blocked: bwrap unavailable",
        ]
        polls = [
            f'[slot a] 2027/01/02 12:43:{sec:02d} [{sec:08x}] GET /api/v1/quicknotes/notes -> 404 (0s) client="core-smoke/1"'
            for sec in range(60)
        ]
        formatted = core_sample.format_hub_log_for_failure("\n".join(startup + polls) + "\n", max_chars=2000)
        self.assertIn("modules: loaded none", formatted)
        self.assertIn("sandbox check blocked: bwrap unavailable", formatted)
        self.assertIn("58 repeated GET /api/v1/quicknotes/notes -> 404 lines omitted", formatted)
        self.assertIn("12:43:00", formatted)
        self.assertIn("12:43:59", formatted)
        self.assertNotIn("12:43:30", formatted)

    def test_format_hub_log_preserves_head_and_tail_when_over_budget(self):
        lines = [f"unique startup line {i}: " + ("x" * 60) for i in range(60)]
        formatted = core_sample.format_hub_log_for_failure("\n".join(lines), max_chars=600)
        self.assertIn("unique startup line 0:", formatted)
        self.assertIn("unique startup line 59:", formatted)
        self.assertIn("chars omitted", formatted)

    def test_wait_route_reports_last_status_and_fails_fast_if_hub_exits(self):
        class DeadHub:
            returncode = 2

            def poll(self):
                return self.returncode

        with self.assertRaises(core_sample.Failed) as dead_ctx:
            core_sample.wait_route(DeadHub(), "http://127.0.0.1:18660", "tok", "the sample's route", timeout=5)
        self.assertIn("hub exited (2)", str(dead_ctx.exception))

        class LiveHub:
            def poll(self):
                return None

        with mock.patch.object(core_sample, "call", return_value=(404, {"error": "not found"})), \
             mock.patch.object(core_sample.smoke, "wait_for", side_effect=lambda what, _s, probe: (probe(), (_ for _ in ()).throw(core_sample.TimedOut(what)))):
            with self.assertRaises(core_sample.TimedOut) as timeout_ctx:
                core_sample.wait_route(LiveHub(), "http://127.0.0.1:18660", "tok", "the sample's route", timeout=5)
        self.assertIn("last status=404", str(timeout_ctx.exception))

    def test_collect_failure_diagnostics_includes_extension_state_and_handles_errors(self):
        with tempfile.TemporaryDirectory(prefix="core-sample-diag-") as directory:
            log = Path(directory) / "hub.log"
            log.write_text(
                "startup ok\n"
                '[slot a] 2027/01/02 12:43:00 [1] GET /api/v1/quicknotes/notes -> 404 (0s)\n'
                '[slot a] 2027/01/02 12:43:01 [2] GET /api/v1/quicknotes/notes -> 404 (0s)\n'
                '[slot a] 2027/01/02 12:43:02 [3] GET /api/v1/quicknotes/notes -> 404 (0s)\n'
            )

            def fake_run_personad(_bindir, _env, _cwd, *args, timeout=10):
                if args == ("extension", "list"):
                    return 0, "quicknotes 0.2.0 installed error Quick notes (sandbox failed)"
                if args == ("extension", "show", "quicknotes"):
                    return 0, json.dumps({
                        "id": "quicknotes",
                        "version": "0.2.0",
                        "enabled": True,
                        "status": "error",
                        "error": "sandbox failed",
                        "sandbox": {"enabled": True, "active": False, "why": "bwrap failed"},
                        "secret_unused": "should-not-leak",
                    })
                return 1, "unexpected"

            with mock.patch.object(core_sample.smoke, "http", return_value=(200, '{"ok":true,"features":["ui_stream"]}')), \
                 mock.patch.object(core_sample, "run_personad", side_effect=fake_run_personad):
                report = core_sample.collect_failure_diagnostics(
                    Path(directory), {"PERSONA_HOME": directory}, Path(directory),
                    "http://127.0.0.1:18660", "tok", log, last_write="installed quicknotes 0.2.0 (starting)"
                )
            self.assertIn("installed quicknotes 0.2.0 (starting)", report)
            self.assertIn("features=['ui_stream']", report)
            self.assertIn("quicknotes 0.2.0 installed error", report)
            self.assertIn('"active": false', report)
            self.assertNotIn("should-not-leak", report)
            self.assertIn("1 repeated GET /api/v1/quicknotes/notes -> 404 lines omitted", report)


if __name__ == "__main__":
    unittest.main()
