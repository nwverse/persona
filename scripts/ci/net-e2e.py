#!/usr/bin/env python3
"""End-to-end check for tunnels between computers (#18406, phase 1).

Builds personad, persona-hub, persona-manager, persona-node and persona-link from a checkout
(default: this one) with server/build-tags.txt, starts a disposable postgres:18-alpine container
and an isolated hub + built-in manager on free loopback ports with a clean environment and its own
hub.json and token, pairs three nodes (alpha, beta, gamma) in separate isolated homes without
systemd, sets gamma's trust to work at run time, and starts target loopback services for beta
(an unprivileged sshd with ephemeral keys, an HTTP server with a known file, and an unexposed TCP
listener).

Nothing of this computer's own hub, node, Persona Link or ~/.persona is read or touched; every
process started by the script is stopped by its own PID in finally (also on Ctrl-C and timeout).
Every wait has a timeout, and the script ends with one verdict line: PASS, FAIL or TIMEOUT.

    python3 scripts/ci/net-e2e.py [--checkout <dir>] [--work <dir>] [--bindir <dir>]
        [--keep] [--timeout <seconds>]

Needs Go, Docker (DOCKER names another client), OpenSSH (/usr/sbin/sshd, ssh, ssh-keygen),
and Python 3.9+.
"""
import argparse
import getpass
import http.server
import json
import os
import re
import secrets
import shutil
import signal
import socket
import socketserver
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
DOCKER = os.environ.get("DOCKER", "docker")
POSTGRES_IMAGE = "postgres:18-alpine"
PROGRAMS = ("personad", "persona-hub", "persona-manager", "persona-node", "persona-link")


class Failed(Exception):
    pass


class TimedOut(Exception):
    pass


class Interrupted(Exception):
    pass


class Deadline:
    def __init__(self, seconds):
        self.end = time.monotonic() + seconds

    def remaining(self, limit):
        left = self.end - time.monotonic()
        if left <= 0:
            raise TimedOut("overall --timeout")
        return min(limit, left)


def check(cond, why):
    if not cond:
        raise Failed(why)


class Reporter:
    def __init__(self):
        self.rows = []
        self.failed = 0

    def record(self, name, ok, detail=""):
        self.rows.append({"name": name, "ok": bool(ok), "detail": detail})
        word = "PASS" if ok else "FAIL"
        if not ok:
            self.failed += 1
        suffix = f" ({detail})" if detail else ""
        print(f"{word} {name}{suffix}", flush=True)
        return ok

    def require(self, name, cond, detail=""):
        if not self.record(name, cond, detail):
            raise Failed(f"{name}: {detail}" if detail else name)


def listening_ports():
    """TCP ports currently listening on this host (via ss -ltn), so we never collide with them."""
    ports = set()
    try:
        r = subprocess.run(["ss", "-ltn"], capture_output=True, text=True, timeout=10)
        if r.returncode != 0:
            return ports
        for line in r.stdout.splitlines()[1:]:
            parts = line.split()
            if len(parts) < 4:
                continue
            local = parts[3]
            if ":" in local:
                raw_port = local.rsplit(":", 1)[1]
                if raw_port.isdigit():
                    ports.add(int(raw_port))
    except (OSError, subprocess.SubprocessError):
        pass
    return ports


def pick_free_port(reserved):
    """Pick an unused loopback TCP port not in reserved or currently listening on the host."""
    in_use = listening_ports() | reserved
    for _ in range(64):
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
            s.bind(("127.0.0.1", 0))
            port = s.getsockname()[1]
        if port not in in_use:
            reserved.add(port)
            return port
    raise Failed("could not find a free loopback port")


def go_env_defaults():
    """Read Go cache locations from the host's Go toolchain without leaking any PERSONA_* vars."""
    out = {}
    for key in ("GOCACHE", "GOMODCACHE", "GOPATH"):
        if key in os.environ and os.environ[key]:
            out[key] = os.environ[key]
            continue
        r = subprocess.run(["go", "env", key], capture_output=True, text=True, timeout=15)
        if r.returncode == 0 and r.stdout.strip():
            out[key] = r.stdout.strip()
    return out


