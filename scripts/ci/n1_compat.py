#!/usr/bin/env python3
"""N-1 compatibility: the previous stable release can open and read the database this checkout's migrations produce.

Blue-green cutover and rolling upgrades run the previous release (N-1) against the schema this checkout migrates to
(docs/operations/n1-compatibility.md). This job:

1. starts a disposable Postgres (or uses PERSONA_N1_DATABASE_URL);
2. replays the wire corpora and checks the v0.16.0 typed frames against that tag when it is N-1;
3. migrates a fresh database with this checkout's migrations (server/internal/db TestN1CompatMigrate);
4. uses the previous stable tag's temporary worktree, copies server/internal/db/n1_compat_test.go in, and
   runs TestN1CompatProbe there: that release must open the database and read its settings.

It does not run the previous release's full db test suite or a manager start against this schema: see the doc.
The previous release is N1_PREVIOUS_TAG, else the newest vX.Y.Z tag that does not point at HEAD.
"""
import concurrent.futures
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts" / "test"))
from server_test_env import clean_environment  # noqa: E402

DOCKER = os.environ.get("DOCKER", "docker")
PROBE = "server/internal/db/n1_compat_test.go"
STABLE_TAG = re.compile(r"^v(\d+)\.(\d+)\.(\d+)$")
GO_TIMEOUT = 900
POSTGRES_RUN_TIMEOUT = 180
POSTGRES_READY_TIMEOUT = 90
POSTGRES_PROBE_TIMEOUT = 20
POSTGRES_CONNECT_TIMEOUT = 10
POSTGRES_PORT_TIMEOUT = 60
POSTGRES_LOGS_TIMEOUT = 10
POSTGRES_REMOVE_TIMEOUT = 120
POSTGRES_POLL_INTERVAL = 0.5


class Failed(Exception):
    pass


def choose_previous(tags_newest_first, head_commit):
    """First stable tag, newest first, whose commit is not HEAD. tags: [(tag, commit)]."""
    for tag, commit in tags_newest_first:
        if STABLE_TAG.match(tag) and commit != head_commit:
            return tag
    return None


def git(*args, check=True):
    return subprocess.run(["git", "-c", "core.hooksPath=" + os.devnull, "-C", str(ROOT), *args],
                          capture_output=True, text=True, check=check, timeout=120)


def stable_tags_with_commits():
    tags = [tag for tag in git("tag", "--list", "v*", "--sort=-v:refname").stdout.splitlines() if STABLE_TAG.match(tag)]
    return [(tag, git("rev-parse", "refs/tags/" + tag + "^{commit}").stdout.strip()) for tag in tags]


def remove_container(name):
    """Best-effort forced removal of a disposable container; never masks caller errors."""
    try:
        result = subprocess.run(
            [DOCKER, "rm", "-f", name],
            capture_output=True, text=True, timeout=POSTGRES_REMOVE_TIMEOUT,
        )
    except (subprocess.SubprocessError, OSError) as error:
        sys.stderr.write("n1-compat: warning: failed to remove container {0}: {1}\n".format(name, error))
        return
    if result.returncode != 0:
        detail = "\n".join(
            part for part in ((result.stderr or "").strip(), (result.stdout or "").strip()) if part
        )
        if detail and "No such container" not in detail:
            sys.stderr.write(
                "n1-compat: warning: docker rm -f {0} exited {1}: {2}\n".format(name, result.returncode, detail[-400:])
            )


def _docker_logs_tail(name, tail=50, timeout=POSTGRES_LOGS_TIMEOUT):
    """Best-effort tail of a container's logs for timeout diagnostics; never raises."""
    try:
        result = subprocess.run(
            [DOCKER, "logs", "--tail", str(tail), name],
            capture_output=True, text=True, timeout=timeout,
        )
    except (subprocess.SubprocessError, OSError) as error:
        return "<docker logs unavailable: {0}>".format(error)
    out = "\n".join(part for part in ((result.stdout or "").strip(), (result.stderr or "").strip()) if part)
    if result.returncode != 0:
        suffix = ": {0}".format(out[-1000:]) if out else ""
        return "<docker logs exit {0}{1}>".format(result.returncode, suffix)
    return out[-2000:] if out else "<empty>"


