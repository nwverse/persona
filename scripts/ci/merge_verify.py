#!/usr/bin/env python3
"""Build and test a PR merged onto the latest base before scripts/hooks/merge-pr.sh merges it.

scripts/hooks/merge-pr.sh runs this while holding persona-pr-merge.lock:

  python3 scripts/ci/merge_verify.py --root <repository> --base <base sha> --head <head sha>

It sweeps any stale merge-verify-* worktrees under the lock, creates a detached temporary worktree at <base>,
merges <head> into it (with commit signing and signature verification disabled), and verifies what the PR touches
with credential environment variables stripped (reusing scripts/test/server_test_env.py's isolation rules, POSIX
umask 0022, isolated HOME/TMPDIR under /tmp, GOWORK=off, GOTOOLCHAIN=local, and controlled GOFLAGS):

- Touched and dependent Go modules: discovers every non-testdata go.mod (including moved/deleted modules via the
  base tree and non-Markdown //go:embed inputs) and builds the full local `replace` dependency graph. For each
  affected module:
  1. `go build ./...` (plus `GOOS=js GOARCH=wasm go build ./cmd/password-wasm` when password-wasm/passwordpake
     changes, and cross-GOOS `go vet` for changed `_windows.go`/`_darwin.go` files).
  2. Fail-closed `go list -test ./...` (resolving TestImports/XTestImports).
  3. Full-module test compilation (`go test -vet=off -run=^$ -exec=... ./...`), catching compile breaks in
     transitive importers, go.mod-only changes, and heavy packages.
  4. `go test -count=1` for directly changed light packages plus bounded direct reverse importers. Heavy partitioned
     packages (scripts/test/go_partitions.py) are compiled and test-compiled only under the merge lock; their full
     partitioned suites run in pr_watch's base-attributed verification stage.
  5. Base-failure attribution for light packages: build/setup/vet failures always refuse immediately; named Go test
     failures are rerun with `-run '^(...)$'` on a lazy detached base worktree in the identical environment (with
     optional base_sha-validated caching outside the worktree). Pre-existing base failures are prominently reported
     and allowed (rerunning with `-skip` on merged if a base panic occurred); any new failure refuses the merge.
- Touched web files (`web/`, non-Markdown): restores `web/node_modules` from a read-only, manifest-verified
  package-lock.json-hashed cache (or `npm ci --prefer-offline --no-audit --no-fund`), runs all `prebuild` steps
  except `check:privacy`, runs `npm run typecheck`, runs all remaining `scripts.build` steps (omitting only the
  duplicate leading `typecheck.mjs`), and runs any `postbuild` steps.

Full failure logs are persisted under `<git-common-dir>/persona-merge-verify/logs/`. Temporary worktrees, sandbox
homes, and `GOTMPDIR` are always removed on exit; SIGTERM immediately SIGKILLs active child process groups so
cleanup finishes well inside pr_watch's stop grace window.

Exit codes: 0 passed (or nothing touched needed verification), 1 code/build/test/typecheck/conflict refusal,
2 timeout or infrastructure error (missing tool, git/toolchain error).
"""
import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import platform
import re
import shlex
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import time
from urllib.parse import parse_qsl, urlencode, urlsplit, urlunsplit

sys.path.insert(0, str(Path(__file__).resolve().parent))
import go_failure_compare as gfc  # noqa: E402

WINDOWS = os.name == "nt"

SKIP_ENV = "PERSONA_MERGE_SKIP_VERIFY"
BUILD_TIMEOUT_ENV = "PERSONA_MERGE_VERIFY_BUILD_TIMEOUT"
TEST_TIMEOUT_ENV = "PERSONA_MERGE_VERIFY_TEST_TIMEOUT"
WEB_TIMEOUT_ENV = "PERSONA_MERGE_VERIFY_WEB_TIMEOUT"
TOTAL_TIMEOUT_ENV = "PERSONA_MERGE_VERIFY_TIMEOUT"
MAX_IMPORTERS_ENV = "PERSONA_MERGE_VERIFY_MAX_IMPORTERS"
MAX_TOTAL_IMPORTERS_ENV = "PERSONA_MERGE_VERIFY_MAX_TOTAL_IMPORTERS"
GOCACHE_ENV = "PERSONA_MERGE_VERIFY_GOCACHE"
WEB_CACHE_ENV = "PERSONA_MERGE_VERIFY_WEB_CACHE"
EPHEMERAL_CACHE_ENV = "PERSONA_MERGE_VERIFY_EPHEMERAL_CACHE"
GOFLAGS_ENV = "PERSONA_MERGE_VERIFY_GOFLAGS"
GOTOOLCHAIN_ENV = "PERSONA_MERGE_VERIFY_GOTOOLCHAIN"
DATABASE_FILE_ENV = "PERSONA_MERGE_VERIFY_DATABASE_FILE"
TMPDIR_ENV = "PERSONA_MERGE_VERIFY_TMPDIR"

DEFAULT_BUILD_TIMEOUT = 180
DEFAULT_TEST_TIMEOUT = 180
DEFAULT_WEB_TIMEOUT = 240
DEFAULT_TOTAL_TIMEOUT = 420
DEFAULT_GIT_TIMEOUT = 120
DEFAULT_LIST_TIMEOUT = 90
DEFAULT_BASE_COMPARE_TIMEOUT = 90
CLEANUP_RESERVE_SECONDS = 30
DEFAULT_MAX_REVERSE_IMPORTERS = 15
DEFAULT_MAX_TOTAL_IMPORTERS = 25
MAX_BASE_COMPARE_TESTS = 20
MAX_BASE_COMPARE_PACKAGES = 3
MAX_WEB_CACHE_ENTRIES = 2
MAX_FAILURE_LOGS = 30

GROUP_TERM_GRACE_SECONDS = 5.0
GROUP_POLL_INTERVAL = 0.1
GROUP_KILL_CONFIRM_SECONDS = 5.0

DEFAULT_HEAVY_PACKAGES = frozenset({
    "./internal/node",
    "./internal/assistant",
    "./internal/hub",
    "./internal/devices",
    "./internal/extmgr",
    "./internal/modules/voice",
    "./internal/db",
})

IGNORED_GO_WALK_DIRS = frozenset({".git", "node_modules", "testdata", "vendor"})
IGNORED_GO_PATH_PARTS = frozenset({"testdata", "vendor", "node_modules"})

# Strict non-secret allowlist passed into PR-controlled builds and tests (after server_test_env.clean_environment).
ALLOWLIST_COMMON_ENV = (
    "LANG", "LC_ALL", "LC_CTYPE", "TZ", "TERM",
    "GOPROXY", "GOSUMDB", "NODE_ENV", "NPM_CONFIG_REGISTRY", "npm_config_registry",
)
ALLOWLIST_WINDOWS_ENV = (
    "SYSTEMROOT", "SystemRoot", "COMSPEC", "ComSpec", "WINDIR", "PATHEXT",
    "OS", "NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE",
)
ALLOWLIST_PROXY_ENV = (
    "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
    "http_proxy", "https_proxy", "all_proxy", "no_proxy",
)
DATABASE_QUERY_KEYS = frozenset({
    "sslmode", "sslrootcert", "sslcert", "sslkey", "sslpassword", "sslsni", "sslnegotiation",
    "connect_timeout", "target_session_attrs", "application_name",
})
DATABASE_QUERY_DEFAULTS = {"passfile": "", "sslcert": "", "sslkey": "", "sslrootcert": ""}

GO_BUILD_PKG_RE = re.compile(r"^#\s+(\S+)")
GO_FAIL_TEST_RE = re.compile(r"^\s*--- FAIL:\s+(\S+)")
GO_FAIL_PKG_RE = re.compile(r"^FAIL\t(\S+)")
TS_ERROR_FILE_RE = re.compile(r"^([^\s:(][^:(]*\.(?:[cm]?[jt]sx?|json))\(\d+,\d+\):\s+error TS\d+:")
REPLACE_BLOCK_OPEN_RE = re.compile(r"^replace\s*\($")
REPLACE_LINE_RE = re.compile(r"^\s*(?:replace\s+)?(\S+)\s+(?:\S+\s+)?=>\s+(\S+)\s*$")
GO_BUILD_CONSTRAINT_RE = re.compile(r"^//go:build\s+(.+)$")
NPM_LOCK_ERROR_RE = re.compile(
    r"(?:EUSAGE|can only install packages when your package\.json and package-lock\.json are in sync|"
    r"Invalid:\s+lock file|JSONParseError|EJSONPARSE|Missing:.*from lock file)",
    re.I,
)

# Active child processes tracked so SIGTERM immediately SIGKILLs them without waiting 5s.
_ACTIVE_PROCS = set()
_SERVER_TEST_ENV_CACHE = None


class VerifyError(Exception):
    """Infrastructure failure or timeout (exit 2)."""


class Refusal(Exception):
    """Actionable build, test, typecheck or merge-conflict refusal (exit 1)."""


def _load_server_test_env():
    """Load scripts/test/server_test_env.py dynamically so merge_verify reuses its exact isolation helpers."""
    global _SERVER_TEST_ENV_CACHE
    if _SERVER_TEST_ENV_CACHE is not None:
        return _SERVER_TEST_ENV_CACHE
    path = Path(__file__).resolve().parents[1] / "test/server_test_env.py"
    if not path.is_file():
        return None
    spec = importlib.util.spec_from_file_location("persona_merge_verify_server_test_env", path)
    if spec is None or spec.loader is None:
        return None
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    _SERVER_TEST_ENV_CACHE = mod
    return mod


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


def resolve_command(command, env=None):
    if not WINDOWS or not command:
        return command
    search_path = env.get("PATH") if env else None
    found = shutil.which(command[0], path=search_path)
    return [found, *command[1:]] if found else command


def _kill_process_group(pgid, sig):
    try:
        os.killpg(pgid, sig)
    except (ProcessLookupError, PermissionError):
        # Nothing left to signal; macOS raises EPERM when every group member is already a zombie.
        pass


