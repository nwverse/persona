#!/usr/bin/env python3
"""Build and test a PR merged onto the latest base before scripts/hooks/merge-pr.sh merges it.

scripts/hooks/merge-pr.sh runs this while holding persona-pr-merge.lock:

  python3 scripts/ci/merge_verify.py --root <repository> --base <base sha> --head <head sha>

It creates a detached temporary worktree at <base>, merges <head> into it, and verifies only what the PR touches:
- Touched Go modules: `go build ./...` (including `server` when a locally replaced module such as `sdk/go` or
  `server/extensions/*` changes), then `go test -count=1` for directly changed packages plus cheap reverse importers.
- Reverse-importer rule: when a changed package modifies at least one non-`_test.go` `.go` file, direct importers
  (Imports, TestImports, XTestImports) are computed via one `go list ./...` call. A changed package's reverse
  importers are added only when their count is at most MAX_REVERSE_IMPORTERS (default 15), total added reverse
  importers stay within MAX_TOTAL_IMPORTERS (default 25), and multi-minute partitioned packages (scripts/test/
  go_partitions.py) are excluded unless directly changed by the PR. `go build ./...` still verifies compilation of
  every importer across the module regardless of fan-out.
- Touched web files (`web/`, non-Markdown): `npm ci --prefer-offline --no-audit --no-fund` when `package-lock.json`
  is present and `node_modules` is absent, `npm run typecheck`, and the web build (`npm run pake:build` plus Vite
  builds when Persona's prebuild runs the full-repo privacy scan, else `npm run build`).

Private `GOCACHE` and `GOTMPDIR` under the temporary directory are used unless already set in the environment, and
both the temporary worktree and any temporary caches created here are removed on every exit path (pass, failure,
conflict, timeout). Timeouts fail closed and terminate the entire child process group.

Exit codes: 0 passed (or nothing touched needed build/test), 1 merge conflict / build / test / typecheck failure,
2 timeout or infrastructure error (missing tool, git error).
"""
import argparse
import json
import os
from pathlib import Path
import re
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import time

WINDOWS = os.name == "nt"

SKIP_ENV = "PERSONA_MERGE_SKIP_VERIFY"
BUILD_TIMEOUT_ENV = "PERSONA_MERGE_VERIFY_BUILD_TIMEOUT"
TEST_TIMEOUT_ENV = "PERSONA_MERGE_VERIFY_TEST_TIMEOUT"
WEB_TIMEOUT_ENV = "PERSONA_MERGE_VERIFY_WEB_TIMEOUT"
TOTAL_TIMEOUT_ENV = "PERSONA_MERGE_VERIFY_TIMEOUT"
MAX_IMPORTERS_ENV = "PERSONA_MERGE_VERIFY_MAX_IMPORTERS"
MAX_TOTAL_IMPORTERS_ENV = "PERSONA_MERGE_VERIFY_MAX_TOTAL_IMPORTERS"

DEFAULT_BUILD_TIMEOUT = 180
DEFAULT_TEST_TIMEOUT = 180
DEFAULT_WEB_TIMEOUT = 240
DEFAULT_TOTAL_TIMEOUT = 420
DEFAULT_GIT_TIMEOUT = 120
DEFAULT_LIST_TIMEOUT = 60
DEFAULT_MAX_REVERSE_IMPORTERS = 15
DEFAULT_MAX_TOTAL_IMPORTERS = 25

# Multi-minute partitioned packages (scripts/test/go_partitions.py): always compile-checked by `go build ./...` and
# tested when directly changed by the PR, but skipped from reverse-importer expansion so a small helper PR stays
# within the merge-time latency target.
DEFAULT_HEAVY_PACKAGES = frozenset({
    "./internal/node",
    "./internal/assistant",
    "./internal/hub",
    "./internal/devices",
    "./internal/extmgr",
    "./internal/modules/voice",
    "./internal/db",
})

# Environment variables scrubbed from `go test` so tests never touch a live Persona profile or production Postgres.
SCRUB_PREFIXES = ("PERSONA_", "JARVIS_", "PG")
SCRUB_KEYS = {
    "CLAUDE_CONFIG_DIR", "CODEX_HOME", "CODEX_CONFIG_DIR",
    "BASH_ENV", "ENV", "ZDOTDIR",
}