def _postgres_timeout_message(name, stage, timeout_seconds, attempts, probe_timeouts, last_rc, last_output):
    summary = (
        "Postgres readiness timed out ({stage} after {timeout:.0f}s; "
        "attempts={attempts}, probe_timeouts={probe_timeouts}"
    ).format(
        stage=stage,
        timeout=timeout_seconds,
        attempts=attempts,
        probe_timeouts=probe_timeouts,
    )
    if last_rc is not None:
        summary += ", last_exit={0}".format(last_rc)
        if last_output:
            summary += ", last_output={0!r}".format(last_output)
    summary += ")"
    logs = _docker_logs_tail(name)
    return "{0}\ndocker logs --tail 50 {1}:\n{2}".format(summary, name, logs)


def start_postgres(name, ready_timeout=POSTGRES_READY_TIMEOUT, probe_timeout=POSTGRES_PROBE_TIMEOUT):
    started = False
    ready = False
    try:
        try:
            run_result = subprocess.run(
                [DOCKER, "run", "--detach", "--name", name, "-e", "POSTGRES_USER=persona",
                 "-e", "POSTGRES_PASSWORD=n1-only", "-e", "POSTGRES_DB=persona", "-p", "127.0.0.1::5432",
                 "postgres:18-alpine", "-c", "fsync=off", "-c", "synchronous_commit=off",
                 "-c", "full_page_writes=off"],
                capture_output=True, text=True, timeout=POSTGRES_RUN_TIMEOUT,
            )
        except subprocess.TimeoutExpired:
            # Docker may have created or started the container before the CLI timed out.
            started = True
            raise
        if run_result.returncode != 0:
            detail = "\n".join(
                part for part in ((run_result.stdout or "").strip(), (run_result.stderr or "").strip()) if part
            )
            raise Failed("docker run {0} failed (exit {1}): {2}".format(
                name, run_result.returncode, detail[-400:] or "<no output>"
            ))
        started = True

        now = time.monotonic()
        deadline = now + ready_timeout
        attempts = 0
        probe_timeouts = 0
        last_rc = None
        last_output = ""
        while True:
            remaining = deadline - now
            if attempts > 0 and remaining <= 0:
                raise Failed(_postgres_timeout_message(
                    name, "psql", ready_timeout, attempts, probe_timeouts, last_rc, last_output
                ))
            effective_timeout = min(probe_timeout, max(0.1, remaining))
            connect_timeout = max(1, min(POSTGRES_CONNECT_TIMEOUT, int(effective_timeout)))
            attempts += 1
            try:
                probe = subprocess.run(
                    [DOCKER, "exec", "-e", "PGCONNECT_TIMEOUT={0}".format(connect_timeout), name,
                     "psql", "-h", "127.0.0.1", "-U", "persona", "-d", "persona", "-c", "select 1"],
                    capture_output=True, text=True, timeout=effective_timeout,
                )
            except subprocess.TimeoutExpired:
                probe_timeouts += 1
            else:
                if probe.returncode == 0:
                    break
                last_rc = probe.returncode
                combined = "\n".join(
                    part for part in ((probe.stdout or "").strip(), (probe.stderr or "").strip()) if part
                )
                if combined:
                    last_output = combined[-400:]
            now = time.monotonic()
            remaining = deadline - now
            if remaining <= 0:
                raise Failed(_postgres_timeout_message(
                    name, "psql", ready_timeout, attempts, probe_timeouts, last_rc, last_output
                ))
            time.sleep(min(POSTGRES_POLL_INTERVAL, remaining))
            now = time.monotonic()

        port_now = time.monotonic()
        port_deadline = port_now + POSTGRES_PORT_TIMEOUT
        port_attempts = 0
        port_timeouts = 0
        port = None
        while port is None:
            port_remaining = port_deadline - port_now
            if port_attempts > 0 and port_remaining <= 0:
                raise Failed(_postgres_timeout_message(
                    name, "docker port", POSTGRES_PORT_TIMEOUT, port_attempts, port_timeouts, None, ""
                ))
            port_attempts += 1
            try:
                port_result = subprocess.run(
                    [DOCKER, "port", name, "5432/tcp"],
                    capture_output=True, text=True, check=True,
                    timeout=min(probe_timeout, POSTGRES_PORT_TIMEOUT, max(0.1, port_remaining)),
                )
            except subprocess.TimeoutExpired:
                port_timeouts += 1
                port_now = time.monotonic()
                port_remaining = port_deadline - port_now
                if port_remaining <= 0:
                    raise Failed(_postgres_timeout_message(
                        name, "docker port", POSTGRES_PORT_TIMEOUT, port_attempts, port_timeouts, None, ""
                    ))
                time.sleep(min(POSTGRES_POLL_INTERVAL, port_remaining))
                port_now = time.monotonic()
                continue
            port_lines = [line.strip() for line in (port_result.stdout or "").splitlines() if ":" in line]
            if not port_lines:
                detail = "\n".join(
                    part for part in ((port_result.stdout or "").strip(), (port_result.stderr or "").strip()) if part
                )
                raise Failed("docker port returned no mapping for {0}: {1}".format(name, detail[-400:] or "<empty>"))
            port = port_lines[0].rsplit(":", 1)[1]

        ready = True
        return "postgres://persona:n1-only@127.0.0.1:{0}/persona?sslmode=disable".format(port)
    finally:
        if started and not ready:
            remove_container(name)


