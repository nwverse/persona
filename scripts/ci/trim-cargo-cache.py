#!/usr/bin/env python3
"""Trim a Cargo target directory before saving CI caches so caches never snowball.

Keeps compiled third-party dependency artifacts (deps/, build/, .fingerprint/)
for every profile directory while removing:
  - incremental compilation state (incremental/)
  - workspace-owned artifacts in deps/, .fingerprint/, and build/ (both exact
    target/package names and -<16-hex> hash-suffixed entries)
  - top-level binaries, shared/static libraries, dep-info files, and examples/
  - transient CI scratch directories under target/ (c-abi-smoke, no-ohos-sdk,
    tmp, doc)

Because actions/checkout@v4 assigns fresh mtimes on every run, Cargo always
rebuilds workspace crates anyway; caching only third-party dependencies keeps
the archive small, deterministic, and invariant across repeated source edits.
"""

from __future__ import annotations

import argparse
import glob
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tomllib

HEX_CHARS = frozenset("0123456789abcdef")
ROOT_SCRATCH_DIRS = ("c-abi-smoke", "no-ohos-sdk", "tmp", "doc")
KEPT_PROFILE_SUBDIRS = frozenset(("deps", "build", ".fingerprint"))


def _add_variants(names: set[str], raw: str) -> None:
    if not raw:
        return
    names.add(raw)
    names.add(raw.replace("-", "_"))


def _discover_workspace_names_from_manifests(workspace: Path) -> set[str]:
    """Pure-TOML fallback when cargo metadata is unavailable."""
    names: set[str] = set()
    root_toml = workspace / "Cargo.toml"
    if not root_toml.is_file():
        return names
    root_data = tomllib.loads(root_toml.read_text(encoding="utf-8"))
    members = root_data.get("workspace", {}).get("members", [])
    member_dirs: list[Path] = []
    if members:
        for pattern in members:
            matched = sorted(glob.glob(str(workspace / pattern)))
            member_dirs.extend(Path(p) for p in matched if Path(p).is_dir())
    else:
        member_dirs.append(workspace)

    for member_dir in member_dirs:
        manifest = member_dir / "Cargo.toml"
        if not manifest.is_file():
            continue
        data = tomllib.loads(manifest.read_text(encoding="utf-8"))
        pkg_name = data.get("package", {}).get("name")
        if isinstance(pkg_name, str):
            _add_variants(names, pkg_name)
        lib = data.get("lib")
        if isinstance(lib, dict) and isinstance(lib.get("name"), str):
            _add_variants(names, lib["name"])
        for section in ("bin", "test", "example", "bench"):
            for entry in data.get(section, []) or []:
                if isinstance(entry, dict) and isinstance(entry.get("name"), str):
                    _add_variants(names, entry["name"])
        # Auto-discovered integration tests, binaries, examples, and benches.
        for subdir in ("tests", "examples", "benches", os.path.join("src", "bin")):
            d = member_dir / subdir
            if not d.is_dir():
                continue
            for item in d.iterdir():
                if item.is_file() and item.suffix == ".rs":
                    _add_variants(names, item.stem)
                elif item.is_dir() and (item / "main.rs").is_file():
                    _add_variants(names, item.name)
    return names


def discover_workspace_names(workspace: Path, *, use_cargo: bool = True) -> set[str]:
    """Return workspace package and target names (both hyphen and underscore forms)."""
    names = _discover_workspace_names_from_manifests(workspace)
    if not use_cargo:
        return names
    try:
        proc = subprocess.run(
            ["cargo", "metadata", "--no-deps", "--format-version", "1"],
            cwd=workspace,
            capture_output=True,
            text=True,
            timeout=60,
            check=True,
        )
        metadata = json.loads(proc.stdout)
    except (OSError, subprocess.SubprocessError, json.JSONDecodeError):
        return names

    for pkg in metadata.get("packages", []):
        if isinstance(pkg.get("name"), str):
            _add_variants(names, pkg["name"])
        for target in pkg.get("targets", []):
            if isinstance(target.get("name"), str):
                _add_variants(names, target["name"])
    return names


def _is_hex16(text: str) -> bool:
    return len(text) == 16 and all(ch in HEX_CHARS for ch in text)


def _strip_known_prefixes(filename: str) -> str:
    if filename.startswith("lib"):
        return filename[3:]
    return filename


def _matches_workspace(entry_name: str, workspace_names: set[str], *, strip_lib: bool) -> bool:
    name = _strip_known_prefixes(entry_name) if strip_lib else entry_name
    base = name.split(".", 1)[0]
    if base in workspace_names:
        return True
    if "-" in base:
        prefix, suffix = base.rsplit("-", 1)
        if _is_hex16(suffix) and prefix in workspace_names:
            return True
    return False