def clean_env(home, tmp_dir, *, for_go=False, extra=None):
    """Build an isolated environment that never sees the host's ~/.persona, hub, node or engines."""
    home = Path(home)
    persona_home = home / ".persona"
    xdg_config = home / ".config"
    xdg_runtime = home / ".run"
    for d in (home, persona_home, xdg_config, xdg_runtime, tmp_dir):
        d.mkdir(parents=True, exist_ok=True)
    base_path = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
    if for_go:
        go_bin = shutil.which("go")
        if go_bin:
            go_dir = str(Path(go_bin).resolve().parent)
            if go_dir not in base_path.split(":"):
                base_path = f"{go_dir}:{base_path}"
    env = {
        "PATH": base_path,
        "HOME": str(home),
        "PERSONA_HOME": str(persona_home),
        "XDG_CONFIG_HOME": str(xdg_config),
        "XDG_RUNTIME_DIR": str(xdg_runtime),
        "TMPDIR": str(tmp_dir),
        "LANG": "C.UTF-8",
        "LC_ALL": "C.UTF-8",
        "USER": getpass.getuser(),
        "LOGNAME": getpass.getuser(),
        # Keep nodes away from any terminal engine running on this computer.
        "HERDR_SOCKET_PATH": str(home / "no-herdr.sock"),
        "HC_SOCKET": str(home / "no-hc.sock"),
    }
    if for_go:
        for k, v in os.environ.items():
            if k.startswith("GO") or k == "CGO_ENABLED":
                env[k] = v
        for k, v in go_env_defaults().items():
            env.setdefault(k, v)
        env["GOTMPDIR"] = str(tmp_dir)
    if extra:
        env.update(extra)
    return env


def run(args, timeout, **kw):
    try:
        return subprocess.run(args, timeout=timeout, capture_output=True, text=True, **kw)
    except subprocess.TimeoutExpired:
        raise TimedOut(" ".join(map(str, args[:4])))


def wait_for(what, seconds, probe, interval=0.5):
    deadline = time.monotonic() + seconds
    last_err = None
    while True:
        try:
            res = probe()
            if res:
                return res
        except (OSError, urllib.error.URLError, json.JSONDecodeError) as e:
            last_err = e
        if time.monotonic() >= deadline:
            suffix = f" ({last_err})" if last_err else ""
            raise TimedOut(f"{what}{suffix}")
        time.sleep(interval)


def stop_proc_group(proc, name, timeout=15):
    """Stop one subprocess started with start_new_session=True, strictly by its own PID."""
    if proc is None:
        return None
    if proc.poll() is not None:
        return proc.returncode
    try:
        os.killpg(proc.pid, signal.SIGTERM)
    except ProcessLookupError:
        return proc.poll()
    try:
        return proc.wait(timeout=timeout)
    except subprocess.TimeoutExpired:
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        try:
            return proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            raise Failed(f"{name} (pid {proc.pid}) did not exit after SIGKILL")


def build_programs(checkout, bindir, tmp_dir, deadline):
    server_dir = checkout / "server"
    tags_file = server_dir / "build-tags.txt"
    tags = tags_file.read_text().strip() if tags_file.exists() else ""
    bindir.mkdir(parents=True, exist_ok=True)
    build_home = bindir.parent / "build-home"
    env = clean_env(build_home, tmp_dir, for_go=True)
    cmd = ["go", "build"]
    if tags:
        cmd += ["-tags", tags]
    cmd += ["-trimpath", "-o", str(bindir) + "/"]
    cmd += [f"./cmd/{p}" for p in PROGRAMS]
    r = run(cmd, deadline.remaining(900), cwd=server_dir, env=env)
    if r.returncode != 0:
        raise Failed("go build: " + (r.stderr or r.stdout).strip()[-2000:])
    for p in PROGRAMS:
        check((bindir / p).is_file(), f"missing built binary {bindir / p}")


