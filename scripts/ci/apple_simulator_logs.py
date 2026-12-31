"""Summarize Persona and SpringBoard unified-log events inside one owned readiness simulator.

The query runs `log show` through `simctl spawn` on the probe's own simulator and covers only
that probe's readiness interval. The report keeps counts, categories and a few bounded recent
messages, or an explicit collection status. It never establishes a launch cause by itself.
"""

from collections import Counter, deque
from datetime import datetime, timedelta, timezone
import json
import os
from pathlib import Path
import re
import selectors
import subprocess
import time

import apple_launch_diagnostics as launch

TIMEOUT = 15
MAX_RAW_BYTES = 2 * 1024 * 1024
MAX_LINE = 64 * 1024
MAX_MESSAGE = 400
RECENT = 12
PHASES = ("live", "postmortem")
LEVELS = ("Default", "Info", "Debug", "Error", "Fault")
DEVICE_PATH = re.compile(r"/CoreSimulator/Devices/([0-9A-Fa-f-]{36})/")
CLUES = [(name, re.compile(pattern, re.I)) for name, pattern in (
    ("watchdog", r"\bwatchdog\b|0x8badf00d"),
    ("dynamic-loader", r"\bdyld\b|library not loaded|symbol not found"),
    ("code-signing", r"code ?sign(?:ing|ature)?\b|invalid signature"),
    ("crash", r"\bcrash(?:ed|ing)?\b|uncaught exception|\bEXC_[A-Z_]+|\bSIGABRT\b"),
    ("denial", r"\bdenied\b|\brefused\b|not permitted"),
    ("termination", r"\bterminat(?:e|ed|ing|ion)\b|\bexited\b|\bjetsam\b"),
    ("test-bundle", r"\bxctest|test bundle|bundle ?inject"),
    ("launch", r"\blaunch(?:ing|ed|es)?\b|FBSOpenApplication"),
    ("scene", r"\bscene\b|FBScene|\bforeground\b|\bbackground\b"),
)]
NOTABLE = {"watchdog", "dynamic-loader", "code-signing", "crash", "denial", "termination"}


class LineLimitError(ValueError):
    """One log record exceeded the per-line bound."""


def command(context, start, end):
    """Whole-second bounds that cover the window; records are clipped exactly on read."""
    first = start.astimezone(timezone.utc).replace(microsecond=0)
    last = end.astimezone(timezone.utc)
    if last.microsecond:
        last = last.replace(microsecond=0) + timedelta(seconds=1)
    bundle = context["bundle_id"]
    predicate = ('(process == "Persona" AND processImagePath ENDSWITH "/Persona.app/Persona") OR '
                 f'(process == "SpringBoard" AND eventMessage CONTAINS[c] "{bundle}")')
    return ["xcrun", "simctl", "spawn", context["udid"], "log", "show", "--style", "ndjson", "--info",
            "--start", first.strftime("%Y-%m-%d %H:%M:%S") + "+00:00",
            "--end", last.strftime("%Y-%m-%d %H:%M:%S") + "+00:00", "--predicate", predicate]


class Summary:
    """Fold scoped records into counts and bounded recent samples while they are read."""

    def __init__(self, udid=None, bundle=None, start=None, end=None):
        self.udid, self.bundle, self.start, self.end = udid, bundle, start, end
        self.leading = True
        self.skipped = Counter()
        self.processes = {name: {"event_count": 0, "first": None, "last": None, "levels": Counter(),
                                 "clues": {}, "recent": deque(maxlen=RECENT), "notable": deque(maxlen=RECENT)}
                          for name in ("Persona", "SpringBoard")}

    def line(self, raw):
        entry = launch.log_entry(raw, self.leading)
        if entry is None:
            return
        self.leading = False
        if launch.log_summary_record(entry):
            return
        try:
            path, message = entry["processImagePath"], entry["eventMessage"]
            if not isinstance(path, str) or not isinstance(message, str):
                raise TypeError()
            stamp = launch.log_timestamp(entry["timestamp"])
        except (KeyError, TypeError, ValueError):
            self.skipped["incomplete-record"] += 1
            return
        if not self.start <= stamp <= self.end:
            self.skipped["outside-window"] += 1
            return
        device = DEVICE_PATH.search(path)
        if device and device[1].upper() != self.udid:
            self.skipped["other-device"] += 1
            return
        if path.endswith("/Persona.app/Persona"):
            process = "Persona"
        elif path.endswith("/SpringBoard.app/SpringBoard") and (
                launch.anchored(self.bundle, message) or launch.anchored(self.bundle + ".tests", message)):
            process = "SpringBoard"
        else:
            self.skipped["out-of-scope"] += 1
            return
        self.record(process, stamp, entry.get("messageType"), message)

    def record(self, process, stamp, level, message):
        when = stamp.astimezone(timezone.utc).isoformat(timespec="microseconds")
        level = level if level in LEVELS else "Other"
        clue = next((name for name, pattern in CLUES if pattern.search(message)), "other")
        observation = self.processes[process]
        observation["event_count"] += 1
        observation["first"] = min(observation["first"] or when, when)
        observation["last"] = max(observation["last"] or when, when)
        observation["levels"][level] += 1
        bucket = observation["clues"].setdefault(clue, {"count": 0, "first": when, "last": when})
        bucket["count"] += 1
        bucket["first"], bucket["last"] = min(bucket["first"], when), max(bucket["last"], when)
        # The existing launch collector's secret filter applies to every exported message.
        text = "[withheld]" if launch.SECRET.search(message) else message[:MAX_MESSAGE]
        sample = {"timestamp": when, "level": level, "clue": clue, "message": text}
        observation["recent"].append(sample)
        if level in ("Error", "Fault") or clue in NOTABLE:
            observation["notable"].append(sample)

    def export(self, query):
        completed = query["status"] == "completed"
        processes = {}
        for name, observation in self.processes.items():
            count = observation["event_count"]
            processes[name] = {
                "status": "observed" if count else ("absent" if completed else "unavailable"),
                "event_count": count, "first": observation["first"], "last": observation["last"],
                "levels": dict(observation["levels"]), "clues": observation["clues"],
                "recent": list(observation["recent"]), "notable": list(observation["notable"]),
            }
        return processes


