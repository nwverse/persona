"""Live readiness observation stays bounded, owned and separate from test verdicts."""
import json
import os
from pathlib import Path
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
BUNDLE = watch.launch.BUNDLE


def launchctl(*rows, block=True):
    """A `launchctl print system` shaped fixture; rows are (pid, last exit, label)."""
    services = "".join(f"\t\t{pid:>8} {status:>6}     \t{label}\n" for pid, status, label in rows)
    body = f"\tservices = {{\n{services}\t}}\n" if block else ""
    return ("system = {\n\ttype = system\n\thandle = 0\n" + body +
            "\tendpoints = {\n\t\t\"private.endpoint\" = {\n\t\t\tport = 0x1\n\t\t}\n\t}\n"
            f"\t     777      -     \t{BUNDLE}\n}}\n").encode()


def completed(stdout=b"", code=0, stderr=b""):
    return subprocess.CompletedProcess([], code, stdout, stderr)


class HostIdentityTests(unittest.TestCase):
    def test_exact_owned_host_path_only(self):
        output = "\n".join([
            f"  41 /Library/Developer/CoreSimulator/Devices/{UDID}/data/Containers/Bundle/Application/X/Persona.app/Persona",
            f"  42 /Library/Developer/CoreSimulator/Devices/{OTHER}/data/Containers/Bundle/Application/X/Persona.app/Persona",
            f"  43 /Library/Developer/CoreSimulator/Devices/{UDID}/data/Containers/Bundle/Application/X/Persona.app/PersonaTests",
            "  44 /tmp/Persona.app/Persona --private-argument",
            f"  45 /Library/Developer/CoreSimulator/Devices/{UDID}/data/Containers/Bundle/Application/X/Persona.app/Persona -argument",
        ])
        result = subprocess.CompletedProcess([], 0, output, "")
        observation = watch.host_pids(UDID, lambda *args, **kwargs: result)
        self.assertEqual(observation, {"query_status": "completed", "host_pids": [41]})

    def test_process_list_failure_timeout_and_empty_have_distinct_verdicts(self):
        cases = [
            (subprocess.CompletedProcess([], 0, "", ""), "completed"),
            (subprocess.CompletedProcess([], 1, "", ""), "query-failed"),
            (subprocess.TimeoutExpired("ps", 5), "query-timeout"),
            (OSError("synthetic private path"), "query-failed"),
        ]
        for result, status in cases:
            with self.subTest(status=status, result=type(result).__name__):
                def runner(*args, **kwargs):
                    if isinstance(result, Exception):
                        raise result
                    return result
                observation = watch.host_pids(UDID, runner)
                self.assertEqual(observation, {"query_status": status, "host_pids": []})
                self.assertNotIn("synthetic", str(observation))


