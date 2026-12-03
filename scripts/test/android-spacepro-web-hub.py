#!/usr/bin/env python3
"""Run HubWebGatewayTest against a disposable Go hub and database, optionally using an installed personad binary."""
import argparse
from contextlib import ExitStack
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile

from android_handoff_fixture import ROOT, postgres, start_hub


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--personad", type=Path, help="test this executable in the isolated runtime")
    parser.add_argument("command", nargs=argparse.REMAINDER, help="optional verification command after --")
    args = parser.parse_args()
    command = args.command or [str(ROOT / "android/gradlew"), ":spacepro:testDebugUnitTest", "--tests",
                               "persona.spacepro.remote.HubWebGatewayTest", "--rerun"]
    if command[0] == "--":
        command = command[1:]
    with tempfile.TemporaryDirectory(prefix="persona-spacepro-web-") as directory, ExitStack() as stack:
        work = Path(directory)
        binaries = work / "bin"
        binaries.mkdir()
        if args.personad:
            shutil.copy2(args.personad.resolve(strict=True), binaries / "personad")
        else:
            subprocess.run(["go", "build", "-o", str(binaries / "personad"), "./cmd/personad"], cwd=ROOT / "server", check=True)
        database, _ = postgres(stack)
        base, _, _, health, _, api, _ = start_hub(stack, work, binaries, [], database)
        # Hand Android only the freshly issued device; the fixture's owner credential stays here.
        issued = api("auth/tokens", {"name": "Disposable spatial web window", "kind": "phone"})
        fixture = work / "fixture.json"
        with open(fixture, "x", opener=lambda path, flags: os.open(path, flags, 0o600)) as output:
            json.dump({"confirmed_loopback": True, "base_url": base, "hub_id": health["hub_id"],
                       "device_id": issued["id"], "device_credential": issued["token"]}, output)
        env = dict(os.environ, PERSONA_SPACEPRO_WEB_HUB_FIXTURE=str(fixture))
        return subprocess.run(command, cwd=ROOT / "android", env=env).returncode


if __name__ == "__main__":
    raise SystemExit(main())
