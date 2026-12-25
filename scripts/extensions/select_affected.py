#!/usr/bin/env python3
"""Plan sharded Go compilation for extensions affected by shared modules.

``.github/workflows/extensions-ci.yml`` computes a ``shared_changed`` output when
``sdk/go``, ``pluginkit``, ``tools``, ``catalog``, ``scripts/extensions`` and a few
other shared paths change, but historically no job consumed that output, so a
change confined to ``sdk/go`` or ``pluginkit`` produced zero extension validation.

This analyzer builds a reverse dependency graph from each ``extensions/<id>/go.mod``
and, for the smaller ``pluginkit/spaces`` package, from Go import statements. It then
maps the changed paths onto the affected extensions and emits deterministic shards for
parallel ``go vet`` / ``go test -c`` compilation plus a fixed set of core anchor
extensions that always receive the race-enabled test run.

Only the Python standard library is used. The JSON document on stdout is consumed by
GitHub Actions through ``fromJSON(...)``; ``--github-output`` additionally writes the
compact ``$GITHUB_OUTPUT`` key/value lines.

Usage examples::

    python3 scripts/extensions/select_affected.py sdk/go/ext/ext.go
    git diff --name-only base...head | python3 scripts/extensions/select_affected.py --stdin
    python3 scripts/extensions/select_affected.py --git-diff "$BASE...$HEAD"
    python3 scripts/extensions/select_affected.py --all --shards 4
"""

from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
from dataclasses import dataclass, field
from pathlib import Path

SDK_GO_MODULE = "github.com/nwverse/persona/sdk/go"
PLUGINKIT_MODULE = "github.com/nwverse/persona-extensions/pluginkit"
# pluginkit/spaces is a package inside the pluginkit module, not a separate module, so
# its reverse graph is built from import paths. Subpackages (spaces/kernel,
# spaces/store) share the same prefix.
SPACES_IMPORT_PREFIX = PLUGINKIT_MODULE + "/spaces"

DEFAULT_SHARDS = 4
DEFAULT_ANCHORS = (
    "search-as-code",
    "github",
    "mail",
    "captures",
    "spaces",
    "quickpick",
)

# Shared paths mirrored from the `select` job in extensions-ci.yml. Keep the prefixes
# and exact-file entries identical so the planner agrees with the workflow gate.
SHARED_PREFIXES = (
    "pluginkit/",
    "tools/",
    "catalog/",
    "scripts/extensions/",
    "sdk/go/",
    "sdk/ts/",
)
SHARED_EXACT_FILES = (
    "schema/extension/author.schema.json",
    ".github/workflows/extensions-ci.yml",
    ".github/workflows/extensions-publish.yml",
)

EXTENSION_PREFIX = "extensions/"

KIND_SDK_GO = "sdk_go"
KIND_PLUGINKIT = "pluginkit"
KIND_SPACES = "pluginkit_spaces"
KIND_OTHER_SHARED = "other_shared"
KIND_EXTENSION = "extension"
KIND_OTHER = "other"


@dataclass
class GoMod:
    module: str = ""
    requires: set = field(default_factory=set)
    # module path -> raw replacement target, only for local/relative targets.
    replaces: dict = field(default_factory=dict)


@dataclass
class DependencyGraph:
    # Every top-level extension directory that contains a go.mod, sorted.
    extensions: list = field(default_factory=list)
    sdk_go: set = field(default_factory=set)
    pluginkit: set = field(default_factory=set)
    pluginkit_spaces: set = field(default_factory=set)
    go_mods: dict = field(default_factory=dict)


def normalize_path(path):
    """Normalize a git path to a forward-slash relative path without ``./``."""
    value = str(path).replace("\\", "/").strip()
    while value.startswith("./"):
        value = value[2:]
    return value


def is_shared_path(path):
    if path in SHARED_EXACT_FILES:
        return True
    return any(path.startswith(prefix) for prefix in SHARED_PREFIXES)


def classify_path(path):
    """Return the change bucket for a repository-relative path."""
    if path.startswith("sdk/go/"):
        return KIND_SDK_GO
    if path.startswith("pluginkit/spaces/"):
        return KIND_SPACES
    if path.startswith("pluginkit/"):
        return KIND_PLUGINKIT
    if path.startswith(EXTENSION_PREFIX):
        return KIND_EXTENSION
    if is_shared_path(path):
        return KIND_OTHER_SHARED
    return KIND_OTHER


