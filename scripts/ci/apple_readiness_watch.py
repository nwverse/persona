"""Observe one CI app-hosted test launch without changing its readiness contract."""

import argparse
from collections import Counter, deque
from datetime import datetime, timedelta, timezone
import json
import os
from pathlib import Path
import plistlib
import re
import signal
import subprocess
import time
from xml.parsers.expat import ExpatError

import apple_launch_diagnostics as launch
import apple_simulator_log_summary as simulator_logs

COMMAND_TIMEOUT = 20
POLL_SECONDS = 1
SAMPLE_AFTER = 30
FINISH_BEFORE = 35
MAX_SAMPLE_BYTES = 128 * 1024


def bounded_file(command, path, timeout=COMMAND_TIMEOUT, limit=MAX_SAMPLE_BYTES):
    """Run one bounded read-only command; retain only its bounded diagnostic output."""
    process = None
    code = 127
    try:
        launch.publish(path.with_suffix(path.suffix + ".status.txt"), "incomplete\n")
        temporary = path.with_suffix(path.suffix + ".command")
        with temporary.open("wb") as output:
            # The shell owns the observer's group. A separate session would let
            # this child escape the bounded cleanup while its parent is killed.
            process = subprocess.Popen(command, stdin=subprocess.DEVNULL,
                                       stdout=output, stderr=subprocess.STDOUT)
            try:
                code = process.wait(timeout=timeout)
            except subprocess.TimeoutExpired:
                # The command shares this process group; do not signal the
                # observer itself when only this command reaches its deadline.
                process.kill()
                process.wait()
                code = 124
        if code == 124 and temporary.stat().st_size == 0:
            temporary.write_text("unavailable: command timed out\n")
        temporary.replace(path)
        launch.publish(path.with_suffix(path.suffix + ".status.txt"), str(code) + "\n")
        if path.stat().st_size > limit:
            path.unlink()
            launch.publish_status(path.with_suffix(path.suffix + ".status.txt"), "output-limit\n")
        return code
    except (OSError, subprocess.SubprocessError) as error:
        launch.publish_status(path.with_suffix(path.suffix + ".status.txt"),
                              "unavailable: " + type(error).__name__ + "\n")
        return 127
    finally:
        try:
            if process is not None and process.poll() is None:
                # Reap an interrupted child here. A signal may arrive during
                # this cleanup too; finish the bounded kill/wait, then preserve
                # that interruption for observe()'s final collector.
                process.kill()
                process.wait()
        except KeyboardInterrupt:
            if process is not None and process.poll() is None:
                process.kill()
                process.wait()
            raise


def _pid_query(command, runner):
    """Return command status and private stdout. Only fixed stderr categories leave here."""
    try:
        result = runner(command, capture_output=True, text=True, errors="replace", timeout=5)
    except subprocess.TimeoutExpired:
        return {"query_status": "query-timeout", "exit_code": None, "failure_reason": "timed-out"}, ""
    except (OSError, subprocess.SubprocessError):
        return {"query_status": "query-failed", "exit_code": None, "failure_reason": "command-unavailable"}, ""
    if result.returncode == 0:
        return {"query_status": "completed", "exit_code": 0}, result.stdout
    stderr = (result.stderr or "")[:4096].lower()
    for phrase, reason in (("current state: shutdown", "device-shutdown"),
                           ("device is not booted", "device-not-booted"),
                           ("invalid device", "invalid-device"),
                           ("unable to boot", "boot-unavailable"),
                           ("operation timed out", "operation-timed-out"),
                           ("no such process", "no-such-process"),
                           ("connection refused", "connection-refused"),
                           ("connection invalid", "connection-invalid"),
                           ("no such file or directory", "file-not-found"),
                           ("permission denied", "permission-denied")):
        if phrase in stderr:
            break
    else:
        reason = "unrecognized-stderr" if stderr.strip() else "no-stderr"
    status = {"query_status": "query-failed", "exit_code": result.returncode, "failure_reason": reason}
    error = re.search(r"\(domain=(com\.apple\.CoreSimulator\.SimError|NSPOSIXErrorDomain|NSMachErrorDomain), code=(-?\d{1,9})\)",
                      (result.stderr or "")[:4096])
    if error:
        status.update(error_domain=error[1], error_code=int(error[2]))
    return status, ""


def _executable_pids(udid, runner, pid=None):
    """Match only the owned installed CI executable, including for a PID about to be sampled."""
    selection = ["-p", str(pid)] if pid is not None else ["-ax"]
    status, output = _pid_query(["ps", *selection, "-o", "pid=,comm="], runner)
    pattern = re.compile(r"\s*([1-9][0-9]*)\s+(/.*/CoreSimulator/Devices/" + re.escape(udid) +
                         r"/data/Containers/Bundle/Application/[^/]+/Persona\.app/Persona)")
    pids = set()
    for line in output.splitlines():
        match = pattern.fullmatch(line)
        if not match or (pid is not None and int(match[1]) != pid):
            continue
        # Different apps can install a binary with the same product name.
        try:
            with Path(match[2]).with_name("Info.plist").open("rb") as stream:
                info = plistlib.load(stream)
        except (OSError, ValueError, plistlib.InvalidFileException, ExpatError):
            status["verification_error"] = "unreadable-bundle-identity"
            continue
        if (isinstance(info, dict) and info.get("CFBundleIdentifier") == launch.BUNDLE
                and info.get("CFBundleExecutable") == "Persona"):
            pids.add(int(match[1]))
    return status, sorted(pids)