def go_test(server_dir, pattern, env, label, package="db"):
    """Run one test, verbose, and fail unless it passed (a skip would hide a broken probe)."""
    # Throwaway probe binaries need no DWARF debug info or redundant vet pass (build-vet-* vets HEAD).
    result = subprocess.run(["go", "test", "-ldflags=-w", "-vet=off", "-count=1", "-v", "-run", pattern,
                             "./internal/" + package],
                            cwd=server_dir, env=env, capture_output=True, text=True, timeout=GO_TIMEOUT)
    sys.stdout.write(result.stdout[-4000:])
    if result.returncode != 0 or "--- PASS: " + pattern.strip("^$") not in result.stdout:
        sys.stderr.write(result.stderr[-4000:])
        raise Failed("{0} did not pass".format(label))


def compile_probe(server_dir, out_binary, env, label, package="db"):
    """Pre-compile a throwaway test binary so its compilation can overlap with HEAD migrations."""
    result = subprocess.run(["go", "test", "-ldflags=-w", "-vet=off", "-c", "-o", str(out_binary),
                             "./internal/" + package],
                            cwd=server_dir, env=env, capture_output=True, text=True, timeout=GO_TIMEOUT)
    if result.returncode != 0:
        sys.stdout.write(result.stdout[-4000:])
        sys.stderr.write(result.stderr[-4000:])
        raise Failed("{0} build failed".format(label))


def run_compiled_probe(binary, server_dir, pattern, env, label, package="db"):
    """Run a pre-compiled test binary and fail unless it passed."""
    result = subprocess.run([str(binary), "-test.v", "-test.count=1", "-test.run", pattern],
                            cwd=Path(server_dir) / "internal" / package, env=env,
                            capture_output=True, text=True, timeout=GO_TIMEOUT)
    sys.stdout.write(result.stdout[-4000:])
    if result.returncode != 0 or "--- PASS: " + pattern.strip("^$") not in result.stdout:
        sys.stderr.write(result.stderr[-4000:])
        raise Failed("{0} did not pass".format(label))


def add_previous_worktree(worktree, previous):
    """Create a detached worktree for `previous` with the server and its local Go dependencies."""
    git("worktree", "add", "--no-checkout", "--detach", str(worktree), previous)
    sparse = subprocess.run(
        ["git", "-c", "core.hooksPath=" + os.devnull, "-C", str(worktree),
         "sparse-checkout", "set", "--cone", "server", "sdk/go", "extensions/imessage"],
        capture_output=True, text=True, timeout=120,
    )
    if sparse.returncode != 0:
        # Fallback for repositories or git builds without cone sparse-checkout support.
        subprocess.run(
            ["git", "-c", "core.hooksPath=" + os.devnull, "-C", str(worktree), "sparse-checkout", "disable"],
            capture_output=True, text=True, timeout=60,
        )
    subprocess.run(
        ["git", "-c", "core.hooksPath=" + os.devnull, "-C", str(worktree), "checkout", "--detach", previous],
        capture_output=True, text=True, check=True, timeout=120,
    )