GO_BUILD_PKG_RE = re.compile(r"^#\s+(\S+)")
GO_FAIL_TEST_RE = re.compile(r"^--- FAIL:\s+(\S+)")
GO_FAIL_PKG_RE = re.compile(r"^FAIL\t(\S+)")
TS_ERROR_FILE_RE = re.compile(r"^([^\s:(][^:(]*\.(?:[cm]?[jt]sx?|json))\(\d+,\d+\):\s+error TS\d+:")
REPLACE_RE = re.compile(r"^\s*(?:replace\s+)?(\S+)\s+(?:\S+\s+)?=>\s+(\S+)\s*$")


class VerifyError(Exception):
    """Infrastructure failure or timeout (exit 2)."""


class Refusal(Exception):
    """Actionable build, test, typecheck or merge-conflict refusal (exit 1)."""


def env_positive_float(name, default):
    raw = os.environ.get(name)
    if raw is None or not raw.strip():
        return float(default)
    try:
        value = float(raw.strip())
    except ValueError:
        raise VerifyError(f"{name} must be a positive number of seconds, got {raw!r}") from None
    if value <= 0:
        raise VerifyError(f"{name} must be a positive number of seconds, got {raw!r}")
    return value


def env_nonneg_int(name, default):
    raw = os.environ.get(name)
    if raw is None or not raw.strip():
        return int(default)
    try:
        value = int(raw.strip())
    except ValueError:
        raise VerifyError(f"{name} must be a non-negative integer, got {raw!r}") from None
    if value < 0:
        raise VerifyError(f"{name} must be a non-negative integer, got {raw!r}")
    return value


def resolve_command(command):
    if not WINDOWS or not command:
        return command
    found = shutil.which(command[0])
    return [found, *command[1:]] if found else command


def terminate_process_group(process):
    """Terminate a child process and every descendant it spawned."""
    if WINDOWS:
        subprocess.run(["taskkill", "/T", "/F", "/PID", str(process.pid)],
                       capture_output=True, encoding="utf-8", errors="replace", check=False)
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            try:
                process.kill()
                process.wait(timeout=5)
            except (OSError, subprocess.TimeoutExpired):
                pass
        return
    try:
        os.killpg(process.pid, signal.SIGTERM)
    except ProcessLookupError:
        return
    try:
        process.wait(timeout=5)
    except subprocess.TimeoutExpired:
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            pass


def run_bounded(command, cwd, timeout, env=None, label=""):
    """Run command in its own process group with a strict timeout; return (returncode, combined_output)."""
    if timeout <= 0:
        raise VerifyError(
            f"merge verify: {label or command[0]} timed out (total budget exhausted); merge refused "
            f"(adjust {TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an emergency bypass)"
        )
    try:
        process = subprocess.Popen(
            resolve_command(command),
            cwd=str(cwd),
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            encoding="utf-8",
            errors="replace",
            start_new_session=not WINDOWS,
        )
    except OSError as error:
        raise VerifyError(f"merge verify: could not run {label or command[0]}: {error}") from None
    try:
        output, _ = process.communicate(timeout=timeout)
    except subprocess.TimeoutExpired:
        terminate_process_group(process)
        try:
            process.communicate(timeout=2)
        except (OSError, subprocess.TimeoutExpired):
            pass
        raise TimeoutError(label or command[0]) from None
    except BaseException:
        terminate_process_group(process)
        raise
    return process.returncode, output or ""


def git(cwd, *args, timeout=DEFAULT_GIT_TIMEOUT, check=True):
    try:
        result = subprocess.run(
            ["git", "-C", str(cwd), *args],
            capture_output=True,
            encoding="utf-8",
            errors="replace",
            timeout=timeout,
        )
    except subprocess.TimeoutExpired:
        raise VerifyError(f"merge verify: git {' '.join(args[:3])} timed out after {timeout:.0f}s") from None
    if check and result.returncode != 0:
        detail = (result.stderr or result.stdout).strip()
        raise VerifyError(f"merge verify: git {' '.join(args[:3])} failed: {detail}")
    return result


