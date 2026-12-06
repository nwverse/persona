"""Live readiness observation stays bounded, owned and separate from test verdicts."""
from datetime import datetime, timedelta, timezone
import json
import os
from pathlib import Path
import plistlib
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts/ci"))
import apple_readiness_watch as watch

UDID = "11111111-1111-1111-1111-111111111111"
OTHER = "22222222-2222-2222-2222-222222222222"


def command_result(stdout="", *, code=0, stderr=""):
    return subprocess.CompletedProcess([], code, stdout, stderr)


class HostIdentityTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.destination = self.root / "observations"

    def installed_executable(self, device=UDID, bundle=None, container="A"):
        app = (self.root / "CoreSimulator/Devices" / device / "data/Containers/Bundle/Application"
               / container / "Persona.app")
        app.mkdir(parents=True)
        (app / "Info.plist").write_bytes(plistlib.dumps({
            "CFBundleIdentifier": bundle or watch.launch.BUNDLE, "CFBundleExecutable": "Persona"}))
        return app / "Persona"

    def test_service_list_is_scoped_to_one_device_and_exact_app_labels(self):
        bundle = watch.launch.BUNDLE
        output = "\n".join(["PID\tStatus\tLabel",
                            f"40 0 {bundle}",
                            f"41\t0\tUIKitApplication:{bundle}[9791][rb-legacy]",
                            f"41 0 UIKitApplication:{bundle}",
                            f"42 0 UIKitApplication:{bundle}.extension[1][rb-legacy]",
                            f"43 0 UIKitApplication:{bundle}2[1]",
                            f"44 0 UIKitApplication:com.example.other[1]",
                            f"45 0 unknown:{bundle}",
                            f"46 0 UIKitApplication:{bundle}[1]trailing",
                            f"47 0 extra {bundle}",
                            f"- -9 UIKitApplication:{bundle}[2]"])
        runner = mock.Mock(return_value=command_result(output))
        for device in (UDID, OTHER):
            with self.subTest(device=device):
                runner.reset_mock()
                result = watch.host_pids(device, runner)
                self.assertEqual(result, {"query_status": "completed", "exit_code": 0,
                                          "service_state": "running", "host_pids": [40, 41]})
                self.assertEqual([c.args[0] for c in runner.call_args_list],
                                 [["xcrun", "simctl", "spawn", device, "launchctl", "list"]])
        runner.reset_mock()
        with self.assertRaises(watch.launch.ScopeIdentityError):
            watch.host_pids("booted", runner)
        runner.assert_not_called()

    def test_completed_listing_distinguishes_unlisted_from_listed_without_pid(self):
        for row, state in [(f"- -9 UIKitApplication:{watch.launch.BUNDLE}[1]", "listed-without-pid"),
                           ("50 0 UIKitApplication:com.example.other[1]", "not-listed"),
                           ("", "not-listed")]:
            with self.subTest(state=state):
                runner = mock.Mock(side_effect=[command_result(row), command_result()])
                self.assertEqual(watch.host_pids(UDID, runner), {
                    "query_status": "completed", "exit_code": 0, "service_state": state,
                    "host_pids": [], "host_fallback": {"query_status": "completed", "exit_code": 0}})

    def test_failed_queries_record_exit_or_timeout_and_only_fixed_reasons(self):
        private = "private-value" * 1000
        service = f"1337 0 UIKitApplication:{watch.launch.BUNDLE}[1]"
        cases = [
            (command_result(service, code=149, stderr="Unable to spawn in current state: Shutdown " + private),
             "query-failed", 149, "device-shutdown"),
            (command_result(code=7, stderr=private), "query-failed", 7, "unrecognized-stderr"),
            (command_result(code=7), "query-failed", 7, "no-stderr"),
            (subprocess.TimeoutExpired("simctl", 5, output=service, stderr=private),
             "query-timeout", None, "timed-out"),
            (FileNotFoundError(private), "query-failed", None, "command-unavailable"),
        ]
        for result, status, code, reason in cases:
            with self.subTest(status=status, reason=reason):
                runner = mock.Mock(side_effect=[result, command_result(code=1, stderr=private)])
                observation = watch.sample_host(UDID, self.destination, "host-first", runner)
                self.assertEqual(observation, {
                    "query_status": status, "exit_code": code, "failure_reason": reason,
                    "service_state": "unavailable", "host_pids": [],
                    "host_fallback": {"query_status": "query-failed", "exit_code": 1,
                                      "failure_reason": "unrecognized-stderr"}})
                self.assertNotIn("private-value", (self.destination / "host-first.json").read_text())

    def test_core_simulator_not_booted_retains_only_the_domain_and_numeric_code(self):
        stderr = ("(domain=com.apple.CoreSimulator.SimError, code=405):\n"
                  "Process spawn via launchd failed because device is not booted.\nprivate-value")
        runner = mock.Mock(side_effect=[command_result(code=149, stderr=stderr), command_result()])
        record = watch.host_pids(UDID, runner)
        self.assertEqual((record["exit_code"], record["failure_reason"]), (149, "device-not-booted"))
        self.assertEqual((record["error_domain"], record["error_code"]), ("com.apple.CoreSimulator.SimError", 405))
        self.assertNotIn("private-value", json.dumps(record))

    def test_fallback_accepts_only_the_owned_installed_ci_executable(self):
        own = self.installed_executable()
        other_device = self.installed_executable(device=OTHER)
        other_app = self.installed_executable(bundle="com.example.other", container="B")
        processes = "\n".join([f"41 {own}", f"42 {other_device}", f"43 {own}Tests",
                               f"44 {other_app}", f"45 {own} -argument", "46 Persona"])
        runner = mock.Mock(side_effect=[command_result(code=9), command_result(processes),
                                        command_result(f"41 {own}")])
        with mock.patch.object(watch, "bounded_file") as sample:
            observation = watch.sample_host(UDID, self.destination, "host-first", runner)
        self.assertEqual(observation["query_status"], "query-failed")
        self.assertEqual(observation["host_pids"], [41])
        self.assertEqual([c.args[0] for c in runner.call_args_list[1:]], [
            ["ps", "-ax", "-o", "pid=,comm="], ["ps", "-p", "41", "-o", "pid=,comm="]])
        sample.assert_called_once_with(["sample", "41", "2", "-file", "/dev/stdout"],
                                       self.destination / "host-first-pid-41.sample.txt", timeout=10)

    def test_service_pid_is_observed_but_sample_requires_current_owned_executable(self):
        service = command_result(f"41 0 UIKitApplication:{watch.launch.BUNDLE}[1][rb-legacy]")
        owned = self.installed_executable()
        other = self.installed_executable(device=OTHER)
        for ps, verified in [(command_result(f"41 {owned}"), True),
                             (command_result(f"41 {other}"), False),
                             (command_result("41 Persona"), False),
                             (command_result(code=1), False),
                             (subprocess.TimeoutExpired("ps", 5), False)]:
            with self.subTest(ps=ps):
                runner = mock.Mock(side_effect=[service, ps])
                with mock.patch.object(watch, "bounded_file") as sample:
                    observation = watch.sample_host(UDID, self.destination, "host-final", runner)
                self.assertEqual(observation["host_pids"], [41])
                self.assertEqual(sample.call_count, int(verified))
                self.assertEqual(runner.call_args.args[0], ["ps", "-p", "41", "-o", "pid=,comm="])
                if not verified:
                    status = self.destination / "host-final-pid-41.sample.txt.status.txt"
                    self.assertTrue(status.read_text().startswith("unavailable: "))


class ObserverTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.output = self.root / "output"
        self.output.mkdir()
        self.destination = self.output / "diagnostics/live-readiness"
        self.app = self.root / "Persona.app/Persona"
        self.test_bundle = self.root / "Persona.app/PlugIns/PersonaTests.xctest/PersonaTests"
        self.empty = {"query_status": "completed", "host_pids": [], "service_state": "not-listed"}
        self.runner = mock.Mock(return_value=command_result())
        self.live = mock.Mock()
        patcher = mock.patch.object(watch.simulator_logs, "collect")
        self.log_summary = patcher.start()
        self.addCleanup(patcher.stop)
        (self.output / "simulator-readiness-context.json").write_text(json.dumps({
            "udid": UDID, "bundle_id": watch.launch.BUNDLE, "started_at": "2026-01-01T00:00:00+00:00"}))
        (self.output / "simulator.log").write_text(UDID + "\n")

    def test_observer_preserves_product_phase_and_final_host_state(self):
        ticks = iter([0, 1, 2])
        monotonic = lambda: next(ticks, 200)
        events = []
        with mock.patch.object(watch, "product_evidence",
                               side_effect=lambda *args, **kwargs: events.append("product")) as product, \
                mock.patch.object(watch, "sample_host",
                                  side_effect=lambda *args: events.append("host") or self.empty) as sample, \
                mock.patch.object(watch, "bounded_file", return_value=0) as bounded, \
                mock.patch.object(watch, "start_live_log", return_value=self.live), \
                mock.patch.object(watch, "stop_live_log"), \
                mock.patch.object(watch.launch, "collect") as collect:
            watch.observe(UDID, watch.launch.BUNDLE, self.app, self.test_bundle,
                          self.destination, 140, runner=self.runner, monotonic=monotonic, sleep=lambda _: None,
                          scope_root=self.output)
        product.assert_called_once()
        self.assertEqual([call.args[2] for call in sample.call_args_list], ["host-first", "host-final"])
        self.assertEqual(events[0], "host")
        bounded.assert_called_once()
        collect.assert_called_once_with(self.output / "diagnostics", self.destination,
                                       now=mock.ANY, scope_root=self.output)
        self.assertIn("readiness-deadline", (self.destination / "observer.status.txt").read_text())

    def test_scoped_summaries_run_inside_the_probe_before_the_final_reserve(self):
        elapsed = [0]
        observed = []
        def collect(scope, dest, *, regular, deadline):
            observed.append((scope, dest, regular, elapsed[0], deadline))
        self.log_summary.side_effect = collect
        with mock.patch.object(watch, "product_evidence"), mock.patch.object(watch, "bounded_file"), \
                mock.patch.object(watch, "start_live_log", return_value=self.live), \
                mock.patch.object(watch.launch, "collect"), mock.patch.object(watch, "sample_host", return_value=self.empty), \
                mock.patch.object(watch, "host_pids", return_value=self.empty):
            watch.observe(UDID, watch.launch.BUNDLE, self.app, self.test_bundle, self.destination,
                          900, monotonic=lambda: elapsed[0], sleep=lambda _: elapsed.__setitem__(0, elapsed[0] + 10),
                          scope_root=self.output)
        self.assertEqual(len(observed), 2)
        for scope, dest, regular, when, cutoff in observed:
            self.assertEqual((scope, dest, regular, cutoff), (self.output, self.destination, False, 900 - watch.FINISH_BEFORE))
            self.assertLess(when, cutoff)
        self.assertGreater(observed[-1][3], observed[0][3])

    def test_stop_before_xcode_cleanup_retains_host_sample(self):
        self.destination.mkdir(parents=True)
        (self.destination / "observer.stop").write_text("")
        with mock.patch.object(watch, "product_evidence"), \
                mock.patch.object(watch, "sample_host", return_value=self.empty) as sample, \
                mock.patch.object(watch, "bounded_file", return_value=0), \
                mock.patch.object(watch, "start_live_log", return_value=self.live) as start, \
                mock.patch.object(watch, "stop_live_log") as stop, \
                mock.patch.object(watch.launch, "collect"):
            watch.observe(UDID, watch.launch.BUNDLE, self.app, self.test_bundle, self.destination, 900, runner=self.runner)
        sample.assert_called_once_with(UDID, self.destination, "host-final", mock.ANY)
        start.assert_not_called()
        self.assertTrue(all(call.args == (None,) for call in stop.call_args_list))
        self.assertIn("xcodebuild-finished", (self.destination / "observer.status.txt").read_text())

    def test_unavailable_live_stream_does_not_skip_final_collection(self):
        with mock.patch.object(watch, "product_evidence"), \
                mock.patch.object(watch, "sample_host", return_value=self.empty) as sample, \
                mock.patch.object(watch, "bounded_file", return_value=0), \
                mock.patch.object(watch.launch, "start_live_log", side_effect=OSError("synthetic startup failure")), \
                mock.patch.object(watch.launch, "collect") as collect:
            ticks = iter([0, 1, 2])
            watch.observe(UDID, watch.launch.BUNDLE, self.app, self.test_bundle,
                          self.destination, 140, runner=self.runner, monotonic=lambda: next(ticks, 200),
                          sleep=lambda _: None, scope_root=self.output)
        collect.assert_called_once()
        self.assertEqual([call.args[2] for call in sample.call_args_list], ["host-first", "host-final"])
        self.assertIn("live-log-startup-failure", (self.destination / "live-launch.status.txt").read_text())

    def test_stop_failure_keeps_final_host_and_original_final_collector(self):
        ticks = iter([0, 1, 2])
        live = mock.Mock()
        live.stop.side_effect = TimeoutError("synthetic stop timeout")
        with mock.patch.object(watch, "product_evidence"), \
                mock.patch.object(watch, "sample_host", return_value={"query_status": "completed", "host_pids": [41]}), \
                mock.patch.object(watch, "bounded_file", return_value=0), \
                mock.patch.object(watch, "start_live_log", return_value=live), \
                mock.patch.object(watch.launch, "collect") as collect:
            watch.observe(UDID, watch.launch.BUNDLE, self.app, self.test_bundle,
                          self.destination, 140, runner=self.runner, monotonic=lambda: next(ticks, 200),
                          sleep=lambda _: None, scope_root=self.output)
        live.correlate.assert_called_with([41])
        live.fail.assert_called_once_with("stop-failure")
        collect.assert_called_once()
        self.assertIn("readiness-deadline", (self.destination / "observer.status.txt").read_text())

    def test_final_host_pids_are_correlated_before_stream_stop(self):
        ticks = iter([0, 1, 2])
        events = []
        live = mock.Mock()
        live.correlate.side_effect = lambda pids: events.append(("correlate", pids))
        live.stop.side_effect = lambda: events.append(("stop",))
        with mock.patch.object(watch, "product_evidence"), \
                mock.patch.object(watch, "sample_host",
                                  side_effect=[self.empty, {"query_status": "completed", "host_pids": [99]}]), \
                mock.patch.object(watch, "bounded_file", return_value=0), \
                mock.patch.object(watch, "start_live_log", return_value=live), \
                mock.patch.object(watch.launch, "collect"):
            watch.observe(UDID, watch.launch.BUNDLE, self.app, self.test_bundle,
                          self.destination, 140, runner=self.runner, monotonic=lambda: next(ticks, 200),
                          sleep=lambda _: None, scope_root=self.output)
        self.assertEqual(events, [("correlate", [99]), ("stop",)])

    def test_parent_exit_enters_the_existing_final_collection(self):
        with mock.patch.object(watch, "product_evidence"), \
                mock.patch.object(watch, "sample_host", return_value=self.empty) as sample, \
                mock.patch.object(watch, "bounded_file", return_value=0), \
                mock.patch.object(watch, "start_live_log", return_value=self.live), \
                mock.patch.object(watch.os, "getppid", side_effect=[123, 123, 123, 1]), \
                mock.patch.object(watch.launch, "collect") as collect:
            watch.observe(UDID, watch.launch.BUNDLE, self.app, self.test_bundle,
                          self.destination, 140, runner=self.runner, monotonic=lambda: 0,
                          sleep=lambda _: None, scope_root=self.output)
        collect.assert_called_once()
        self.assertEqual([call.args[2] for call in sample.call_args_list], ["host-first", "host-final"])
        self.assertIn("xcodebuild-finished", (self.destination / "observer.status.txt").read_text())

    def test_live_scope_failure_returns_unavailable_without_a_process(self):
        self.destination.mkdir(parents=True)
        (self.output / watch.launch.CONTEXT).unlink()
        live = watch.start_live_log(self.output, self.destination)
        self.assertIsNone(live)
        self.assertIn("live-log-scope-context-fields",
                      (self.destination / "live-launch.status.txt").read_text())

    def test_live_programmer_error_is_not_relabelled_as_unavailable(self):
        with mock.patch.object(watch.launch, "start_live_log", side_effect=TypeError("programmer error")):
            with self.assertRaisesRegex(TypeError, "programmer error"):
                watch.start_live_log(self.output, self.destination)

    def test_repeated_misses_and_failures_preserve_first_snapshot_and_bounded_poll_history(self):
        elapsed = 0
        start = datetime(2026, 1, 1, tzinfo=timezone.utc)
        def sleep(seconds):
            nonlocal elapsed
            elapsed += seconds

        def runner(command, **kwargs):
            if command[0] == "ps" or elapsed % 2 == 1:
                return command_result()
            if elapsed % 4 == 0:
                return command_result(code=149, stderr="device in current state: Shutdown")
            raise subprocess.TimeoutExpired(command, 5)

        with mock.patch.object(watch, "datetime", wraps=datetime) as clock, \
                mock.patch.object(watch, "product_evidence"), mock.patch.object(watch, "bounded_file"), \
                mock.patch.object(watch, "start_live_log", return_value=None), \
                mock.patch.object(watch.launch, "collect"):
            clock.now.side_effect = lambda tz: start + timedelta(seconds=elapsed)
            watch.observe(UDID, watch.launch.BUNDLE, self.app, self.test_bundle, self.destination,
                          watch.FINISH_BEFORE + 40, runner=runner, monotonic=lambda: elapsed, sleep=sleep)
        first = json.loads((self.destination / "host-first.json").read_text())
        polls = json.loads((self.destination / "host-polls.json").read_text())
        final = json.loads((self.destination / "host-final.json").read_text())
        self.assertEqual(first["captured_at"], start.isoformat())
        self.assertEqual(polls["counts"], {"not-listed": 20, "query-failed": 10, "query-timeout": 10})
        self.assertEqual(len(polls["recent"]), 32)
        self.assertEqual(polls["recent"][0]["captured_at"], (start + timedelta(seconds=8)).isoformat())
        self.assertLess(polls["recent"][-1]["captured_at"], final["captured_at"])
        self.assertEqual(final["captured_at"], (start + timedelta(seconds=40)).isoformat())

    def test_poll_detects_a_late_host_without_replacing_the_initial_miss(self):
        service = command_result(f"41 0 UIKitApplication:{watch.launch.BUNDLE}[1]")
        runner = mock.Mock(side_effect=[command_result(), command_result(),  # initial query and fallback
                                        service, command_result("41 Persona"),  # poll and sample verification
                                        command_result(), command_result()])  # final query and fallback
        with mock.patch.object(watch, "product_evidence"), mock.patch.object(watch, "bounded_file") as bounded, \
                mock.patch.object(watch, "start_live_log", return_value=self.live), \
                mock.patch.object(watch.launch, "collect"):
            watch.observe(UDID, watch.launch.BUNDLE, self.app, self.test_bundle, self.destination,
                          watch.FINISH_BEFORE + 1, runner=runner, monotonic=lambda: 0,
                          sleep=lambda _: (self.destination / "observer.stop").touch())
        first = json.loads((self.destination / "host-first.json").read_text())
        detected = json.loads((self.destination / "host-detected.json").read_text())
        final = json.loads((self.destination / "host-final.json").read_text())
        self.assertEqual([first["host_pids"], detected["host_pids"], final["host_pids"]], [[], [41], []])
        self.live.correlate.assert_called_once_with([41])
        self.assertFalse(any(c.args[0][0] == "sample" for c in bounded.call_args_list))
        self.assertTrue((self.destination / "host-detected-pid-41.sample.txt.status.txt").is_file())

    def test_product_evidence_checks_app_bundle_and_executable_separately(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            app = root / "Persona.app/Persona"
            tests = root / "Persona.app/PlugIns/PersonaTests.xctest/PersonaTests"
            calls = []
            def record(command, path, **kwargs):
                calls.append(command)
                return 0
            with mock.patch.object(watch, "bounded_file", side_effect=record):
                watch.product_evidence(app, tests, root)
            self.assertEqual(calls.count(["codesign", "--verify", "--verbose=2", str(app.parent)]), 1)
            self.assertEqual(calls.count(["codesign", "--verify", "--verbose=2", str(tests.parent)]), 1)
            for path in (app, tests, app.parent / "Frameworks/libXCTestBundleInject.dylib"):
                self.assertIn(["file", str(path)], calls)
                self.assertIn(["otool", "-L", str(path)], calls)
            self.assertFalse(any(command[0] == "codesign" and command[-1] == str(app) for command in calls))

    def test_second_sample_distinguishes_persistent_host_wait(self):
        ticks = iter([0, 1, 2, 3, 35, 36])
        monotonic = lambda: next(ticks, 200)
        with mock.patch.object(watch, "product_evidence"), \
                mock.patch.object(watch, "sample_host", return_value={"query_status": "completed", "host_pids": [41]}) as sample, \
                mock.patch.object(watch, "bounded_file", return_value=0), \
                mock.patch.object(watch, "start_live_log", return_value=self.live), \
                mock.patch.object(watch, "stop_live_log"), \
                mock.patch.object(watch.launch, "collect"):
            watch.observe(UDID, watch.launch.BUNDLE, self.app, self.test_bundle,
                          self.destination, 140, runner=self.runner, monotonic=monotonic, sleep=lambda _: None,
                          scope_root=self.output)
        self.assertEqual([call.args[2] for call in sample.call_args_list],
                         ["host-first", "host-after-30s", "host-final"])


class BoundedCommandTests(unittest.TestCase):
    def test_bounded_file_keeps_exit_and_timeout_and_never_passes_output_as_json(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            path = root / "output.txt"
            self.assertEqual(watch.bounded_file([sys.executable, "-c", "print('bounded')"], path), 0)
            self.assertEqual(path.read_text(), "bounded\n")
            path.unlink()
            command = "import signal; signal.signal(signal.SIGTERM, signal.SIG_IGN); signal.pause()"
            self.assertEqual(watch.bounded_file([sys.executable, "-c", command], path, timeout=0.05), 124)
            self.assertEqual(path.read_text(), "unavailable: command timed out\n")
            self.assertEqual(path.with_suffix(".txt.status.txt").read_text(), "124\n")

    def test_bounded_command_shares_the_observer_group(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "output.txt"
            command = ("import os, signal; "
                       "open(os.environ['WATCH_TEST_PID'], 'w').write(str(os.getpid()) + ' ' + str(os.getpgid(0))); "
                       "signal.signal(signal.SIGTERM, signal.SIG_IGN); signal.pause()")
            pid_path = Path(directory) / "pid"
            original = watch.subprocess.Popen
            captured = {}
            def record(*args, **kwargs):
                process = original(*args, **kwargs)
                captured["process"] = process
                captured["kwargs"] = kwargs
                return process
            with mock.patch.dict(os.environ, {"WATCH_TEST_PID": str(pid_path)}), \
                    mock.patch.object(watch.subprocess, "Popen", side_effect=record):
                self.assertEqual(watch.bounded_file([sys.executable, "-c", command], path, timeout=0.1), 124)
            process = captured["process"]
            self.assertNotIn("start_new_session", captured["kwargs"])
            self.assertEqual(process.wait(timeout=1), -9)
            pid, pgid = map(int, pid_path.read_text().split())
            self.assertEqual(pid, process.pid)
            self.assertEqual(pgid, os.getpgid(0))
            self.assertEqual(path.read_text(), "unavailable: command timed out\n")
            self.assertEqual(path.with_suffix(".txt.status.txt").read_text(), "124\n")

    def test_bounded_file_preserves_an_interrupt_during_cleanup(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "output.txt"
            process = mock.Mock()
            process.returncode = None
            process.wait.side_effect = KeyboardInterrupt
            process.poll.side_effect = lambda: process.returncode
            process.kill.side_effect = lambda: setattr(process, "returncode", -9)
            with mock.patch.object(watch.subprocess, "Popen", return_value=process):
                with self.assertRaises(KeyboardInterrupt):
                    watch.bounded_file(["synthetic-command"], path)
            process.kill.assert_called_once()
            self.assertGreaterEqual(process.wait.call_count, 2)

    def test_interrupted_collection_has_explicit_atomic_incomplete_status(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            destination = root / "live-readiness"
            app = root / "Persona.app/Persona"
            tests = root / "Persona.app/PlugIns/PersonaTests.xctest/PersonaTests"
            with mock.patch.object(watch, "product_evidence", side_effect=KeyboardInterrupt), \
                    mock.patch.object(watch, "sample_host", side_effect=KeyboardInterrupt), \
                    mock.patch.object(watch, "start_live_log"):
                with self.assertRaises(KeyboardInterrupt):
                    watch.observe(UDID, watch.launch.BUNDLE, app, tests, destination, 900, runner=mock.Mock(return_value=command_result()), scope_root=root)
            self.assertTrue((destination / "observer.status.txt").read_text().startswith("collection incomplete;"))
            path = destination / "product-0-architecture.txt"
            self.assertEqual(path.read_text(), "unavailable: product collection incomplete\n")
            self.assertEqual(path.with_suffix(".txt.status.txt").read_text(), "incomplete\n")


if __name__ == "__main__":
    unittest.main()
