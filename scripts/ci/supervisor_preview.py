#!/usr/bin/env python3
"""Capture the space-supervisor screens against a disposable mock after the remote Web build.

All processes and images live outside the checkout. Image records in the gate log let a reviewer
retrieve the captures without committing screenshots or depending on a runner-specific artifact path.
"""
import base64
import hashlib
import os
from pathlib import Path
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request

ROOT = Path(__file__).resolve().parents[2]


def port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def stop(child):
    if child.poll() is None:
        os.killpg(child.pid, signal.SIGTERM)
        try:
            child.wait(timeout=5)
        except subprocess.TimeoutExpired:
            os.killpg(child.pid, signal.SIGKILL)
            child.wait()


def ready(url, child):
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        if child.poll() is not None:
            raise RuntimeError("Preview service exited before becoming ready")
        try:
            with urllib.request.urlopen(url, timeout=1) as response:
                if response.status == 200:
                    return
        except OSError:
            pass
        time.sleep(0.1)
    raise RuntimeError("Preview service did not become ready")


def main():
    web = ROOT / "web"
    hub_port, web_port = port(), port()
    hub_url, web_url = f"http://127.0.0.1:{hub_port}", f"http://127.0.0.1:{web_port}"
    children = []
    with tempfile.TemporaryDirectory(prefix="persona-supervisor-preview-") as tmp:
        output = Path(tmp)
        with (output / "mock.log").open("w+") as mock_log, (output / "preview.log").open("w+") as web_log:
            try:
                install = subprocess.Popen(["npm", "exec", "--", "playwright", "install", "chromium"],
                    cwd=web, start_new_session=True)
                children.append(install)
                if install.wait(timeout=180) != 0:
                    raise RuntimeError("Chromium installation failed")
                executable = subprocess.check_output(["node", "--input-type=module", "-e",
                    'import {chromium} from "playwright-core"; process.stdout.write(chromium.executablePath())'],
                    cwd=web, text=True, timeout=10)
                env = {**os.environ, "PORT": str(hub_port), "MOCK_LOOSE": "1", "MOCK_SPACES": "1", "MOCK_LEADERS": "1"}
                mock = subprocess.Popen([sys.executable, "scripts/mock/mock_hub.py"], cwd=ROOT, env=env,
                    stdout=mock_log, stderr=subprocess.STDOUT, start_new_session=True)
                children.append(mock)
                ready(hub_url + "/api/v1/assistant/tracks", mock)
                preview = subprocess.Popen(["node", "node_modules/vite/bin/vite.js", "preview", "--host", "127.0.0.1",
                    "--port", str(web_port), "--strictPort"], cwd=web, env={**os.environ, "PERSONA_HUB_URL": hub_url},
                    stdout=web_log, stderr=subprocess.STDOUT, start_new_session=True)
                children.append(preview)
                ready(web_url, preview)
                browser = subprocess.Popen(["node", "e2e/space-supervisor.mjs", web_url, hub_url, tmp, executable],
                    cwd=web, start_new_session=True)
                children.append(browser)
                if browser.wait(timeout=180) != 0:
                    raise RuntimeError("Space supervisor browser assertions failed")
                captures = sorted(output.glob("*.png"))
                if not captures:
                    raise RuntimeError("Browser returned no screenshots")
                for path in captures:
                    data = path.read_bytes()
                    print("SUPERVISOR_PREVIEW_IMAGE", path.name, hashlib.sha256(data).hexdigest(),
                        base64.b64encode(data).decode(), flush=True)
                print(f"SUPERVISOR_PREVIEW_PASS captures={len(captures)}", flush=True)
            except Exception:
                for log in (mock_log, web_log):
                    log.flush()
                    log.seek(0)
                    print(log.read()[-12000:], file=sys.stderr)
                raise
            finally:
                for child in reversed(children):
                    stop(child)
                print("SUPERVISOR_PREVIEW_CLEANUP services=stopped browser=closed", flush=True)
    return 0


def interrupted(signum, _frame):
    raise SystemExit(128 + signum)


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, interrupted)
    sys.exit(main())