def host_pids(udid, runner=subprocess.run):
    """Keep the owned service-list result even when the host executable fallback succeeds."""
    launch.identity(udid, launch.BUNDLE)
    status, output = _pid_query(["xcrun", "simctl", "spawn", udid, "launchctl", "list"], runner)
    bundle = re.escape(launch.BUNDLE)
    service = re.compile(r"\s*(-|[1-9][0-9]*)\s+-?[0-9]+\s+(?:" + bundle + r"|UIKitApplication:" +
                         bundle + r"(?:\[[^\[\]\s]+\])*)\s*")
    state = "not-listed" if status["query_status"] == "completed" else "unavailable"
    pids = set()
    for line in output.splitlines():
        match = service.fullmatch(line)
        if match:
            state = "listed-without-pid"
            if match[1] != "-":
                pids.add(int(match[1]))
    if pids:
        return {**status, "service_state": "running", "host_pids": sorted(pids)}
    fallback, pids = _executable_pids(udid, runner)
    return {**status, "service_state": state, "host_pids": pids, "host_fallback": fallback}


def start_live_log(scope_root, destination, deadline=None):
    """A scope failure must not remove the existing final collection."""
    try:
        return launch.start_live_log(scope_root, destination, deadline=deadline,
                                     regular=destination.name == "live-regular-readiness")
    except (OSError, subprocess.SubprocessError, launch.ScopeValidationError) as error:
        destination.mkdir(parents=True, exist_ok=True)
        category = error.category if isinstance(error, launch.ScopeValidationError) else "startup-failure"
        launch.publish(destination / "live-launch.status.txt",
                       f"unavailable: live-log-{category}; no launch cause established\n")
        return None


def stop_live_log(live):
    if live is None:
        return
    try:
        live.stop()
    except (OSError, subprocess.SubprocessError, TimeoutError):
        try:
            live.fail("stop-failure")
        except (OSError, subprocess.SubprocessError, launch.StatusPublicationError):
            # Live status publication cannot replace or skip the final collector.
            pass


def correlate_live(live, observation):
    if live is not None and observation["host_pids"]:
        live.correlate(observation["host_pids"])


def sample_host(udid, destination, label, runner=subprocess.run, *, observation=None):
    if observation is None:
        observation = host_pids(udid, runner)
    pids = observation["host_pids"]
    destination.mkdir(parents=True, exist_ok=True)
    launch.publish(destination / (label + ".json"), json.dumps({
        "captured_at": datetime.now(timezone.utc).isoformat(), **observation,
        "note": "Process presence is not test-bundle or readiness evidence."}, indent=2) + "\n")
    for pid in pids:
        path = destination / (label + f"-pid-{pid}.sample.txt")
        status, verified = _executable_pids(udid, runner, pid)
        if pid not in verified:
            reason = status.get("failure_reason") or status.get("verification_error", "unverified-executable")
            launch.publish(path.with_suffix(path.suffix + ".status.txt"), f"unavailable: {reason}\n")
            continue
        bounded_file(["sample", str(pid), "2", "-file", "/dev/stdout"], path, timeout=10)
    return observation


def product_evidence(app, test_bundle, destination):
    """Check the disposable app bundle and its executable, without entitlements/source."""
    for index, path in enumerate([app, test_bundle, app.parent / "Frameworks/libXCTestBundleInject.dylib"]):
        bounded_file(["file", str(path)], destination / f"product-{index}-architecture.txt", timeout=5)
    for index, bundle in enumerate([app.parent, test_bundle.parent]):
        bounded_file(["codesign", "--verify", "--verbose=2", str(bundle)],
                     destination / f"product-{index}-bundle-signature.txt", timeout=10)
    for index, path in enumerate([app, test_bundle, app.parent / "Frameworks/libXCTestBundleInject.dylib"]):
        bounded_file(["otool", "-L", str(path)], destination / f"product-{index}-libraries.txt", timeout=10)