def changed_paths(root, base, head):
    """Files touched by head since its merge base with base, listing both sides of renames."""
    result = git(root, "diff", "--name-only", "--no-renames", "-z", f"{base}...{head}")
    return [p for p in result.stdout.split("\0") if p]


def is_web_path(path):
    return path.startswith("web/") and not path.endswith(".md")


def is_go_candidate(path):
    name = path.rsplit("/", 1)[-1]
    if name in ("go.mod", "go.sum") or path.endswith(".go"):
        return True
    return path.startswith(("server/", "sdk/go/")) and not path.endswith(".md")


def needs_verification(paths):
    return any(is_go_candidate(p) or is_web_path(p) for p in paths)


def _handle_remove_readonly(func, path, exc_info):
    try:
        os.chmod(path, stat.S_IWRITE | stat.S_IREAD)
        func(path)
    except OSError:
        pass


def rmtree_force(path):
    if not Path(path).exists():
        return
    if sys.version_info >= (3, 12):
        shutil.rmtree(path, onexc=_handle_remove_readonly)
    else:
        shutil.rmtree(path, onerror=_handle_remove_readonly)


def cleanup_worktree_and_temp(root, tree, temp_dir):
    """Remove the temporary detached worktree and temporary directory (including private caches)."""
    if tree is not None:
        try:
            git(root, "worktree", "remove", "--force", str(tree), check=False, timeout=60)
        except VerifyError:
            pass
        if Path(tree).exists():
            rmtree_force(tree)
        try:
            git(root, "worktree", "prune", check=False, timeout=60)
        except VerifyError:
            pass
    if temp_dir is not None and Path(temp_dir).exists():
        rmtree_force(temp_dir)


def find_enclosing_go_mod(tree, rel_path):
    """Nearest ancestor directory (relative to tree, POSIX) containing go.mod, or None."""
    current = Path(rel_path).parent
    while True:
        candidate = tree / current / "go.mod"
        if candidate.is_file():
            rel = current.as_posix()
            return "." if rel in ("", ".") else rel
        if current == current.parent:
            return None
        current = current.parent


def find_owning_go_pkg_dir(tree, mod_dir, rel_path):
    """Nearest ancestor directory inside mod_dir that still exists and holds at least one .go file, or None."""
    mod_root = tree if mod_dir == "." else tree / mod_dir
    current = (tree / rel_path).parent
    try:
        current.relative_to(mod_root)
    except ValueError:
        return None
    while True:
        if current.is_dir() and any(f.suffix == ".go" and f.is_file() for f in current.iterdir()):
            rel = current.relative_to(mod_root).as_posix()
            return "." if rel in ("", ".") else "./" + rel
        if current == mod_root or current == current.parent:
            return None
        current = current.parent


def parse_local_replaces(go_mod_path):
    """Return {module_path: resolved_target_path} for local filesystem `replace` directives in go.mod."""
    replaces = {}
    if not go_mod_path.is_file():
        return replaces
    mod_dir = go_mod_path.parent
    in_block = False
    for raw_line in go_mod_path.read_text(encoding="utf-8", errors="replace").splitlines():
        line = raw_line.split("//", 1)[0].strip()
        if not line:
            continue
        if line.startswith("replace ("):
            in_block = True
            continue
        if in_block and line == ")":
            in_block = False
            continue
        if in_block or line.startswith("replace "):
            match = REPLACE_RE.match(line)
            if not match:
                continue
            mod_path, target = match.group(1), match.group(2)
            if target.startswith((".", "/", "\\")):
                replaces[mod_path] = (mod_dir / target).resolve()
    return replaces