def parse_go_mod(text):
    """Parse module/require/replace directives from a go.mod file.

    Handles single-line and parenthesized ``require``/``replace`` blocks, optional
    versions on replace left-hand sides, and trailing ``//`` comments.
    """
    parsed = GoMod()
    block = None  # "require" | "replace" | None

    replace_single = re.compile(
        r"^replace\s+(\S+)(?:\s+\S+)?\s*=>\s*(\S+)\s*(?://.*)?$"
    )
    replace_block_entry = re.compile(
        r"^(\S+)(?:\s+\S+)?\s*=>\s*(\S+)\s*(?://.*)?$"
    )

    for raw_line in text.splitlines():
        line = raw_line.split("//", 1)[0].strip()
        if not line:
            continue

        if line.startswith("module "):
            parts = line.split()
            if len(parts) >= 2:
                parsed.module = parts[1]
            continue

        if line in ("require (", "replace ("):
            block = line.split()[0]
            continue
        if line == ")":
            block = None
            continue

        if block == "require":
            parsed.requires.add(line.split()[0])
            continue

        if block == "replace":
            match = replace_block_entry.match(line)
            if match:
                parsed.replaces[match.group(1)] = match.group(2)
            continue

        if line.startswith("require "):
            parts = line.split()
            if len(parts) >= 2:
                parsed.requires.add(parts[1])
            continue

        if line.startswith("replace "):
            match = replace_single.match(line)
            if match:
                parsed.replaces[match.group(1)] = match.group(2)

    return parsed


def _resolve_local_target(ext_dir, target):
    """Resolve a relative replace target to an absolute path, or None."""
    if not target or not (target.startswith(".") or target.startswith("/")):
        return None
    candidate = (ext_dir / target).resolve()
    return candidate


def _target_points_at(target_resolved, canonical_dir):
    if target_resolved is None:
        return False
    canonical = canonical_dir.resolve()
    return target_resolved == canonical or canonical in target_resolved.parents


def _extension_imports_spaces(ext_dir):
    """True when the extension imports any package under pluginkit/spaces."""
    # Go imports may use double-quoted strings or backtick raw strings; match
    # both, requiring the closing delimiter to match the opening one.
    pattern = re.compile(
        r'(?P<quote>"|`)'
        + re.escape(SPACES_IMPORT_PREFIX)
        + r'(?:/[^"`]*)?(?P=quote)'
    )
    skip_parts = {"vendor", "node_modules", "dist"}
    for go_file in ext_dir.rglob("*.go"):
        try:
            relative = go_file.relative_to(ext_dir)
        except ValueError:
            continue
        if any(part in skip_parts for part in relative.parts):
            continue
        try:
            text = go_file.read_text(encoding="utf-8", errors="replace")
        except OSError:
            continue
        if pattern.search(text):
            return True
    return False


def build_dependency_graph(root):
    """Scan every ``extensions/<id>/go.mod`` and build reverse dependency sets."""
    root = Path(root)
    graph = DependencyGraph()
    extensions_root = root / "extensions"
    if not extensions_root.is_dir():
        return graph

    sdk_go_dir = root / "sdk" / "go"
    pluginkit_dir = root / "pluginkit"
    spaces_dir = root / "pluginkit" / "spaces"

    for ext_dir in sorted(p for p in extensions_root.iterdir() if p.is_dir()):
        go_mod_path = ext_dir / "go.mod"
        if not go_mod_path.is_file():
            continue

        ext_id = ext_dir.name
        graph.extensions.append(ext_id)
        parsed = parse_go_mod(go_mod_path.read_text(encoding="utf-8"))
        graph.go_mods[ext_id] = parsed

        replaces_sdk = any(
            key == SDK_GO_MODULE
            and _target_points_at(_resolve_local_target(ext_dir, target), sdk_go_dir)
            for key, target in parsed.replaces.items()
        )
        replaces_plugin = any(
            key == PLUGINKIT_MODULE
            and _target_points_at(_resolve_local_target(ext_dir, target), pluginkit_dir)
            for key, target in parsed.replaces.items()
        )
        replaces_spaces = any(
            key == SPACES_IMPORT_PREFIX
            or key.startswith(SPACES_IMPORT_PREFIX + "/")
            and _target_points_at(
                _resolve_local_target(ext_dir, target), spaces_dir
            )
            for key, target in parsed.replaces.items()
        )

        if SDK_GO_MODULE in parsed.requires or replaces_sdk:
            graph.sdk_go.add(ext_id)
        if PLUGINKIT_MODULE in parsed.requires or replaces_plugin:
            graph.pluginkit.add(ext_id)
        if replaces_spaces or _extension_imports_spaces(ext_dir):
            graph.pluginkit_spaces.add(ext_id)

    return graph