def run(argv, summary, timeout, popen=subprocess.Popen, monotonic=time.monotonic):
    """Stream one bounded query into the summary; return only a fixed status, never raw stderr."""
    if timeout <= 0:
        return {"status": "deadline", "exit_code": None}
    try:
        process = popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                        stderr=subprocess.PIPE, bufsize=0)
    except (OSError, subprocess.SubprocessError):
        return {"status": "start-failure", "exit_code": None}
    deadline = monotonic() + timeout
    errors = bytearray()
    pending = bytearray()
    size = 0
    try:
        with selectors.DefaultSelector() as selector:
            selector.register(process.stdout, selectors.EVENT_READ, "events")
            selector.register(process.stderr, selectors.EVENT_READ, "errors")
            while selector.get_map():
                remaining = deadline - monotonic()
                if remaining <= 0:
                    raise TimeoutError()
                for key, _ in selector.select(remaining):
                    chunk = os.read(key.fd, 8192)
                    if not chunk:
                        selector.unregister(key.fileobj)
                        continue
                    if key.data == "errors":
                        # Only a short prefix is kept, to pick a fixed failure category.
                        errors.extend(chunk[:max(0, 4096 - len(errors))])
                        continue
                    size += len(chunk)
                    if size > MAX_RAW_BYTES:
                        raise launch.OutputLimitError()
                    pending.extend(chunk)
                    while (newline := pending.find(b"\n")) >= 0:
                        line = bytes(pending[:newline])
                        del pending[:newline + 1]
                        summary.line(line)
                    if len(pending) > MAX_LINE:
                        raise LineLimitError()
        summary.line(bytes(pending))
        code = process.wait(timeout=max(0, deadline - monotonic()))
        if code:
            return {"status": "exit-error", "exit_code": code, "failure_reason": launch.simctl_failure(bytes(errors))}
        return {"status": "completed", "exit_code": 0}
    except (TimeoutError, subprocess.TimeoutExpired):
        return {"status": "timeout", "exit_code": None}
    except launch.OutputLimitError:
        return {"status": "output-limit", "exit_code": None}
    except LineLimitError:
        return {"status": "line-limit", "exit_code": None}
    except launch.StreamParseError:
        return {"status": "parse-failure", "exit_code": None}
    except OSError:
        return {"status": "read-failure", "exit_code": None}
    finally:
        if process.poll() is None:
            process.kill()
            process.wait()
        process.stdout.close()
        process.stderr.close()


def collect(scope_root, destination, *, regular=False, phase="live", timeout=TIMEOUT, now=None,
            popen=subprocess.Popen, monotonic=time.monotonic):
    """Publish `simulator-log-<phase>.json` for the phone or regular-iPad probe and return it.

    A scope failure is reported as a not-run query with its fixed category. Events read
    before a timeout or limit are kept, and the report is then marked incomplete.
    """
    if phase not in PHASES:
        raise ValueError("unknown simulator log phase")
    current = now or datetime.now(timezone.utc)
    report = {"phase": phase, "captured_at": current.isoformat(), "scope": None}
    try:
        context, start, end = launch.observation_scope(Path(scope_root), current, regular=regular)
    except launch.ScopeValidationError as error:
        summary = Summary()
        query = {"status": "not-run", "exit_code": None, "reason": error.category}
    else:
        start, end = start.astimezone(timezone.utc), end.astimezone(timezone.utc)
        report["scope"] = {"udid": context["udid"], "bundle_id": context["bundle_id"],
                           "start": start.isoformat(), "end": end.isoformat()}
        summary = Summary(context["udid"], context["bundle_id"], start, end)
        query = run(command(context, start, end), summary, timeout, popen=popen, monotonic=monotonic)
    report["query"] = query
    report["complete"] = query["status"] == "completed"
    report["skipped_records"] = dict(summary.skipped)
    report["processes"] = summary.export(query)
    report["note"] = "Scoped simulator log observation only; no launch cause established."
    destination = Path(destination)
    destination.mkdir(parents=True, exist_ok=True)
    launch.publish(destination / f"simulator-log-{phase}.json", json.dumps(report, indent=2) + "\n")
    return report