def go_env_for_build_and_test(base_env, temp_dir, for_test=False):
    """Build child environment for Go commands.

    Preserves a caller-configured GOCACHE; otherwise creates a private GOCACHE under temp_dir that cleanup deletes.
    For tests, scrubs live Persona/Postgres runtime variables while retaining Go toolchain/cache paths.
    """
    env = dict(base_env)
    if for_test:
        env = {k: v for k, v in env.items()
               if not k.startswith(SCRUB_PREFIXES) and k not in SCRUB_KEYS}
    if not env.get("GOCACHE"):
        private_cache = Path(temp_dir) / "gocache"
        private_cache.mkdir(parents=True, exist_ok=True)
        env["GOCACHE"] = str(private_cache)
    if not env.get("GOTMPDIR"):
        private_tmp = Path(temp_dir) / "gotmp"
        private_tmp.mkdir(parents=True, exist_ok=True)
        env["GOTMPDIR"] = str(private_tmp)
    existing_flags = env.get("GOFLAGS", "").strip()
    if not existing_flags:
        env["GOFLAGS"] = "-trimpath -gcflags=all=-dwarf=false -ldflags=-w"
    else:
        tokens = existing_flags.split()
        if not any(tok.lstrip("-").split("=", 1)[0] == "trimpath" for tok in tokens):
            env["GOFLAGS"] = f"{existing_flags} -trimpath"
    return env


def heavy_packages_in(tree):
    """Read partitioned heavy package names if scripts/test/go_partitions.py exists, else default set."""
    partitions_file = tree / "scripts/test/go_partitions.py"
    if not partitions_file.is_file():
        return DEFAULT_HEAVY_PACKAGES
    text = partitions_file.read_text(encoding="utf-8", errors="replace")
    match = re.search(r"^PACKAGES\s*=\s*\{(?P<body>[^}]*)\}", text, re.M | re.S)
    if not match:
        return DEFAULT_HEAVY_PACKAGES
    found = set(re.findall(r'"(\./[^"]+)"', match.group("body")))
    return frozenset(found) if found else DEFAULT_HEAVY_PACKAGES


def list_module_packages(mod_root, env, timeout):
    """Run one `go list ./...` and return (dir_to_import, import_to_rel, reverse_importers)."""
    fmt = '{{.ImportPath}}\t{{.Dir}}\t{{join .Imports " "}}\t{{join .TestImports " "}}\t{{join .XTestImports " "}}'
    code, out = run_bounded(["go", "list", "-f", fmt, "./..."], cwd=mod_root, timeout=timeout, env=env,
                            label=f"go list in {mod_root.name}")
    if code != 0:
        return None
    dir_to_import = {}
    import_to_rel = {}
    reverse_importers = {}
    resolved_mod_root = mod_root.resolve()
    for line in out.splitlines():
        if "\t" not in line:
            continue
        parts = line.split("\t")
        if len(parts) < 2:
            continue
        imp_path = parts[0].strip()
        pkg_dir = Path(parts[1].strip()).resolve()
        try:
            rel = pkg_dir.relative_to(resolved_mod_root).as_posix()
        except ValueError:
            continue
        rel_pkg = "." if rel in ("", ".") else "./" + rel
        dir_to_import[rel_pkg] = imp_path
        import_to_rel[imp_path] = rel_pkg
        deps = set()
        for col in parts[2:]:
            deps.update(col.split())
        for dep in deps:
            reverse_importers.setdefault(dep, set()).add(imp_path)
    return dir_to_import, import_to_rel, reverse_importers


def select_packages_to_test(
    direct_rel_pkgs,
    api_changed_rel_pkgs,
    cross_module_api_imports,
    dir_to_import,
    import_to_rel,
    reverse_importers,
    heavy_pkgs,
    max_per_pkg,
    max_total,
):
    """Compute (ordered_rel_pkgs, notes) for `go test -count=1` in one module."""
    direct_set = {p for p in direct_rel_pkgs if p in dir_to_import}
    api_imports = {dir_to_import[p] for p in api_changed_rel_pkgs if p in dir_to_import}
    api_imports.update(cross_module_api_imports)

    added_importers = set()
    notes = []
    for imp in sorted(api_imports):
        importers = sorted(reverse_importers.get(imp, ()))
        if not importers:
            continue
        if len(importers) > max_per_pkg:
            notes.append(f"skipped {len(importers)} reverse importers of {imp} (cap {max_per_pkg}; covered by go build)")
            continue
        for importer in importers:
            rel = import_to_rel.get(importer)
            if not rel or rel in direct_set:
                continue
            if rel in heavy_pkgs:
                notes.append(f"skipped heavy reverse importer {rel} of {imp} (covered by go build)")
                continue
            if len(added_importers) >= max_total:
                notes.append(f"reached total reverse-importer cap ({max_total})")
                break
            added_importers.add(rel)
    selected = sorted(direct_set | added_importers)
    return selected, notes


