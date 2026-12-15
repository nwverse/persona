#!/usr/bin/env python3
"""Shared Go test failure parsing and base-comparison helpers for pr_watch_repair and merge_verify."""
import json
from pathlib import Path
import re

HARD_FAILURE_RE = re.compile(
    r"(?:\[build failed\]|\[setup failed\]|build constraints exclude all Go files|"
    r"^vet:\s|^# \S+ \[)",
    re.M,
)
TIMEOUT_PANIC_RE = re.compile(r"panic:\s+test timed out", re.I)
TOOLCHAIN_MISMATCH_RE = re.compile(
    r"(?:requires go >=|cannot find toolchain|GOTOOLCHAIN=local|go: go\.mod requires go)",
    re.I,
)
FAIL_TEST_RE = re.compile(r"^\s*--- FAIL:\s+([A-Za-z0-9_./-]+)", re.M)
PARTITIONED_FAIL_RE = re.compile(r"^--- FAIL:\s+([^\s]+)\s+\(([^,]+),")
FAIL_PKG_RE = re.compile(r"^FAIL\t(\S+)")
PANIC_LINE_RE = re.compile(r"^panic:\s+")


def failed_test_names(text):
    """Extract sorted top-level Go test names from `go test` output."""
    names = set()
    for match in FAIL_TEST_RE.finditer(text or ""):
        names.add(match.group(1).split("/")[0])
    return sorted(names)


def is_hard_compile_or_setup_failure(text):
    """True when Go output contains build/setup/vet failures that must never be base-exempted."""
    return bool(HARD_FAILURE_RE.search(text or ""))


def is_timeout_panic(text):
    """True when `go test` hit its internal `-timeout` panic."""
    return bool(TIMEOUT_PANIC_RE.search(text or ""))


def is_toolchain_mismatch(text):
    """True when the host Go toolchain version does not satisfy go.mod."""
    return bool(TOOLCHAIN_MISMATCH_RE.search(text or ""))


def has_test_panic(text):
    """True when a Go test panicked (which can abort later tests in the same package)."""
    return bool(PANIC_LINE_RE.search(text or ""))


def failed_go_tests(worktree, text, mod_dir="server", import_to_rel=None):
    """Map each failing package to its sorted top-level failed test names.

    Supports both:
    - Partitioned output (`--- FAIL: TestName (/path/server/pkg, ...)`) used by pr_watch_repair.
    - Standard `go test` output (`--- FAIL: TestName (0.01s)` followed by `FAIL\\t<import_path>\\t...`).

    When `import_to_rel` is provided, keys are relative Go package paths (`./pkg/...`); otherwise keys are
    paths relative to `<worktree>/<mod_dir>` without leading `./` (matching pr_watch_repair's convention).
    """
    failures = {}
    pending_tests = set()
    mod_root = Path(worktree) if mod_dir == "." else Path(worktree) / mod_dir
    marker = f"/{mod_dir}/" if mod_dir != "." else "/"

    for line in (text or "").splitlines():
        pm = PARTITIONED_FAIL_RE.match(line)
        if pm and marker in pm.group(2):
            test = pm.group(1).split("/")[0]
            pkg = pm.group(2).split(marker, 1)[1].strip()
            if import_to_rel is not None:
                pkg_key = "." if pkg in ("", ".") else ("./" + pkg.lstrip("./"))
            else:
                pkg_key = pkg
            failures.setdefault(pkg_key, set()).add(test)
            continue

        tm = FAIL_TEST_RE.match(line)
        if tm:
            pending_tests.add(tm.group(1).split("/")[0])
            continue

        fm = FAIL_PKG_RE.match(line)
        if fm:
            imp = fm.group(1)
            pkg_key = None
            if import_to_rel is not None and imp in import_to_rel:
                pkg_key = import_to_rel[imp]
            elif marker in ("/" + imp):
                tail = ("/" + imp).split(marker, 1)[1]
                pkg_key = ("./" + tail) if import_to_rel is not None else tail
            if pkg_key is not None and pending_tests:
                failures.setdefault(pkg_key, set()).update(pending_tests)
            pending_tests.clear()
            continue

        if line.startswith("ok\t") or line.startswith("?\t"):
            pending_tests.clear()

    result = {}
    for pkg_key, tests in failures.items():
        if not tests:
            continue
        rel_dir = pkg_key[2:] if pkg_key.startswith("./") else ("" if pkg_key == "." else pkg_key)
        pkg_dir = mod_root if not rel_dir else mod_root / rel_dir
        if pkg_dir.is_dir() and any(pkg_dir.glob("*.go")):
            result[pkg_key] = sorted(tests)
    return result


def load_base_failures_cache(cache_dir, base_sha):
    """Load validated base-failure cache for base_sha stored outside any worktree."""
    path = Path(cache_dir) / f"{base_sha}.json"
    if not path.is_file():
        return {}
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return {}
    if not isinstance(data, dict) or data.get("base_sha") != base_sha:
        return {}
    entries = data.get("failures")
    if not isinstance(entries, dict):
        return {}
    return entries


def save_base_failures_cache(cache_dir, base_sha, failures_map):
    """Atomically save base-failure cache keyed by base_sha outside any worktree."""
    cache_path = Path(cache_dir)
    cache_path.mkdir(parents=True, exist_ok=True)
    target = cache_path / f"{base_sha}.json"
    tmp = cache_path / f".{base_sha}.tmp"
    payload = {"base_sha": base_sha, "failures": failures_map}
    try:
        tmp.write_text(json.dumps(payload, indent=2, sort_keys=True) + "\n", encoding="utf-8")
        tmp.replace(target)
    except OSError:
        try:
            tmp.unlink(missing_ok=True)
        except OSError:
            pass
