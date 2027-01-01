"""Collect only Apple failure diagnostics, never source/configuration or keys."""

import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import shutil
import subprocess

import apple_launch_diagnostics
import apple_simulator_logs


LOGS = ("simulator.log", "simulator-boot.log", "simulator-readiness.log",
        "regular-simulator.log", "regular-simulator-boot.log", "regular-readiness.log", "native-ssh-trace.log",
        "ios-unit.log", "ios-html-card.log", "ios-html-security.log",
        "vision-build.log", "vision-simulator.log", "vision-launch.log")
# (regular, context, readiness log, observer folder, device) for each app-hosted readiness probe.
PROBES = ((False, apple_launch_diagnostics.CONTEXT, "simulator-readiness.log", "live-readiness", "iPhone"),
          (True, "regular-readiness-context.json", "regular-readiness.log", "live-regular-readiness", "regular iPad"))
# The caller allows 180 seconds; simctl list (120), df (30) and the launch log (20) already
# take 170 at worst, so both probes' summaries together stay within the remaining 10.
POSTMORTEM_LOG_SECONDS = 4


def probe_context(output, regular, device, now):
    """A validated context, or a fixed unavailable reason; never the rejected content."""
    try:
        context, start = apple_launch_diagnostics.owned_context(output, regular)
        if start > now:
            raise apple_launch_diagnostics.ScopeContextTimeError()
        return context
    except apple_launch_diagnostics.ScopeContextFieldsError:
        return {"unavailable": f"{device} probe did not publish an owned regular-file context"}
    except apple_launch_diagnostics.ScopeValidationError as error:
        return {"unavailable": f"{device} probe context failed validation ({error.category})"}


def started(output, scope, regular, name, log):
    """The one predicate for which probes get context and postmortem evidence."""
    if scope == "regular":
        # The dedicated iPad diagnostic always reports its own probe, and only that probe.
        return regular
    return os.path.lexists(output / name) or (output / log).is_file()


def retain_contexts(output, destination, scope, now):
    """Keep each attempted probe's input context whether or not any log query succeeds."""
    for regular, name, log, _, device in PROBES:
        if not started(output, scope, regular, name, log):
            continue  # This probe never started in this job.
        data = json.dumps(probe_context(output, regular, device, now)) + "\n"
        archive = destination / "readiness-context"
        archive.mkdir(exist_ok=True)
        apple_launch_diagnostics.publish(archive / name, data)
        if scope == "regular":
            # The dedicated iPad diagnostic also keeps its context at the artifact root.
            # Never read the earlier iPhone's root context in this shared job output.
            apple_launch_diagnostics.publish(destination / name, data)


def postmortem_logs(output, destination, scope):
    """One bounded simulator-side summary per started probe, before the simulators are deleted."""
    for regular, name, log, folder, _ in PROBES:
        if not started(output, scope, regular, name, log):
            continue
        live = destination / folder
        if live.is_symlink():
            continue
        try:
            apple_simulator_logs.collect(output, live, regular=regular, phase="postmortem",
                                         timeout=POSTMORTEM_LOG_SECONDS)
        except OSError:
            print(f"apple-ci: {folder} simulator log summary could not be published")


def collect(output, destination, runner=subprocess.run, scope="all", now=None):
    destination.mkdir(parents=True, exist_ok=True)
    retain_contexts(output, destination, scope, now or datetime.now(timezone.utc))
    logs = LOGS if scope != "regular" else (
        "regular-simulator.log", "regular-simulator-boot.log", "regular-readiness.log")
    for path in [output / name for name in logs] + sorted(output.glob("runtimes-*.json")):
        if path.is_file() and not path.is_symlink():
            shutil.copyfile(path, destination / path.name)
    for bundle in sorted(output.glob("*.xcresult")):
        if bundle.is_dir() and not bundle.is_symlink() and (scope != "regular" or bundle.name == "ios-regular-readiness.xcresult"):
            # Do not follow links out of a generated result bundle.
            shutil.copytree(bundle, destination / bundle.name, dirs_exist_ok=True,
                            ignore=lambda directory, names: [name for name in names
                                if (Path(directory) / name).is_symlink()])
    for name in ("live-readiness", "live-regular-readiness"):
        if scope == "regular" and name != "live-regular-readiness":
            continue
        source = output / "diagnostics" / name
        for path in sorted(source.glob("*")) if source.is_dir() else []:
            # The observer writes only bounded, allowlisted launch evidence. Copy
            # flat files without following links; no DerivedData or source enters.
            if path.is_file() and not path.is_symlink() and path.suffix in {".json", ".txt"}:
                live = destination / name
                live.mkdir(exist_ok=True)
                shutil.copyfile(path, live / path.name)
    for path in sorted((output / "diagnostics").glob("build-resources/*")) if (output / "diagnostics").is_dir() and scope != "regular" else []:
        # Bounded compiler metadata and resource samples only, never compiler
        # arguments, source files or private configuration.
        if path.is_file() and not path.is_symlink() and path.suffix in {".json", ".txt"}:
            resources = destination / "build-resources"
            resources.mkdir(exist_ok=True)
            shutil.copyfile(path, resources / path.name)
    if scope != "regular":
        # The regular observer already retained its own scoped launch collection.
        apple_launch_diagnostics.collect(output, destination)
    postmortem_logs(output, destination, scope)
    commands = [
        ("simctl-list", ["xcrun", "simctl", "list", "--json"], 120, "json"),
        ("disk-space", ["df", "-h", str(output)], 30, "txt"),
    ]
    for name, command, timeout, suffix in commands:
        try:
            result = runner(command, capture_output=True, text=True, timeout=timeout)
            (destination / f"{name}.{suffix}").write_text(result.stdout)
            (destination / f"{name}.stderr.txt").write_text(result.stderr)
            (destination / f"{name}.status.txt").write_text(str(result.returncode) + "\n")
        except (OSError, subprocess.SubprocessError) as error:
            (destination / f"{name}.stderr.txt").write_text(str(error) + "\n")
            (destination / f"{name}.status.txt").write_text("unavailable\n")
    print(f"apple-ci: failure diagnostics: {destination}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    parser.add_argument("destination", type=Path)
    parser.add_argument("--scope", choices=("all", "regular"), default="all")
    args = parser.parse_args()
    collect(args.output, args.destination, scope=args.scope)


if __name__ == "__main__":
    main()