def format_go_build_failure(mod_dir, output):
    lines = [ln for ln in output.splitlines() if ln.strip()]
    pkgs = []
    for ln in lines:
        match = GO_BUILD_PKG_RE.match(ln)
        if match and match.group(1) not in pkgs:
            pkgs.append(match.group(1))
    pkg_note = f" (packages: {', '.join(pkgs[:6])})" if pkgs else ""
    snippet = "\n".join(lines[-30:])
    return f"merge verify: go build ./... failed in {mod_dir}{pkg_note}:\n{snippet}"


def format_go_test_failure(mod_dir, output):
    lines = [ln for ln in output.splitlines() if ln.strip()]
    pkgs = []
    tests = []
    for ln in lines:
        m_pkg = GO_FAIL_PKG_RE.match(ln)
        if m_pkg and m_pkg.group(1) not in pkgs:
            pkgs.append(m_pkg.group(1))
        m_build = GO_BUILD_PKG_RE.match(ln)
        if m_build and m_build.group(1) not in pkgs:
            pkgs.append(m_build.group(1))
        m_test = GO_FAIL_TEST_RE.match(ln)
        if m_test and m_test.group(1) not in tests:
            tests.append(m_test.group(1))
    parts = []
    if pkgs:
        parts.append("packages: " + ", ".join(pkgs[:6]))
    if tests:
        parts.append("tests: " + ", ".join(tests[:8]))
    detail = f" ({'; '.join(parts)})" if parts else ""
    snippet = "\n".join(lines[-40:])
    return f"merge verify: go test failed in {mod_dir}{detail}:\n{snippet}"


def format_web_typecheck_failure(output):
    lines = [ln for ln in output.splitlines() if ln.strip()]
    files = []
    for ln in lines:
        match = TS_ERROR_FILE_RE.match(ln)
        if match and match.group(1) not in files:
            files.append(match.group(1))
    file_note = f" (files: {', '.join(files[:6])})" if files else ""
    snippet = "\n".join(lines[-30:])
    return f"merge verify: web typecheck failed{file_note}:\n{snippet}"


def format_web_build_failure(step, output):
    lines = [ln for ln in output.splitlines() if ln.strip()]
    snippet = "\n".join(lines[-30:])
    return f"merge verify: web build ({step}) failed:\n{snippet}"