class DisposablePostgres:
    def __init__(self, name):
        self.name = name
        self.password = secrets.token_hex(12)
        self.url = ""
        self.started = False

    def start(self, deadline):
        cmd = [
            DOCKER, "run", "--detach", "--name", self.name,
            "-e", "POSTGRES_USER=persona",
            "-e", f"POSTGRES_PASSWORD={self.password}",
            "-e", "POSTGRES_DB=persona",
            "-p", "127.0.0.1::5432",
            POSTGRES_IMAGE,
            "-c", "fsync=off",
            "-c", "synchronous_commit=off",
            "-c", "full_page_writes=off",
        ]
        r = run(cmd, deadline.remaining(180))
        if r.returncode != 0:
            raise Failed("start postgres container: " + (r.stderr or r.stdout).strip())
        self.started = True

        def ready():
            if run([DOCKER, "exec", self.name, "pg_isready", "-U", "persona", "-d", "persona"], 10).returncode != 0:
                return False
            return run([DOCKER, "exec", self.name, "psql", "-h", "127.0.0.1", "-U", "persona", "-d", "persona",
                        "-c", "select 1"], 10).returncode == 0

        wait_for("disposable postgres readiness", deadline.remaining(90), ready, interval=0.5)
        pr = run([DOCKER, "port", self.name, "5432/tcp"], 10)
        if pr.returncode != 0 or not pr.stdout.strip():
            raise Failed("docker port 5432/tcp: " + pr.stderr.strip())
        port = pr.stdout.strip().splitlines()[0].rsplit(":", 1)[1]
        self.url = f"postgres://persona:{self.password}@127.0.0.1:{port}/persona?sslmode=disable"
        return self.url

    def psql(self, sql, db_name="persona", timeout=20):
        r = run([DOCKER, "exec", self.name, "psql", "-v", "ON_ERROR_STOP=1", "-h", "127.0.0.1",
                 "-U", "persona", "-d", db_name, "-Atc", sql], timeout)
        if r.returncode != 0:
            raise Failed(f"psql ({db_name}): {(r.stderr or r.stdout).strip()}")
        return r.stdout.strip()

    def stop(self):
        if not self.started:
            return
        try:
            subprocess.run([DOCKER, "rm", "-fv", self.name], capture_output=True, text=True, timeout=60)
        finally:
            self.started = False


