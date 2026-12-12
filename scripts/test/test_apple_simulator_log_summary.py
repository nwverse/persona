"""Exercise the real pipe reader with local fixture processes only."""

from datetime import datetime, timedelta, timezone
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "ci"))
import apple_launch_diagnostics as launch
import apple_simulator_log_summary as summary


PHONE = "AAAAAAAA-AAAA-4AAA-AAAA-AAAAAAAAAAAA"
IPAD = "BBBBBBBB-BBBB-4BBB-BBBB-BBBBBBBBBBBB"
START = datetime(2026, 1, 5, 23, 59, 58, 123456, tzinfo=timezone.utc)
END = START + timedelta(seconds=3, microseconds=654321)
BUNDLE = launch.BUNDLE
PRIVATE = "/Users/private/shared/password=raw-credential"
PERSONA = "/data/Containers/Bundle/Application/X/Persona.app/Persona"
SPRINGBOARD = "/System/Library/CoreServices/SpringBoard.app/SpringBoard"
POPEN = subprocess.Popen


def row(path=PERSONA, message=PRIVATE, stamp=START):
    return {"processImagePath": path, "eventMessage": message,
            "timestamp": stamp.strftime("%Y-%m-%d %H:%M:%S.%f%z"),
            "senderImagePath": PRIVATE, "subsystem": PRIVATE, "unused": PRIVATE}


def output(*entries):
    payload = b"\n".join(json.dumps(entry).encode() for entry in entries)
    return "import sys\nsys.stdout.buffer.write(" + repr(payload) + ")"


class SimulatorLogSummaryTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.dest = self.root / "diagnostics"
        self.context(launch.CONTEXT, "simulator.log", PHONE, START)
        self.context("regular-readiness-context.json", "regular-simulator.log",
                     IPAD, START - timedelta(minutes=5))
        self.calls = []

    def context(self, filename, simulator, udid, start, bundle=BUNDLE):
        (self.root / filename).write_text(json.dumps({
            "started_at": start.isoformat(), "udid": udid, "bundle_id": bundle}))
        (self.root / simulator).write_text(udid + "\n")

    def collect(self, source="", **kwargs):
        def spawn(command, **options):
            self.calls.append(command)
            self.assertEqual(command[:3], ["xcrun", "simctl", "spawn"])
            self.assertEqual(command[4:6], ["log", "show"])
            self.assertIs(options["stdin"], subprocess.DEVNULL)
            self.assertFalse(options.get("shell"))
            self.assertFalse(options.get("start_new_session"))
            child = POPEN([sys.executable, "-I", "-c", source], **options)
            self.child = child
            return child

        kwargs.setdefault("now", END)
        with mock.patch.object(subprocess, "Popen", side_effect=spawn):
            result = summary.collect(self.root, self.dest, **kwargs)
        if hasattr(self, "child"):
            self.assertIsNotNone(self.child.poll(), "log query survived the collection budget")
        query_file = "simulator-log-postmortem-query.json" if kwargs.get("postmortem") else "simulator-log-query.json"
        self.assertEqual(json.loads((self.dest / query_file).read_text()), result)
        for artifact in self.dest.iterdir():
            contents = artifact.read_text()
            self.assertNotIn("raw-credential", contents)
            self.assertNotIn("CoreSimulator/Devices", contents)
            self.assertNotIn("eventMessage", contents)
            self.assertLess(len(contents), 8192)
        return result

    def test_inclusive_microseconds_offset_bundle_process_and_device(self):
        foreign = "/Library/Developer/CoreSimulator/Devices/" + IPAD
        owned = "/Library/Developer/CoreSimulator/Devices/" + PHONE
        result = self.collect(output(
            row(owned + PERSONA, "dyld: " + PRIVATE, END.astimezone(timezone(timedelta(hours=8)))),
            row(PERSONA, "Library not loaded " + PRIVATE, START),
            row(SPRINGBOARD, "launch request for <" + BUNDLE + "> " + PRIVATE),
            row(SPRINGBOARD, BUNDLE + ".tests denied " + PRIVATE),
            row(SPRINGBOARD, BUNDLE + ".production denied"),
            row(SPRINGBOARD, "prefix." + BUNDLE + " denied"),
            row(SPRINGBOARD, BUNDLE + ".tests-debug denied"),
            row(SPRINGBOARD, "launch for " + PHONE),
            row(foreign + PERSONA), row(foreign + SPRINGBOARD, BUNDLE),
            row(PERSONA + "Helper", BUNDLE), row("/Other.app/Persona", BUNDLE),
            row(PERSONA, BUNDLE, START - timedelta(microseconds=1)),
            row(PERSONA, BUNDLE, END + timedelta(microseconds=1)),
            {"finished": 1, "count": 14}))
        self.assertEqual(len(self.calls), 1)
        cmd = self.calls[0]
        self.assertEqual(cmd[3], PHONE)
        self.assertEqual(cmd[cmd.index("--start") + 1], "2026-01-05 23:59:58+0000")
        self.assertEqual(cmd[cmd.index("--end") + 1], "2026-01-06 00:00:02+0000")
        predicate = cmd[cmd.index("--predicate") + 1]
        for term in ('process == "Persona"', 'ENDSWITH "/Persona.app/Persona"',
                     'process == "SpringBoard"', 'CONTAINS[c] "' + BUNDLE + '"'):
            self.assertIn(term, predicate)
        self.assertEqual(result["scope"], {"udid": PHONE, "bundle_id": BUNDLE,
                                          "start": START.isoformat(), "end": END.isoformat()})
        self.assertEqual(result["query"], {"status": "completed", "returncode": 0})
        self.assertEqual(result["processes"]["Persona"], {"status": "observed", "event_count": 2,
                         "clues": {"dynamic-loader": {"count": 2, "first": START.isoformat(),
                                                      "last": END.isoformat()}}})
        spring = result["processes"]["SpringBoard"]
        self.assertEqual(spring["event_count"], 2)
        self.assertEqual(set(spring["clues"]), {"launch", "denial"})

    def test_regular_postmortem_clamps_to_owned_readiness_horizon(self):
        start = START - timedelta(minutes=5)
        end = start + timedelta(seconds=launch.READINESS_SECONDS)
        report = self.collect(output(row(stamp=end), row(stamp=end + timedelta(microseconds=1))),
                              regular=True, now=end + timedelta(minutes=10), postmortem=True)
        self.assertEqual(self.calls[0][3], IPAD)
        self.assertEqual(report["scope"]["start"], start.isoformat())
        self.assertEqual(report["scope"]["end"], end.isoformat())
        self.assertEqual(report["processes"]["Persona"]["event_count"], 1)
        self.assertEqual(report["processes"]["SpringBoard"]["status"], "absent")
        self.assertTrue((self.dest / "simulator-log-postmortem.json").is_file())

    def test_bad_scope_never_queries_another_simulator(self):
        for identity, log, bundle, start, reason in [
            (PHONE, IPAD, BUNDLE, START, "scope-owned-simulator"),
            (PHONE, PHONE, BUNDLE + ".prod", START, "scope-identity"),
            ("booted", "booted", BUNDLE, START, "scope-identity"),
            (PHONE, PHONE, BUNDLE, END + timedelta(seconds=1), "scope-context-time"),
            (PHONE, PHONE, BUNDLE, END - timedelta(hours=3), "scope-context-time"),
        ]:
            with self.subTest(reason=reason):
                self.context(launch.CONTEXT, "simulator.log", identity, start, bundle)
                (self.root / "simulator.log").write_text(log)
                report = self.collect()
                self.assertEqual(report["query"], {"status": "not-run", "reason": reason,
                                                   "returncode": None})
                self.assertIsNone(report["scope"])
                self.assertEqual(report["processes"]["Persona"]["status"], "unavailable")
        (self.root / "regular-simulator.log").unlink()
        report = self.collect(regular=True)
        self.assertEqual(report["query"]["reason"], "scope-owned-simulator")
        self.assertEqual(self.calls, [])

    def test_clean_empty_vs_failed_query_and_unparseable_output(self):
        for source, status, code, verdict in [
            (output({"count": 0, "finished": 1}), "completed", 0, "absent"),
            ("import sys; sys.stderr.write(%r); sys.exit(67)" % PRIVATE,
             "exit-error", 67, "unavailable"),
            ("print(%r)" % PRIVATE, "malformed-output", None, "unavailable"),
            (output({"error": PRIVATE}), "malformed-output", None, "unavailable"),
            (output(dict(row(), timestamp="2026-01-05 23:59:59")), "malformed-output", None,
             "unavailable"),
        ]:
            with self.subTest(status=status):
                report = self.collect(source)
                self.assertEqual(report["query"]["status"], status)
                if code is not None:
                    self.assertEqual(report["query"]["returncode"], code)
                self.assertEqual([item["status"] for item in report["processes"].values()],
                                 [verdict, verdict])

    def test_sanitized_start_failure(self):
        with mock.patch.object(subprocess, "Popen", side_effect=OSError(PRIVATE)):
            report = summary.collect(self.root, self.dest, now=END)
        self.assertEqual(report["query"], {"status": "start-failed", "returncode": None})
        self.assertNotIn(PRIVATE, (self.dest / "simulator-log-query.json").read_text())

    def test_publication_failure_only_exposes_fixed_category(self):
        with mock.patch.object(launch, "publish", side_effect=OSError(PRIVATE)):
            with self.assertRaisesRegex(launch.StatusPublicationError,
                                        "^simulator-log-publication-failed$"):
                self.collect()

    def test_byte_line_and_scanned_event_limits(self):
        for name, cap, source, status in [
            ("MAX_BYTES", 400, "import sys; sys.stderr.write('x' * 9000)", "byte-limit"),
            ("MAX_BYTES", 400, "print('x' * 9000)", "byte-limit"),
            ("MAX_LINE", 9000, "print('x' * 9001)", "line-limit"),
            ("MAX_EVENTS", 2, output(row(stamp=END + timedelta(seconds=2)), row(), row()),
             "event-limit"),
        ]:
            with self.subTest(status=status), mock.patch.object(summary, name, cap):
                report = self.collect(source)
                self.assertEqual(report["query"]["status"], status)
                self.assertEqual(report["processes"]["SpringBoard"]["status"], "unavailable")
                self.assertEqual(report["processes"]["Persona"]["event_count"],
                                 1 if status == "event-limit" else 0)

    def test_deadline_applies_before_spawn_during_reads_and_after_eof(self):
        report = self.collect(deadline=time.monotonic() - 1)
        self.assertEqual(self.calls, [])
        self.assertEqual(report["query"], {"status": "deadline", "returncode": None})
        for setup in ("", "os.close(1); os.close(2)"):
            before = time.monotonic()
            report = self.collect("import os, time\n" + setup + "\ntime.sleep(20)",
                                  deadline=before + 0.65)
            self.assertLess(time.monotonic() - before, 1.5)
            self.assertEqual(report["query"]["status"], "deadline")
            self.assertLess(report["query"]["returncode"], 0)
            self.assertEqual(report["processes"]["Persona"]["status"], "unavailable")

    def test_empty_postmortem_preserves_in_window_query_error(self):
        live = self.collect("raise SystemExit(67)")
        postmortem = self.collect(output({"count": 0, "finished": 1}), postmortem=True)
        self.assertEqual(postmortem["query"]["status"], "completed")
        self.assertEqual(live["query"], {"status": "exit-error", "returncode": 67})
        self.assertEqual(json.loads((self.dest / "simulator-log-query.json").read_text()), live)

    def test_fallback_retains_live_events_and_reports_its_own_outcome(self):
        report = self.collect(output(row(message="test bundle injected " + PRIVATE)))
        live = self.dest / "simulator-log-live.json"
        observed = live.read_bytes()
        self.assertEqual(json.loads(observed), report)
        for source, status in [
            (output({"count": 0, "finished": 1}), "completed"),
            ("raise SystemExit(9)", "exit-error"),
            (output(row(SPRINGBOARD, BUNDLE + " scene " + PRIVATE)) + "\nraise SystemExit(9)",
             "exit-error"),
        ]:
            attempt = self.collect(source, postmortem=True)
            self.assertEqual(attempt["query"]["status"], status)
            self.assertEqual(live.read_bytes(), observed)
        partial = self.dest / "simulator-log-postmortem-partial.json"
        self.assertEqual(json.loads(partial.read_bytes()), attempt)
        self.collect(output(row()) + "\nraise SystemExit(10)")
        self.assertTrue((self.dest / "simulator-log-live-partial.json").exists())
        self.assertEqual(live.read_bytes(), observed)
        (self.root / "simulator.log").unlink()
        attempt = self.collect()
        self.assertEqual(attempt["query"]["status"], "not-run")
        self.assertEqual(live.read_bytes(), observed)


if __name__ == "__main__":
    unittest.main()