def verify_go(tree, go_paths, temp_dir, deadline, build_timeout, test_timeout, max_per_pkg, max_total, out):
    """Build touched Go modules and test changed packages plus cheap reverse importers."""
    touched_modules = set()
    direct_pkgs = {}
    api_changed_pkgs = {}
    for path in go_paths:
        mod_dir = find_enclosing_go_mod(tree, path)
        if mod_dir is None:
            continue
        touched_modules.add(mod_dir)
        direct_pkgs.setdefault(mod_dir, set())
        api_changed_pkgs.setdefault(mod_dir, set())
        pkg_rel = find_owning_go_pkg_dir(tree, mod_dir, path)
        if pkg_rel is not None:
            direct_pkgs[mod_dir].add(pkg_rel)
            if path.endswith(".go") and not path.endswith("_test.go"):
                api_changed_pkgs[mod_dir].add(pkg_rel)

    if not touched_modules:
        return False

    if shutil.which("go") is None:
        raise VerifyError(
            f"merge verify: go is not on PATH; run merge-pr.sh where Go is installed "
            f"(or set {SKIP_ENV}=1 for an emergency bypass)"
        )

    # If a locally replaced module (e.g. sdk/go or server/extensions/*) changed, also verify server/.
    server_go_mod = tree / "server/go.mod"
    if server_go_mod.is_file() and "server" not in touched_modules:
        replaces = parse_local_replaces(server_go_mod)
        touched_resolved = {(tree if m == "." else tree / m).resolve() for m in touched_modules}
        if any(target in touched_resolved for target in replaces.values()):
            touched_modules.add("server")
            direct_pkgs.setdefault("server", set())
            api_changed_pkgs.setdefault("server", set())

    # Order non-server modules before server so cross-module API import paths are collected first.
    ordered_modules = sorted(touched_modules, key=lambda m: (1 if m == "server" else 0, m))
    heavy_pkgs = heavy_packages_in(tree)
    build_env = go_env_for_build_and_test(os.environ, temp_dir, for_test=False)
    test_env = go_env_for_build_and_test(os.environ, temp_dir, for_test=True)
    cross_module_api_imports = set()

    for mod_dir in ordered_modules:
        mod_root = tree if mod_dir == "." else tree / mod_dir
        remaining = deadline - time.monotonic()
        budget = min(build_timeout, remaining)
        started = time.monotonic()
        try:
            code, output = run_bounded(["go", "build", "./..."], cwd=mod_root, timeout=budget, env=build_env,
                                       label=f"go build ./... in {mod_dir}")
        except TimeoutError:
            raise VerifyError(
                f"merge verify: go build ./... in {mod_dir} timed out after {budget:.0f}s; merge refused "
                f"(adjust {BUILD_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an emergency bypass)"
            ) from None
        if code != 0:
            raise Refusal(format_go_build_failure(mod_dir, output))
        out(f"merge verify: go build ./... in {mod_dir} passed ({time.monotonic() - started:.1f}s)")

        mod_direct = direct_pkgs.get(mod_dir, set())
        mod_api = api_changed_pkgs.get(mod_dir, set())
        extra_imports = cross_module_api_imports if mod_dir == "server" else set()

        remaining = deadline - time.monotonic()
        list_budget = min(DEFAULT_LIST_TIMEOUT, remaining)
        try:
            listed = list_module_packages(mod_root, build_env, list_budget)
        except TimeoutError:
            raise VerifyError(
                f"merge verify: go list in {mod_dir} timed out after {list_budget:.0f}s; merge refused "
                f"(adjust {TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an emergency bypass)"
            ) from None

        if listed is None:
            selected = sorted(mod_direct)
            notes = []
        else:
            dir_to_import, import_to_rel, reverse_importers = listed
            if mod_dir != "server":
                for p in mod_api:
                    if p in dir_to_import:
                        cross_module_api_imports.add(dir_to_import[p])
            selected, notes = select_packages_to_test(
                mod_direct, mod_api, extra_imports, dir_to_import, import_to_rel,
                reverse_importers, heavy_pkgs, max_per_pkg, max_total,
            )

        for note in notes:
            out(f"merge verify: {mod_dir}: {note}")

        if not selected:
            continue

        remaining = deadline - time.monotonic()
        budget = min(test_timeout, remaining)
        go_timeout_s = max(1, int(budget) - 5) if budget > 10 else max(1, int(budget))
        cmd = ["go", "test", "-count=1", f"-timeout={go_timeout_s}s", *selected]
        started = time.monotonic()
        try:
            code, output = run_bounded(cmd, cwd=mod_root, timeout=budget, env=test_env,
                                       label=f"go test in {mod_dir} ({', '.join(selected[:4])})")
        except TimeoutError:
            pkg_preview = ", ".join(selected[:4]) + ("..." if len(selected) > 4 else "")
            raise VerifyError(
                f"merge verify: go test in {mod_dir} ({pkg_preview}) timed out after {budget:.0f}s; merge refused "
                f"(adjust {TEST_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an emergency bypass)"
            ) from None
        if code != 0:
            raise Refusal(format_go_test_failure(mod_dir, output))
        out(f"merge verify: go test ({len(selected)} pkg(s)) in {mod_dir} passed ({time.monotonic() - started:.1f}s)")

    return True


