"""Collect a bounded summary of unified log messages inside one readiness simulator."""

from datetime import datetime, timedelta, timezone
import json
import os
from pathlib import Path
import re
import selectors
import subprocess
import time

import apple_launch_diagnostics as launch


TIMEOUT = 4.0
CLEANUP_SECONDS = 0.15
MAX_BYTES = 1024 * 1024  # stdout and stderr combined
MAX_LINE = 64 * 1024
MAX_EVENTS = 1024  # includes records discarded by the exact scope filter
DEVICE_PATH = re.compile(r"/CoreSimulator/Devices/([^/]+)/")
CLUES = [(name, re.compile(pattern, re.I)) for name, pattern in (
    ("watchdog", r"\bwatchdog\b|0x8badf00d"),
    ("dynamic-loader", r"\bdyld\b|library not loaded|symbol not found"),
    ("code-signing", r"code sign(?:ing|ature)|invalid signature"),
    ("crash", r"\bcrash(?:ed)?\b|uncaught exception|\bEXC_\w+|\bSIGABRT\b"),
    ("denial", r"\bdenied\b|\brefused\b|not permitted"),
    ("termination", r"\bterminat(?:e|ed|ing|ion)\b|\bexited\b|\bjetsam\b"),
    ("test-bundle", r"xctest|test bundle|bundle inject"),
    ("launch", r"\blaunch(?:ing|ed|es)?\b|FBSOpenApplication"),
    ("scene", r"\bscene\b|FBScene|\bforeground\b|\bbackground\b"),
)]


def _command(context, start, end):
    # log show accepts whole seconds and a colonless offset. Include the last
    # fractional second, then enforce the inclusive microsecond bounds on read.
    date_format = "%Y-%m-%d %H:%M:%S+0000"
    predicate = ('type == logEvent AND ((process == "Persona" AND processImagePath '
                 'ENDSWITH "/Persona.app/Persona") OR (process == "SpringBoard" AND '
                 'composedMessage CONTAINS[c] "' + context["bundle_id"] + '"))')
    return ["xcrun", "simctl", "spawn", context["udid"], "log", "show", "--style", "ndjson",
            "--info", "--debug", "--timezone", "UTC", "--start", start.strftime(date_format),
            "--end", (end + timedelta(seconds=1)).strftime(date_format), "--predicate", predicate]


class _Limit(Exception):
    """Only fixed collector limit names may be used here."""


class _Events:
    def __init__(self, context, start, end, processes):
        self.context = context
        self.start, self.end = start, end
        self.processes = processes
        self.lines = 0
        self.pending = bytearray()

    def feed(self, chunk):
        pieces = chunk.split(b"\n")
        for index, piece in enumerate(pieces):
            if len(self.pending) + len(piece) > MAX_LINE:
                raise _Limit("line-limit")
            self.pending.extend(piece)
            if index < len(pieces) - 1:
                self.record()
                self.pending.clear()

    def record(self):
        if not self.pending.strip():
            return
        entry = launch.ndjson(self.pending)
        # 'log show --style ndjson' terminates with a count, even on an empty store.
        if (set(entry) == {"count", "finished"} and entry["finished"] == 1
                and type(entry["count"]) is int and entry["count"] >= 0):
            return
        if self.lines >= MAX_EVENTS:
            raise _Limit("event-limit")
        self.lines += 1
        path = entry.get("processImagePath")
        message = entry.get("eventMessage")
        stamp = entry.get("timestamp")
        if not all(isinstance(field, str) for field in (path, message, stamp)):
            raise launch.StreamParseError()
        stamp = launch.log_timestamp(stamp)
        if not self.start <= stamp <= self.end:
            return
        device = DEVICE_PATH.search(path)
        if device and device[1].upper() != self.context["udid"]:
            return
        if path.endswith("/Persona.app/Persona"):
            process = "Persona"
        elif path.endswith("/SpringBoard.app/SpringBoard"):
            bundle = self.context["bundle_id"]
            if not (launch.anchored(bundle, message) or launch.anchored(bundle + ".tests", message)):
                return
            process = "SpringBoard"
        else:
            return

        when = stamp.astimezone(timezone.utc).isoformat(timespec="microseconds")
        clue = next((name for name, pattern in CLUES if pattern.search(message)), "other")
        observation = self.processes[process]
        observation["event_count"] += 1
        bucket = observation["clues"].setdefault(clue, {"count": 0, "first": when, "last": when})
        bucket["count"] += 1
        bucket["first"] = min(bucket["first"], when)
        bucket["last"] = max(bucket["last"], when)


