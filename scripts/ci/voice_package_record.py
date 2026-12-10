#!/usr/bin/env python3
"""A change to the voice module's code raises the official voice package version it records (#28665).

The official voice package (nwverse/persona-extensions, extensions/voice) is a port of server/internal/modules/voice
pinned to a persona revision and published on its own cycle. server/internal/modules/voice/official_package.json
records the package version that carries the module's code as it is, and a digest of that code
(TestOfficialPackageRecordsThisCode fails until the digest is the code's). A hub runs its built-in voice in place of an
installed official package older than that version (server/internal/extmgr/voice_standin.go), so a change to the
code that kept the version would let a package ported before the change pass for one that has it. This refuses that:
when the change touches the module's production code or its prompts (the files the digest covers), or the digest, the
version must rise above the merge base's and the base's.

  python3 scripts/ci/voice_package_record.py --base <sha> [--head <sha>] [--root <repository>]

Without --base, CI_BASE_SHA; with neither there is nothing to compare (a main run) and it passes. Exit codes: 0 pass,
1 the version did not rise, 2 the check could not run.
"""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import sys

RECORD = "server/internal/modules/voice/official_package.json"
MODULE = "server/internal/modules/voice/"
PROMPTS = ("server/internal/prompts/voice/", "server/internal/prompts/mcp/voice/")
VERSION = re.compile(r"^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$")


class CannotRun(Exception):
    pass


def git(root, *args):
    r = subprocess.run(["git", "-C", str(root), *args], capture_output=True, text=True, timeout=60)
    if r.returncode != 0:
        raise CannotRun(f"git {' '.join(args)}: {r.stderr.strip()}")
    return r.stdout


def covered(path):
    """Whether path is one of the files the record's digest covers (official_package_test.go)."""
    if path.startswith(PROMPTS):
        return True
    if not path.startswith(MODULE):
        return False
    name = path[len(MODULE):]
    if "/" in name or name.endswith("_test.go") or name.startswith("official_package."):
        return False
    return name.endswith(".go") or name == "module.json"


def record_at(root, rev):
    """The record at rev, or None where it is not."""
    listed = git(root, "ls-tree", "--name-only", rev, "--", RECORD).strip()
    if not listed:
        return None
    try:
        rec = json.loads(git(root, "show", f"{rev}:{RECORD}"))
    except json.JSONDecodeError as e:
        raise CannotRun(f"{RECORD} at {rev[:12]}: {e}")
    version = rec.get("version", "")
    if not isinstance(version, str) or not VERSION.match(version):
        raise CannotRun(f"{RECORD} at {rev[:12]}: version {version!r} is not MAJOR.MINOR.PATCH")
    return rec


def key(version):
    return tuple(int(p) for p in version.split("."))


def check(root, base, head):
    """The failures, one line each ([] when the change passes)."""
    merge_base = git(root, "merge-base", base, head).strip()
    changed = [p for p in git(root, "diff", "--no-renames", "--name-only", merge_base, head).splitlines() if covered(p)]
    before, after, main = record_at(root, merge_base), record_at(root, head), record_at(root, base)
    if after is None:
        return [f"{RECORD} is gone: the hub reads the version that carries its voice code from it"] if before else []
    if before is None:
        return []  # the record is new
    if not changed and after.get("digest") == before.get("digest"):
        return []
    floor = max((r["version"] for r in (before, main) if r), key=key)
    if key(after["version"]) > key(floor):
        return []
    what = ", ".join(changed[:5]) + (f" and {len(changed) - 5} more" if len(changed) > 5 else "") if changed else "its digest"
    return [f"{RECORD}: the change touches the voice module's code ({what}) but keeps version {after['version']}: raise it "
            f"above {floor}. The official voice package at {floor} or below does not carry this code, and hubs run their "
            f"built-in voice in place of an older package (docs/assistant/voice.md, \"The official package and this module\")"]


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--root", default=str(Path(__file__).resolve().parents[2]))
    ap.add_argument("--base", default=os.environ.get("CI_BASE_SHA", ""))
    ap.add_argument("--head", default="HEAD")
    args = ap.parse_args(argv)
    if not args.base:
        print("voice package record: no base to compare with: nothing to check")
        return 0
    try:
        failures = check(Path(args.root), args.base, args.head)
    except (CannotRun, subprocess.TimeoutExpired) as e:
        print(f"voice package record: could not run: {e}", file=sys.stderr)
        return 2
    for line in failures:
        print(line, file=sys.stderr)
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