def verify_web(tree, web_paths, deadline, web_timeout, out):
    """Run web dependency install (if lockfile present), npm run typecheck, and the web build."""
    if not web_paths:
        return False
    web_dir = tree / "web"
    pkg_json_path = web_dir / "package.json"
    if not pkg_json_path.is_file():
        return False

    if shutil.which("npm") is None or shutil.which("node") is None:
        raise VerifyError(
            f"merge verify: npm/node is not on PATH; run merge-pr.sh where Node is installed "
            f"(or set {SKIP_ENV}=1 for an emergency bypass)"
        )

    try:
        pkg_data = json.loads(pkg_json_path.read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        raise VerifyError(f"merge verify: could not read web/package.json: {error}") from None
    scripts = pkg_data.get("scripts") if isinstance(pkg_data.get("scripts"), dict) else {}

    web_env = dict(os.environ)

    # Install locked dependencies inside the temporary worktree (removed when the worktree is removed).
    if (web_dir / "package-lock.json").is_file() and not (web_dir / "node_modules").is_dir():
        remaining = deadline - time.monotonic()
        budget = min(web_timeout, remaining)
        started = time.monotonic()
        try:
            code, output = run_bounded(
                ["npm", "ci", "--prefer-offline", "--no-audit", "--no-fund"],
                cwd=web_dir, timeout=budget, env=web_env, label="npm ci in web",
            )
        except TimeoutError:
            raise VerifyError(
                f"merge verify: npm ci in web timed out after {budget:.0f}s; merge refused "
                f"(adjust {WEB_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an emergency bypass)"
            ) from None
        if code != 0:
            raise VerifyError(f"merge verify: npm ci in web failed:\n" + "\n".join(output.splitlines()[-25:]))
        out(f"merge verify: web npm ci passed ({time.monotonic() - started:.1f}s)")

    # 1. npm run typecheck
    if "typecheck" in scripts:
        remaining = deadline - time.monotonic()
        budget = min(web_timeout, remaining)
        started = time.monotonic()
        try:
            code, output = run_bounded(["npm", "run", "typecheck"], cwd=web_dir, timeout=budget, env=web_env,
                                       label="npm run typecheck in web")
        except TimeoutError:
            raise VerifyError(
                f"merge verify: npm run typecheck in web timed out after {budget:.0f}s; merge refused "
                f"(adjust {WEB_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an emergency bypass)"
            ) from None
        if code != 0:
            raise Refusal(format_web_typecheck_failure(output))
        out(f"merge verify: web npm run typecheck passed ({time.monotonic() - started:.1f}s)")

    # 2. Web build
    if "build" in scripts:
        prebuild = str(scripts.get("prebuild", ""))
        use_direct_vite = (
            "check:privacy" in prebuild
            and (web_dir / "scripts/heap.mjs").is_file()
            and (web_dir / "vite.config.ts").is_file()
        )
        if use_direct_vite:
            # merge-pr.sh already ran privacy_check.py on the PR range, and we just ran npm run typecheck.
            # Run pake:build plus the Vite production builds (which also enforce FIRST_SCREEN_BUDGET).
            bin_dir = web_dir / "node_modules/.bin"
            build_env = dict(web_env)
            if bin_dir.is_dir():
                build_env["PATH"] = str(bin_dir) + os.pathsep + build_env.get("PATH", "")
            steps = []
            if "pake:build" in scripts:
                steps.append(("pake:build", ["npm", "run", "pake:build"]))
            steps.append(("vite build", ["node", "scripts/heap.mjs", "vite", "build"]))
            for cfg_name, cfg_file in (("vite public build", "vite.public.config.ts"),
                                       ("vite review build", "vite.review.config.ts")):
                if (web_dir / cfg_file).is_file():
                    steps.append((cfg_name, ["node", "scripts/heap.mjs", "vite", "build", "--config", cfg_file]))
            started = time.monotonic()
            for step_name, cmd in steps:
                remaining = deadline - time.monotonic()
                budget = min(web_timeout, remaining)
                try:
                    code, output = run_bounded(cmd, cwd=web_dir, timeout=budget, env=build_env,
                                               label=f"web {step_name}")
                except TimeoutError:
                    raise VerifyError(
                        f"merge verify: web {step_name} timed out after {budget:.0f}s; merge refused "
                        f"(adjust {WEB_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an emergency bypass)"
                    ) from None
                if code != 0:
                    raise Refusal(format_web_build_failure(step_name, output))
            out(f"merge verify: web build passed ({time.monotonic() - started:.1f}s)")
        else:
            remaining = deadline - time.monotonic()
            budget = min(web_timeout, remaining)
            started = time.monotonic()
            try:
                code, output = run_bounded(["npm", "run", "build"], cwd=web_dir, timeout=budget, env=web_env,
                                           label="npm run build in web")
            except TimeoutError:
                raise VerifyError(
                    f"merge verify: npm run build in web timed out after {budget:.0f}s; merge refused "
                    f"(adjust {WEB_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an emergency bypass)"
                ) from None
            if code != 0:
                raise Refusal(format_web_build_failure("npm run build", output))
            out(f"merge verify: web npm run build passed ({time.monotonic() - started:.1f}s)")

    return True


def check(root, base, head, out=print):
    """Run pre-merge build/test verification on head merged onto base."""
    root = Path(root).resolve()
    build_timeout = env_positive_float(BUILD_TIMEOUT_ENV, DEFAULT_BUILD_TIMEOUT)
    test_timeout = env_positive_float(TEST_TIMEOUT_ENV, DEFAULT_TEST_TIMEOUT)
    web_timeout = env_positive_float(WEB_TIMEOUT_ENV, DEFAULT_WEB_TIMEOUT)
    total_timeout = env_positive_float(TOTAL_TIMEOUT_ENV, DEFAULT_TOTAL_TIMEOUT)
    max_per_pkg = env_nonneg_int(MAX_IMPORTERS_ENV, DEFAULT_MAX_REVERSE_IMPORTERS)
    max_total = env_nonneg_int(MAX_TOTAL_IMPORTERS_ENV, DEFAULT_MAX_TOTAL_IMPORTERS)

    base_sha = git(root, "rev-parse", "--verify", "--end-of-options", f"{base}^{{commit}}").stdout.strip()
    head_sha = git(root, "rev-parse", "--verify", "--end-of-options", f"{head}^{{commit}}").stdout.strip()
    paths = changed_paths(root, base_sha, head_sha)
    if not needs_verification(paths):
        out("merge verify: the PR changes no Go or web files; skipped")
        return

    go_paths = [p for p in paths if is_go_candidate(p)]
    web_paths = [p for p in paths if is_web_path(p)]

    deadline = time.monotonic() + total_timeout
    temp_dir = None
    tree = None
    try:
        temp_dir = Path(tempfile.mkdtemp(prefix="merge-verify-"))
        tree = temp_dir / "tree"
        git(root, "worktree", "add", "-q", "--detach", str(tree), base_sha)
        merged = git(
            tree,
            "-c", "user.name=merge-pr",
            "-c", "user.email=merge-pr@example.com",
            "merge", "-q", "--no-edit", "--no-verify", head_sha,
            check=False,
        )
        if merged.returncode != 0:
            raise Refusal("merge verify: the PR does not merge cleanly onto the base; merge origin/main into it first")

        ran_go = verify_go(tree, go_paths, temp_dir, deadline, build_timeout, test_timeout,
                           max_per_pkg, max_total, out)
        ran_web = verify_web(tree, web_paths, deadline, web_timeout, out)
        if not ran_go and not ran_web:
            out("merge verify: no Go module or web package found for changed files; skipped")
    finally:
        cleanup_worktree_and_temp(root, tree, temp_dir)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", default=str(Path(__file__).resolve().parents[2]))
    parser.add_argument("--base", required=True)
    parser.add_argument("--head", required=True)
    args = parser.parse_args(argv)
    if not WINDOWS:
        def _handle_sigterm(signum, _frame):
            raise SystemExit(128 + signum)
        signal.signal(signal.SIGTERM, _handle_sigterm)
    try:
        check(args.root, args.base, args.head)
    except Refusal as error:
        print(str(error), file=sys.stderr)
        return 1
    except VerifyError as error:
        print(str(error), file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main())