def observe(udid, bundle, app, test_bundle, destination, seconds, runner=subprocess.run,
            monotonic=time.monotonic, sleep=time.sleep, scope_root=None):
    launch.identity(udid, bundle)
    parent_pid = os.getppid()
    if app.name != "Persona" or app.parent.name != "Persona.app" or test_bundle.name != "PersonaTests":
        raise ValueError("unexpected CI product identity")
    destination.mkdir(parents=True, exist_ok=True)
    # An interrupted collector must never expose a successful final status or
    # claim unavailable evidence without an explicit terminal reason.
    launch.publish(destination / "observer.status.txt",
                   "collection incomplete; bounded unavailable evidence retained; no launch cause established\n")
    launch.publish(destination / "host-final.json",
                   json.dumps({"unavailable": "observer did not complete; no host-process verdict"}) + "\n")
    for product in range(3):
        for kind in ("architecture", "libraries"):
            path = destination / f"product-{product}-{kind}.txt"
            launch.publish(path, "unavailable: product collection incomplete\n")
            launch.publish(path.with_suffix(path.suffix + ".status.txt"), "incomplete\n")
    for product in range(2):
        path = destination / f"product-{product}-bundle-signature.txt"
        launch.publish(path, "unavailable: bundle signature collection incomplete\n")
        launch.publish(path.with_suffix(path.suffix + ".status.txt"), "incomplete\n")
    sampled = False
    host_seen_at = None
    deadline = monotonic() + seconds
    log_cutoff = deadline - FINISH_BEFORE
    log_checks = deque(sorted({deadline - seconds / 2, log_cutoff - SAMPLE_AFTER}))
    live = None
    poll_counts = Counter()
    recent_polls = deque(maxlen=32)
    stopped = (destination / "observer.stop").exists()
    try:
        try:
            if not stopped:
                live = start_live_log(scope_root, destination,
                                      deadline=datetime.now(timezone.utc) + timedelta(seconds=seconds))
                first = sample_host(udid, destination, "host-first", runner)
                correlate_live(live, first)
                if first["host_pids"]:
                    host_seen_at = monotonic()
            product_evidence(app, test_bundle, destination)
            launch.publish(destination / "product-ready", "bounded product phase finished\n")
            if (destination / "observer.stop").exists():
                stopped = True
            while not stopped and monotonic() < deadline - FINISH_BEFORE:
                if (destination / "observer.stop").exists():
                    stopped = True
                    break
                if os.getppid() != parent_pid:
                    # Job control deliberately keeps this observer outside the
                    # readiness process group. If that shell dies before its
                    # trap can publish observer.stop, finish the same bounded
                    # final evidence rather than polling until the full horizon.
                    stopped = True
                    break
                now = monotonic()
                if scope_root is not None and log_checks and now >= log_checks[0]:
                    log_checks.popleft()
                    simulator_logs.collect(scope_root, destination, regular=destination.name == "live-regular-readiness",
                                           deadline=log_cutoff)
                if host_seen_at is not None and not sampled and now - host_seen_at >= SAMPLE_AFTER:
                    observation = sample_host(udid, destination, "host-after-30s", runner)
                    correlate_live(live, observation)
                    sampled = True
                elif host_seen_at is None:
                    observation = host_pids(udid, runner)
                    outcome = (observation["service_state"] if observation["query_status"] == "completed"
                               else observation["query_status"])
                    poll_counts[outcome] += 1
                    recent_polls.append({"captured_at": datetime.now(timezone.utc).isoformat(), **observation})
                    launch.publish(destination / "host-polls.json", json.dumps({
                        "counts": poll_counts, "recent": list(recent_polls)}) + "\n")
                    if observation["host_pids"]:
                        correlate_live(live, observation)
                        sample_host(udid, destination, "host-detected", runner, observation=observation)
                        host_seen_at = now
                sleep(min(POLL_SECONDS, max(0, deadline - FINISH_BEFORE - monotonic())))
        except KeyboardInterrupt:
            stopped = True
        if stopped and scope_root is not None and log_checks and monotonic() < log_cutoff:
            simulator_logs.collect(scope_root, destination, regular=destination.name == "live-regular-readiness",
                                   deadline=log_cutoff)
        final_observation = sample_host(udid, destination, "host-final", runner)
        correlate_live(live, final_observation)
        # Sample before Xcode timeout cleanup can shut down the device. If Xcode
        # returned, retain its completed probe separately from this observation.
        bounded_file(["xcrun", "simctl", "list", "runtimes", "-j"],
                     destination / "runtimes-final.json", timeout=10, limit=1024 * 1024)
        now = datetime.now(timezone.utc)
        launch.collect(destination.parent, destination, now=now, scope_root=scope_root)
        launch.publish(destination / "observer.status.txt",
                       ("xcodebuild-finished" if stopped else "readiness-deadline") +
                       "; observation only; no launch cause established\n")
    finally:
        stop_live_log(live)
        if not (destination / "observer.status.txt").exists():
            launch.publish(destination / "observer.status.txt",
                           "final collection incomplete; bounded unavailable evidence retained; no launch cause established\n")


def interrupted(signum, _frame):
    raise KeyboardInterrupt


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--udid", required=True)
    parser.add_argument("--bundle-id", required=True)
    parser.add_argument("--app", type=Path, required=True)
    parser.add_argument("--test-bundle", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--scope-root", type=Path, required=True)
    parser.add_argument("--seconds", type=float, default=launch.READINESS_SECONDS)
    args = parser.parse_args()
    if not 0 < args.seconds <= launch.READINESS_SECONDS:
        parser.error("observation cannot exceed the readiness deadline")
    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, interrupted)
    observe(args.udid, args.bundle_id, args.app, args.test_bundle, args.output, args.seconds,
            scope_root=args.scope_root)


if __name__ == "__main__":
    main()