def _query(command, events, deadline):
    read_until = deadline - CLEANUP_SECONDS
    if time.monotonic() >= read_until:
        return {"status": "deadline", "returncode": None}
    try:
        # Inherit the observer's group so an interrupted observer's shell can
        # reap the entire job. Only this direct child is killed on a local limit.
        process = subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, bufsize=0)
    except (OSError, subprocess.SubprocessError):
        return {"status": "start-failed", "returncode": None}
    status = "read-failed"
    try:
        size = 0
        with selectors.DefaultSelector() as selector:
            for stream in (process.stdout, process.stderr):
                selector.register(stream, selectors.EVENT_READ)
            while selector.get_map():
                remaining = read_until - time.monotonic()
                if remaining <= 0:
                    raise TimeoutError()
                for key, _ in selector.select(remaining):
                    chunk = os.read(key.fd, min(8192, MAX_BYTES - size + 1))
                    size += len(chunk)
                    if size > MAX_BYTES:
                        raise _Limit("byte-limit")
                    if not chunk:
                        selector.unregister(key.fileobj)
                    if key.fileobj is process.stdout:
                        if chunk:
                            events.feed(chunk)
                        else:
                            events.record()  # final record may have no newline
        code = process.wait(timeout=max(0, read_until - time.monotonic()))
        status = "completed" if code == 0 else "exit-error"
    except _Limit as error:
        status = str(error)
    except (TimeoutError, subprocess.TimeoutExpired):
        status = "deadline"
    except (ValueError, OverflowError, RecursionError):
        status = "malformed-output"
    except (OSError, subprocess.SubprocessError):
        status = "read-failed"
    finally:
        process.stdout.close()
        process.stderr.close()
        if process.poll() is None:
            process.kill()
            try:
                process.wait(timeout=max(0, deadline - time.monotonic()))
            except subprocess.TimeoutExpired:
                status = "deadline"
    return {"status": status, "returncode": process.returncode}


def collect(scope_root, destination, *, regular=False, now=None, deadline=None, postmortem=False):
    """Return and atomically publish a JSON-ready report for the phone or regular iPad.

    now is an aware snapshot time (defaults to the current UTC time). deadline
    is an optional absolute time.monotonic() cutoff for the whole query.
    Each phase retains its latest query status. Nonempty observations also
    get a live or postmortem snapshot, with a -partial suffix on incomplete reads.
    Use a destination directory per readiness invocation and pass postmortem=True
    on fallback so a later query cannot replace any live observation.
    """
    stop = time.monotonic() + TIMEOUT
    if deadline is not None:
        stop = min(stop, deadline)
    processes = {name: {"event_count": 0, "clues": {}} for name in ("Persona", "SpringBoard")}
    phase = "postmortem" if postmortem else "live"
    report = {"phase": phase, "scope": None, "processes": processes}
    try:
        current = datetime.now(timezone.utc) if now is None else now
        if not isinstance(current, datetime) or current.utcoffset() is None:
            raise launch.ScopeContextTimeError()
        context, start, end = launch.observation_scope(Path(scope_root), current, regular=regular)
    except launch.ScopeValidationError as error:
        query = {"status": "not-run", "reason": error.category, "returncode": None}
    else:
        start = start.astimezone(timezone.utc)
        end = end.astimezone(timezone.utc)
        report["scope"] = {"udid": context["udid"], "bundle_id": context["bundle_id"],
                           "start": start.isoformat(), "end": end.isoformat()}
        events = _Events(context, start, end, processes)
        query = _query(_command(context, start, end), events, stop)
    report["query"] = query
    for observation in processes.values():
        if observation["event_count"]:
            observation["status"] = "observed"
        elif query["status"] == "completed":
            observation["status"] = "absent"
        else:
            observation["status"] = "unavailable"

    destination = Path(destination)
    data = json.dumps(report, indent=2) + "\n"
    try:
        destination.mkdir(parents=True, exist_ok=True)
        if any(item["event_count"] for item in processes.values()):
            suffix = ".json" if query["status"] == "completed" else "-partial.json"
            launch.publish(destination / ("simulator-log-" + phase + suffix), data)
        query_file = "simulator-log-postmortem-query.json" if postmortem else "simulator-log-query.json"
        launch.publish(destination / query_file, data)
    except OSError:
        raise launch.StatusPublicationError("simulator-log-publication-failed") from None
    return report