class SimulatorServiceTests(unittest.TestCase):
    def services(self, result):
        calls = []
        def runner(command, **kwargs):
            calls.append((command, kwargs))
            if isinstance(result, BaseException):
                raise result
            return result
        observation = watch.simulator_services(UDID, runner)
        self.assertEqual(calls, [(["xcrun", "simctl", "spawn", UDID, "launchctl", "print", "system"],
                                  {"capture_output": True, "timeout": watch.SERVICE_TIMEOUT})])
        return observation

    def test_running_instance_returns_only_its_pid_and_exit_token(self):
        observation = self.services(completed(launchctl(
            ("0", "-", "com.apple.example"),
            ("41", "-", f"UIKitApplication:{BUNDLE}[1a2b][rb-legacy]"),
            ("42", "-", f"UIKitApplication:{BUNDLE}.tests[1a2b]"),
            ("43", "-", f"{BUNDLE}x"),
            ("44", "-", f"UIKitApplication:{BUNDLE}[1a2b] --private-argument"),
        )))
        self.assertEqual(observation, {"query_status": "completed", "exit_code": 0, "service_state": "running",
                                       "services_listed": 4, "simulator_pids": [41], "last_exit": "-"})
        self.assertNotIn("private", json.dumps(observation))
        self.assertNotIn("UIKitApplication", json.dumps(observation))

    def test_absent_listed_and_unrecognized_output_are_distinct(self):
        cases = [
            (launchctl(("0", "-", "com.apple.example")), "completed", "absent"),
            (launchctl(("0", "-9", BUNDLE)), "completed", "listed-not-running"),
            (launchctl(("-", "(SIGKILL)", f"UIKitApplication:{BUNDLE}[ab]")), "completed", "listed-not-running"),
            (launchctl(block=False), "unrecognized-output", "unknown"),
            (b"", "unrecognized-output", "unknown"),
        ]
        for output, status, state in cases:
            with self.subTest(state=state, output=output[-40:]):
                observation = self.services(completed(output))
                self.assertEqual((observation["query_status"], observation["service_state"]), (status, state))
                self.assertEqual(observation["simulator_pids"], [])
        crashed = self.services(completed(launchctl(("-", "(EXC_BAD_ACCESS)", f"UIKitApplication:{BUNDLE}[ab]"))))
        self.assertEqual((crashed["service_state"], crashed["last_exit"]), ("listed-not-running", "(EXC_BAD_ACCESS)"))
        # A CI row in a shape the parser does not know is unknown, never absent.
        for row in (("-", "(exit:9)", BUNDLE), ("-", "-", f"{BUNDLE} extra")):
            with self.subTest(row=row):
                odd = self.services(completed(launchctl(("0", "-", "com.apple.example"), row)))
                self.assertEqual((odd["query_status"], odd["service_state"]), ("unrecognized-output", "unknown"))
        # A row outside the services block, such as the trailing fixture row, never counts.
        self.assertEqual(self.services(completed(launchctl()))["service_state"], "absent")
        self.assertEqual(self.services(completed(launchctl(("0", "-9", BUNDLE))))["last_exit"], "-9")

    def test_failed_and_timed_out_queries_never_claim_an_absent_service(self):
        cases = [
            (completed(code=149, stderr=b"Unable to lookup in current state: Shutdown /private/path"),
             "query-failed", 149, "device-not-booted"),
            (completed(code=1, stderr=b"Invalid device: 11111111"), "query-failed", 1, "invalid-device"),
            (completed(code=3, stderr=b"synthetic private diagnostic"), "query-failed", 3, "unrecognized-stderr"),
            (completed(code=3), "query-failed", 3, "no-stderr"),
            (subprocess.TimeoutExpired("xcrun", 5), "query-timeout", None, None),
            (OSError("synthetic private path"), "query-failed", None, "command-unavailable"),
        ]
        for result, status, code, reason in cases:
            with self.subTest(status=status, reason=reason):
                observation = self.services(result)
                self.assertEqual(observation["query_status"], status)
                self.assertEqual(observation["exit_code"], code)
                self.assertEqual(observation.get("failure_reason"), reason)
                self.assertEqual(observation["service_state"], "unknown")
                self.assertEqual(observation["simulator_pids"], [])
                self.assertNotIn("private", json.dumps(observation))

    def test_output_limit_and_text_output_are_bounded(self):
        with mock.patch.object(watch, "MAX_SERVICE_BYTES", 16):
            observation = self.services(completed(launchctl(("41", "-", BUNDLE))))
        self.assertEqual((observation["query_status"], observation["service_state"]), ("output-limit", "unknown"))
        text = launchctl(("41", "-", BUNDLE)).decode()
        self.assertEqual(self.services(completed(text))["simulator_pids"], [41])

    def test_unowned_identity_is_rejected_before_any_command(self):
        with self.assertRaises(watch.launch.ScopeIdentityError):
            watch.simulator_services("not-a-udid", lambda *args, **kwargs: self.fail("query ran"))

    def test_polls_keep_bounded_counts_and_recent_observations(self):
        with tempfile.TemporaryDirectory() as directory:
            polls = watch.Polls(Path(directory) / "host-polls.json")
            for _ in range(watch.RECENT_POLLS + 4):
                polls.add("host", {"query_status": "completed", "host_pids": []})
            polls.add("simulator", {"query_status": "query-timeout", "service_state": "unknown",
                                    "simulator_pids": []})
            polls.add("simulator", {"query_status": "completed", "service_state": "absent",
                                    "simulator_pids": []})
            record = json.loads((Path(directory) / "host-polls.json").read_text())
        self.assertEqual(record["counts"], {"host:absent": watch.RECENT_POLLS + 4,
                                            "simulator:query-timeout": 1, "simulator:absent": 1})
        self.assertEqual(len(record["recent"]), watch.RECENT_POLLS)
        self.assertEqual(record["recent"][-1]["kind"], "simulator")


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
        self.empty = {"query_status": "completed", "host_pids": []}
        self.live = mock.Mock()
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
                          self.destination, 140, monotonic=monotonic, sleep=lambda _: None,
                          scope_root=self.output)
        product.assert_called_once()
        self.assertEqual([call.args[2] for call in sample.call_args_list], ["host-first", "host-final"])
        self.assertEqual(events[0], "host")
        bounded.assert_called_once()
        collect.assert_called_once_with(self.output / "diagnostics", self.destination,
                                       now=mock.ANY, scope_root=self.output)
        self.assertIn("readiness-deadline", (self.destination / "observer.status.txt").read_text())

    def test_stop_before_xcode_cleanup_retains_host_sample(self):
        self.destination.mkdir(parents=True)
        (self.destination / "observer.stop").write_text("")
        with mock.patch.object(watch, "product_evidence"), \
                mock.patch.object(watch, "sample_host", return_value=self.empty) as sample, \
                mock.patch.object(watch, "bounded_file", return_value=0), \
                mock.patch.object(watch, "start_live_log", return_value=self.live) as start, \
                mock.patch.object(watch, "stop_live_log") as stop, \
                mock.patch.object(watch.launch, "collect"):
            watch.observe(UDID, watch.launch.BUNDLE, self.app, self.test_bundle, self.destination, 900)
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
                          self.destination, 140, monotonic=lambda: next(ticks, 200),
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
                          self.destination, 140, monotonic=lambda: next(ticks, 200),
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
                          self.destination, 140, monotonic=lambda: next(ticks, 200),
                          sleep=lambda _: None, scope_root=self.output)
        self.assertEqual(events, [("correlate", [99]), ("stop",)])

    def test_parent_exit_enters_the_existing_final_collection(self):
        with mock.patch.object(watch, "product_evidence"), \
                mock.patch.object(watch, "sample_host", return_value=self.empty) as sample, \
                mock.patch.object(watch, "host_pids", return_value=self.empty) as host, \
                mock.patch.object(watch, "simulator_services") as services, \
                mock.patch.object(watch, "bounded_file", return_value=0), \
                mock.patch.object(watch, "start_live_log", return_value=self.live), \
                mock.patch.object(watch.os, "getppid", side_effect=[123, 123, 123, 1]), \
                mock.patch.object(watch.launch, "collect") as collect:
            watch.observe(UDID, watch.launch.BUNDLE, self.app, self.test_bundle,
                          self.destination, 140, monotonic=lambda: 0,
                          sleep=lambda _: None, scope_root=self.output)
        collect.assert_called_once()
        self.assertEqual([call.args[2] for call in sample.call_args_list], ["host-first", "host-final"])
        host.assert_called_once_with(UDID, mock.ANY)
        services.assert_not_called()
        record = json.loads((self.destination / "host-polls.json").read_text())
        self.assertEqual(record["counts"], {"host:absent": 1})
        self.assertIn("xcodebuild-finished", (self.destination / "observer.status.txt").read_text())

    def test_absent_host_polls_simulator_services_every_thirty_seconds_and_logs_once(self):
        clock = {"now": 0.0}
        def sleep(seconds):
            clock["now"] += max(seconds, 1)
        timeout = {"query_status": "query-timeout", "exit_code": None, "service_state": "unknown",
                   "simulator_pids": []}
        listed = {"query_status": "completed", "exit_code": 0, "service_state": "listed-not-running",
                  "services_listed": 3, "simulator_pids": [], "last_exit": "-9"}
        with mock.patch.object(watch, "product_evidence"), \
                mock.patch.object(watch, "sample_host", return_value=self.empty) as sample, \
                mock.patch.object(watch, "host_pids", return_value=self.empty), \
                mock.patch.object(watch, "simulator_services", side_effect=[timeout, listed, listed]) as query, \
                mock.patch.object(watch, "bounded_file", return_value=0), \
                mock.patch.object(watch, "start_live_log", return_value=self.live), \
                mock.patch.object(watch.simulator_logs, "collect") as logs, \
                mock.patch.object(watch.launch, "collect") as collect:
            watch.observe(UDID, watch.launch.BUNDLE, self.app, self.test_bundle,
                          self.destination, 140, monotonic=lambda: clock["now"], sleep=sleep,
                          scope_root=self.output)
        # Polling ends at 105 seconds; services run at 30, 60 and 90, never on every host poll.
        self.assertEqual(query.call_count, 3)
        logs.assert_called_once_with(self.output, self.destination, regular=False, phase="live",
                                     timeout=watch.simulator_logs.TIMEOUT)
        self.assertEqual([call.args[2] for call in sample.call_args_list], ["host-first", "host-final"])
        collect.assert_called_once()
        record = json.loads((self.destination / "host-polls.json").read_text())
        self.assertEqual(record["counts"]["simulator:query-timeout"], 1)
        self.assertEqual(record["counts"]["simulator:listed-not-running"], 2)

    def test_log_checkpoint_is_clipped_to_polling_and_publication_failure_keeps_final_collection(self):
        ticks = iter([0, 1, 2, 104])
        with mock.patch.object(watch, "product_evidence"), \
                mock.patch.object(watch, "sample_host", return_value=self.empty) as sample, \
                mock.patch.object(watch, "bounded_file", return_value=0), \
                mock.patch.object(watch, "start_live_log", return_value=self.live), \
                mock.patch.object(watch.simulator_logs, "collect", side_effect=OSError("synthetic")) as logs, \
                mock.patch.object(watch.launch, "collect") as collect:
            watch.observe(UDID, watch.launch.BUNDLE, self.app, self.test_bundle,
                          self.destination, 140, monotonic=lambda: next(ticks, 200),
                          sleep=lambda _: None, scope_root=self.output)
        self.assertEqual(logs.call_args.kwargs["timeout"], 1)
        self.assertEqual([call.args[2] for call in sample.call_args_list], ["host-first", "host-final"])
        collect.assert_called_once()
        self.assertIn("readiness-deadline", (self.destination / "observer.status.txt").read_text())

    def test_detecting_poll_is_sampled_once_and_regular_log_scope_is_its_own(self):
        destination = self.output / "diagnostics/live-regular-readiness"
        clock = {"now": 0.0}
        def sleep(seconds):
            clock["now"] += max(seconds, 1)
        found = {"query_status": "completed", "host_pids": [41]}
        with mock.patch.object(watch, "product_evidence"), \
                mock.patch.object(watch, "sample_host", side_effect=lambda udid, path, label, runner, observation=None:
                                  observation or self.empty) as sample, \
                mock.patch.object(watch, "host_pids", side_effect=[self.empty, found]), \
                mock.patch.object(watch, "simulator_services"), \
                mock.patch.object(watch, "bounded_file", return_value=0), \
                mock.patch.object(watch, "start_live_log", return_value=self.live), \
                mock.patch.object(watch.simulator_logs, "collect") as logs, \
                mock.patch.object(watch.launch, "collect"):
            watch.observe(UDID, watch.launch.BUNDLE, self.app, self.test_bundle,
                          destination, 140, monotonic=lambda: clock["now"], sleep=sleep,
                          scope_root=self.output)
        self.assertEqual([call.args[2] for call in sample.call_args_list],
                         ["host-first", "host-detected", "host-after-30s", "host-final"])
        self.assertEqual(sample.call_args_list[1].kwargs["observation"], found)
        self.live.correlate.assert_any_call([41])
        self.assertTrue(logs.call_args.kwargs["regular"])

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

    def test_sample_host_publishes_query_status_and_samples_only_returned_pids(self):
        result = subprocess.CompletedProcess([], 0, f"41 /Library/Developer/CoreSimulator/Devices/{UDID}/X/Persona.app/Persona\n", "")
        services = completed(launchctl(("41", "-", f"UIKitApplication:{BUNDLE}[ab]")))
        runner = lambda command, **kwargs: services if command[0] == "xcrun" else result
        with mock.patch.object(watch, "bounded_file", return_value=0) as bounded:
            observation = watch.sample_host(UDID, self.destination, "host-first", runner)
        self.assertEqual(observation["query_status"], "completed")
        self.assertEqual(observation["host_pids"], [41])
        bounded.assert_called_once()
        record = json.loads((self.destination / "host-first.json").read_text())
        self.assertEqual(record["query_status"], "completed")
        self.assertEqual(record["host_pids"], [41])
        self.assertEqual(record["simulator"]["service_state"], "running")
        self.assertEqual(record["simulator"]["simulator_pids"], [41])

    def test_failed_simulator_query_does_not_hide_host_pids_and_both_are_correlated(self):
        result = subprocess.CompletedProcess([], 0, "", "")
        failure = completed(code=149, stderr=b"device is not booted")
        runner = lambda command, **kwargs: failure if command[0] == "xcrun" else result
        observation = watch.sample_host(UDID, self.destination, "host-final", runner)
        record = json.loads((self.destination / "host-final.json").read_text())
        self.assertEqual((record["query_status"], record["host_pids"]), ("completed", []))
        self.assertEqual(record["simulator"]["query_status"], "query-failed")
        self.assertEqual(record["simulator"]["failure_reason"], "device-not-booted")
        self.assertIn("unknown, not absent", record["note"])
        live = mock.Mock()
        watch.correlate_live(live, observation)
        live.correlate.assert_not_called()
        watch.correlate_live(live, {"host_pids": [41], "simulator": {"simulator_pids": [52, 41]}})
        live.correlate.assert_called_once_with([41, 52])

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
                          self.destination, 140, monotonic=monotonic, sleep=lambda _: None,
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
                    watch.observe(UDID, watch.launch.BUNDLE, app, tests, destination, 900, scope_root=root)
            self.assertTrue((destination / "observer.status.txt").read_text().startswith("collection incomplete;"))
            path = destination / "product-0-architecture.txt"
            self.assertEqual(path.read_text(), "unavailable: product collection incomplete\n")
            self.assertEqual(path.with_suffix(".txt.status.txt").read_text(), "incomplete\n")


if __name__ == "__main__":
    unittest.main()
