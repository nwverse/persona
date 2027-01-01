"""Simulator-side readiness log summaries stay scoped, bounded and explicit about collection failures."""
from datetime import datetime, timedelta, timezone
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import textwrap
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts/ci"))
import apple_simulator_logs as logs

launch = logs.launch
UDID = "11111111-1111-1111-1111-111111111111"
OTHER = "22222222-2222-2222-2222-222222222222"
START = datetime(2026, 1, 1, 12, 0, 0, 250000, tzinfo=timezone.utc)
NOW = START + timedelta(minutes=20)
APP = f"/Users/runner/Library/Developer/CoreSimulator/Devices/{UDID}/data/Containers/Bundle/Application/X/Persona.app/Persona"
OTHER_APP = APP.replace(UDID, OTHER)
SPRINGBOARD = "/Library/Developer/CoreSimulator/Volumes/iOS/RuntimeRoot/System/Library/CoreServices/SpringBoard.app/SpringBoard"
HEADER = 'Filtering the log data using "process == \\"Persona\\""'


def event(stamp, message, path=APP, level="Default"):
    return {"timestamp": stamp, "processImagePath": path, "eventMessage": message, "messageType": level,
            "privateField": "DO NOT EXPORT"}


class SimulatorLogTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.destination = self.root / "diagnostics/live-readiness"
        self.record(False)
        self.argv = []

    def record(self, regular, udid=UDID):
        context = "regular-readiness-context.json" if regular else launch.CONTEXT
        (self.root / context).write_text(json.dumps({"udid": udid, "bundle_id": launch.BUNDLE,
                                                     "started_at": START.isoformat()}))
        (self.root / ("regular-simulator.log" if regular else "simulator.log")).write_text(udid + "\n")

    def popen(self, script):
        def start(argv, **kwargs):
            self.argv.append(argv)
            return subprocess.Popen([sys.executable, "-c", textwrap.dedent(script)], **kwargs)
        return start

    def emit(self, *lines, tail="", code=0):
        body = "".join(f"print({line!r}, flush=True)\n" for line in lines)
        return self.popen("import sys, time\n" + body + tail + f"\nsys.exit({code})\n")

    def collect(self, popen, **kwargs):
        kwargs.setdefault("now", NOW)
        return logs.collect(self.root, self.destination, popen=popen, **kwargs)

    def published(self, phase="live"):
        return json.loads((self.destination / f"simulator-log-{phase}.json").read_text())

    def test_command_targets_the_owned_simulator_with_covering_whole_second_bounds(self):
        report = self.collect(self.emit())
        argv, = self.argv
        self.assertEqual(argv[:9], ["xcrun", "simctl", "spawn", UDID, "log", "show", "--style", "ndjson", "--info"])
        self.assertEqual(argv[argv.index("--start") + 1], "2026-01-01 12:00:00+00:00")
        # The 900-second window ends at 12:15:00.25, so the query covers the whole last second.
        self.assertEqual(argv[argv.index("--end") + 1], "2026-01-01 12:15:01+00:00")
        predicate = argv[argv.index("--predicate") + 1]
        self.assertIn('process == "Persona" AND processImagePath ENDSWITH "/Persona.app/Persona"', predicate)
        self.assertIn(f'process == "SpringBoard" AND eventMessage CONTAINS[c] "{launch.BUNDLE}"', predicate)
        self.assertEqual(report["scope"], {"udid": UDID, "bundle_id": launch.BUNDLE,
                                           "start": START.isoformat(), "end": (START + timedelta(seconds=900)).isoformat()})
        self.assertEqual(report["query"], {"status": "completed", "exit_code": 0})
        self.assertTrue(report["complete"])
        self.assertEqual({name: item["status"] for name, item in report["processes"].items()},
                         {"Persona": "absent", "SpringBoard": "absent"})
        self.assertEqual(self.published(), report)

    def test_filter_notice_offsets_scope_and_secrets_are_handled_while_reading(self):
        lines = [
            HEADER, "",
            json.dumps(event("2026-01-01 04:01:00.000000-0800", "Launching test host")),
            json.dumps(event("2026-01-01T17:32:00.5+05:30", "Library not loaded: @rpath/X", level="Error")),
            json.dumps(event("2026-01-01T12:03:00Z", "token=synthetic-private-value")),
            json.dumps(event("2026-01-01 12:00:00.100000+0000", "before the window")),
            json.dumps(event("2026-01-01 12:04:00.000000+0000", "other device", path=OTHER_APP)),
            json.dumps(event("2026-01-01 12:05:00.000000+0000", f"Scene for {launch.BUNDLE} terminated",
                             path=SPRINGBOARD, level="Info")),
            json.dumps(event("2026-01-01 12:05:30.000000+0000", f"Scene for {launch.BUNDLE}x", path=SPRINGBOARD)),
            json.dumps(event("2026-01-01 12:06:00.000000+0000", "unrelated", path="/usr/libexec/lsd")),
            json.dumps({"timestamp": "2026-01-01 12:07:00+0000", "processImagePath": APP}),
            json.dumps({"count": 9, "finished": 1}),
        ]
        report = self.collect(self.emit(*lines))
        self.assertEqual(report["query"]["status"], "completed")
        persona, springboard = report["processes"]["Persona"], report["processes"]["SpringBoard"]
        self.assertEqual(persona["status"], "observed")
        self.assertEqual(persona["event_count"], 3)
        self.assertEqual((persona["first"], persona["last"]),
                         ("2026-01-01T12:01:00.000000+00:00", "2026-01-01T12:03:00.000000+00:00"))
        self.assertEqual(persona["levels"], {"Default": 2, "Error": 1})
        self.assertEqual(set(persona["clues"]), {"launch", "dynamic-loader", "other"})
        self.assertEqual([item["message"] for item in persona["recent"]],
                         ["Launching test host", "Library not loaded: @rpath/X", "[withheld]"])
        self.assertEqual([item["clue"] for item in persona["notable"]], ["dynamic-loader"])
        self.assertEqual(springboard["event_count"], 1)
        self.assertEqual(springboard["clues"]["termination"]["count"], 1)
        self.assertEqual(report["skipped_records"], {"outside-window": 1, "other-device": 1,
                                                     "out-of-scope": 2, "incomplete-record": 1})
        exported = json.dumps(self.published())
        for private in ("DO NOT EXPORT", "synthetic-private-value", OTHER, "unrelated"):
            self.assertNotIn(private, exported)

    def test_partial_reads_keep_events_and_never_claim_absence(self):
        first = json.dumps(event("2026-01-01 12:01:00+0000", "Launching test host"))
        cases = [
            ("parse-failure", self.emit(first, HEADER)),
            ("timeout", self.emit(first, tail="time.sleep(30)")),
        ]
        for status, popen in cases:
            with self.subTest(status=status):
                report = self.collect(popen, timeout=1 if status == "timeout" else logs.TIMEOUT)
                self.assertEqual(report["query"]["status"], status)
                self.assertFalse(report["complete"])
                self.assertEqual(report["processes"]["Persona"]["event_count"], 1)
                self.assertEqual(report["processes"]["SpringBoard"]["status"], "unavailable")

    def test_failed_queries_have_fixed_statuses(self):
        report = self.collect(self.popen(
            "import sys\nsys.stderr.write('Unable to lookup in current state: Shutdown /private/path')\nsys.exit(149)\n"))
        self.assertEqual(report["query"], {"status": "exit-error", "exit_code": 149,
                                           "failure_reason": "device-not-booted"})
        self.assertNotIn("/private/path", json.dumps(self.published()))
        self.assertEqual(report["processes"]["Persona"]["status"], "unavailable")
        def missing(argv, **kwargs):
            raise FileNotFoundError("synthetic private tool path")
        self.assertEqual(self.collect(missing)["query"], {"status": "start-failure", "exit_code": None})
        with mock.patch.object(logs, "MAX_RAW_BYTES", 64):
            self.assertEqual(self.collect(self.emit("x" * 80))["query"]["status"], "output-limit")
        with mock.patch.object(logs, "MAX_LINE", 16):
            self.assertEqual(self.collect(self.popen("import sys\nsys.stdout.write('x' * 40)\n"))["query"]["status"],
                             "line-limit")
        self.argv.clear()
        self.assertEqual(self.collect(self.emit(), timeout=0)["query"], {"status": "deadline", "exit_code": None})
        self.assertEqual(self.argv, [])

    def test_scope_failures_are_published_as_not_run_and_regular_uses_its_own_context(self):
        (self.root / launch.CONTEXT).unlink()
        report = self.collect(self.emit(), phase="postmortem")
        self.assertEqual(report["query"], {"status": "not-run", "exit_code": None, "reason": "scope-context-fields"})
        self.assertIsNone(report["scope"])
        self.assertEqual(self.published("postmortem")["processes"]["Persona"]["status"], "unavailable")
        self.assertEqual(self.argv, [])
        self.record(False)
        late = self.collect(self.emit(), now=START + timedelta(hours=3))
        self.assertEqual(late["query"]["reason"], "scope-context-time")
        self.record(True, OTHER)
        regular = logs.collect(self.root, self.root / "live-regular-readiness", regular=True,
                               now=NOW, popen=self.emit())
        self.assertEqual(regular["scope"]["udid"], OTHER)
        self.assertEqual(self.argv[-1][3], OTHER)
        with self.assertRaises(ValueError):
            self.collect(self.emit(), phase="other")


if __name__ == "__main__":
    unittest.main()