def check_wire(previous, worktree, env):
    probe = Path("server/internal/compatprobe")
    frozen = ROOT / probe / "testdata" / f"wire-corpus-{previous}.json"
    if previous == "v0.16.0":
        recorded = worktree.parent / "wire.json"
        shutil.copyfile(ROOT / probe / "wire_corpus_test.go", worktree / probe / "wire_corpus_test.go")
        go_test(worktree / "server", "^TestRecordWireCorpus$", {**env, "PERSONA_WIRE_CORPUS_OUT": str(recorded)},
                "release wire recorder", "compatprobe")
        expected = json.loads(frozen.read_text())
        if json.loads(recorded.read_text()) != {key: value for key, value in expected.items() if not key.startswith("app.")}:
            raise Failed(f"{previous} wire types or handshake differ from the frozen corpus")
    go_test(ROOT / "server", "^TestWireCorpusReplay$", env, "wire replay", "compatprobe")


def main():
    head = git("rev-parse", "HEAD").stdout.strip()
    previous = os.environ.get("N1_PREVIOUS_TAG") or choose_previous(stable_tags_with_commits(), head)
    if not previous:
        raise Failed("no previous stable release tag: fetch tags (git fetch --tags) or set N1_PREVIOUS_TAG")
    print("n1-compat: previous release {0} at HEAD {1}".format(previous, head[:12]))

    container = None
    temp = None
    worktree = None
    url = os.environ.get("PERSONA_N1_DATABASE_URL")
    try:
        if not url:
            name = "persona-n1-{0}".format(os.getpid())
            # Start Postgres in parallel with environment cleanup and previous-tag sparse worktree creation
            # so container boot/init never sits serially on the critical path.
            with concurrent.futures.ThreadPoolExecutor(max_workers=2) as prep:
                pg_future = prep.submit(start_postgres, name)
                try:
                    env = clean_environment(os.environ)
                    temp = Path(tempfile.mkdtemp(prefix="persona-n1-"))
                    worktree = temp / "previous"
                    add_previous_worktree(worktree, previous)
                except BaseException:
                    try:
                        pg_future.result()
                        container = name
                    except BaseException:
                        pass
                    raise
                url = pg_future.result()
                container = name
        else:
            env = clean_environment(os.environ)
            temp = Path(tempfile.mkdtemp(prefix="persona-n1-"))
            worktree = temp / "previous"
            add_previous_worktree(worktree, previous)
        shutil.copyfile(ROOT / PROBE, worktree / PROBE)
        probe_bin = temp / "n1-probe.test"
        # Overlap all three independent compile/run steps: wire corpus replay (read-only), HEAD migrations
        # (compiling & running HEAD ./internal/db), and pre-compiling the previous release's ./internal/db probe
        # binary (which shares zero Go build cache entries with HEAD's changed db package). Once HEAD migrations
        # finish, execute the already-compiled probe binary immediately (~0.1s) against the migrated database.
        with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
            wire_future = pool.submit(check_wire, previous, worktree, env)
            migrate_future = pool.submit(
                go_test, ROOT / "server", "^TestN1CompatMigrate$",
                {**env, "PERSONA_N1_MIGRATE_URL": url}, "HEAD migrations",
            )
            probe_build_future = pool.submit(
                compile_probe, worktree / "server", probe_bin, env,
                "previous release probe",
            )
            migrate_future.result()
            probe_build_future.result()
            wire_future.result()
        run_compiled_probe(probe_bin, worktree / "server", "^TestN1CompatProbe$",
                           {**env, "PERSONA_N1_DATABASE_URL": url},
                           "previous release reading the migrated database")
        print("n1-compat: OK ({0} opens and reads the database migrated by HEAD)".format(previous))
    finally:
        if worktree is not None:
            try:
                git("worktree", "remove", "--force", str(worktree), check=False)
            except (subprocess.SubprocessError, OSError) as error:
                sys.stderr.write("n1-compat: warning: failed to remove worktree {0}: {1}\n".format(worktree, error))
        if temp is not None:
            shutil.rmtree(temp, ignore_errors=True)
        if container:
            remove_container(container)


if __name__ == "__main__":
    try:
        main()
    except (Failed, subprocess.SubprocessError, OSError) as error:
        sys.stderr.write("n1-compat: FAIL {0}\n".format(error))
        sys.exit(1)
