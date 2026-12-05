"""Collect only Apple failure diagnostics, never source/configuration or keys."""

import argparse
from datetime import datetime, timezone
import json
from pathlib import Path
import shutil
import subprocess

import apple_launch_diagnostics
import apple_simulator_log_summary


LOGS = ("simulator.log", "simulator-boot.log", "simulator-readiness.log",
        "regular-simulator.log", "regular-simulator-boot.log", "regular-readiness.log", "native-ssh-trace.log",
        "ios-unit.log", "ios-html-card.log", "ios-html-security.log",
        "ios-visual-compact.log", "ios-visual-regular.log", "ios-about-regular.log",
        "vision-build.log", "vision-simulator.log", "vision-launch.log")


def artifact_directory(path):
    if path.is_symlink():
        raise ValueError("artifact directory must not be a symlink")
    path.mkdir(parents=True, exist_ok=True)
    return path


def publish_probe_context(output, destination, regular):
    name = "regular-readiness-context.json" if regular else apple_launch_diagnostics.CONTEXT
    try:
        data, _, _ = apple_launch_diagnostics.observation_scope(
            output, datetime.now(timezone.utc), regular=regular, allow_current_start=True)
    except apple_launch_diagnostics.ScopeValidationError:
        device = "regular iPad" if regular else "iPhone"
        data = {"unavailable": f"{device} probe did not publish an owned regular-file context"}
    apple_launch_diagnostics.publish(artifact_directory(destination) / name, json.dumps(data) + "\n")


def collect(output, destination, runner=subprocess.run, scope="all"):
    artifact_directory(destination)
    if scope == "regular":
        publish_probe_context(output, destination, regular=True)
    else:
        for regular, name in ((False, "simulator"), (True, "regular")):
            context_name = name + "-readiness-context.json"
            if ((output / context_name).exists() or (output / context_name).is_symlink()
                    or (output / (name + "-readiness.log")).exists()):
                publish_probe_context(output, destination / "readiness-context", regular)
    logs = LOGS if scope != "regular" else (
        "regular-simulator.log", "regular-simulator-boot.log", "regular-readiness.log")
    for path in [output / name for name in logs] + sorted(output.glob("runtimes-*.json")):
        visual_required = path.name == "ios-about-regular.log" and (
            output / "regular-visual-context.json").is_file()
        if visual_required and (not path.is_file() or path.is_symlink()):
            apple_launch_diagnostics.publish(
                destination / "ios-about-regular.log.status.txt",
                "unavailable: visual invocation started but its console log was not published\n")
            raise RuntimeError("the required visual console log is missing")
        if path.is_file() and not path.is_symlink():
            try:
                shutil.copyfile(path, destination / path.name)
            except OSError:
                if visual_required:
                    apple_launch_diagnostics.publish(
                        destination / "ios-about-regular.log.status.txt",
                        "unavailable: visual console log copy failed\n")
                    raise RuntimeError("the required visual console log could not be included") from None
                raise
            if visual_required:
                if not (destination / path.name).is_file():
                    raise RuntimeError("the required visual console log could not be included")
                apple_launch_diagnostics.publish(
                    destination / "ios-about-regular.log.status.txt",
                    "included: actual xcodebuild stdout and stderr\n")
    for bundle in sorted(output.glob("*.xcresult")):
        if bundle.is_dir() and not bundle.is_symlink() and (scope != "regular" or bundle.name == "ios-regular-readiness.xcresult"):
            # Do not follow links out of a generated result bundle.
            shutil.copytree(bundle, destination / bundle.name, dirs_exist_ok=True,
                            ignore=lambda directory, names: [name for name in names
                                if (Path(directory) / name).is_symlink()])
    for name in ("live-readiness", "live-regular-readiness", "live-regular-visual"):
        if scope == "regular" and name != "live-regular-readiness":
            continue
        source = output / "diagnostics" / name
        for path in sorted(source.glob("*")) if source.is_dir() and not source.is_symlink() else []:
            # The observer writes only bounded, allowlisted launch evidence. Copy
            # flat files without following links; no DerivedData or source enters.
            if path.is_file() and not path.is_symlink() and path.suffix in {".json", ".txt"}:
                live = artifact_directory(destination / name)
                if path != live / path.name:
                    shutil.copyfile(path, live / path.name)
    for regular, context, folder in ((False, apple_launch_diagnostics.CONTEXT, "live-readiness"),
                                     (True, "regular-readiness-context.json", "live-regular-readiness")):
        if (scope != "regular" or regular) and (output / context).exists():
            live = artifact_directory(destination / folder)
            apple_simulator_log_summary.collect(output, live, regular=regular, postmortem=True)
    for path in sorted((output / "diagnostics").glob("build-resources/*")) if (output / "diagnostics").is_dir() and scope != "regular" else []:
        # Bounded compiler metadata and resource samples only, never compiler
        # arguments, source files or private configuration.
        if path.is_file() and not path.is_symlink() and path.suffix in {".json", ".txt"}:
            resources = artifact_directory(destination / "build-resources")
            if path != resources / path.name:
                shutil.copyfile(path, resources / path.name)
    if scope != "regular":
        apple_launch_diagnostics.collect(output, destination)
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