class DisposableHub:
    def __init__(self, bindir, work, tmp_dir, http_port, tls_port, db_url):
        self.bindir = bindir
        self.work = work
        self.tmp_dir = tmp_dir
        self.home = work / "hub-home"
        self.persona_dir = self.home / ".persona"
        self.http_port = http_port
        self.tls_port = tls_port
        self.base = f"http://127.0.0.1:{http_port}"
        self.token = secrets.token_hex(24)
        self.db_url = db_url
        self.log = work / "hub.log"
        self.proc = None
        self._log_file = None
        self._session_filter_state = False

    def env(self, **extra):
        merged = {"PERSONA_LOCAL_NODE": "0"}
        merged.update(extra)
        return clean_env(self.home, self.tmp_dir, extra=merged)

    def manager_config_path(self):
        return self.persona_dir / "managers/assistant/manager.json"

    def write_config(self):
        self.persona_dir.mkdir(parents=True, exist_ok=True)
        self.persona_dir.chmod(0o700)
        cfg = self.persona_dir / "hub.json"
        data = {
            "listen": f"127.0.0.1:{self.http_port}",
            "token": self.token,
            "public_url": self.base,
            "name": "Net E2E Hub",
            "database_url": self.db_url,
            "machines": [],
            "public": {"tls_listen": f"127.0.0.1:{self.tls_port}"},
        }
        cfg.write_text(json.dumps(data, indent=2) + "\n")
        cfg.chmod(0o600)

    def start(self, deadline):
        self.write_config()
        self._log_file = open(self.log, "w")
        self.proc = subprocess.Popen(
            [str(self.bindir / "persona-hub"), "run"],
            cwd=self.work,
            env=self.env(),
            stdout=self._log_file,
            stderr=subprocess.STDOUT,
            start_new_session=True,
        )

        def healthy():
            check(self.proc.poll() is None, f"hub exited ({self.proc.returncode}) before healthy")
            status, body = self.api("GET", "/api/v1/health", auth=False)
            return status == 200 and json.loads(body).get("ok") is True

        wait_for("disposable hub health", deadline.remaining(90), healthy, interval=0.5)

        mod_re = re.compile(r"modules: loaded (.+)$", re.M)

        def manager_ready():
            check(self.proc.poll() is None, f"hub exited ({self.proc.returncode}) before manager ready")
            if not self.log.exists() or not mod_re.search(self.log.read_text()):
                return False
            mgr_cfg = self.manager_config_path()
            if not mgr_cfg.is_file():
                return False
            try:
                raw = json.loads(mgr_cfg.read_text())
            except json.JSONDecodeError:
                return False
            from_hub = raw.get("machines_from_hub") or {}
            return from_hub.get("own") is True

        wait_for("built-in manager ready and own-list active", deadline.remaining(120), manager_ready, interval=0.5)

    def api(self, method, path, body=None, token=None, auth=True, timeout=15):
        headers = {}
        data = None
        if auth:
            headers["Authorization"] = f"Bearer {token if token is not None else self.token}"
        if body is not None:
            data = json.dumps(body).encode("utf-8")
            headers["Content-Type"] = "application/json"
        req = urllib.request.Request(self.base + path, data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(req, timeout=timeout) as resp:
                return resp.status, resp.read().decode("utf-8")
        except urllib.error.HTTPError as e:
            return e.code, e.read().decode("utf-8")

    def pair_link(self, machine_id, add=True, deadline=None):
        cmd = [str(self.bindir / "personad"), "hub", "pair", "--machine", machine_id]
        if add:
            cmd.append("--add")
        limit = deadline.remaining(30) if deadline else 30
        r = run(cmd, limit, cwd=self.work, env=self.env())
        if r.returncode != 0:
            raise Failed(f"hub pair --machine {machine_id}: {(r.stderr or r.stdout).strip()[-1000:]}")
        url = r.stdout.strip().splitlines()[-1].strip() if r.stdout.strip() else ""
        check(url.startswith("persona://link?"), f"unexpected pair link for {machine_id}: {url!r}")
        return url

    def confirm_machine(self, machine_id):
        status, body = self.api("POST", f"/api/v1/machines/{machine_id}/confirm", body={})
        check(status == 200, f"confirm {machine_id}: HTTP {status} {body[:300]}")

    def disable_herdr_autostart(self, machine_id):
        """Turn off herdr_autostart so disposable e2e nodes never spawn detached herdr daemons."""
        status, body = self.api("PUT", f"/api/v1/machines/{machine_id}/herdr", body={"autostart": False})
        check(status == 200, f"disable herdr autostart for {machine_id}: HTTP {status} {body[:300]}")

    def machines(self):
        status, body = self.api("GET", "/api/v1/machines")
        check(status == 200, f"GET /api/v1/machines: HTTP {status} {body[:300]}")
        return json.loads(body).get("machines") or []

    def wait_machine_online(self, machine_id, deadline, want_online=True, want_trust=None, timeout=60):
        def probe():
            check(self.proc.poll() is None, f"hub exited ({self.proc.returncode}) while waiting for {machine_id}")
            for m in self.machines():
                if m.get("id") != machine_id:
                    continue
                if bool(m.get("online")) != want_online:
                    return None
                if want_trust is not None and (m.get("trust") or "") != want_trust:
                    return None
                return m
            return None

        return wait_for(
            f"machine {machine_id} online={want_online}" + (f" trust={want_trust!r}" if want_trust is not None else ""),
            deadline.remaining(timeout),
            probe,
            interval=0.5,
        )

    def set_machine_trust(self, machine_id, trust, deadline):
        """Set machines[].trust (e.g. 'work' or '') in the manager's own list and trigger a live handover.

        Editing manager.json alone takes effect at the hub's next devices.config handover
        (docs/assistant/managers.md, "Each manager's computers"); toggling the hub-level
        persona-session-filter setting calls devicesConfigChanged(), delivering devices.config
        within ~200 ms without restarting the hub or manager.
        """
        cfg_path = self.manager_config_path()
        check(cfg_path.is_file(), f"manager.json missing at {cfg_path}")
        raw = json.loads(cfg_path.read_text())
        machines = raw.get("machines")
        check(isinstance(machines, list), f"manager.json has no machines list: {cfg_path}")
        found = False
        for entry in machines:
            if isinstance(entry, dict) and entry.get("id") == machine_id:
                if trust:
                    entry["trust"] = trust
                else:
                    entry.pop("trust", None)
                found = True
                break
        check(found, f"machine {machine_id!r} not found in {cfg_path}")
        tmp_path = cfg_path.with_suffix(".json.tmp")
        tmp_path.write_text(json.dumps(raw, indent=2) + "\n")
        tmp_path.chmod(0o600)
        os.replace(tmp_path, cfg_path)

        # Trigger devicesConfigChanged() on the running hub so the manager calls Configure -> withOwnList.
        self._session_filter_state = not self._session_filter_state
        status, body = self.api("PUT", "/api/v1/machines/persona-session-filter",
                                body={"on": self._session_filter_state})
        check(status == 200, f"trigger devices.config handover: HTTP {status} {body[:300]}")

    def wait_reported_trust(self, pg, machine_id, want_trust, deadline, timeout=30):
        """Wait until the hub records the manager's reported entry for machine_id with the expected trust."""
        def probe():
            out = pg.psql("SELECT value::text FROM hub_settings WHERE key = 'hub.machine_entries'")
            if not out:
                return False
            data = json.loads(out)
            for entries in data.values():
                if not isinstance(entries, dict) or machine_id not in entries:
                    continue
                cfg = (entries[machine_id] or {}).get("cfg") or {}
                got = cfg.get("trust", "")
                if got == want_trust:
                    return True
            return False

        wait_for(f"hub reported entry {machine_id} trust={want_trust!r}", deadline.remaining(timeout), probe, interval=0.5)

    def stop(self):
        try:
            code = stop_proc_group(self.proc, "persona-hub", timeout=30)
            self.proc = None
            return code
        finally:
            if self._log_file is not None:
                self._log_file.close()
                self._log_file = None


class IsolatedNode:
    def __init__(self, machine_id, bindir, work, tmp_dir):
        self.id = machine_id
        self.bindir = bindir
        self.work = work
        self.tmp_dir = tmp_dir
        self.home = work / f"node-{machine_id}"
        self.persona_dir = self.home / ".persona"
        self.node_log = work / f"node-{machine_id}.log"
        self.link_log = work / f"link-{machine_id}.log"
        self.link_stdio = work / f"link-{machine_id}-stdio.log"
        self.node_proc = None
        self.link_proc = None
        self._node_log_f = None
        self._link_stdio_f = None

    def env(self, **extra):
        return clean_env(self.home, self.tmp_dir, extra=extra)

    def pair(self, pair_url, deadline):
        r = run([str(self.bindir / "persona-link"), "pair", pair_url],
                deadline.remaining(60), cwd=self.work, env=self.env())
        if r.returncode != 0:
            raise Failed(f"persona-link pair ({self.id}): {(r.stderr or r.stdout).strip()[-1000:]}")
        check((self.persona_dir / "link.json").is_file(), f"{self.id}: link.json missing after pair")
        check(not (self.persona_dir / "hub.json").exists(), f"{self.id}: unexpected hub.json in node home")

    def start_node(self, deadline):
        self._node_log_f = open(self.node_log, "a")
        self.node_proc = subprocess.Popen(
            [str(self.bindir / "persona-node"), "node", "--attach"],
            cwd=self.work,
            env=self.env(),
            stdout=self._node_log_f,
            stderr=subprocess.STDOUT,
            start_new_session=True,
        )
        attach_sock = self.persona_dir / "node-attach.sock"
        node_sock = self.persona_dir / "node.sock"

        def socks_ready():
            check(self.node_proc.poll() is None, f"persona-node ({self.id}) exited ({self.node_proc.returncode})")
            return attach_sock.exists() and node_sock.exists()

        wait_for(f"node {self.id} sockets", deadline.remaining(30), socks_ready, interval=0.2)

    def start_link(self, deadline):
        self._link_stdio_f = open(self.link_stdio, "a")
        self.link_proc = subprocess.Popen(
            [str(self.bindir / "persona-link"), "run", "--log", str(self.link_log)],
            cwd=self.work,
            env=self.env(),
            stdout=self._link_stdio_f,
            stderr=subprocess.STDOUT,
            start_new_session=True,
        )
        # Brief liveness check so an immediate startup failure surfaces quickly.
        time.sleep(0.2)
        check(self.link_proc.poll() is None, f"persona-link ({self.id}) exited ({self.link_proc.returncode})")

    def start(self, deadline):
        self.start_node(deadline)
        self.start_link(deadline)

    def stop_node(self):
        try:
            stop_proc_group(self.node_proc, f"persona-node ({self.id})", timeout=15)
            self.node_proc = None
        finally:
            if self._node_log_f is not None:
                self._node_log_f.close()
                self._node_log_f = None

    def stop_link(self):
        try:
            stop_proc_group(self.link_proc, f"persona-link ({self.id})", timeout=15)
            self.link_proc = None
        finally:
            if self._link_stdio_f is not None:
                self._link_stdio_f.close()
                self._link_stdio_f = None

    def stop(self):
        self.stop_link()
        self.stop_node()


class TargetServices:
    """Loopback services for beta: an isolated sshd, an HTTP file server, and an unexposed TCP listener."""

    def __init__(self, work, tmp_dir, ssh_port, http_port, unexposed_port):
        self.work = work
        self.tmp_dir = tmp_dir
        self.ssh_port = ssh_port
        self.http_port = http_port
        self.unexposed_port = unexposed_port
        self.ssh_dir = work / "beta-ssh"
        self.www_dir = work / "beta-www"
        self.http_filename = "net-e2e-check.txt"
        self.http_body = f"persona-net-e2e-{secrets.token_hex(12)}\n"
        self.sshd_log = work / "beta-sshd.log"
        self.sshd_proc = None
        self._sshd_log_f = None
        self.http_server = None
        self.unexposed_server = None
        self.client_key = self.ssh_dir / "client_ed25519"
        self.known_hosts = self.ssh_dir / "known_hosts"

    def start(self, deadline):
        self.ssh_dir.mkdir(parents=True, exist_ok=True)
        self.ssh_dir.chmod(0o700)
        self.www_dir.mkdir(parents=True, exist_ok=True)
        (self.www_dir / self.http_filename).write_text(self.http_body)

        host_key = self.ssh_dir / "host_ed25519"
        authorized = self.ssh_dir / "authorized_keys"
        for key_path in (host_key, self.client_key):
            r = run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", str(key_path)],
                    deadline.remaining(30))
            if r.returncode != 0:
                raise Failed(f"ssh-keygen {key_path.name}: {(r.stderr or r.stdout).strip()}")
        authorized.write_text((self.client_key.with_suffix(".pub")).read_text())
        authorized.chmod(0o600)

        host_pub = (host_key.with_suffix(".pub")).read_text().strip()
        # Accept both direct loopback and *.persona virtual hostnames for this run's sshd port.
        self.known_hosts.write_text(
            f"[127.0.0.1]:{self.ssh_port} {host_pub}\n"
            f"[beta.persona]:{self.ssh_port} {host_pub}\n"
        )
        self.known_hosts.chmod(0o600)

        user = getpass.getuser()
        sshd_cfg = self.ssh_dir / "sshd_config"
        sshd_cfg.write_text(
            f"ListenAddress 127.0.0.1:{self.ssh_port}\n"
            f"Port {self.ssh_port}\n"
            f"HostKey {host_key}\n"
            f"PidFile {self.ssh_dir / 'sshd.pid'}\n"
            f"AuthorizedKeysFile {authorized}\n"
            "PasswordAuthentication no\n"
            "KbdInteractiveAuthentication no\n"
            "PubkeyAuthentication yes\n"
            "UsePAM no\n"
            "StrictModes no\n"
            f"AllowUsers {user}\n"
            "Subsystem sftp internal-sftp\n"
        )
        sshd_cfg.chmod(0o600)

        sshd_bin = "/usr/sbin/sshd" if os.path.exists("/usr/sbin/sshd") else shutil.which("sshd")
        check(bool(sshd_bin), "sshd binary not found (/usr/sbin/sshd)")
        self._sshd_log_f = open(self.sshd_log, "w")
        sshd_env = {
            "PATH": os.environ.get("PATH", "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"),
            "HOME": str(self.work / "sshd-home"),
            "TMPDIR": str(self.tmp_dir),
            "LANG": "C.UTF-8",
        }
        (self.work / "sshd-home").mkdir(parents=True, exist_ok=True)
        self.sshd_proc = subprocess.Popen(
            [sshd_bin, "-D", "-e", "-f", str(sshd_cfg)],
            cwd=self.work,
            env=sshd_env,
            stdout=self._sshd_log_f,
            stderr=subprocess.STDOUT,
            start_new_session=True,
        )

        def ssh_banner():
            check(self.sshd_proc.poll() is None, f"sshd exited ({self.sshd_proc.returncode})")
            with socket.create_connection(("127.0.0.1", self.ssh_port), timeout=2) as s:
                s.settimeout(2)
                data = s.recv(64)
                return data.startswith(b"SSH-")

        wait_for("beta sshd banner", deadline.remaining(30), ssh_banner, interval=0.2)

        www_dir = str(self.www_dir)

        class QuietHandler(http.server.SimpleHTTPRequestHandler):
            def __init__(self, *a, **kw):
                super().__init__(*a, directory=www_dir, **kw)

            def log_message(self, *a):
                pass

        self.http_server = http.server.ThreadingHTTPServer(("127.0.0.1", self.http_port), QuietHandler)
        self.http_server.daemon_threads = True
        threading.Thread(target=self.http_server.serve_forever, daemon=True).start()

        class UnexposedHandler(socketserver.BaseRequestHandler):
            def handle(self):
                try:
                    self.request.sendall(b"UNEXPOSED\n")
                except OSError:
                    pass

        class ThreadedTCPServer(socketserver.ThreadingMixIn, socketserver.TCPServer):
            allow_reuse_address = True
            daemon_threads = True

        self.unexposed_server = ThreadedTCPServer(("127.0.0.1", self.unexposed_port), UnexposedHandler)
        threading.Thread(target=self.unexposed_server.serve_forever, daemon=True).start()

    def verify_local(self, deadline):
        """Sanity-check all three target services directly on 127.0.0.1."""
        # 1. Direct ssh login
        user = getpass.getuser()
        r = run(
            [
                "ssh",
                "-F", "/dev/null",
                "-o", "BatchMode=yes",
                "-o", "StrictHostKeyChecking=yes",
                "-o", f"UserKnownHostsFile={self.known_hosts}",
                "-o", "IdentitiesOnly=yes",
                "-o", "ConnectTimeout=10",
                "-i", str(self.client_key),
                "-p", str(self.ssh_port),
                f"{user}@127.0.0.1",
                "echo ssh-local-ok",
            ],
            deadline.remaining(30),
        )
        check(r.returncode == 0 and r.stdout.strip() == "ssh-local-ok",
              f"direct ssh check failed (exit {r.returncode}): {(r.stderr or r.stdout).strip()[:400]}")

        # 2. Direct HTTP GET
        with urllib.request.urlopen(f"http://127.0.0.1:{self.http_port}/{self.http_filename}", timeout=10) as resp:
            got = resp.read().decode("utf-8")
            check(resp.status == 200 and got == self.http_body, f"direct HTTP mismatch: status={resp.status} body={got!r}")

        # 3. Direct unexposed TCP listener
        with socket.create_connection(("127.0.0.1", self.unexposed_port), timeout=5) as s:
            s.settimeout(5)
            got = s.recv(64)
            check(got == b"UNEXPOSED\n", f"direct unexposed listener mismatch: {got!r}")

    def stop(self):
        if self.unexposed_server is not None:
            try:
                self.unexposed_server.shutdown()
                self.unexposed_server.server_close()
            finally:
                self.unexposed_server = None
        if self.http_server is not None:
            try:
                self.http_server.shutdown()
                self.http_server.server_close()
            finally:
                self.http_server = None
        try:
            stop_proc_group(self.sshd_proc, "beta sshd", timeout=15)
            self.sshd_proc = None
        finally:
            if self._sshd_log_f is not None:
                self._sshd_log_f.close()
                self._sshd_log_f = None