def _group_has_members(pgid):
    try:
        os.killpg(pgid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


def _close_pipes(process):
    for stream in (process.stdin, process.stdout, process.stderr):
        if stream is not None:
            try:
                stream.close()
            except OSError:
                pass


def terminate_process_group(process, grace=GROUP_TERM_GRACE_SECONDS, immediate_kill=False):
    """Terminate a child process and EVERY descendant in its process group, even if the direct child exits first."""
    try:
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

        pgid = process.pid
        if not immediate_kill and grace > 0:
            _kill_process_group(pgid, signal.SIGTERM)
            deadline = time.monotonic() + grace
            while time.monotonic() < deadline:
                if process.poll() is None:
                    try:
                        process.wait(timeout=GROUP_POLL_INTERVAL)
                    except subprocess.TimeoutExpired:
                        pass
                if not _group_has_members(pgid):
                    break
                time.sleep(GROUP_POLL_INTERVAL)

        if immediate_kill or _group_has_members(pgid) or process.poll() is None:
            _kill_process_group(pgid, signal.SIGKILL)
            confirm_deadline = time.monotonic() + GROUP_KILL_CONFIRM_SECONDS
            while time.monotonic() < confirm_deadline:
                if process.poll() is None:
                    try:
                        process.wait(timeout=GROUP_POLL_INTERVAL)
                    except subprocess.TimeoutExpired:
                        pass
                if not _group_has_members(pgid):
                    break
                time.sleep(GROUP_POLL_INTERVAL)
        if process.poll() is None:
            try:
                process.wait(timeout=2)
            except subprocess.TimeoutExpired:
                pass
    finally:
        _close_pipes(process)


def run_bounded(command, cwd, timeout, env=None, label="", merge_stderr=True):
    """Run command in its own process group with a strict timeout; return (returncode, stdout, stderr)."""
    if timeout <= 0:
        raise VerifyError(
            f"merge verify: {label or command[0]} timed out (total budget exhausted); merge refused "
            f"(adjust {TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an emergency bypass)"
        )
    popen_kwargs = {
        "cwd": str(cwd),
        "env": env,
        "stdin": subprocess.DEVNULL,
        "stdout": subprocess.PIPE,
        "stderr": subprocess.STDOUT if merge_stderr else subprocess.PIPE,
        "encoding": "utf-8",
        "errors": "replace",
    }
    if WINDOWS:
        popen_kwargs["creationflags"] = getattr(subprocess, "CREATE_NEW_PROCESS_GROUP", 0)
    else:
        popen_kwargs["start_new_session"] = True
    try:
        process = subprocess.Popen(resolve_command(command, env=env), **popen_kwargs)
    except OSError as error:
        raise VerifyError(f"merge verify: could not run {label or command[0]}: {error}") from None
    _ACTIVE_PROCS.add(process)
    try:
        stdout, stderr = process.communicate(timeout=timeout)
    except subprocess.TimeoutExpired:
        terminate_process_group(process)
        raise TimeoutError(label or command[0]) from None
    except BaseException:
        terminate_process_group(process, immediate_kill=True)
        raise
    finally:
        _ACTIVE_PROCS.discard(process)
    return process.returncode, stdout or "", stderr or ""


def _git_subcommand(args):
    """Return the actual git subcommand name, skipping leading `-c key=val` or `-C dir` pairs."""
    idx = 0
    while idx < len(args):
        tok = args[idx]
        if tok in ("-c", "-C", "--git-dir", "--work-tree"):
            idx += 2
            continue
        if tok.startswith("-"):
            idx += 1
            continue
        return tok
    return " ".join(args[:3])


def git(cwd, *args, timeout=DEFAULT_GIT_TIMEOUT, check=True):
    subcmd = _git_subcommand(args)
    try:
        code, stdout, stderr = run_bounded(
            ["git", "-C", str(cwd), *args],
            cwd=cwd,
            timeout=timeout,
            label=f"git {subcmd}",
            merge_stderr=False,
        )
    except TimeoutError:
        raise VerifyError(f"merge verify: git {subcmd} timed out after {timeout:.0f}s") from None
    result = subprocess.CompletedProcess(["git", "-C", str(cwd), *args], code, stdout, stderr)
    if check and code != 0:
        detail = (stderr or stdout).strip()
        raise VerifyError(f"merge verify: git {subcmd} failed: {detail}")
    return result


def changed_paths(root, base, head, timeout=DEFAULT_GIT_TIMEOUT):
    """Files touched by head since its merge base with base, listing both sides of renames."""
    result = git(root, "diff", "--name-only", "--no-renames", "-z", f"{base}...{head}", timeout=timeout)
    return [p for p in result.stdout.split("\0") if p]


def is_web_path(path):
    return path.startswith("web/") and not path.endswith(".md")


def _has_ignored_go_part(rel_path):
    parts = Path(rel_path).parts
    return any(part in IGNORED_GO_PATH_PARTS or (part.startswith((".", "_")) and part not in (".", ".."))
               for part in parts[:-1])


def discover_repo_manifests(root, revs, timeout=DEFAULT_GIT_TIMEOUT):
    """Return (all_go_mod_dirs, base_go_mod_dirs, has_web_pkg) across revs without checking out a worktree."""
    all_go_mod_dirs = set()
    base_go_mod_dirs = set()
    has_web_pkg = False
    for idx, rev in enumerate(revs):
        result = git(root, "ls-tree", "-r", "--name-only", "-z", rev, timeout=timeout)
        for path in result.stdout.split("\0"):
            if not path:
                continue
            if path == "web/package.json":
                has_web_pkg = True
            elif path == "go.mod":
                all_go_mod_dirs.add(".")
                if idx == 0:
                    base_go_mod_dirs.add(".")
            elif path.endswith("/go.mod") and not _has_ignored_go_part(path):
                mod_dir = path[:-len("/go.mod")]
                all_go_mod_dirs.add(mod_dir)
                if idx == 0:
                    base_go_mod_dirs.add(mod_dir)
    return all_go_mod_dirs, base_go_mod_dirs, has_web_pkg


def is_go_candidate(path, go_mod_dirs):
    """True when a changed path belongs to any Go module (including //go:embed assets) or Go build files."""
    if path.endswith(".md"):
        return False
    name = path.rsplit("/", 1)[-1]
    if name in ("go.mod", "go.sum", "go.work", "go.work.sum") or path.endswith((".go", ".s", ".c", ".h")):
        return True
    for mod_dir in go_mod_dirs:
        if mod_dir == ".":
            return True
        if path.startswith(mod_dir + "/"):
            return True
    return False


def _long_path(path):
    text = str(Path(path).resolve())
    if WINDOWS and len(text) > 200 and not text.startswith("\\\\?\\"):
        return "\\\\?\\" + text
    return text


def _handle_remove_readonly(func, path, exc_info):
    try:
        parent = os.path.dirname(path)
        if parent and os.path.exists(parent):
            try:
                os.chmod(parent, os.stat(parent).st_mode | stat.S_IWRITE)
            except OSError:
                pass
        os.chmod(path, stat.S_IWRITE | stat.S_IREAD)
        func(path)
    except OSError:
        pass


def rmtree_force(path):
    target = Path(path)
    if not target.exists():
        return
    resolved = _long_path(target)
    try:
        if sys.version_info >= (3, 12):
            shutil.rmtree(resolved, onexc=_handle_remove_readonly)
        else:
            shutil.rmtree(resolved, onerror=_handle_remove_readonly)
    except OSError as error:
        print(f"merge verify: warning: could not fully remove {target}: {error}", file=sys.stderr)
    if target.exists():
        print(f"merge verify: warning: temporary directory remained after cleanup: {target}", file=sys.stderr)


def cleanup_worktrees_and_temp(root, trees, temp_dir):
    """Remove temporary detached worktrees and temp directory, guarded against duplicate SIGTERM."""
    prev_sigterm = None
    if not WINDOWS:
        try:
            prev_sigterm = signal.getsignal(signal.SIGTERM)
            signal.signal(signal.SIGTERM, signal.SIG_IGN)
        except (ValueError, OSError):
            prev_sigterm = None
    try:
        for tree in trees:
            if tree is None:
                continue
            try:
                git(root, "worktree", "remove", "--force", str(tree), check=False, timeout=20)
            except VerifyError:
                pass
            if Path(tree).exists():
                rmtree_force(tree)
        try:
            git(root, "worktree", "prune", check=False, timeout=15)
        except VerifyError:
            pass
        if temp_dir is not None and Path(temp_dir).exists():
            rmtree_force(temp_dir)
    finally:
        if prev_sigterm is not None:
            try:
                signal.signal(signal.SIGTERM, prev_sigterm)
            except (ValueError, OSError):
                pass


def sweep_stale_worktrees(root, temp_parent, timeout=30):
    """Under persona-pr-merge.lock, sweep any stale merge-verify-* worktrees left by prior SIGKILLs."""
    try:
        listed = git(root, "worktree", "list", "--porcelain", check=False, timeout=timeout)
    except VerifyError:
        return
    if listed.returncode != 0:
        return
    stale_parents = set()
    for line in listed.stdout.splitlines():
        if not line.startswith("worktree "):
            continue
        wt_path = Path(line[len("worktree "):].strip())
        # Worktrees created by merge_verify live at <merge-verify-XXXXXX>/(tree|base-tree).
        if wt_path.name in ("tree", "base-tree") and wt_path.parent.name.startswith("merge-verify-"):
            try:
                git(root, "worktree", "remove", "--force", str(wt_path), check=False, timeout=15)
            except VerifyError:
                pass
            if wt_path.exists():
                rmtree_force(wt_path)
            stale_parents.add(wt_path.parent)
    for parent in sorted(stale_parents):
        if parent.exists():
            rmtree_force(parent)
    try:
        git(root, "worktree", "prune", check=False, timeout=15)
    except VerifyError:
        pass
    # Also remove orphaned merge-verify-* temp dirs in temp_parent belonging to this repo whose owner PID is dead.
    if temp_parent and Path(temp_parent).is_dir():
        resolved_root = str(Path(root).resolve())
        try:
            entries = list(Path(temp_parent).glob("merge-verify-*"))
        except OSError:
            entries = []
        for entry in entries:
            marker = entry / ".owner.json"
            if not marker.is_file():
                continue
            try:
                meta = json.loads(marker.read_text(encoding="utf-8"))
            except (OSError, ValueError):
                continue
            if meta.get("root") != resolved_root:
                continue
            owner_pid = meta.get("pid")
            alive = False
            if isinstance(owner_pid, int) and owner_pid > 0 and owner_pid != os.getpid():
                try:
                    os.kill(owner_pid, 0)
                    alive = True
                except ProcessLookupError:
                    alive = False
                except PermissionError:
                    alive = True
            if not alive:
                rmtree_force(entry)


def git_common_dir(root):
    raw = git(root, "rev-parse", "--git-common-dir").stdout.strip()
    path = Path(raw)
    return path.resolve() if path.is_absolute() else (Path(root) / path).resolve()


def state_root_dir(root):
    path = git_common_dir(root) / "persona-merge-verify"
    path.mkdir(parents=True, exist_ok=True)
    return path


def save_failure_log(root, head_sha, step_slug, output):
    """Persist full failure output outside the temporary worktree and return its path."""
    logs_dir = state_root_dir(root) / "logs"
    logs_dir.mkdir(parents=True, exist_ok=True)
    safe_slug = re.sub(r"[^A-Za-z0-9._-]+", "-", step_slug).strip("-") or "failure"
    target = logs_dir / f"{head_sha[:12]}-{safe_slug}-{os.getpid()}.log"
    try:
        target.write_text(output, encoding="utf-8", errors="replace")
    except OSError:
        return None
    # Prune oldest logs beyond MAX_FAILURE_LOGS.
    try:
        files = sorted((p for p in logs_dir.glob("*.log") if p.is_file()),
                       key=lambda p: p.stat().st_mtime, reverse=True)
        for old in files[MAX_FAILURE_LOGS:]:
            old.unlink(missing_ok=True)
    except OSError:
        pass
    return target


def resolve_persistent_gocache(root, temp_dir, base_env):
    """Resolve the Go build cache directory."""
    explicit = (base_env.get(GOCACHE_ENV) or "").strip()
    if explicit:
        path = Path(explicit).expanduser().resolve()
        path.mkdir(parents=True, exist_ok=True)
        return path
    caller_cache = (base_env.get("GOCACHE") or "").strip()
    if caller_cache:
        path = Path(caller_cache).expanduser().resolve()
        path.mkdir(parents=True, exist_ok=True)
        return path
    if (base_env.get(EPHEMERAL_CACHE_ENV) or "").strip() == "1":
        path = Path(temp_dir) / "gocache"
        path.mkdir(parents=True, exist_ok=True)
        return path
    path = state_root_dir(root) / "gocache"
    path.mkdir(parents=True, exist_ok=True)
    return path


def resolve_web_cache_root(root, base_env):
    if (base_env.get(EPHEMERAL_CACHE_ENV) or "").strip() == "1":
        return None
    explicit = (base_env.get(WEB_CACHE_ENV) or "").strip()
    if explicit:
        path = Path(explicit).expanduser().resolve()
        path.mkdir(parents=True, exist_ok=True)
        return path
    path = state_root_dir(root) / "web-nm"
    path.mkdir(parents=True, exist_ok=True)
    return path


def resolve_host_go_paths(base_env, timeout=30):
    """Resolve GOMODCACHE and GOPATH from the host environment or `go env` BEFORE isolating HOME."""
    values = {}
    for key in ("GOMODCACHE", "GOPATH", "GOROOT"):
        val = (base_env.get(key) or "").strip()
        if val:
            values[key] = val
    if "GOMODCACHE" in values and "GOPATH" in values:
        return values
    if shutil.which("go", path=base_env.get("PATH")) is None:
        return values
    lookup_env = {k: v for k, v in base_env.items() if k != "GOWORK"}
    lookup_env["GOWORK"] = "off"
    try:
        code, stdout, _ = run_bounded(
            ["go", "env", "-json", "GOMODCACHE", "GOPATH", "GOROOT"],
            cwd=Path.cwd(),
            timeout=timeout,
            env=lookup_env,
            label="go env",
            merge_stderr=False,
        )
    except (VerifyError, TimeoutError):
        return values
    if code == 0 and stdout.strip():
        try:
            parsed = json.loads(stdout)
        except ValueError:
            parsed = {}
        if isinstance(parsed, dict):
            for key in ("GOMODCACHE", "GOPATH", "GOROOT"):
                if key not in values and isinstance(parsed.get(key), str) and parsed[key].strip():
                    values[key] = parsed[key].strip()
    return values


def resolve_host_npm_cache(root, base_env):
    """Find an existing npm cache directory so isolated `npm ci --prefer-offline` works without real HOME."""
    for key in ("npm_config_cache", "NPM_CONFIG_CACHE"):
        val = (base_env.get(key) or "").strip()
        if val:
            return val
    orig_home = base_env.get("HOME") or base_env.get("USERPROFILE") or ""
    if orig_home:
        candidate = Path(orig_home) / ".npm"
        if candidate.is_dir():
            return str(candidate)
    if (base_env.get(EPHEMERAL_CACHE_ENV) or "").strip() != "1":
        cache_dir = state_root_dir(root) / "npm-cache"
        cache_dir.mkdir(parents=True, exist_ok=True)
        return str(cache_dir)
    return None


def _controlled_goflags(base_env):
    """Use controlled GOFLAGS with -trimpath (via server_test_env.with_trimpath when available)."""
    explicit = (base_env.get(GOFLAGS_ENV) or "").strip()
    raw = explicit if explicit else "-gcflags=all=-dwarf=false -ldflags=-w"
    ste = _load_server_test_env()
    if ste is not None and hasattr(ste, "with_trimpath"):
        return ste.with_trimpath(raw)
    tokens = raw.split()
    if not any(tok.lstrip("-").split("=", 1)[0] == "trimpath" for tok in tokens):
        return f"{raw} -trimpath"
    return raw


def _goflags_for_vet(goflags):
    """Strip -ldflags entries for `go vet` (which does not accept -ldflags in GOFLAGS)."""
    kept = [tok for tok in goflags.split()
            if tok.lstrip("-").split("=", 1)[0] != "ldflags"]
    return " ".join(kept)


def _load_test_database_url(base_env):
    """Optionally read an explicit test database JSON file (refusing any non-test database)."""
    path_str = (base_env.get(DATABASE_FILE_ENV) or "").strip()
    if not path_str:
        return None
    try:
        data = json.loads(Path(path_str).read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        raise VerifyError(f"merge verify: could not read {DATABASE_FILE_ENV}: {error}") from None
    url = data.get("database_url", "") if isinstance(data, dict) else ""
    if not isinstance(url, str) or not url or any(ord(c) <= 32 or ord(c) == 127 for c in url):
        raise VerifyError(f"merge verify: {DATABASE_FILE_ENV} must contain a valid Postgres database_url")
    parsed = urlsplit(url)
    if parsed.scheme not in {"postgres", "postgresql"} or not parsed.netloc or parsed.fragment:
        raise VerifyError(f"merge verify: {DATABASE_FILE_ENV} database_url must be a Postgres URL")
    if not parsed.path.endswith("_test"):
        raise VerifyError(f"merge verify: {DATABASE_FILE_ENV} database_url must target a *_test database")
    if ";" in parsed.query or re.search(r"%(?![0-9A-Fa-f]{2})", parsed.query):
        raise VerifyError(f"merge verify: {DATABASE_FILE_ENV} has invalid database query")
    pairs = parse_qsl(parsed.query, keep_blank_values=True, strict_parsing=True, errors="strict") if parsed.query else []
    settings = {}
    for k, v in pairs:
        if k not in DATABASE_QUERY_KEYS or k in settings:
            raise VerifyError(f"merge verify: {DATABASE_FILE_ENV} has unsupported or repeated query option {k!r}")
        settings[k] = v
    for k, v in DATABASE_QUERY_DEFAULTS.items():
        settings.setdefault(k, v)
    return urlunsplit(parsed._replace(query=urlencode(settings)))


def build_sandbox_env(base_env, temp_dir, gocache_dir, go_paths, *, allow_proxy=False, npm_cache=None,
                      test_db_url=None):
    """Build an allowlisted environment with credential env vars stripped, matching server_test_env.py.

    Matches scripts/test/server_test_env.py:
    - Calls server_test_env.clean_environment(base_env) (removes RUNTIME_PREFIXES, PROFILE_VARIABLES including
      all XDG_*, PROXY_VARIABLES, and PERSONA_HOME PATH entries).
    - Leaves XDG_* UNSET (never re-populates XDG_DATA_HOME etc., matching server_test_env.py so tests like
      TestConfigureExtraPath behave identically to standard server tests).
    - Strips all non-allowlisted variables (GH_TOKEN, GITHUB_TOKEN, NPM_TOKEN, model/cloud API keys, etc.).
    """
    ste = _load_server_test_env()
    cleaned = ste.clean_environment(base_env) if ste is not None else dict(base_env)
    sandbox_home = Path(temp_dir) / "home"
    sandbox_tmp = Path(temp_dir) / "tmp"
    gotmp = sandbox_tmp / "gotmp"
    for d in (sandbox_home, sandbox_tmp, gotmp):
        d.mkdir(parents=True, exist_ok=True)

    env = {
        "PATH": cleaned.get("PATH", os.defpath),
        "HOME": str(sandbox_home),
        "TMPDIR": str(sandbox_tmp),
        "TMP": str(sandbox_tmp),
        "TEMP": str(sandbox_tmp),
        "GIT_TERMINAL_PROMPT": "0",
        "GH_PROMPT_DISABLED": "1",
        "CI": "1",
        "PYTHONUTF8": "1",
        "GOCACHE": str(gocache_dir),
        "GOTMPDIR": str(gotmp),
        "GOWORK": "off",
        "GOFLAGS": _controlled_goflags(base_env),
        "GOTOOLCHAIN": (base_env.get(GOTOOLCHAIN_ENV) or "local").strip() or "local",
    }
    if WINDOWS:
        env["USERPROFILE"] = str(sandbox_home)
        env["APPDATA"] = str(sandbox_home / "AppData/Roaming")
        env["LOCALAPPDATA"] = str(sandbox_home / "AppData/Local")
        for key in ALLOWLIST_WINDOWS_ENV:
            val = cleaned.get(key)
            if val:
                env[key] = val
    for key in ALLOWLIST_COMMON_ENV:
        val = cleaned.get(key)
        if val:
            env[key] = val
    if allow_proxy:
        for key in ALLOWLIST_PROXY_ENV:
            val = base_env.get(key)
            if val:
                env[key] = val
    for key in ("GOMODCACHE", "GOPATH", "GOROOT"):
        val = go_paths.get(key)
        if val:
            env[key] = val
    orig_home = base_env.get("HOME") or base_env.get("USERPROFILE") or ""
    for key, rel in (("RUSTUP_HOME", ".rustup"), ("CARGO_HOME", ".cargo")):
        val = (base_env.get(key) or "").strip()
        if val:
            env[key] = val
        elif orig_home and (Path(orig_home) / rel).is_dir():
            env[key] = str(Path(orig_home) / rel)
    if npm_cache:
        env["npm_config_cache"] = npm_cache
    if test_db_url:
        env["PERSONA_TEST_DATABASE_URL"] = test_db_url
    return env


def discover_worktree_go_modules(tree):
    """Find every non-testdata/vendor go.mod directory (relative POSIX path, '.' for root) in tree."""
    modules = []
    tree_root = Path(tree)
    for dirpath, dirnames, filenames in os.walk(tree_root):
        dirnames[:] = sorted(
            d for d in dirnames
            if d not in IGNORED_GO_WALK_DIRS and not d.startswith((".", "_"))
        )
        if "go.mod" in filenames:
            rel = Path(dirpath).relative_to(tree_root).as_posix()
            modules.append("." if rel in ("", ".") else rel)
    return sorted(modules)


def find_enclosing_go_mod(rel_path, known_modules):
    """Nearest ancestor directory (in known_modules) containing rel_path, or None."""
    current = Path(rel_path).parent
    while True:
        rel = current.as_posix()
        key = "." if rel in ("", ".") else rel
        if key in known_modules:
            return key
        if current == current.parent:
            return None
        current = current.parent


def find_owning_go_pkg_dir(tree, mod_dir, rel_path):
    """Find the owning Go package dir inside mod_dir for rel_path.

    For files inside `testdata`/hidden/`_` directories (e.g. `pkg/parser/testdata/sub/fixture.go`) or non-`.go`
    embedded assets, walks upward to the owning package directory.
    For deleted `.go` files whose own package directory no longer exists in `tree`, returns None instead of
    climbing into an unrelated parent package (e.g. deleting `internal/node/subpkg/` does not treat
    `internal/node` as directly modified; `go build` + `go list -test` still catch broken imports).
    """
    mod_root = Path(tree) if mod_dir == "." else Path(tree) / mod_dir
    start = (Path(tree) / rel_path).parent
    try:
        start_rel_parts = start.relative_to(mod_root).parts
    except ValueError:
        return None

    in_ignored = any(part in IGNORED_GO_PATH_PARTS or part.startswith((".", "_")) for part in start_rel_parts)
    if rel_path.endswith(".go") and not in_ignored:
        if start.is_dir() and any(f.suffix == ".go" and f.is_file() for f in start.iterdir()):
            rel = start.relative_to(mod_root).as_posix()
            return "." if rel in ("", ".") else "./" + rel
        return None

    current = start
    while True:
        rel_parts = current.relative_to(mod_root).parts
        ignored = any(part in IGNORED_GO_PATH_PARTS or part.startswith((".", "_")) for part in rel_parts)
        if not ignored and current.is_dir() and any(f.suffix == ".go" and f.is_file() for f in current.iterdir()):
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
        if REPLACE_BLOCK_OPEN_RE.match(line):
            in_block = True
            continue
        if in_block and line == ")":
            in_block = False
            continue
        if in_block or line.startswith("replace ") or line.startswith("replace\t"):
            match = REPLACE_LINE_RE.match(line)
            if not match:
                continue
            mod_path, target = match.group(1), match.group(2)
            if target.startswith((".", "/", "\\")):
                replaces[mod_path] = (mod_dir / target).resolve()
    return replaces


def build_module_replace_graph(tree, all_modules, deleted_old_modules=()):
    """Return (deps_of, dependents_of, broken_replace_modules) for local `replace` edges.

    Any module whose local `replace` target points to a missing directory or to a deleted/moved old module
    is added to `broken_replace_modules` so `go build ./...` catches stale replacements (A2).
    """
    tree_root = Path(tree)
    resolved_to_mod = {
        (tree_root if m == "." else tree_root / m).resolve(): m
        for m in all_modules
    }
    deleted_resolved = {
        (tree_root if m == "." else tree_root / m).resolve()
        for m in deleted_old_modules
    }
    deps_of = {m: set() for m in all_modules}
    dependents_of = {m: set() for m in all_modules}
    broken_replace_modules = set()
    for mod in all_modules:
        go_mod = (tree_root if mod == "." else tree_root / mod) / "go.mod"
        for target_path in parse_local_replaces(go_mod).values():
            target_mod = resolved_to_mod.get(target_path)
            if target_mod and target_mod != mod:
                deps_of[mod].add(target_mod)
                dependents_of[target_mod].add(mod)
            elif target_path in deleted_resolved or not target_path.exists():
                broken_replace_modules.add(mod)
    return deps_of, dependents_of, broken_replace_modules


def expand_and_order_modules(touched_modules, deps_of, dependents_of):
    """Include all modules that transitively replace any touched module, ordered dependencies-first."""
    expanded = set(touched_modules)
    queue = list(touched_modules)
    while queue:
        cur = queue.pop(0)
        for dep_mod in sorted(dependents_of.get(cur, ())):
            if dep_mod not in expanded:
                expanded.add(dep_mod)
                queue.append(dep_mod)

    in_degree = {m: len(deps_of.get(m, set()) & expanded) for m in expanded}
    ready = sorted(m for m, deg in in_degree.items() if deg == 0)
    ordered = []
    while ready:
        cur = ready.pop(0)
        ordered.append(cur)
        for dep_mod in sorted(dependents_of.get(cur, set()) & expanded):
            in_degree[dep_mod] -= 1
            if in_degree[dep_mod] == 0:
                ready.append(dep_mod)
                ready.sort()
    for m in sorted(expanded):
        if m not in ordered:
            ordered.append(m)
    return ordered


def heavy_packages_in(tree):
    """Read partitioned heavy package names if scripts/test/go_partitions.py exists, else default set."""
    partitions_file = Path(tree) / "scripts/test/go_partitions.py"
    if not partitions_file.is_file():
        return DEFAULT_HEAVY_PACKAGES
    text = partitions_file.read_text(encoding="utf-8", errors="replace")
    match = re.search(r"^PACKAGES\s*=\s*\{(?P<body>[^}]*)\}", text, re.M | re.S)
    if not match:
        return DEFAULT_HEAVY_PACKAGES
    found = set(re.findall(r'"(\./[^"]+)"', match.group("body")))
    return frozenset(found) if found else DEFAULT_HEAVY_PACKAGES


def _host_goos():
    sys_name = platform.system().lower()
    if sys_name.startswith("darwin"):
        return "darwin"
    if sys_name.startswith("windows"):
        return "windows"
    return "linux"


def detect_cross_goos_targets(tree, mod_dir, go_paths):
    """Return {target_goos: sorted_rel_pkgs} for changed `.go` files targeting a non-host GOOS."""
    host = _host_goos()
    mod_prefix = "" if mod_dir == "." else mod_dir + "/"
    targets = {}
    for rel_path in go_paths:
        if not rel_path.endswith(".go"):
            continue
        if mod_prefix and not rel_path.startswith(mod_prefix):
            continue
        full_path = Path(tree) / rel_path
        if not full_path.is_file():
            continue
        pkg_rel = find_owning_go_pkg_dir(tree, mod_dir, rel_path)
        if not pkg_rel:
            continue
        name = full_path.name
        found_os = None
        for candidate in ("windows", "darwin", "linux"):
            if name.endswith(f"_{candidate}.go") or name.endswith(f"_{candidate}_test.go"):
                found_os = candidate
                break
        if found_os is None:
            try:
                head_lines = full_path.read_text(encoding="utf-8", errors="replace").splitlines()[:10]
            except OSError:
                head_lines = []
            for line in head_lines:
                m = GO_BUILD_CONSTRAINT_RE.match(line.strip())
                if not m:
                    continue
                expr = m.group(1)
                if "wasm" in expr or "js" in expr:
                    continue
                for candidate in ("windows", "darwin", "linux"):
                    if re.search(rf"\b{candidate}\b", expr) and f"!{candidate}" not in expr:
                        found_os = candidate
                        break
                if found_os:
                    break
        if found_os and found_os != host:
            targets.setdefault(found_os, set()).add(pkg_rel)
    return {os_name: sorted(pkgs) for os_name, pkgs in sorted(targets.items())}


def format_go_list_failure(mod_dir, output, log_path=None):
    lines = [ln for ln in output.splitlines() if ln.strip()]
    snippet = "\n".join(lines[-30:])
    tail = f"\nfull log: {log_path}" if log_path else ""
    return f"merge verify: go list -test ./... failed in {mod_dir} (broken package or test import):\n{snippet}{tail}"


def list_module_packages(root, head_sha, mod_dir, mod_root, env, timeout):
    """Run one fail-closed `go list -test ./...` and return (dir_to_import, import_to_rel, reverse_importers, pkg_imports)."""
    fmt = '{{if not .ForTest}}{{.ImportPath}}\t{{.Dir}}\t{{join .Imports " "}}\t{{join .TestImports " "}}\t{{join .XTestImports " "}}{{end}}'
    code, out, _ = run_bounded(["go", "list", "-test", "-f", fmt, "./..."], cwd=mod_root, timeout=timeout, env=env,
                               label=f"go list in {mod_dir}")
    if code != 0:
        log_path = save_failure_log(root, head_sha, f"go-list-{mod_dir}", out)
        if gfc.is_toolchain_mismatch(out):
            tail = f"\nfull log: {log_path}" if log_path else ""
            raise VerifyError(f"merge verify: Go toolchain mismatch in {mod_dir}:\n{out.strip()[-1500:]}{tail}")
        raise Refusal(format_go_list_failure(mod_dir, out, log_path=log_path))
    dir_to_import = {}
    import_to_rel = {}
    reverse_importers = {}
    pkg_imports = {}
    resolved_mod_root = mod_root.resolve()
    for line in out.splitlines():
        if "\t" not in line:
            continue
        parts = line.split("\t")
        if len(parts) < 2:
            continue
        imp_path = parts[0].strip()
        if not imp_path or imp_path.endswith(".test"):
            continue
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
        pkg_imports[rel_pkg] = deps
        for dep in deps:
            reverse_importers.setdefault(dep, set()).add(imp_path)
    return dir_to_import, import_to_rel, reverse_importers, pkg_imports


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
    *,
    exclude_direct_heavy=True,
):
    """Compute (selected_light_pkgs, heavy_direct_pkgs, notes) for `go test -count=1` in one module.

    Full-module test compilation (`go test -vet=off -run=^$ -exec=... ./...`) runs separately for every touched
    module, so skipped reverse importers and heavy packages are always compile-checked.
    """
    valid_direct = {p for p in direct_rel_pkgs if p in dir_to_import}
    heavy_direct = sorted(p for p in valid_direct if exclude_direct_heavy and p in heavy_pkgs)
    light_direct = valid_direct - set(heavy_direct)
    api_imports = {dir_to_import[p] for p in api_changed_rel_pkgs if p in dir_to_import}
    api_imports.update(cross_module_api_imports)

    added_importers = set()
    notes = []
    if heavy_direct:
        notes.append(
            f"heavy package(s) {', '.join(heavy_direct)} compiled and test-compiled only under merge lock "
            f"(full partitioned tests run in pr_watch / CI verification)"
        )
    for imp in sorted(api_imports):
        importers = sorted(reverse_importers.get(imp, ()))
        if not importers:
            continue
        if len(importers) > max_per_pkg:
            notes.append(f"test-compiling only for {len(importers)} reverse importers of {imp} (cap {max_per_pkg})")
            continue
        for importer in importers:
            rel = import_to_rel.get(importer)
            if not rel or rel in valid_direct:
                continue
            if rel in heavy_pkgs:
                notes.append(f"test-compiling only for heavy reverse importer {rel} of {imp}")
                continue
            if len(added_importers) >= max_total:
                if not any("total reverse-importer cap" in n for n in notes):
                    notes.append(f"reached total reverse-importer cap ({max_total}); remaining importers test-compiled")
                continue
            added_importers.add(rel)
    selected = sorted(light_direct | added_importers)
    return selected, heavy_direct, notes


def format_go_build_failure(mod_dir, output, cmd="go build ./...", log_path=None):
    lines = [ln for ln in output.splitlines() if ln.strip()]
    pkgs = []
    for ln in lines:
        match = GO_BUILD_PKG_RE.match(ln)
        if match and match.group(1) not in pkgs:
            pkgs.append(match.group(1))
    pkg_note = f" (packages: {', '.join(pkgs[:6])})" if pkgs else ""
    snippet = "\n".join(lines[-30:])
    tail = f"\nfull log: {log_path}" if log_path else ""
    return f"merge verify: {cmd} failed in {mod_dir}{pkg_note}:\n{snippet}{tail}"


def format_go_test_failure(mod_dir, output, phase="go test", log_path=None):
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
    tail = f"\nfull log: {log_path}" if log_path else ""
    return f"merge verify: {phase} failed in {mod_dir}{detail}:\n{snippet}{tail}"


def format_web_typecheck_failure(output, log_path=None):
    lines = [ln for ln in output.splitlines() if ln.strip()]
    files = []
    for ln in lines:
        match = TS_ERROR_FILE_RE.match(ln)
        if match and match.group(1) not in files:
            files.append(match.group(1))
    file_note = f" (files: {', '.join(files[:6])})" if files else ""
    snippet = "\n".join(lines[-30:])
    tail = f"\nfull log: {log_path}" if log_path else ""
    return f"merge verify: web typecheck failed{file_note}:\n{snippet}{tail}"


def format_web_build_failure(step, output, log_path=None):
    lines = [ln for ln in output.splitlines() if ln.strip()]
    snippet = "\n".join(lines[-30:])
    tail = f"\nfull log: {log_path}" if log_path else ""
    return f"merge verify: web build ({step}) failed:\n{snippet}{tail}"


def _noop_exec_flag():
    """Cross-platform -exec argument for `go test` that compiles test binaries without running them."""
    if not WINDOWS:
        return "true"
    exe = sys.executable
    quoted = f'"{exe}"' if (" " in exe or "\t" in exe) else exe
    return f"{quoted} -c pass"


def _uses_postgres_tests(selected, pkg_imports):
    db_markers = ("/internal/db", "github.com/jackc/pgx")
    for pkg in selected:
        if pkg in ("./internal/db", "./internal/assistant", "./internal/hub"):
            return True
        for dep in pkg_imports.get(pkg, ()):
            if any(marker in dep for marker in db_markers):
                return True
    return False


def _compare_light_failures_on_base(
    root,
    base_sha,
    head_sha,
    tree,
    mod_dir,
    merged_output,
    import_to_rel,
    go_env,
    temp_dir,
    worktrees_to_clean,
    base_tree_box,
    deadline,
    out,
):
    """Compare named light-package Go test failures against clean base_sha using the same sandbox env.

    Returns (all_base_owned, base_owned_map) where base_owned_map is {rel_pkg: [tests]}.
    Never exempts build/setup/vet failures or unattributed failures.
    """
    if gfc.is_hard_compile_or_setup_failure(merged_output):
        return False, {}
    grouped = gfc.failed_go_tests(tree, merged_output, mod_dir=mod_dir, import_to_rel=import_to_rel)
    if not grouped:
        return False, {}
    total_tests = sum(len(tests) for tests in grouped.values())
    if len(grouped) > MAX_BASE_COMPARE_PACKAGES or total_tests > MAX_BASE_COMPARE_TESTS:
        return False, {}

    cache_dir = state_root_dir(root) / "base-failures"
    cached = gfc.load_base_failures_cache(cache_dir, base_sha)
    cache_dirty = False
    base_owned = {}
    new_failures = {}

    def ensure_base_tree():
        if base_tree_box[0] is not None:
            return base_tree_box[0]
        remaining = deadline - time.monotonic()
        bt = Path(temp_dir) / "base-tree"
        git(root, "worktree", "add", "-q", "--detach", str(bt), base_sha,
            timeout=min(DEFAULT_GIT_TIMEOUT, remaining))
        base_tree_box[0] = bt
        worktrees_to_clean.append(bt)
        return bt

    for rel_pkg, tests in sorted(grouped.items()):
        cache_key = f"{mod_dir}:{rel_pkg}"
        known_on_base = set(cached.get(cache_key, []))
        to_check = [t for t in tests if t not in known_on_base]
        reproduced = set(t for t in tests if t in known_on_base)

        if to_check:
            bt = ensure_base_tree()
            base_mod_root = bt if mod_dir == "." else bt / mod_dir
            pkg_rel_dir = rel_pkg[2:] if rel_pkg.startswith("./") else ("" if rel_pkg == "." else rel_pkg)
            base_pkg_dir = base_mod_root if not pkg_rel_dir else base_mod_root / pkg_rel_dir
            if not base_pkg_dir.is_dir():
                # Package is brand-new in the PR; cannot be base-owned.
                new_failures[rel_pkg] = to_check
                continue
            remaining = deadline - time.monotonic()
            budget = min(DEFAULT_BASE_COMPARE_TIMEOUT, remaining)
            go_timeout_s = max(1, int(budget) - 5) if budget > 10 else max(1, int(budget))
            pattern = "^(" + "|".join(re.escape(t) for t in to_check) + ")$"
            try:
                code, base_out, _ = run_bounded(
                    ["go", "test", "-count=1", f"-timeout={go_timeout_s}s", "-run", pattern, rel_pkg],
                    cwd=base_mod_root,
                    timeout=budget,
                    env=go_env,
                    label=f"base comparison go test in {mod_dir} ({rel_pkg})",
                )
            except TimeoutError:
                raise VerifyError(
                    f"merge verify: base comparison go test in {mod_dir} ({rel_pkg}) timed out after {budget:.0f}s; "
                    f"merge refused (adjust {TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1)"
                ) from None
            if code != 0 and not gfc.is_hard_compile_or_setup_failure(base_out):
                base_failed = set(gfc.failed_test_names(base_out))
                newly_confirmed = base_failed & set(to_check)
                if newly_confirmed:
                    reproduced.update(newly_confirmed)
                    merged_list = sorted(known_on_base | newly_confirmed)
                    cached[cache_key] = merged_list
                    cache_dirty = True

        still_new = sorted(set(tests) - reproduced)
        if reproduced:
            base_owned[rel_pkg] = sorted(reproduced)
        if still_new:
            new_failures[rel_pkg] = still_new

    if cache_dirty:
        gfc.save_base_failures_cache(cache_dir, base_sha, cached)

    if new_failures:
        return False, base_owned

    # If a base-failing test panicked, rerun the affected package(s) on merged skipping only the base-owned
    # tests so no PR-introduced failure hidden later in the package is masked.
    if gfc.has_test_panic(merged_output):
        mod_root = Path(tree) if mod_dir == "." else Path(tree) / mod_dir
        for rel_pkg, base_tests in sorted(base_owned.items()):
            remaining = deadline - time.monotonic()
            budget = min(DEFAULT_BASE_COMPARE_TIMEOUT, remaining)
            go_timeout_s = max(1, int(budget) - 5) if budget > 10 else max(1, int(budget))
            skip_pattern = "^(" + "|".join(re.escape(t) for t in base_tests) + ")$"
            try:
                code, rerun_out, _ = run_bounded(
                    ["go", "test", "-count=1", f"-timeout={go_timeout_s}s", "-skip", skip_pattern, rel_pkg],
                    cwd=mod_root,
                    timeout=budget,
                    env=go_env,
                    label=f"go test -skip base failures in {mod_dir} ({rel_pkg})",
                )
            except TimeoutError:
                raise VerifyError(
                    f"merge verify: go test -skip base failures in {mod_dir} ({rel_pkg}) timed out; merge refused"
                ) from None
            if code != 0:
                log_path = save_failure_log(root, head_sha, f"go-test-skip-{mod_dir}", rerun_out)
                raise Refusal(format_go_test_failure(mod_dir, rerun_out,
                                                     phase="go test (after skipping base panics)", log_path=log_path))

    return True, base_owned


def verify_go(
    root,
    base_sha,
    head_sha,
    tree,
    go_paths,
    base_go_mod_dirs,
    base_env,
    temp_dir,
    gocache_dir,
    go_paths_env,
    worktrees_to_clean,
    deadline,
    build_timeout,
    test_timeout,
    max_per_pkg,
    max_total,
    out,
):
    """Build touched & dependent Go modules, run full-module test compilation, cross-GOOS vet, and light Go tests."""
    if not go_paths:
        return False

    all_modules = discover_worktree_go_modules(tree)
    if not all_modules:
        return False
    known_modules = set(all_modules)
    deleted_old_modules = set(base_go_mod_dirs) - known_modules

    touched_modules = set()
    direct_pkgs = {}
    api_changed_pkgs = {}
    for path in go_paths:
        mod_dir = find_enclosing_go_mod(path, known_modules)
        if mod_dir is None:
            old_mod = find_enclosing_go_mod(path, base_go_mod_dirs)
            if old_mod is not None:
                deleted_old_modules.add(old_mod)
            continue
        touched_modules.add(mod_dir)
        direct_pkgs.setdefault(mod_dir, set())
        api_changed_pkgs.setdefault(mod_dir, set())
        pkg_rel = find_owning_go_pkg_dir(tree, mod_dir, path)
        if pkg_rel is not None:
            direct_pkgs[mod_dir].add(pkg_rel)
            if path.endswith(".go") and not path.endswith("_test.go"):
                api_changed_pkgs[mod_dir].add(pkg_rel)

    deps_of, dependents_of, broken_replace_modules = build_module_replace_graph(
        tree, all_modules, deleted_old_modules=deleted_old_modules
    )
    touched_modules.update(broken_replace_modules)
    if not touched_modules:
        return False

    if shutil.which("go", path=base_env.get("PATH")) is None:
        raise VerifyError(
            f"merge verify: go is not on PATH; run merge-pr.sh where Go is installed "
            f"(or set {SKIP_ENV}=1 for an emergency bypass)"
        )

    ordered_modules = expand_and_order_modules(touched_modules, deps_of, dependents_of)
    for mod_dir in ordered_modules:
        direct_pkgs.setdefault(mod_dir, set())
        api_changed_pkgs.setdefault(mod_dir, set())

    heavy_pkgs = heavy_packages_in(tree)
    test_db_url = _load_test_database_url(base_env)
    go_env = build_sandbox_env(base_env, temp_dir, gocache_dir, go_paths_env, allow_proxy=False,
                               test_db_url=test_db_url)
    build_env = {k: v for k, v in go_env.items() if k != "PERSONA_TEST_DATABASE_URL"}
    vet_env = dict(build_env, GOFLAGS=_goflags_for_vet(build_env["GOFLAGS"]))
    cross_module_api_imports = set()
    base_tree_box = [None]

    for mod_dir in ordered_modules:
        mod_root = Path(tree) if mod_dir == "." else Path(tree) / mod_dir

        # 1. Production build for the whole module.
        remaining = deadline - time.monotonic()
        budget = min(build_timeout, remaining)
        started = time.monotonic()
        try:
            code, output, _ = run_bounded(["go", "build", "./..."], cwd=mod_root, timeout=budget, env=build_env,
                                          label=f"go build ./... in {mod_dir}")
        except TimeoutError:
            raise VerifyError(
                f"merge verify: go build ./... in {mod_dir} timed out after {budget:.0f}s; merge refused "
                f"(adjust {BUILD_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an emergency bypass)"
            ) from None
        if code != 0:
            log_path = save_failure_log(root, head_sha, f"go-build-{mod_dir}", output)
            if gfc.is_toolchain_mismatch(output):
                tail = f"\nfull log: {log_path}" if log_path else ""
                raise VerifyError(f"merge verify: Go toolchain mismatch in {mod_dir}:\n{output.strip()[-1500:]}{tail}")
            raise Refusal(format_go_build_failure(mod_dir, output, log_path=log_path))
        out(f"merge verify: go build ./... in {mod_dir} passed ({time.monotonic() - started:.1f}s)")

        # 1b. Conditional-build WASM binary check.
        if mod_dir == "server" and (mod_root / "cmd/password-wasm").is_dir():
            if any(p.startswith(("server/cmd/password-wasm/", "server/internal/passwordpake/")) for p in go_paths):
                remaining = deadline - time.monotonic()
                budget = min(build_timeout, remaining)
                wasm_env = dict(build_env, GOOS="js", GOARCH="wasm")
                started = time.monotonic()
                try:
                    code, output, _ = run_bounded(["go", "build", "./cmd/password-wasm"], cwd=mod_root, timeout=budget,
                                                  env=wasm_env, label="go build (js/wasm) ./cmd/password-wasm")
                except TimeoutError:
                    raise VerifyError(
                        f"merge verify: go build (js/wasm) ./cmd/password-wasm timed out after {budget:.0f}s; "
                        f"merge refused (adjust {BUILD_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1)"
                    ) from None
                if code != 0:
                    log_path = save_failure_log(root, head_sha, "go-build-wasm", output)
                    raise Refusal(format_go_build_failure("server (js/wasm)", output,
                                                          cmd="go build ./cmd/password-wasm", log_path=log_path))
                out(f"merge verify: go build (js/wasm) ./cmd/password-wasm passed ({time.monotonic() - started:.1f}s)")

        # 1c. Cross-GOOS vet for changed _windows.go / _darwin.go / _linux.go files (A3).
        cross_targets = detect_cross_goos_targets(tree, mod_dir, go_paths)
        for target_goos, target_pkgs in cross_targets.items():
            remaining = deadline - time.monotonic()
            budget = min(build_timeout, remaining)
            cross_env = dict(vet_env, GOOS=target_goos, GOARCH="amd64")
            started = time.monotonic()
            try:
                code, output, _ = run_bounded(["go", "vet", *target_pkgs], cwd=mod_root, timeout=budget, env=cross_env,
                                              label=f"GOOS={target_goos} go vet in {mod_dir}")
            except TimeoutError:
                raise VerifyError(
                    f"merge verify: GOOS={target_goos} go vet in {mod_dir} timed out after {budget:.0f}s; merge refused"
                ) from None
            if code != 0:
                log_path = save_failure_log(root, head_sha, f"go-vet-{target_goos}-{mod_dir}", output)
                raise Refusal(format_go_build_failure(f"{mod_dir} (GOOS={target_goos})", output,
                                                      cmd=f"GOOS={target_goos} go vet", log_path=log_path))
            out(f"merge verify: GOOS={target_goos} go vet ({len(target_pkgs)} pkg(s)) in {mod_dir} "
                f"passed ({time.monotonic() - started:.1f}s)")

        # 2. Fail-closed `go list -test ./...` (resolves Imports, TestImports, XTestImports).
        remaining = deadline - time.monotonic()
        list_budget = min(DEFAULT_LIST_TIMEOUT, remaining)
        try:
            dir_to_import, import_to_rel, reverse_importers, pkg_imports = list_module_packages(
                root, head_sha, mod_dir, mod_root, build_env, list_budget
            )
        except TimeoutError:
            raise VerifyError(
                f"merge verify: go list in {mod_dir} timed out after {list_budget:.0f}s; merge refused "
                f"(adjust {TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an emergency bypass)"
            ) from None

        # 3. Full-module test compilation (covers transitive importers A1, go.mod-only A11, and heavy packages).
        remaining = deadline - time.monotonic()
        budget = min(build_timeout, remaining)
        compile_cmd = ["go", "test", "-vet=off", "-run=^$", f"-exec={_noop_exec_flag()}", "./..."]
        started = time.monotonic()
        try:
            code, output, _ = run_bounded(
                compile_cmd, cwd=mod_root, timeout=budget, env=build_env,
                label=f"full-module test compilation in {mod_dir}",
            )
        except TimeoutError:
            raise VerifyError(
                f"merge verify: full-module test compilation in {mod_dir} timed out after {budget:.0f}s; "
                f"merge refused (adjust {BUILD_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1)"
            ) from None
        if code != 0:
            log_path = save_failure_log(root, head_sha, f"go-test-compile-{mod_dir}", output)
            if gfc.is_toolchain_mismatch(output):
                tail = f"\nfull log: {log_path}" if log_path else ""
                raise VerifyError(f"merge verify: Go toolchain mismatch in {mod_dir}:\n{output.strip()[-1500:]}{tail}")
            raise Refusal(format_go_test_failure(mod_dir, output, phase="go test (compile check)", log_path=log_path))
        out(f"merge verify: full-module test compilation in {mod_dir} passed ({time.monotonic() - started:.1f}s)")

        # 4. Select light packages to execute with `go test -count=1` (heavy server packages stay compile-only under lock).
        mod_direct = direct_pkgs.get(mod_dir, set())
        mod_api = api_changed_pkgs.get(mod_dir, set())
        for p in mod_api:
            if p in dir_to_import:
                cross_module_api_imports.add(dir_to_import[p])

        selected, _, notes = select_packages_to_test(
            mod_direct, mod_api, cross_module_api_imports, dir_to_import, import_to_rel,
            reverse_importers, heavy_pkgs if mod_dir == "server" else frozenset(),
            max_per_pkg, max_total, exclude_direct_heavy=(mod_dir == "server"),
        )
        for note in notes:
            out(f"merge verify: {mod_dir}: {note}")

        if not selected:
            continue

        if not test_db_url and _uses_postgres_tests(selected, pkg_imports):
            out(f"merge verify: note: Postgres-backed tests in {mod_dir} were skipped "
                f"(no {DATABASE_FILE_ENV} configured)")

        remaining = deadline - time.monotonic()
        budget = min(test_timeout, remaining)
        go_timeout_s = max(1, int(budget) - 5) if budget > 10 else max(1, int(budget))
        cmd = ["go", "test", "-count=1", f"-timeout={go_timeout_s}s", *selected]
        started = time.monotonic()
        try:
            code, output, _ = run_bounded(
                cmd, cwd=mod_root, timeout=budget, env=go_env,
                label=f"go test in {mod_dir} ({', '.join(selected[:4])})",
            )
        except TimeoutError:
            pkg_preview = ", ".join(selected[:4]) + ("..." if len(selected) > 4 else "")
            raise VerifyError(
                f"merge verify: go test in {mod_dir} ({pkg_preview}) timed out after {budget:.0f}s; "
                f"merge refused (adjust {TEST_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an "
                f"emergency bypass)"
            ) from None

        if code != 0:
            log_path = save_failure_log(root, head_sha, f"go-test-{mod_dir}", output)
            if gfc.is_timeout_panic(output):
                tail = f"\nfull log: {log_path}" if log_path else ""
                raise VerifyError(
                    f"merge verify: go test in {mod_dir} hit internal -timeout panic; merge refused "
                    f"(adjust {TEST_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1){tail}"
                )
            if gfc.is_toolchain_mismatch(output):
                tail = f"\nfull log: {log_path}" if log_path else ""
                raise VerifyError(f"merge verify: Go toolchain mismatch in {mod_dir}:\n{output.strip()[-1500:]}{tail}")

            all_base_owned, base_owned = _compare_light_failures_on_base(
                root, base_sha, head_sha, tree, mod_dir, output, import_to_rel,
                go_env, temp_dir, worktrees_to_clean, base_tree_box, deadline, out,
            )
            if all_base_owned and base_owned:
                summary = "; ".join(f"{pkg}: {', '.join(tests)}" for pkg, tests in sorted(base_owned.items()))
                out(f"merge verify: BASE-EXISTING FAILURES in {mod_dir} "
                    f"(reproduced on base {base_sha[:10]}, not attributed to PR): {summary}")
            else:
                raise Refusal(format_go_test_failure(mod_dir, output, log_path=log_path))
        else:
            out(f"merge verify: go test ({len(selected)} pkg(s)) in {mod_dir} "
                f"passed ({time.monotonic() - started:.1f}s)")

    return True


def _snapshot_manifest(directory):
    """Return {rel_posix: [size, mtime_ns]} for regular files in directory (excluding .cache/.vite/.tmp)."""
    manifest = {}
    root_path = Path(directory)
    for dirpath, dirnames, filenames in os.walk(root_path):
        dirnames[:] = sorted(d for d in dirnames if d not in (".cache", ".vite", ".tmp"))
        base = Path(dirpath)
        for name in filenames:
            p = base / name
            if p.is_symlink():
                continue
            try:
                st = p.stat()
            except OSError:
                continue
            manifest[p.relative_to(root_path).as_posix()] = [st.st_size, st.st_mtime_ns]
    return manifest


def _make_files_readonly(directory):
    """Strip write bits on regular files inside cached node_modules so PR hardlinks cannot poison the cache."""
    for dirpath, dirnames, filenames in os.walk(directory):
        dirnames[:] = [d for d in dirnames if d not in (".cache", ".vite", ".tmp")]
        base = Path(dirpath)
        for name in filenames:
            p = base / name
            if p.is_symlink():
                continue
            try:
                mode = p.stat().st_mode
                os.chmod(p, mode & ~0o222)
            except OSError:
                pass


def _verify_cache_manifest(cache_dir, manifest_path):
    if not cache_dir.is_dir() or not manifest_path.is_file():
        return False
    try:
        expected = json.loads(manifest_path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return False
    if not isinstance(expected, dict):
        return False
    actual = _snapshot_manifest(cache_dir)
    return actual == expected


def _copy_node_modules_hardlink(src, dst, deadline=None):
    """Clone a cached node_modules snapshot into dst using hardlinks when possible (isolated .cache per worktree)."""
    def _link_or_copy(s, d):
        if deadline is not None and time.monotonic() > deadline:
            raise TimeoutError("web node_modules cache restore")
        try:
            os.link(s, d)
        except OSError:
            shutil.copy2(s, d)

    shutil.copytree(src, dst, symlinks=True, copy_function=_link_or_copy,
                    ignore=shutil.ignore_patterns(".cache", ".vite", ".tmp"))


def _prune_web_cache(cache_root, keep_name):
    try:
        entries = [p for p in Path(cache_root).iterdir() if p.is_dir() and not p.name.startswith(".tmp-")]
    except OSError:
        return
    entries.sort(key=lambda p: p.stat().st_mtime, reverse=True)
    kept = 0
    for entry in entries:
        if entry.name == keep_name or kept < MAX_WEB_CACHE_ENTRIES:
            kept += 1
            continue
        rmtree_force(entry)
        manifest = Path(cache_root) / f"{entry.name}.manifest.json"
        try:
            manifest.unlink(missing_ok=True)
        except OSError:
            pass


def _install_web_deps(root, head_sha, web_dir, web_cache_root, install_env, deadline, web_timeout, out):
    """Install or restore web/node_modules; returns (cached_nm, manifest_path) if a shared cache was used."""
    lock_file = web_dir / "package-lock.json"
    nm_dir = web_dir / "node_modules"
    if not lock_file.is_file() or nm_dir.is_dir():
        return None, None
    lock_sha = hashlib.sha256(lock_file.read_bytes()).hexdigest()[:16]
    cached_nm = (Path(web_cache_root) / lock_sha) if web_cache_root is not None else None
    manifest_path = (Path(web_cache_root) / f"{lock_sha}.manifest.json") if web_cache_root is not None else None

    if cached_nm is not None and cached_nm.is_dir():
        if _verify_cache_manifest(cached_nm, manifest_path):
            started = time.monotonic()
            try:
                _copy_node_modules_hardlink(cached_nm, nm_dir, deadline=deadline)
                out(f"merge verify: web node_modules restored from cache ({lock_sha}, {time.monotonic() - started:.1f}s)")
                return cached_nm, manifest_path
            except TimeoutError:
                rmtree_force(nm_dir)
                raise VerifyError(
                    f"merge verify: web node_modules cache restore timed out; merge refused "
                    f"(adjust {TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1)"
                ) from None
            except OSError:
                rmtree_force(nm_dir)
        else:
            out(f"merge verify: web node_modules cache ({lock_sha}) failed integrity check; rebuilding")
            rmtree_force(cached_nm)
            try:
                manifest_path.unlink(missing_ok=True)
            except OSError:
                pass

    remaining = deadline - time.monotonic()
    budget = min(web_timeout, remaining)
    started = time.monotonic()
    try:
        code, output, _ = run_bounded(
            ["npm", "ci", "--prefer-offline", "--no-audit", "--no-fund"],
            cwd=web_dir, timeout=budget, env=install_env, label="npm ci in web",
        )
    except TimeoutError:
        raise VerifyError(
            f"merge verify: npm ci in web timed out after {budget:.0f}s; merge refused "
            f"(adjust {WEB_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an emergency bypass)"
        ) from None
    if code != 0:
        log_path = save_failure_log(root, head_sha, "web-npm-ci", output)
        tail = f"\nfull log: {log_path}" if log_path else ""
        msg = "merge verify: npm ci in web failed:\n" + "\n".join(output.splitlines()[-25:]) + tail
        if NPM_LOCK_ERROR_RE.search(output):
            raise Refusal(msg)
        raise VerifyError(msg)
    out(f"merge verify: web npm ci passed ({time.monotonic() - started:.1f}s)")

    if cached_nm is not None and not cached_nm.exists() and nm_dir.is_dir():
        staging = Path(web_cache_root) / f".tmp-{lock_sha}-{os.getpid()}"
        try:
            rmtree_force(staging)
            shutil.copytree(nm_dir, staging, symlinks=True,
                            ignore=shutil.ignore_patterns(".cache", ".vite", ".tmp"))
            _make_files_readonly(staging)
            manifest_data = _snapshot_manifest(staging)
            try:
                staging.replace(cached_nm)
                manifest_path.write_text(json.dumps(manifest_data, sort_keys=True) + "\n", encoding="utf-8")
            except OSError:
                rmtree_force(staging)
            _prune_web_cache(web_cache_root, lock_sha)
        except OSError:
            rmtree_force(staging)
    return None, None


def _split_and_steps(script_text):
    """Split a simple `cmd1 && cmd2 && ...` package.json script into argv lists, or None if shell syntax is used."""
    if not script_text or not script_text.strip():
        return []
    if any(tok in script_text for tok in ("|", ";", ">", "<", "`", "$(", "\n")):
        return None
    parts = [part.strip() for part in script_text.split("&&")]
    if not parts or any(not p for p in parts):
        return None
    argv_list = []
    for part in parts:
        try:
            argv = shlex.split(part)
        except ValueError:
            return None
        if not argv:
            return None
        argv_list.append(argv)
    return argv_list


def _is_privacy_step(argv):
    joined = " ".join(argv)
    return (
        argv == ["npm", "run", "check:privacy"]
        or "privacy_check.py" in joined
    )


def _is_typecheck_step(argv):
    return (
        len(argv) >= 2
        and argv[0] == "node"
        and argv[1].replace("\\", "/").endswith("scripts/typecheck.mjs")
    )


def verify_web(root, head_sha, tree, web_paths, base_env, temp_dir, gocache_dir, go_paths_env,
               deadline, web_timeout, out):
    """Run web dependency install, prebuild (minus check:privacy), typecheck, build, and postbuild."""
    if not web_paths:
        return False
    web_dir = Path(tree) / "web"
    pkg_json_path = web_dir / "package.json"
    if not pkg_json_path.is_file():
        return False

    if shutil.which("npm", path=base_env.get("PATH")) is None or shutil.which("node", path=base_env.get("PATH")) is None:
        raise VerifyError(
            f"merge verify: npm/node is not on PATH; run merge-pr.sh where Node is installed "
            f"(or set {SKIP_ENV}=1 for an emergency bypass)"
        )

    try:
        pkg_data = json.loads(pkg_json_path.read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        raise VerifyError(f"merge verify: could not read web/package.json: {error}") from None
    scripts = pkg_data.get("scripts") if isinstance(pkg_data.get("scripts"), dict) else {}

    npm_cache = resolve_host_npm_cache(root, base_env)
    install_env = build_sandbox_env(base_env, temp_dir, gocache_dir, go_paths_env, allow_proxy=True,
                                    npm_cache=npm_cache)
    web_env = build_sandbox_env(base_env, temp_dir, gocache_dir, go_paths_env, allow_proxy=False,
                                npm_cache=npm_cache)
    web_cache_root = resolve_web_cache_root(root, base_env)
    cached_nm, manifest_path = _install_web_deps(
        root, head_sha, web_dir, web_cache_root, install_env, deadline, web_timeout, out
    )

    bin_dir = web_dir / "node_modules/.bin"
    build_env = dict(web_env)
    if bin_dir.is_dir():
        build_env["PATH"] = str(bin_dir) + os.pathsep + build_env.get("PATH", "")

    try:
        prebuild_raw = str(scripts.get("prebuild", ""))
        build_raw = str(scripts.get("build", ""))
        postbuild_raw = str(scripts.get("postbuild", ""))
        skip_privacy_prebuild = "check:privacy" in prebuild_raw

        prebuild_steps = _split_and_steps(prebuild_raw) if skip_privacy_prebuild else None
        build_steps = _split_and_steps(build_raw) if skip_privacy_prebuild else None
        postbuild_steps = _split_and_steps(postbuild_raw) if skip_privacy_prebuild else None
        use_parsed_lifecycle = (
            skip_privacy_prebuild
            and prebuild_steps is not None
            and build_steps is not None
            and postbuild_steps is not None
        )

        # 1. Run all prebuild steps except check:privacy (before typecheck, matching `npm run build`).
        if use_parsed_lifecycle:
            filtered_prebuild = [argv for argv in prebuild_steps if not _is_privacy_step(argv)]
            for argv in filtered_prebuild:
                step_name = " ".join(argv[:4])
                if "pake:build" in step_name and shutil.which("go", path=base_env.get("PATH")) is None:
                    raise VerifyError(
                        f"merge verify: go is not on PATH (needed by web pake:build); run merge-pr.sh where Go is "
                        f"installed (or set {SKIP_ENV}=1 for an emergency bypass)"
                    )
                remaining = deadline - time.monotonic()
                budget = min(web_timeout, remaining)
                started = time.monotonic()
                try:
                    code, output, _ = run_bounded(argv, cwd=web_dir, timeout=budget, env=build_env,
                                                  label=f"web prebuild ({step_name})")
                except TimeoutError:
                    raise VerifyError(
                        f"merge verify: web prebuild ({step_name}) timed out after {budget:.0f}s; merge refused "
                        f"(adjust {WEB_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1)"
                    ) from None
                if code != 0:
                    log_path = save_failure_log(root, head_sha, f"web-prebuild-{step_name}", output)
                    raise Refusal(format_web_build_failure(f"prebuild: {step_name}", output, log_path=log_path))
                out(f"merge verify: web prebuild ({step_name}) passed ({time.monotonic() - started:.1f}s)")

        # 2. npm run typecheck
        ran_typecheck = False
        if "typecheck" in scripts:
            remaining = deadline - time.monotonic()
            budget = min(web_timeout, remaining)
            started = time.monotonic()
            try:
                code, output, _ = run_bounded(["npm", "run", "typecheck"], cwd=web_dir, timeout=budget, env=web_env,
                                              label="npm run typecheck in web")
            except TimeoutError:
                raise VerifyError(
                    f"merge verify: npm run typecheck in web timed out after {budget:.0f}s; merge refused "
                    f"(adjust {WEB_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an emergency bypass)"
                ) from None
            if code != 0:
                log_path = save_failure_log(root, head_sha, "web-typecheck", output)
                raise Refusal(format_web_typecheck_failure(output, log_path=log_path))
            ran_typecheck = True
            out(f"merge verify: web npm run typecheck passed ({time.monotonic() - started:.1f}s)")

        # 3. Web build (+ postbuild)
        if "build" in scripts:
            if use_parsed_lifecycle:
                steps = [argv for argv in build_steps if not (ran_typecheck and _is_typecheck_step(argv))]
                steps.extend(postbuild_steps)
                started = time.monotonic()
                for argv in steps:
                    step_name = " ".join(argv[:4])
                    remaining = deadline - time.monotonic()
                    budget = min(web_timeout, remaining)
                    try:
                        code, output, _ = run_bounded(argv, cwd=web_dir, timeout=budget, env=build_env,
                                                      label=f"web build ({step_name})")
                    except TimeoutError:
                        raise VerifyError(
                            f"merge verify: web build ({step_name}) timed out after {budget:.0f}s; merge refused "
                            f"(adjust {WEB_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1)"
                        ) from None
                    if code != 0:
                        log_path = save_failure_log(root, head_sha, f"web-build-{step_name}", output)
                        raise Refusal(format_web_build_failure(step_name, output, log_path=log_path))
                out(f"merge verify: web build passed ({time.monotonic() - started:.1f}s)")
            else:
                remaining = deadline - time.monotonic()
                budget = min(web_timeout, remaining)
                started = time.monotonic()
                try:
                    code, output, _ = run_bounded(["npm", "run", "build"], cwd=web_dir, timeout=budget, env=web_env,
                                                  label="npm run build in web")
                except TimeoutError:
                    raise VerifyError(
                        f"merge verify: npm run build in web timed out after {budget:.0f}s; merge refused "
                        f"(adjust {WEB_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1)"
                    ) from None
                if code != 0:
                    log_path = save_failure_log(root, head_sha, "web-build", output)
                    raise Refusal(format_web_build_failure("npm run build", output, log_path=log_path))
                out(f"merge verify: web npm run build passed ({time.monotonic() - started:.1f}s)")
    finally:
        # Verify the hardlinked cache was not tampered with by PR build scripts (A7).
        if cached_nm is not None and manifest_path is not None:
            if not _verify_cache_manifest(cached_nm, manifest_path):
                print("merge verify: warning: web node_modules cache was modified during build; invalidating cache",
                      file=sys.stderr)
                rmtree_force(cached_nm)
                try:
                    manifest_path.unlink(missing_ok=True)
                except OSError:
                    pass

    return True


def _temp_parent_dir(base_env):
    """Match server_test_env.py:231: use /tmp on POSIX unless PERSONA_MERGE_VERIFY_TMPDIR overrides it."""
    override = (base_env.get(TMPDIR_ENV) or "").strip()
    if override:
        Path(override).mkdir(parents=True, exist_ok=True)
        return override
    if not WINDOWS and os.path.isdir("/tmp"):
        return "/tmp"
    return None


def check(root, base, head, out=print):
    """Run pre-merge build/test verification on head merged onto base."""
    root = Path(root).resolve()
    base_env = dict(os.environ)
    build_timeout = env_positive_float(BUILD_TIMEOUT_ENV, DEFAULT_BUILD_TIMEOUT)
    test_timeout = env_positive_float(TEST_TIMEOUT_ENV, DEFAULT_TEST_TIMEOUT)
    web_timeout = env_positive_float(WEB_TIMEOUT_ENV, DEFAULT_WEB_TIMEOUT)
    total_timeout = env_positive_float(TOTAL_TIMEOUT_ENV, DEFAULT_TOTAL_TIMEOUT)
    max_per_pkg = env_nonneg_int(MAX_IMPORTERS_ENV, DEFAULT_MAX_REVERSE_IMPORTERS)
    max_total = env_nonneg_int(MAX_TOTAL_IMPORTERS_ENV, DEFAULT_MAX_TOTAL_IMPORTERS)

    started_at = time.monotonic()
    # Reserve CLEANUP_RESERVE_SECONDS for cleanup when total_timeout allows, so pr_watch never SIGKILLs mid-cleanup.
    work_budget = max(1.0, total_timeout - CLEANUP_RESERVE_SECONDS) if total_timeout > 60 else total_timeout
    deadline = started_at + work_budget
    temp_parent = _temp_parent_dir(base_env)

    # Sweep stale merge-verify-* worktrees under persona-pr-merge.lock before starting.
    sweep_stale_worktrees(root, temp_parent, timeout=min(30.0, max(5.0, deadline - time.monotonic())))

    base_sha = git(root, "rev-parse", "--verify", "--end-of-options", f"{base}^{{commit}}",
                   timeout=min(DEFAULT_GIT_TIMEOUT, deadline - time.monotonic())).stdout.strip()
    head_sha = git(root, "rev-parse", "--verify", "--end-of-options", f"{head}^{{commit}}",
                   timeout=min(DEFAULT_GIT_TIMEOUT, deadline - time.monotonic())).stdout.strip()
    paths = changed_paths(root, base_sha, head_sha, timeout=min(DEFAULT_GIT_TIMEOUT, deadline - time.monotonic()))
    if not paths:
        out("merge verify: the PR changes no files; skipped")
        return

    all_go_mod_dirs, base_go_mod_dirs, has_web_pkg = discover_repo_manifests(
        root, (base_sha, head_sha), timeout=min(DEFAULT_GIT_TIMEOUT, deadline - time.monotonic())
    )
    go_paths = [p for p in paths if is_go_candidate(p, all_go_mod_dirs)] if all_go_mod_dirs else []
    web_paths = [p for p in paths if is_web_path(p)] if has_web_pkg else []
    if not go_paths and not web_paths:
        out("merge verify: the PR changes no Go or web files; skipped")
        return

    temp_dir = None
    worktrees_to_clean = []
    prev_umask = None
    if not WINDOWS:
        prev_umask = os.umask(0o022)
        os.umask(prev_umask | 0o022)
    try:
        temp_dir = Path(tempfile.mkdtemp(prefix="merge-verify-", dir=temp_parent))
        try:
            (temp_dir / ".owner.json").write_text(
                json.dumps({"root": str(root), "pid": os.getpid()}) + "\n", encoding="utf-8"
            )
        except OSError:
            pass
        gocache_dir = resolve_persistent_gocache(root, temp_dir, base_env)
        go_paths_env = resolve_host_go_paths(base_env, timeout=min(30.0, max(5.0, deadline - time.monotonic())))
        tree = temp_dir / "tree"
        git(root, "worktree", "add", "-q", "--detach", str(tree), base_sha,
            timeout=min(DEFAULT_GIT_TIMEOUT, deadline - time.monotonic()))
        worktrees_to_clean.append(tree)
        merged = git(
            tree,
            "-c", "user.name=merge-pr",
            "-c", "user.email=merge-pr@example.com",
            "-c", "commit.gpgSign=false",
            "-c", "tag.gpgSign=false",
            "-c", "merge.verifySignatures=false",
            "merge", "-q", "--no-edit", "--no-verify", "--no-gpg-sign", head_sha,
            timeout=min(DEFAULT_GIT_TIMEOUT, deadline - time.monotonic()),
            check=False,
        )
        if merged.returncode != 0:
            unmerged = git(tree, "ls-files", "-u", check=False, timeout=30).stdout.strip()
            if unmerged:
                conflicts = sorted({line.split("\t", 1)[1] for line in unmerged.splitlines() if "\t" in line})
                preview = ", ".join(conflicts[:10])
                extra = f" ({preview})" if preview else ""
                raise Refusal(
                    f"merge verify: the PR does not merge cleanly onto the base{extra}; "
                    f"merge origin/main into it first"
                )
            detail = (merged.stderr or merged.stdout).strip()
            raise VerifyError(f"merge verify: git merge failed: {detail}")

        ran_go = verify_go(
            root, base_sha, head_sha, tree, go_paths, base_go_mod_dirs, base_env, temp_dir,
            gocache_dir, go_paths_env, worktrees_to_clean, deadline, build_timeout, test_timeout,
            max_per_pkg, max_total, out,
        )
        ran_web = verify_web(
            root, head_sha, tree, web_paths, base_env, temp_dir, gocache_dir, go_paths_env,
            deadline, web_timeout, out,
        )
        if not ran_go and not ran_web:
            out("merge verify: no Go module or web package found for changed files; skipped")
    finally:
        cleanup_worktrees_and_temp(root, worktrees_to_clean, temp_dir)
        if prev_umask is not None:
            os.umask(prev_umask)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", default=str(Path(__file__).resolve().parents[2]))
    parser.add_argument("--base", required=True)
    parser.add_argument("--head", required=True)
    args = parser.parse_args(argv)
    if not WINDOWS:
        def _handle_sigterm(signum, _frame):
            # Immediately SIGKILL active child process groups so cleanup finishes well inside pr_watch's stop grace.
            for proc in list(_ACTIVE_PROCS):
                terminate_process_group(proc, immediate_kill=True)
            raise SystemExit(128 + signum)
        signal.signal(signal.SIGTERM, _handle_sigterm)
        signal.signal(signal.SIGINT, _handle_sigterm)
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