def _dir_size_bytes(path: Path) -> int:
    if path.is_symlink():
        return 0
    if path.is_file():
        try:
            return path.stat().st_size
        except OSError:
            return 0
    if not path.is_dir():
        return 0
    total = 0
    for root, _dirs, files in os.walk(path, followlinks=False):
        for fname in files:
            fpath = Path(root) / fname
            try:
                if not fpath.is_symlink():
                    total += fpath.stat().st_size
            except OSError:
                pass
    return total


def _remove_path(path: Path) -> tuple[int, int]:
    """Remove a file, symlink, or directory tree. Returns (removed_items, removed_bytes)."""
    if not path.exists() and not path.is_symlink():
        return 0, 0
    size = _dir_size_bytes(path)
    if path.is_symlink() or path.is_file():
        path.unlink()
    elif path.is_dir():
        shutil.rmtree(path)
    return 1, size


def _find_profile_dirs(target_dir: Path) -> list[Path]:
    """Locate profile dirs at target/<profile> and target/<triple>/<profile>."""
    profiles: list[Path] = []
    if not target_dir.is_dir():
        return profiles
    for child in sorted(target_dir.iterdir()):
        if not child.is_dir() or child.is_symlink():
            continue
        if child.name in ROOT_SCRATCH_DIRS:
            continue
        if (child / "deps").is_dir() or (child / "incremental").is_dir() or (child / ".fingerprint").is_dir():
            profiles.append(child)
        else:
            for sub in sorted(child.iterdir()):
                if not sub.is_dir() or sub.is_symlink():
                    continue
                if (sub / "deps").is_dir() or (sub / "incremental").is_dir() or (sub / ".fingerprint").is_dir():
                    profiles.append(sub)
    return profiles


def trim_target_dir(target_dir: Path, workspace: Path, *, use_cargo: bool = True) -> dict[str, int]:
    """Prune workspace artifacts and incremental state from target_dir in place."""
    if not target_dir.is_dir():
        return {"before_bytes": 0, "after_bytes": 0, "removed_items": 0, "removed_bytes": 0, "profiles": 0}

    before_bytes = _dir_size_bytes(target_dir)
    workspace_names = discover_workspace_names(workspace, use_cargo=use_cargo)
    removed_items = 0
    removed_bytes = 0

    for scratch in ROOT_SCRATCH_DIRS:
        items, nbytes = _remove_path(target_dir / scratch)
        removed_items += items
        removed_bytes += nbytes

    profiles = _find_profile_dirs(target_dir)
    for prof in profiles:
        # Remove incremental state, examples/, and all top-level binaries/libraries/dep-info
        # outside deps/, build/, and .fingerprint/.
        for child in sorted(prof.iterdir()):
            if child.name in KEPT_PROFILE_SUBDIRS:
                continue
            items, nbytes = _remove_path(child)
            removed_items += items
            removed_bytes += nbytes

        deps_dir = prof / "deps"
        if deps_dir.is_dir():
            for child in sorted(deps_dir.iterdir()):
                if _matches_workspace(child.name, workspace_names, strip_lib=True):
                    items, nbytes = _remove_path(child)
                    removed_items += items
                    removed_bytes += nbytes

        for meta_name in (".fingerprint", "build"):
            meta_dir = prof / meta_name
            if meta_dir.is_dir():
                for child in sorted(meta_dir.iterdir()):
                    if _matches_workspace(child.name, workspace_names, strip_lib=False):
                        items, nbytes = _remove_path(child)
                        removed_items += items
                        removed_bytes += nbytes

    after_bytes = _dir_size_bytes(target_dir)
    return {
        "before_bytes": before_bytes,
        "after_bytes": after_bytes,
        "removed_items": removed_items,
        "removed_bytes": removed_bytes,
        "profiles": len(profiles),
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--workspace", type=Path, required=True, help="Path to Cargo workspace root")
    parser.add_argument("--target-dir", type=Path, required=True, help="Path to Cargo target directory")
    parser.add_argument("--no-cargo-metadata", action="store_true", help="Skip cargo metadata and parse Cargo.toml only")
    args = parser.parse_args(argv)

    stats = trim_target_dir(
        args.target_dir.resolve(),
        args.workspace.resolve(),
        use_cargo=not args.no_cargo_metadata,
    )
    mib = 1024 * 1024
    print(
        f"Cargo target cache trim: {stats['before_bytes'] / mib:.1f} MiB -> "
        f"{stats['after_bytes'] / mib:.1f} MiB "
        f"(removed {stats['removed_items']} items / {stats['removed_bytes'] / mib:.1f} MiB "
        f"across {stats['profiles']} profile dir(s))"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