def tail_logs(work):
    for name in ("hub.log", "beta-sshd.log", "node-alpha.log", "link-alpha.log",
                 "node-beta.log", "link-beta.log", "node-gamma.log", "link-gamma.log"):
        p = work / name
        if p.is_file():
            text = p.read_text(errors="replace").strip()
            if text:
                sys.stderr.write(f"=== {name} (tail) ===\n{text[-1500:]}\n")


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--checkout", type=Path, default=ROOT, help="repository checkout to build (default: this checkout)")
    ap.add_argument("--work", type=Path, default=None,
                    help="work directory (created if missing, removed on exit unless --keep; default: mkdtemp under TMPDIR)")
    ap.add_argument("--bindir", type=Path, default=None,
                    help="use pre-built binaries from this directory instead of running go build")
    ap.add_argument("--keep", action="store_true", help="keep the work directory (logs, isolated homes) after teardown")
    ap.add_argument("--timeout", type=int, default=900, help="overall timeout in seconds (default: 900)")
    args = ap.parse_args()

    def handle_alarm(*_):
        raise TimedOut(f"whole check ({args.timeout}s)")

    def handle_interrupt(signum, _):
        raise Interrupted(f"signal {signum}")

    signal.signal(signal.SIGALRM, handle_alarm)
    signal.signal(signal.SIGINT, handle_interrupt)
    signal.signal(signal.SIGTERM, handle_interrupt)
    signal.alarm(args.timeout)

    deadline = Deadline(args.timeout)
    started = time.monotonic()
    checkout = args.checkout.resolve()

    if args.work is not None:
        work = args.work.expanduser().resolve()
        work.mkdir(parents=True, exist_ok=True)
    else:
        work = Path(tempfile.mkdtemp(prefix="persona-net-e2e."))
    tmp_dir = work / "tmp"
    tmp_dir.mkdir(parents=True, exist_ok=True)

    bindir = args.bindir.expanduser().resolve() if args.bindir else work / "bin"
    run_id = secrets.token_hex(4)
    pg = DisposablePostgres(f"persona-net-e2e-{run_id}")
    hub = None
    nodes = {}
    services = None
    rep = Reporter()
    verdict = "FAIL"
    detail = ""

    try:
        reserved = set()
        if args.bindir is None:
            t0 = time.monotonic()
            build_programs(checkout, bindir, tmp_dir, deadline)
            rep.record("build programs", True, f"{', '.join(PROGRAMS)} in {time.monotonic() - t0:.1f}s")
        else:
            for p in PROGRAMS:
                check((bindir / p).is_file(), f"missing binary {bindir / p}")
            rep.record("prebuilt programs", True, str(bindir))

        t0 = time.monotonic()
        db_url = pg.start(deadline)
        rep.record("disposable postgres", True, f"{pg.name} ready in {time.monotonic() - t0:.1f}s")

        http_port = pick_free_port(reserved)
        tls_port = pick_free_port(reserved)
        hub = DisposableHub(bindir, work, tmp_dir, http_port, tls_port, db_url)
        t0 = time.monotonic()
        hub.start(deadline)
        rep.record("disposable hub and manager", True,
                   f"http=127.0.0.1:{http_port} tls=127.0.0.1:{tls_port} in {time.monotonic() - t0:.1f}s")

        # Pair and start alpha, beta, gamma in separate isolated homes without systemd.
        for mid in ("alpha", "beta", "gamma"):
            node = IsolatedNode(mid, bindir, work, tmp_dir)
            nodes[mid] = node
            pair_url = hub.pair_link(mid, add=True, deadline=deadline)
            node.pair(pair_url, deadline)
            hub.confirm_machine(mid)
            hub.disable_herdr_autostart(mid)
            node.start(deadline)

        for mid in ("alpha", "beta", "gamma"):
            m = hub.wait_machine_online(mid, deadline, want_online=True, want_trust="")
            rep.record(f"node {mid} paired, confirmed and online", True,
                       f"transport={m.get('transport') or m.get('kind')}")

        # Set gamma to trust=work at run time via manager.json + live devices.config handover.
        t0 = time.monotonic()
        hub.set_machine_trust("gamma", "work", deadline)
        hub.wait_reported_trust(pg, "gamma", "work", deadline, timeout=30)
        m_gamma = hub.wait_machine_online("gamma", deadline, want_online=True, timeout=30)
        rep.record("gamma trust=work applied at run time", True,
                   f"reconnected online in {time.monotonic() - t0:.1f}s (transport={m_gamma.get('transport') or m_gamma.get('kind')})")

        # Start target services on beta's loopback.
        ssh_port = pick_free_port(reserved)
        beta_http_port = pick_free_port(reserved)
        unexposed_port = pick_free_port(reserved)
        services = TargetServices(work, tmp_dir, ssh_port, beta_http_port, unexposed_port)
        services.start(deadline)
        services.verify_local(deadline)
        rep.record("beta loopback target services", True,
                   f"sshd=127.0.0.1:{ssh_port} http=127.0.0.1:{beta_http_port} unexposed=127.0.0.1:{unexposed_port}")

        verdict = "PASS" if rep.failed == 0 else "FAIL"
    except TimedOut as e:
        verdict = "TIMEOUT"
        detail = str(e)
        print(f"FAIL timeout: {e}", file=sys.stderr, flush=True)
        tail_logs(work)
    except Interrupted as e:
        verdict = "FAIL"
        detail = str(e)
        print(f"FAIL interrupted: {e}", file=sys.stderr, flush=True)
    except Failed as e:
        verdict = "FAIL"
        detail = str(e)
        print(f"FAIL {e}", file=sys.stderr, flush=True)
        tail_logs(work)
    except Exception as e:
        verdict = "FAIL"
        detail = f"{type(e).__name__}: {e}"
        print(f"FAIL unexpected error: {detail}", file=sys.stderr, flush=True)
        tail_logs(work)
    finally:
        signal.alarm(0)
        if services is not None:
            try:
                services.stop()
            except Exception as e:
                print(f"cleanup warning (services): {e}", file=sys.stderr)
        for mid in reversed(list(nodes.keys())):
            try:
                nodes[mid].stop()
            except Exception as e:
                print(f"cleanup warning (node {mid}): {e}", file=sys.stderr)
        if hub is not None:
            try:
                hub_code = hub.stop()
                if verdict == "PASS" and hub_code not in (None, 0):
                    verdict = "FAIL"
                    detail = f"hub exited {hub_code} on SIGTERM"
                    print(f"FAIL hub clean shutdown (exit {hub_code})", flush=True)
            except Exception as e:
                print(f"cleanup warning (hub): {e}", file=sys.stderr)
                if verdict == "PASS":
                    verdict = "FAIL"
                    detail = f"hub shutdown: {e}"
        pg.stop()
        if args.keep:
            print(f"kept work directory: {work}", flush=True)
        else:
            shutil.rmtree(work, ignore_errors=True)

    elapsed = time.monotonic() - started
    passed = sum(1 for r in rep.rows if r["ok"])
    extra = f": {detail}" if detail else ""
    print(f"{verdict} net-e2e: {passed}/{len(rep.rows)} checks passed ({elapsed:.1f}s){extra}", flush=True)
    return 0 if verdict == "PASS" else 1


if __name__ == "__main__":
    sys.exit(main())