def resolve_anchors(root, requested):
    """Keep only anchor extensions that still exist and have a Go module.

    Renamed or removed anchors are reported as missing instead of making CI fail.
    """
    existing = []
    missing = []
    for ext_id in requested:
        ext_id = ext_id.strip()
        if not ext_id:
            continue
        ext_dir = Path(root) / "extensions" / ext_id
        if ext_dir.is_dir() and (ext_dir / "go.mod").is_file():
            existing.append(ext_id)
        else:
            missing.append(ext_id)
    return sorted(existing), missing


def shard_extensions(ext_ids, shard_count):
    """Split sorted ids into deterministic contiguous, near-equal non-empty shards."""
    ordered = sorted(ext_ids)
    if not ordered:
        return []
    count = max(1, min(int(shard_count), len(ordered)))
    base_size, remainder = divmod(len(ordered), count)
    groups = []
    start = 0
    for index in range(count):
        size = base_size + (1 if index < remainder else 0)
        groups.append(ordered[start:start + size])
        start += size
    return [group for group in groups if group]


def git_diff_paths(root, revision_range):
    """Return NUL-delimited ``git diff --name-only`` paths for a revision range."""
    # Never let an inherited GIT_DIR/GIT_INDEX_FILE/... redirect the diff away
    # from the requested checkout.
    git_env = {
        key: value
        for key, value in os.environ.items()
        if not key.startswith("GIT_")
    }
    result = subprocess.run(
        ["git", "-C", str(root), "diff", "--no-renames", "--name-only", "-z",
         revision_range],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        check=False,
        env=git_env,
    )
    if result.returncode != 0:
        detail = result.stderr.decode("utf-8", "replace").strip().splitlines()
        raise SystemExit(
            "select_affected: git diff failed: "
            + (detail[-1] if detail else "unknown error")
        )
    return [
        entry.decode("utf-8", "replace")
        for entry in result.stdout.split(b"\0")
        if entry
    ]


def read_stdin_paths():
    buffer = getattr(sys.stdin, "buffer", None)
    if buffer is not None:
        data = buffer.read()
    else:
        data = sys.stdin.read().encode("utf-8", "replace")
    if b"\0" in data:
        raw_entries = data.split(b"\0")
    else:
        raw_entries = data.splitlines()
    return [
        entry.decode("utf-8", "replace").strip()
        for entry in raw_entries
        if entry.strip()
    ]


def plan(root, changed_paths, shard_count=DEFAULT_SHARDS,
         anchors=DEFAULT_ANCHORS, all_extensions=False):
    """Compute the deterministic impact plan for the given changed paths."""
    graph = build_dependency_graph(root)
    anchor_ids, anchors_missing = resolve_anchors(root, anchors)

    hit_sdk_go = False
    hit_pluginkit = False
    hit_spaces = False
    hit_other_shared = False
    shared_changed = False
    changed_extensions = set()
    normalized = []

    for raw_path in changed_paths:
        path = normalize_path(raw_path)
        if not path:
            continue
        normalized.append(path)
        kind = classify_path(path)
        if kind == KIND_SDK_GO:
            hit_sdk_go = True
            shared_changed = True
        elif kind == KIND_PLUGINKIT:
            hit_pluginkit = True
            shared_changed = True
        elif kind == KIND_SPACES:
            hit_spaces = True
            shared_changed = True
        elif kind == KIND_OTHER_SHARED:
            hit_other_shared = True
            shared_changed = True
        elif kind == KIND_EXTENSION:
            parts = path.split("/")
            if len(parts) >= 2:
                changed_extensions.add(parts[1])

    if all_extensions:
        shared_changed = True

    affected = set()
    if all_extensions:
        affected.update(graph.extensions)
    else:
        if hit_sdk_go:
            affected.update(graph.sdk_go)
        if hit_pluginkit:
            affected.update(graph.pluginkit)
        if hit_spaces:
            affected.update(graph.pluginkit_spaces)
        if hit_other_shared:
            # Shared non-Go inputs (tools/, catalog/, scripts/extensions/, ...)
            # cannot be mapped to a module reverse graph; smoke-test the anchors.
            affected.update(anchor_ids)

    groups = shard_extensions(affected, shard_count)
    shards = [
        {"index": index, "extensions": group}
        for index, group in enumerate(groups)
    ]

    return {
        "schema": "persona.extensions.shared-impact.v1",
        "mode": "all" if all_extensions else "diff",
        "shared_changed": shared_changed,
        "changed_paths": sorted(set(normalized)),
        "changed_extensions": sorted(changed_extensions),
        "triggered": {
            "sdk_go": hit_sdk_go,
            "pluginkit": hit_pluginkit,
            "pluginkit_spaces": hit_spaces,
            "other_shared": hit_other_shared,
        },
        "graph": {
            "extensions": len(graph.extensions),
            "sdk_go": len(graph.sdk_go),
            "pluginkit": len(graph.pluginkit),
            "pluginkit_spaces": len(graph.pluginkit_spaces),
        },
        "affected": sorted(affected),
        "affected_count": len(affected),
        "groups": groups,
        "group_count": len(groups),
        "shards": shards,
        "anchors": anchor_ids,
        "anchors_missing": anchors_missing,
    }


