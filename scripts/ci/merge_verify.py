#!/usr/bin/env python3
"""Build and test a PR merged onto the latest base before scripts/hooks/merge-pr.sh merges it.

scripts/hooks/merge-pr.sh runs this while holding persona-pr-merge.lock:

  python3 scripts/ci/merge_verify.py --root <repository> --base <base sha> --head <head sha>

It creates a detached temporary worktree at <base>, merges <head> into it (with commit signing and signature
verification disabled), and verifies only what the PR touches in a credential-free sandbox environment:
- Touched Go modules: discovers every non-testdata go.mod in the repository and builds a full local `replace`
  dependency graph. Runs `go build ./...` on every touched module and every module that locally replaces a touched
  module, compiles `*_test.go` for skipped reverse importers via `go test -vet=off -run=^$ -exec=...`, fails closed
  if `go list ./...` returns an error, checks `GOOS=js GOARCH=wasm go build ./cmd/password-wasm` when password-wasm
  or passwordpake changes, and runs `go test -count=1` on directly changed packages plus cheap direct reverse
  importers (capped per package and overall; heavy partitioned packages run via scripts/test/go_test_partitioned.py
  when directly changed and are compile-checked when skipped as reverse importers).
- Touched web files (`web/`, non-Markdown): installs locked dependencies (reusing a package-lock.json-hashed cache
  via hardlink copy when available, else `npm ci --prefer-offline --no-audit --no-fund`), runs `pake:build` before
  `npm run typecheck` when present, runs `npm run typecheck`, and runs the web build commands from `web/package.json`
  (omitting only the duplicate full-repo privacy scan and duplicate leading typecheck step when `prebuild` includes
  `check:privacy`, so any custom steps added to `scripts.build` still execute).

By default, compiled Go artifacts reuse a persistent dedicated cache under `<git-common-dir>/persona-merge-verify/`
(or `PERSONA_MERGE_VERIFY_GOCACHE` / `GOCACHE` when set; set `PERSONA_MERGE_VERIFY_EPHEMERAL_CACHE=1` for a
throwaway cache inside the temp directory). Temporary worktrees, sandbox homes, and `GOTMPDIR` are always removed on
every exit path, including failures, conflicts, timeouts, and signals.

Exit codes: 0 passed (or nothing touched needed build/test), 1 merge conflict / build / test / typecheck failure,
2 timeout or infrastructure error (missing tool, git error).
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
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

DEFAULT_BUILD_TIMEOUT = 180
DEFAULT_TEST_TIMEOUT = 300
DEFAULT_WEB_TIMEOUT = 240
DEFAULT_TOTAL_TIMEOUT = 420
DEFAULT_GIT_TIMEOUT = 120
DEFAULT_LIST_TIMEOUT = 90
DEFAULT_MAX_REVERSE_IMPORTERS = 15
DEFAULT_MAX_TOTAL_IMPORTERS = 25
MAX_WEB_CACHE_ENTRIES = 2

GROUP_TERM_GRACE_SECONDS = 5.0
GROUP_POLL_INTERVAL = 0.1
GROUP_KILL_CONFIRM_SECONDS = 5.0

# Multi-minute partitioned packages (scripts/test/go_partitions.py): compile-checked via `go build ./...` and
# `go test -vet=off -run=^$ -exec=...`, run via scripts/test/go_test_partitioned.py when directly changed, and
# excluded from full reverse-importer test execution so small helper PRs stay fast.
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

# Strict non-secret allowlist passed into PR-controlled builds and tests.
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

TRUSTED_PARTITIONED_RUNNER = Path(__file__).resolve().parents[1] / "test/go_test_partitioned.py"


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


def terminate_process_group(process, grace=GROUP_TERM_GRACE_SECONDS):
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

        # Always SIGKILL the group if any member remains (including grandchildren that ignored SIGTERM
        # after the direct child already exited).
        if _group_has_members(pgid) or process.poll() is None:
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
    try:
        stdout, stderr = process.communicate(timeout=timeout)
    except subprocess.TimeoutExpired:
        terminate_process_group(process)
        raise TimeoutError(label or command[0]) from None
    except BaseException:
        terminate_process_group(process)
        raise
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


def changed_paths(root, base, head):
    """Files touched by head since its merge base with base, listing both sides of renames."""
    result = git(root, "diff", "--name-only", "--no-renames", "-z", f"{base}...{head}")
    return [p for p in result.stdout.split("\0") if p]


def is_web_path(path):
    return path.startswith("web/") and not path.endswith(".md")


def _has_ignored_go_part(rel_path):
    parts = Path(rel_path).parts
    return any(part in IGNORED_GO_PATH_PARTS or (part.startswith((".", "_")) and part not in (".", ".."))
               for part in parts[:-1])


def discover_repo_manifests(root, revs):
    """Return (go_mod_dirs, has_web_pkg) across the given Git commits without checking out a worktree."""
    go_mod_dirs = set()
    has_web_pkg = False
    for rev in revs:
        result = git(root, "ls-tree", "-r", "--name-only", "-z", rev)
        for path in result.stdout.split("\0"):
            if not path:
                continue
            if path == "web/package.json":
                has_web_pkg = True
            elif path == "go.mod":
                go_mod_dirs.add(".")
            elif path.endswith("/go.mod") and not _has_ignored_go_part(path):
                go_mod_dirs.add(path[:-len("/go.mod")])
    return go_mod_dirs, has_web_pkg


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


def cleanup_worktree_and_temp(root, tree, temp_dir):
    """Remove the temporary detached worktree and temporary directory, guarded against duplicate SIGTERM."""
    prev_sigterm = None
    if not WINDOWS:
        try:
            prev_sigterm = signal.getsignal(signal.SIGTERM)
            signal.signal(signal.SIGTERM, signal.SIG_IGN)
        except (ValueError, OSError):
            prev_sigterm = None
    try:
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
    finally:
        if prev_sigterm is not None:
            try:
                signal.signal(signal.SIGTERM, prev_sigterm)
            except (ValueError, OSError):
                pass


def git_common_dir(root):
    raw = git(root, "rev-parse", "--git-common-dir").stdout.strip()
    path = Path(raw)
    return path.resolve() if path.is_absolute() else (Path(root) / path).resolve()


def resolve_persistent_gocache(root, temp_dir, base_env):
    """Resolve the Go build cache directory.

    Priority:
    1. PERSONA_MERGE_VERIFY_GOCACHE (explicit override, persistent)
    2. GOCACHE in caller environment (configured cache, persistent)
    3. PERSONA_MERGE_VERIFY_EPHEMERAL_CACHE=1 -> private throwaway temp_dir/gocache
    4. Default -> persistent repo-scoped <git-common-dir>/persona-merge-verify/gocache
    """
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
    path = git_common_dir(root) / "persona-merge-verify" / "gocache"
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
    path = git_common_dir(root) / "persona-merge-verify" / "web-nm"
    path.mkdir(parents=True, exist_ok=True)
    return path


def resolve_host_go_paths(base_env):
    """Resolve GOMODCACHE and GOPATH from the host environment or `go env` BEFORE sandboxing HOME."""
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
            timeout=30,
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
    """Find an existing npm cache directory so sandboxed `npm ci --prefer-offline` works without real HOME."""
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
        cache_dir = git_common_dir(root) / "persona-merge-verify" / "npm-cache"
        cache_dir.mkdir(parents=True, exist_ok=True)
        return str(cache_dir)
    return None


def _sanitized_path(base_env):
    raw = base_env.get("PATH", os.defpath)
    blocked_roots = []
    for key in ("PERSONA_HOME",):
        val = (base_env.get(key) or "").strip()
        if val:
            try:
                blocked_roots.append(Path(val).expanduser().resolve())
            except OSError:
                pass
    if not blocked_roots:
        return raw
    kept = []
    for entry in raw.split(os.pathsep):
        if not entry:
            continue
        try:
            resolved = Path(entry).expanduser().resolve()
        except OSError:
            kept.append(entry)
            continue
        if any(resolved == root or root in resolved.parents for root in blocked_roots):
            continue
        kept.append(entry)
    return os.pathsep.join(kept)


def _controlled_goflags(base_env):
    """Use controlled GOFLAGS so host -tags or -mod=vendor never weaken or break merge verification."""
    explicit = (base_env.get(GOFLAGS_ENV) or "").strip()
    if not explicit:
        return "-trimpath -gcflags=all=-dwarf=false -ldflags=-w"
    tokens = explicit.split()
    if not any(tok.lstrip("-").split("=", 1)[0] == "trimpath" for tok in tokens):
        return f"{explicit} -trimpath"
    return explicit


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
    """Build a strict credential-free allowlist environment for PR-controlled builds and tests."""
    sandbox_home = Path(temp_dir) / "home"
    sandbox_tmp = Path(temp_dir) / "tmp"
    gotmp = sandbox_tmp / "gotmp"
    for d in (sandbox_home, sandbox_home / ".config", sandbox_home / ".cache",
              sandbox_home / ".local/share", sandbox_home / ".local/state", sandbox_tmp, gotmp):
        d.mkdir(parents=True, exist_ok=True)

    env = {
        "PATH": _sanitized_path(base_env),
        "HOME": str(sandbox_home),
        "XDG_CONFIG_HOME": str(sandbox_home / ".config"),
        "XDG_CACHE_HOME": str(sandbox_home / ".cache"),
        "XDG_DATA_HOME": str(sandbox_home / ".local/share"),
        "XDG_STATE_HOME": str(sandbox_home / ".local/state"),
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
            val = base_env.get(key)
            if val:
                env[key] = val
    for key in ALLOWLIST_COMMON_ENV:
        val = base_env.get(key)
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


def find_enclosing_go_mod(tree, rel_path, known_modules):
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
    """Nearest ancestor package dir inside mod_dir with .go files, skipping testdata/hidden/_ dirs."""
    mod_root = Path(tree) if mod_dir == "." else Path(tree) / mod_dir
    current = (Path(tree) / rel_path).parent
    try:
        current.relative_to(mod_root)
    except ValueError:
        return None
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


def build_module_replace_graph(tree, all_modules):
    """Return (deps_of, dependents_of) mapping mod_dir <-> mod_dir for local `replace` edges."""
    resolved_to_mod = {
        (Path(tree) if m == "." else Path(tree) / m).resolve(): m
        for m in all_modules
    }
    deps_of = {m: set() for m in all_modules}
    dependents_of = {m: set() for m in all_modules}
    for mod in all_modules:
        go_mod = (Path(tree) if mod == "." else Path(tree) / mod) / "go.mod"
        for target_path in parse_local_replaces(go_mod).values():
            target_mod = resolved_to_mod.get(target_path)
            if target_mod and target_mod != mod:
                deps_of[mod].add(target_mod)
                dependents_of[target_mod].add(mod)
    return deps_of, dependents_of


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

    # Kahn's topological sort (dependencies before dependents), deterministic alphabetical tie-breaking.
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
    # Cycle fallback (deterministic).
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


def format_go_list_failure(mod_dir, output):
    lines = [ln for ln in output.splitlines() if ln.strip()]
    snippet = "\n".join(lines[-30:])
    return f"merge verify: go list ./... failed in {mod_dir} (broken package or test import):\n{snippet}"


def list_module_packages(mod_dir, mod_root, env, timeout):
    """Run one `go list -test ./...` and return (dir_to_import, import_to_rel, reverse_importers, pkg_imports).

    Using `-test` resolves TestImports and XTestImports across the whole module so deleted packages or broken
    test dependencies fail closed instead of being silently ignored.
    """
    fmt = '{{if not .ForTest}}{{.ImportPath}}\t{{.Dir}}\t{{join .Imports " "}}\t{{join .TestImports " "}}\t{{join .XTestImports " "}}{{end}}'
    code, out, _ = run_bounded(["go", "list", "-test", "-f", fmt, "./..."], cwd=mod_root, timeout=timeout, env=env,
                               label=f"go list in {mod_dir}")
    if code != 0:
        raise Refusal(format_go_list_failure(mod_dir, out))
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
):
    """Compute (selected_to_run, skipped_importers_to_compile, notes) for one module."""
    direct_set = {p for p in direct_rel_pkgs if p in dir_to_import}
    api_imports = {dir_to_import[p] for p in api_changed_rel_pkgs if p in dir_to_import}
    api_imports.update(cross_module_api_imports)

    added_importers = set()
    skipped_importers = set()
    notes = []
    for imp in sorted(api_imports):
        importers = sorted(reverse_importers.get(imp, ()))
        if not importers:
            continue
        if len(importers) > max_per_pkg:
            notes.append(f"compiling tests only for {len(importers)} reverse importers of {imp} (cap {max_per_pkg})")
            for importer in importers:
                rel = import_to_rel.get(importer)
                if rel and rel not in direct_set:
                    skipped_importers.add(rel)
            continue
        for importer in importers:
            rel = import_to_rel.get(importer)
            if not rel or rel in direct_set:
                continue
            if rel in heavy_pkgs:
                notes.append(f"compiling tests only for heavy reverse importer {rel} of {imp}")
                skipped_importers.add(rel)
                continue
            if len(added_importers) >= max_total:
                if not any("total reverse-importer cap" in n for n in notes):
                    notes.append(f"reached total reverse-importer cap ({max_total}); compiling remaining importer tests")
                skipped_importers.add(rel)
                continue
            added_importers.add(rel)
    selected = sorted(direct_set | added_importers)
    skipped = sorted(skipped_importers - set(selected))
    return selected, skipped, notes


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


def format_go_test_failure(mod_dir, output, phase="go test"):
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
    return f"merge verify: {phase} failed in {mod_dir}{detail}:\n{snippet}"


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


def verify_go(tree, go_paths, base_env, temp_dir, gocache_dir, go_paths_env, deadline, build_timeout, test_timeout,
              max_per_pkg, max_total, out):
    """Build touched & dependent Go modules, compile skipped importer tests, and run targeted Go tests."""
    if not go_paths:
        return False

    all_modules = discover_worktree_go_modules(tree)
    if not all_modules:
        return False
    known_modules = set(all_modules)

    touched_modules = set()
    direct_pkgs = {}
    api_changed_pkgs = {}
    for path in go_paths:
        mod_dir = find_enclosing_go_mod(tree, path, known_modules)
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

    if shutil.which("go", path=base_env.get("PATH")) is None:
        raise VerifyError(
            f"merge verify: go is not on PATH; run merge-pr.sh where Go is installed "
            f"(or set {SKIP_ENV}=1 for an emergency bypass)"
        )

    deps_of, dependents_of = build_module_replace_graph(tree, all_modules)
    ordered_modules = expand_and_order_modules(touched_modules, deps_of, dependents_of)
    for mod_dir in ordered_modules:
        direct_pkgs.setdefault(mod_dir, set())
        api_changed_pkgs.setdefault(mod_dir, set())

    heavy_pkgs = heavy_packages_in(tree)
    test_db_url = _load_test_database_url(base_env)
    go_env = build_sandbox_env(base_env, temp_dir, gocache_dir, go_paths_env, allow_proxy=False,
                               test_db_url=test_db_url)
    # Build steps never need a test database URL.
    build_env = {k: v for k, v in go_env.items() if k != "PERSONA_TEST_DATABASE_URL"}
    cross_module_api_imports = set()

    for mod_dir in ordered_modules:
        mod_root = Path(tree) if mod_dir == "." else Path(tree) / mod_dir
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
            raise Refusal(format_go_build_failure(mod_dir, output))
        out(f"merge verify: go build ./... in {mod_dir} passed ({time.monotonic() - started:.1f}s)")

        # Check conditional-build WASM binary when password-wasm or passwordpake changes.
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
                    raise Refusal(format_go_build_failure("server (js/wasm)", output))
                out(f"merge verify: go build (js/wasm) ./cmd/password-wasm passed ({time.monotonic() - started:.1f}s)")

        mod_direct = direct_pkgs.get(mod_dir, set())
        mod_api = api_changed_pkgs.get(mod_dir, set())

        remaining = deadline - time.monotonic()
        list_budget = min(DEFAULT_LIST_TIMEOUT, remaining)
        try:
            dir_to_import, import_to_rel, reverse_importers, pkg_imports = list_module_packages(
                mod_dir, mod_root, build_env, list_budget
            )
        except TimeoutError:
            raise VerifyError(
                f"merge verify: go list in {mod_dir} timed out after {list_budget:.0f}s; merge refused "
                f"(adjust {TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an emergency bypass)"
            ) from None

        for p in mod_api:
            if p in dir_to_import:
                cross_module_api_imports.add(dir_to_import[p])

        selected, skipped_importers, notes = select_packages_to_test(
            mod_direct, mod_api, cross_module_api_imports, dir_to_import, import_to_rel,
            reverse_importers, heavy_pkgs, max_per_pkg, max_total,
        )
        for note in notes:
            out(f"merge verify: {mod_dir}: {note}")

        # Compile tests for skipped reverse importers so *_test.go signature breaks can never fail open.
        if skipped_importers:
            remaining = deadline - time.monotonic()
            budget = min(build_timeout, remaining)
            compile_cmd = ["go", "test", "-vet=off", "-run=^$", f"-exec={_noop_exec_flag()}", *skipped_importers]
            started = time.monotonic()
            try:
                code, output, _ = run_bounded(
                    compile_cmd, cwd=mod_root, timeout=budget, env=build_env,
                    label=f"go test compile ({len(skipped_importers)} skipped importer(s)) in {mod_dir}",
                )
            except TimeoutError:
                raise VerifyError(
                    f"merge verify: test compilation for {len(skipped_importers)} skipped importer(s) in {mod_dir} "
                    f"timed out after {budget:.0f}s; merge refused (adjust {BUILD_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} "
                    f"or set {SKIP_ENV}=1 for an emergency bypass)"
                ) from None
            if code != 0:
                raise Refusal(format_go_test_failure(mod_dir, output, phase="go test (compile check)"))
            out(f"merge verify: test compilation ({len(skipped_importers)} skipped importer(s)) in {mod_dir} "
                f"passed ({time.monotonic() - started:.1f}s)")

        if not selected:
            continue

        if not test_db_url and _uses_postgres_tests(selected, pkg_imports):
            out(f"merge verify: note: Postgres-backed tests in {mod_dir} were skipped "
                f"(no {DATABASE_FILE_ENV} configured)")

        remaining = deadline - time.monotonic()
        budget = min(test_timeout, remaining)
        go_timeout_s = max(1, int(budget) - 5) if budget > 10 else max(1, int(budget))
        use_partitioned = (
            mod_dir == "server"
            and any(p in heavy_pkgs for p in selected)
            and TRUSTED_PARTITIONED_RUNNER.is_file()
        )
        if use_partitioned:
            cmd = [sys.executable, "-B", str(TRUSTED_PARTITIONED_RUNNER),
                   "go", "test", "-count=1", f"-timeout={go_timeout_s}s", *selected]
            mode_note = " (partitioned)"
        else:
            cmd = ["go", "test", "-count=1", f"-timeout={go_timeout_s}s", *selected]
            mode_note = ""

        started = time.monotonic()
        try:
            code, output, _ = run_bounded(
                cmd, cwd=mod_root, timeout=budget, env=go_env,
                label=f"go test{mode_note} in {mod_dir} ({', '.join(selected[:4])})",
            )
        except TimeoutError:
            pkg_preview = ", ".join(selected[:4]) + ("..." if len(selected) > 4 else "")
            raise VerifyError(
                f"merge verify: go test{mode_note} in {mod_dir} ({pkg_preview}) timed out after {budget:.0f}s; "
                f"merge refused (adjust {TEST_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an "
                f"emergency bypass)"
            ) from None
        if code != 0:
            raise Refusal(format_go_test_failure(mod_dir, output))
        out(f"merge verify: go test{mode_note} ({len(selected)} pkg(s)) in {mod_dir} "
            f"passed ({time.monotonic() - started:.1f}s)")

    return True


def _copy_node_modules_hardlink(src, dst):
    """Clone a cached node_modules snapshot into dst using hardlinks when possible (isolated .cache per worktree)."""
    def _link_or_copy(s, d):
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


def _install_web_deps(web_dir, web_cache_root, install_env, deadline, web_timeout, out):
    lock_file = web_dir / "package-lock.json"
    nm_dir = web_dir / "node_modules"
    if not lock_file.is_file() or nm_dir.is_dir():
        return
    lock_sha = hashlib.sha256(lock_file.read_bytes()).hexdigest()[:16]
    cached_nm = (Path(web_cache_root) / lock_sha) if web_cache_root is not None else None
    if cached_nm is not None and cached_nm.is_dir():
        started = time.monotonic()
        try:
            _copy_node_modules_hardlink(cached_nm, nm_dir)
            out(f"merge verify: web node_modules restored from cache ({lock_sha}, {time.monotonic() - started:.1f}s)")
            return
        except OSError:
            rmtree_force(nm_dir)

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
        raise VerifyError("merge verify: npm ci in web failed:\n" + "\n".join(output.splitlines()[-25:]))
    out(f"merge verify: web npm ci passed ({time.monotonic() - started:.1f}s)")

    if cached_nm is not None and not cached_nm.exists() and nm_dir.is_dir():
        staging = Path(web_cache_root) / f".tmp-{lock_sha}-{os.getpid()}"
        try:
            rmtree_force(staging)
            _copy_node_modules_hardlink(nm_dir, staging)
            try:
                staging.replace(cached_nm)
            except OSError:
                rmtree_force(staging)
            _prune_web_cache(web_cache_root, lock_sha)
        except OSError:
            rmtree_force(staging)


def _split_and_steps(script_text):
    """Split a simple `cmd1 && cmd2 && ...` package.json script into argv lists, or None if shell syntax is used."""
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


def _is_typecheck_step(argv):
    return (
        len(argv) >= 2
        and argv[0] == "node"
        and argv[1].replace("\\", "/").endswith("scripts/typecheck.mjs")
    )


def verify_web(tree, web_paths, root, base_env, temp_dir, gocache_dir, go_paths_env, deadline, web_timeout, out):
    """Run web dependency install, pake:build (before typecheck), npm run typecheck, and the web build."""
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
    # Allow proxy only during npm ci; strip proxy and all credentials for typecheck and build.
    install_env = build_sandbox_env(base_env, temp_dir, gocache_dir, go_paths_env, allow_proxy=True,
                                    npm_cache=npm_cache)
    web_env = build_sandbox_env(base_env, temp_dir, gocache_dir, go_paths_env, allow_proxy=False,
                                npm_cache=npm_cache)
    web_cache_root = resolve_web_cache_root(root, base_env)
    _install_web_deps(web_dir, web_cache_root, install_env, deadline, web_timeout, out)

    prebuild = str(scripts.get("prebuild", ""))
    skip_privacy_prebuild = "check:privacy" in prebuild
    has_pake = "pake:build" in scripts and "pake:build" in prebuild

    # Match `npm run build` ordering: run pake:build BEFORE typecheck when prebuild skips check:privacy.
    if skip_privacy_prebuild and has_pake:
        if shutil.which("go", path=base_env.get("PATH")) is None:
            raise VerifyError(
                f"merge verify: go is not on PATH (needed by web pake:build); run merge-pr.sh where Go is installed "
                f"(or set {SKIP_ENV}=1 for an emergency bypass)"
            )
        remaining = deadline - time.monotonic()
        budget = min(web_timeout, remaining)
        started = time.monotonic()
        try:
            code, output, _ = run_bounded(["npm", "run", "pake:build"], cwd=web_dir, timeout=budget, env=web_env,
                                          label="web pake:build")
        except TimeoutError:
            raise VerifyError(
                f"merge verify: web pake:build timed out after {budget:.0f}s; merge refused "
                f"(adjust {WEB_TIMEOUT_ENV}/{TOTAL_TIMEOUT_ENV} or set {SKIP_ENV}=1 for an emergency bypass)"
            ) from None
        if code != 0:
            raise Refusal(format_web_build_failure("pake:build", output))
        out(f"merge verify: web pake:build passed ({time.monotonic() - started:.1f}s)")

    # 1. npm run typecheck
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
            raise Refusal(format_web_typecheck_failure(output))
        ran_typecheck = True
        out(f"merge verify: web npm run typecheck passed ({time.monotonic() - started:.1f}s)")

    # 2. Web build (follows web/package.json scripts.build rather than hardcoding Vite configs).
    if "build" in scripts:
        parsed_steps = _split_and_steps(str(scripts["build"])) if skip_privacy_prebuild else None
        if skip_privacy_prebuild and parsed_steps:
            # Skip only the duplicate leading typecheck.mjs step; execute every other command from scripts.build.
            steps = [argv for argv in parsed_steps if not (ran_typecheck and _is_typecheck_step(argv))]
            bin_dir = web_dir / "node_modules/.bin"
            build_env = dict(web_env)
            if bin_dir.is_dir():
                build_env["PATH"] = str(bin_dir) + os.pathsep + build_env.get("PATH", "")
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
                code, output, _ = run_bounded(["npm", "run", "build"], cwd=web_dir, timeout=budget, env=web_env,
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
    base_env = dict(os.environ)
    build_timeout = env_positive_float(BUILD_TIMEOUT_ENV, DEFAULT_BUILD_TIMEOUT)
    test_timeout = env_positive_float(TEST_TIMEOUT_ENV, DEFAULT_TEST_TIMEOUT)
    web_timeout = env_positive_float(WEB_TIMEOUT_ENV, DEFAULT_WEB_TIMEOUT)
    total_timeout = env_positive_float(TOTAL_TIMEOUT_ENV, DEFAULT_TOTAL_TIMEOUT)
    max_per_pkg = env_nonneg_int(MAX_IMPORTERS_ENV, DEFAULT_MAX_REVERSE_IMPORTERS)
    max_total = env_nonneg_int(MAX_TOTAL_IMPORTERS_ENV, DEFAULT_MAX_TOTAL_IMPORTERS)

    base_sha = git(root, "rev-parse", "--verify", "--end-of-options", f"{base}^{{commit}}").stdout.strip()
    head_sha = git(root, "rev-parse", "--verify", "--end-of-options", f"{head}^{{commit}}").stdout.strip()
    paths = changed_paths(root, base_sha, head_sha)
    if not paths:
        out("merge verify: the PR changes no files; skipped")
        return

    go_mod_dirs, has_web_pkg = discover_repo_manifests(root, (base_sha, head_sha))
    go_paths = [p for p in paths if is_go_candidate(p, go_mod_dirs)] if go_mod_dirs else []
    web_paths = [p for p in paths if is_web_path(p)] if has_web_pkg else []
    if not go_paths and not web_paths:
        out("merge verify: the PR changes no Go or web files; skipped")
        return

    deadline = time.monotonic() + total_timeout
    temp_dir = None
    tree = None
    prev_umask = None
    if not WINDOWS:
        # Match server_test_env.py (#10280): normalize 0002 to 0022 so t.TempDir() fixtures are not group-writable.
        prev_umask = os.umask(0o022)
        os.umask(prev_umask | 0o022)
    try:
        temp_dir = Path(tempfile.mkdtemp(prefix="merge-verify-"))
        gocache_dir = resolve_persistent_gocache(root, temp_dir, base_env)
        go_paths_env = resolve_host_go_paths(base_env)
        tree = temp_dir / "tree"
        git(root, "worktree", "add", "-q", "--detach", str(tree), base_sha)
        merged = git(
            tree,
            "-c", "user.name=merge-pr",
            "-c", "user.email=merge-pr@example.com",
            "-c", "commit.gpgSign=false",
            "-c", "tag.gpgSign=false",
            "-c", "merge.verifySignatures=false",
            "merge", "-q", "--no-edit", "--no-verify", "--no-gpg-sign", head_sha,
            check=False,
        )
        if merged.returncode != 0:
            unmerged = git(tree, "ls-files", "-u", check=False).stdout.strip()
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

        ran_go = verify_go(tree, go_paths, base_env, temp_dir, gocache_dir, go_paths_env,
                           deadline, build_timeout, test_timeout, max_per_pkg, max_total, out)
        ran_web = verify_web(tree, web_paths, root, base_env, temp_dir, gocache_dir, go_paths_env,
                             deadline, web_timeout, out)
        if not ran_go and not ran_web:
            out("merge verify: no Go module or web package found for changed files; skipped")
    finally:
        cleanup_worktree_and_temp(root, tree, temp_dir)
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