def emit_github_output(path, payload):
    """Write compact $GITHUB_OUTPUT key/value lines without newlines in values."""
    lines = [
        f"shared_changed={'true' if payload['shared_changed'] else 'false'}",
        f"has_groups={'true' if payload['groups'] else 'false'}",
        f"affected_count={payload['affected_count']}",
        f"groups={json.dumps(payload['groups'], separators=(',', ':'))}",
        f"shards={json.dumps(payload['shards'], separators=(',', ':'))}",
        f"anchors={json.dumps(payload['anchors'], separators=(',', ':'))}",
    ]
    Path(path).write_text("\n".join(lines) + "\n", encoding="utf-8")


def _parse_args(argv):
    script_dir = Path(__file__).resolve().parent
    default_root = script_dir.parents[1]
    parser = argparse.ArgumentParser(
        description="Plan shared-module impact shards for extension CI."
    )
    parser.add_argument("--root", type=Path, default=default_root,
                        help="repository root (defaults to the checked-out tree)")
    parser.add_argument("--shards", "--shard-count", dest="shards", type=int,
                        default=DEFAULT_SHARDS,
                        help="maximum number of non-empty shards (default 4)")
    parser.add_argument("--anchors", default=",".join(DEFAULT_ANCHORS),
                        help="comma-separated anchor extension ids")
    parser.add_argument("--all", action="store_true",
                        help="select every Go extension (manual dispatch)")
    parser.add_argument("--git-diff", dest="git_diff",
                        help="git diff range, e.g. BASE...HEAD")
    parser.add_argument("--base", help="PR base commit (used with --head)")
    parser.add_argument("--head", help="PR head commit (used with --base)")
    parser.add_argument("--stdin", action="store_true",
                        help="read changed paths from stdin (NUL or newline separated)")
    parser.add_argument("--github-output", type=Path,
                        help="also write compact GITHUB_OUTPUT key/value lines")
    parser.add_argument("paths", nargs="*", help="changed file paths")
    args = parser.parse_args(argv)

    if args.shards < 1:
        parser.error("--shards must be at least 1")
    args.anchor_ids = [part.strip() for part in args.anchors.split(",") if part.strip()]
    return args


def main(argv=None):
    args = _parse_args(argv)
    root = args.root.resolve()

    changed_paths = list(args.paths)
    if args.git_diff:
        changed_paths.extend(git_diff_paths(root, args.git_diff))
    elif args.base and args.head:
        changed_paths.extend(git_diff_paths(root, f"{args.base}...{args.head}"))
    elif args.stdin:
        changed_paths.extend(read_stdin_paths())
    elif not args.all and not sys.stdin.isatty():
        # Piped invocation without explicit flags (e.g. git diff | select_affected.py).
        changed_paths.extend(read_stdin_paths())

    payload = plan(
        root,
        changed_paths,
        shard_count=args.shards,
        anchors=args.anchor_ids,
        all_extensions=args.all,
    )

    json.dump(payload, sys.stdout, indent=2, ensure_ascii=False)
    sys.stdout.write("\n")

    if args.github_output:
        emit_github_output(args.github_output, payload)

    return 0


if __name__ == "__main__":
    raise SystemExit(main())
